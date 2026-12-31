package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/eventqueue"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/services/hub/internal/invocations"
	"github.com/ainsel-project/ainsel/services/hub/internal/tasklogs"
	"github.com/ainsel-project/ainsel/services/hub/internal/types"
)

// requireInternalToken checks the X-Internal-Token header against the
// configured shared secret. Returns true if the request is authorized.
func (s *Server) requireInternalToken(w http.ResponseWriter, r *http.Request) bool {
	if s.internalValidateSecret == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, "internal endpoints disabled")
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Token")), []byte(s.internalValidateSecret)) != 1 {
		httpx.WriteError(w, http.StatusUnauthorized, "invalid internal token")
		return false
	}
	return true
}

// handleIngestEvent accepts POST /api/internal/events from connectors
// (webhook-receiver). Protected by X-Internal-Token.
func (s *Server) handleIngestEvent(w http.ResponseWriter, r *http.Request) {
	if !s.requireInternalToken(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var evt eventqueue.Event
	if err := json.NewDecoder(r.Body).Decode(&evt); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if evt.ID == "" || evt.Connector == "" {
		httpx.WriteError(w, http.StatusBadRequest, "id and connector are required")
		return
	}

	// Stamp the channel the event is born in. The connector label decides it —
	// never whatever the publisher put in the body, since a stream you did not
	// publish to must not be writable by naming it. Provisioning happens here on
	// first sight, so an event can never be stored without a home even if the
	// reconciler has not run yet.
	if s.channelSvc != nil {
		channelID, err := s.channelSvc.ConnectorChannelFor(r.Context(), evt.Connector)
		if err != nil {
			// A missing channel is a broken registry, not a bad event: store it
			// unstamped rather than rejecting a webhook a connector already
			// accepted and would otherwise retry forever.
			slog.Warn("could not resolve birth channel", "event_id", evt.ID, "connector", evt.Connector, "error", err)
		}
		evt.ChannelID = channelID
	}

	if err := s.eventQueue.InsertEvent(r.Context(), evt); err != nil {
		slog.Error("ingest event failed", "event_id", evt.ID, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to store event")
		return
	}

	slog.Info("event ingested", "event_id", evt.ID, "connector", evt.Connector)
	w.WriteHeader(http.StatusAccepted)
}

// headerInvocationID names the task header carrying the invocation id. The
// same constant lives in the router and cron packages; the api package needs
// its own copy because it must rewrite the header when re-pointing a retry at
// a fresh invocation row.
const headerInvocationID = "X-Invocation-ID"

// taskInvocationUpdater and eventConnectorReader narrow the *eventqueue.Store
// surface recordRetryInvocation depends on, so tests can use fakes instead of
// a live PostgreSQL pool.
type taskInvocationUpdater interface {
	UpdateTaskInvocation(ctx context.Context, taskID int64, invocationID string, headers json.RawMessage) error
}

type eventConnectorReader interface {
	EventConnector(ctx context.Context, eventID string) (string, bool, error)
}

// recordRetryInvocation re-points a retry task at a freshly recorded
// invocation row, mutating task in place so the fetch-by-id response hands the
// runner the new id. A per-task Job worker never claims: the row stays
// 'pending' until its worker acks and NakTask increments attempts on it, so
// any task with attempts >= 1 is a retry.
//
// Only a finished ('terminal') invocation is superseded: a 'running' row or
// one that was pruned (unknown) means there is nothing to supersede and the
// task keeps its current id — which also makes a re-fetch of a task whose
// retried attempt is already running a no-op. The closed rows of earlier
// attempts are left untouched as history, which gives the Activity feed one
// row per attempt instead of a single row whose status flip-flops under
// concurrent attempts.
func recordRetryInvocation(ctx context.Context, rec invocations.Store, upd taskInvocationUpdater, events eventConnectorReader, task *eventqueue.Task) error {
	if task == nil || task.Attempts < 1 || task.AgentName == "" {
		return nil
	}
	if task.InvocationID != "" {
		// Only supersede a finished invocation. Get returning false means the
		// row was pruned (e.g. capacity eviction) — then keep the old id rather
		// than orphan the task on a row that was never persisted.
		if orig, ok := rec.Get(task.InvocationID); !ok || !orig.IsTerminal() {
			return nil
		}
	} // else: tasks routed without an invocation (e.g. channel transfers) also
	// get one from this retry on — until now they had none at any attempt.

	connector := ""
	if events != nil {
		c, known, err := events.EventConnector(ctx, task.EventID)
		if err != nil {
			// Best effort: an unknown connector does not justify hiding the
			// attempt — record without the label rather than fail the hook.
			slog.Warn("retry invocation: connector lookup failed", "task_id", task.ID, "event_id", task.EventID, "error", err)
		} else if known {
			connector = c
		}
	}

	recorded := rec.Record(invocations.Invocation{
		AgentName:   task.AgentName,
		TriggerName: task.TriggerName,
		EventID:     task.EventID,
		Connector:   connector,
	})

	headers := rewriteInvocationHeader(task.Headers, recorded.ID)
	if err := upd.UpdateTaskInvocation(ctx, task.ID, recorded.ID, headers); err != nil {
		return fmt.Errorf("repoint task %d to invocation %s: %w", task.ID, recorded.ID, err)
	}

	previous := task.InvocationID
	task.InvocationID = recorded.ID
	task.Headers = headers
	slog.Info("retry invocation recorded",
		"task_id", task.ID,
		"attempt", task.Attempts,
		"agent", task.AgentName,
		"trigger", task.TriggerName,
		"invocation_id", recorded.ID,
		"previous_invocation_id", previous,
	)
	return nil
}

// rewriteInvocationHeader replaces the X-Invocation-ID entry in a task's
// cached headers. Headers without one (or unparsable JSON) are returned
// unchanged — the runner reads the id from the task's invocation_id field,
// the header is only kept for context parity with the first attempt.
func rewriteInvocationHeader(headers json.RawMessage, invocationID string) json.RawMessage {
	if len(headers) == 0 {
		return headers
	}
	var m map[string]any
	if err := json.Unmarshal(headers, &m); err != nil {
		return headers
	}
	m[headerInvocationID] = invocationID
	out, err := json.Marshal(m)
	if err != nil {
		return headers
	}
	return out
}

// handleAgentTaskAck serves POST /api/internal/agents/{name}/tasks/{id}/ack.
//
// Authentication is the dispatcher's job: handleInternalAgent enforces
// X-Internal-Token before dispatching here, and fails closed when the
// secret is unset.
func (s *Server) handleAgentTaskAck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentName, taskID, ok := parseAgentTaskPath(r.URL.Path)
	if !ok {
		httpx.WriteError(w, http.StatusNotFound, "not found")
		return
	}

	// Verify the task belongs to this agent.
	task, err := s.eventQueue.GetTask(r.Context(), taskID, agentName)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to get task")
		return
	}
	if task == nil {
		httpx.WriteError(w, http.StatusNotFound, "task not found")
		return
	}

	if err := s.eventQueue.AckTask(r.Context(), taskID); err != nil {
		slog.Error("ack task failed", "task_id", taskID, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to ack task")
		return
	}

	// Update invocation store if we have one.
	if s.invocations != nil && task.InvocationID != "" {
		s.invocations.Complete(task.InvocationID, "success", "", time.Time{})
	}

	// Broadcast stats to WebSocket clients.
	if s.wsHub != nil {
		s.broadcastQueueStats(r)
	}

	slog.Info("task acked", "task_id", taskID, "agent", agentName, "invocation_id", task.InvocationID)
	w.WriteHeader(http.StatusNoContent)
}

// handleAgentTaskNack serves POST /api/internal/agents/{name}/tasks/{id}/nack.
//
// It closes the attempt's invocation row as 'timeout' when the nack message is
// the runner's turn-timeout (eventqueue.IsTurnTimeoutError) and as 'failure'
// otherwise, so ?state=timeout includes runs the platform's timer ended.
//
// Gated by the internal dispatcher, like handleAgentTaskAck.
func (s *Server) handleAgentTaskNack(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	agentName, taskID, ok := parseAgentTaskPath(r.URL.Path)
	if !ok {
		httpx.WriteError(w, http.StatusNotFound, "not found")
		return
	}

	// Verify the task belongs to this agent.
	task, err := s.eventQueue.GetTask(r.Context(), taskID, agentName)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to get task")
		return
	}
	if task == nil {
		httpx.WriteError(w, http.StatusNotFound, "task not found")
		return
	}

	var body struct {
		Error   string `json:"error"`
		DelayMs int    `json:"delay_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// delay_ms is the worker's base, not the final wait: the hub owns retry
	// pacing, and only the hub can see how many attempts this row has already
	// spent (each one is a fresh Job in per-task mode). The wait doubles per
	// attempt and stops at eventqueue.NakDelayMax.
	delay := eventqueue.NakDelay(task.Attempts, time.Duration(body.DelayMs)*time.Millisecond)

	if err := s.eventQueue.NakTask(r.Context(), taskID, delay, body.Error); err != nil {
		slog.Error("nack task failed", "task_id", taskID, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to nack task")
		return
	}

	// The timer that killed this attempt decides how its own invocation row is
	// closed: a turn timeout is the platform ending the run, not the agent
	// failing it — the same reading the pickup-deadline reaper already uses
	// (#392). Forward-only: rows nacked before this change stay "failure".
	s.reportTaskFailure(agentName, taskID, task.InvocationID, body.Error, nackInvocationStatus(body.Error))

	slog.Info("task nacked",
		"task_id", taskID,
		"agent", agentName,
		"attempts", task.Attempts,
		"delay_ms", delay.Milliseconds(),
	)
	w.WriteHeader(http.StatusNoContent)
}

// nackInvocationStatus is the invocation status a nacked attempt's own record
// closes with: a turn timeout means the platform's timer ended the run, not the
// agent failing it — the same reading the pickup-deadline reaper uses — and
// ?state=timeout includes it. Anything else is a plain failure.
func nackInvocationStatus(errMsg string) string {
	if eventqueue.IsTurnTimeoutError(errMsg) {
		return invocations.StatusTimeout
	}
	return invocations.StatusFailure
}

// reportTaskFailure is the single path that tells everyone a task ended badly:
// it closes the task's invocation record with the given terminal status
// (StatusFailure for a nack, StatusTimeout for the pickup-deadline reaper),
// logs the structured error_event, and broadcasts the error to WebSocket
// clients so the requesting channel learns about it. Extracted from
// handleAgentTaskNack so the expiry reaper reports through the same path a
// failed task uses (issue #236).
func (s *Server) reportTaskFailure(agentName string, taskID int64, invocationID, errMsg, invocationStatus string) {
	// Update invocation store.
	if s.invocations != nil && invocationID != "" {
		s.invocations.Complete(invocationID, invocationStatus, errMsg, time.Time{})
	}

	// Log error event for observability.
	slog.Info("error_event",
		"log_type", "error_event",
		"severity", "error",
		"source", "agent",
		"agent", agentName,
		"error_message", errMsg,
		"task_id", taskID,
		"invocation_id", invocationID,
	)

	// Broadcast error to WebSocket clients.
	if s.wsHub != nil {
		s.broadcastAgentError(agentName, errMsg, invocationID)
	}
}

// ExpireQueuedTasks runs one pass of the pickup-deadline reaper: pending tasks
// past their expires_at become 'expired', and each is reported through the same
// notification path a failed task uses, with its invocation closed as
// 'timeout'. Called from the hub's reaper loop; returns the number of tasks
// expired (for logging) and the first store error, if any.
func (s *Server) ExpireQueuedTasks(ctx context.Context) (int, error) {
	expired, err := s.eventQueue.ExpirePendingTasks(ctx)
	if err != nil {
		return 0, err
	}
	for _, et := range expired {
		slog.Warn("task expired", "task_id", et.ID, "agent_name", et.AgentName, "reason", "not picked up in time")
		s.reportTaskFailure(et.AgentName, et.ID, et.InvocationID, "not picked up in time", invocations.StatusTimeout)
	}
	return len(expired), nil
}

// inRetryBackoff reports whether a task is a pending row still inside its nack
// backoff window at time now. Exported-ish only to the package: it is the
// jobPerTask fetch guard, factored out of the handler so it can be tested
// without a database.
func inRetryBackoff(t *eventqueue.Task, now time.Time) bool {
	return t != nil && t.Status == "pending" && t.RetryAfter != nil && t.RetryAfter.After(now)
}

// handleAgentTaskGet serves GET /api/internal/agents/{name}/tasks/{id}.
//
// It is the fetch path for per-task Jobs: the Job decides which task a pod
// runs, so there is no claim step — the row stays 'pending' until its worker
// acks it, and a pod that dies mid-task leaves nothing behind. The response
// carries the task's current status so a retry can recognise a task an earlier
// attempt already resolved and exit without doing the work twice.
//
// Gated by the internal dispatcher, like handleAgentTaskAck.
func (s *Server) handleAgentTaskGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Same shape as parseAgentTaskPath minus the ack/nack verb.
	trimmed := stripAgentsPrefix(r.URL.Path)
	parts := strings.Split(trimmed, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "tasks" {
		httpx.WriteError(w, http.StatusNotFound, "not found")
		return
	}
	taskID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		httpx.WriteError(w, http.StatusNotFound, "not found")
		return
	}

	task, err := s.eventQueue.GetTask(r.Context(), taskID, parts[0])
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to get task")
		return
	}
	if task == nil {
		httpx.WriteError(w, http.StatusNotFound, "task not found")
		return
	}
	// A nacked task sits out its retry backoff in the hub. Handing it to a
	// fresh pod anyway would silently void that pacing: the Job's own backoff
	// fires on its own schedule, so a task that fails fast (model endpoint
	// down) could burn its whole max_attempts budget in seconds. 409 tells the
	// one-shot worker to stand down; when retry_after elapses the task turns up
	// in the hub's due list again and the operator dispatches a fresh Job.
	if inRetryBackoff(task, time.Now()) {
		httpx.WriteError(w, http.StatusConflict, "task is in retry backoff")
		return
	}
	// Job-mode retry: a per-task Job never claims, so a worker picking up a
	// nacked task fetches it here still pointing at the invocation the nack
	// handler closed 'failure'. Running under that dead id would make the
	// attempt invisible: nothing 'running' in the Activity feed, logs and
	// transcript filed under a completed record. Record a fresh invocation
	// and repoint the task so the response hands the worker the new id.
	// Attempts >= 1 identifies the retry on this path (NakTask counts the
	// attempt on the pending row); the terminal check inside keeps
	// re-fetches of a running attempt a no-op.
	if err := recordRetryInvocation(r.Context(), s.invocations, s.eventQueue, s.eventQueue, task); err != nil {
		slog.Error("retry invocation not recorded", "task_id", task.ID, "agent", parts[0], "error", err)
	}
	httpx.WriteJSON(w, http.StatusOK, task)
}

// handleQueueInfo serves GET /api/v1/queue/info — queue statistics endpoint.
func (s *Server) handleQueueInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	info, err := s.eventQueue.GetStreamInfo(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to get queue info")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, info)
}

// handleQueueRecent serves GET /api/v1/queue/recent?count=20&connector=&filter= — recent events endpoint.
// filter is a subject pattern of the form "<connector>.<eventType>" with
// "*"/">" wildcards (see eventqueue.ParseSubjectFilter).
func (s *Server) handleQueueRecent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	count := 20
	if v := r.URL.Query().Get("count"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			count = n
			if count > 100 {
				count = 100
			}
		}
	}
	connector := r.URL.Query().Get("connector")
	filter := r.URL.Query().Get("filter")

	events, err := s.eventQueue.RecentEvents(r.Context(), count, connector, filter, time.Time{})
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "failed to get recent events")
		return
	}

	// Recent events carry the raw webhook payload just like /api/v1/events, so
	// they get the same scope. An explicit ?connector= the caller cannot read
	// yields an empty list rather than a 403, so the parameter cannot be used
	// to probe which connectors exist.
	if scope := s.telemetryScopeFor(r); !scope.unrestricted {
		if connector != "" && !scope.allowsConnector(connector) {
			httpx.WriteJSON(w, http.StatusOK, []eventqueue.Event{})
			return
		}
		events = s.filterEventsByScope(r, scope, events)
	}

	if events == nil {
		events = []eventqueue.Event{}
	}
	httpx.WriteJSON(w, http.StatusOK, events)
}

// stripAgentsPrefix removes the /api/internal/agents/ prefix from a path,
// returning the remainder (e.g. "{name}/tasks/{id}/ack"). The legacy
// /api/v1/agents/ task aliases are gone; paths on that prefix never reach the
// task handlers anymore.
func stripAgentsPrefix(path string) string {
	return strings.TrimPrefix(path, "/api/internal/agents/")
}

// parseAgentTaskPath extracts agent name and task ID from paths like
// /api/internal/agents/{name}/tasks/{id}/ack or .../tasks/{id}/nack.
func parseAgentTaskPath(path string) (agentName string, taskID int64, ok bool) {
	trimmed := stripAgentsPrefix(path)
	// Expected: {name}/tasks/{id}/ack or {name}/tasks/{id}/nack
	parts := strings.Split(trimmed, "/")
	if len(parts) != 4 || parts[1] != "tasks" {
		return "", 0, false
	}
	id, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return parts[0], id, true
}

// broadcastStats broadcasts current stats to WebSocket clients.
func (s *Server) broadcastQueueStats(r *http.Request) {
	if s.wsHub == nil {
		return
	}
	stats := s.GetStats(r.Context())
	s.wsHub.broadcast(wsMessage{Type: "stats", Data: stats})
}

// broadcastAgentError broadcasts an agent error to WebSocket clients.
func (s *Server) broadcastAgentError(agentName, errMsg, invocationID string) {
	if s.wsHub == nil {
		return
	}
	s.BroadcastError(types.ErrorEntry{
		Severity: "error",
		Source:   "agent",
		Message:  errMsg,
		Details:  map[string]interface{}{"agent": agentName, "invocation_id": invocationID},
	})
}

// handleIngestTaskLog accepts POST /api/internal/task-logs from agent runtimes.
func (s *Server) handleIngestTaskLog(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.authenticateAgentREST(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var entry tasklogs.Entry
	if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	// A verified agent writes its own log lines only (issue #458).
	if caller.verified() && entry.AgentName == "" {
		entry.AgentName = caller.agent
	}
	if refuseOtherAgent(w, caller, entry.AgentName) {
		return
	}

	// The body decodes straight into the row, so the level is agent-supplied
	// free text. task_logs_level_check (migration 0032) would reject a bad
	// value at insert; reject it here as a 400 so the agent sees a usable
	// error instead of a 500.
	if !tasklogs.ValidLevel(entry.Level) {
		httpx.WriteError(w, http.StatusBadRequest, "invalid level: must be debug, info, warn, or error")
		return
	}

	if err := s.taskLogs.Insert(r.Context(), &entry); err != nil {
		slog.Error("task log insert failed", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to store task log")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleIngestTaskMessage accepts POST /api/internal/task-messages from agent runtimes.
func (s *Server) handleIngestTaskMessage(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.authenticateAgentREST(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var msg tasklogs.ConversationMessage
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	// A verified agent writes its own conversation only (issue #458): the
	// rows feed token and cost accounting per agent.
	if caller.verified() && msg.AgentName == "" {
		msg.AgentName = caller.agent
	}
	if refuseOtherAgent(w, caller, msg.AgentName) {
		return
	}

	if err := s.taskLogs.InsertConversation(r.Context(), &msg); err != nil {
		slog.Error("task message insert failed", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "failed to store task message")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
