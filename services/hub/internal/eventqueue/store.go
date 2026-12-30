// Package eventqueue implements a PostgreSQL-backed event queue that replaces
// the former NATS JetStream. Events are inserted by connectors (via the hub ingest API),
// routed by the hub router into agent_tasks, and run by per-task Jobs that fetch
// their task by id and ack or nack it.
package eventqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Event is an incoming connector event stored in the events table.
type Event struct {
	ID string `json:"id"`
	// Connector is the source label: the WebhookConnector CR name for
	// webhook events, or one of the hub-published pseudo-sources ("cron",
	// "chat") for events the hub emits itself.
	Connector string `json:"connector"`
	// ChannelID is the id of the channel this event was born in. Empty for
	// events stored before channels existed and for labels with no provisioned
	// channel.
	ChannelID  string          `json:"channelId,omitempty"`
	Headers    json.RawMessage `json:"headers"`
	Data       json.RawMessage `json:"data"`
	Raw        string          `json:"raw"`
	ReceivedAt time.Time       `json:"received_at"`
}

// Task is a unit of work dispatched to an agent, stored in agent_tasks.
type Task struct {
	ID           int64           `json:"id"`
	EventID      string          `json:"event_id"`
	AgentName    string          `json:"agent_name"`
	TriggerName  string          `json:"trigger_name"`
	InvocationID string          `json:"invocation_id"`
	Headers      json.RawMessage `json:"headers"`
	Payload      json.RawMessage `json:"payload"`
	Attempts     int             `json:"attempts"`
	Status       string          `json:"status"`

	// Error is the last failed attempt's reason, retained after a later attempt
	// completes: AckTask deliberately does not clear it, because "attempt 1 died
	// mid-work" is the only durable evidence of it. The public display
	// projection surfaces it as TaskState.LastError for exactly that reason, and
	// IsTurnTimeoutError names the case that matters most (a turn-timeout nack).
	// This field is the runner's fetch contract (GET
	// /api/internal/agents/{name}/tasks/{id}): do not rename it. "" when none.
	Error string `json:"error,omitempty"`
	// CreatedAt is when the task was enqueued.
	CreatedAt time.Time `json:"createdAt,omitempty"`
	// CompletedAt is when the task reached a terminal status, if it did.
	CompletedAt *time.Time `json:"completedAt,omitempty"`
	// RetryAfter is when a nacked task becomes runnable again (nil when it has
	// never been nacked or has already passed). The jobPerTask fetch refuses to
	// hand out a task still inside this window, so the hub's nack backoff keeps
	// its meaning even though the Job's own retry schedule runs independently.
	RetryAfter *time.Time `json:"retryAfter,omitempty"`

	// StartedAt is the first evidence that a worker is working on this task:
	// the claim time on the resident-agent path, or the first conversation row
	// the worker wrote on the per-task Job path (where nothing claims, so the
	// row stays "pending" for the whole run). Nil means no worker has produced
	// anything yet — the task is queued. Only the enrichment queries
	// (TasksForEvents, TasksForInvocations) populate it; other lookups leave
	// it nil, so callers must also treat Status == "claimed" as started.
	StartedAt *time.Time `json:"startedAt,omitempty"`
}

// Started reports whether there is evidence a worker is working on this task:
// a start-time from the enrichment queries, or a claim (which the plain task
// lookups load without the conversation join).
func (t Task) Started() bool {
	return t.StartedAt != nil || t.Status == "claimed"
}

// QueueDepth is the per-agent work accounting the hub publishes for the
// operator to scale on.
type QueueDepth struct {
	// Pending is tasks not yet resolved, including those still inside a retry
	// backoff and those a per-task Job is running (a Job worker never claims,
	// so its task stays pending until it acks): work is waiting either way, so
	// it also means "not quiet".
	Pending int32
	// Active is tasks in the 'claimed' status. Nothing claims any more, so it
	// stays zero; the field is kept for the published signal's shape.
	Active int32
}

// Store provides event queue operations backed by PostgreSQL.
type Store struct {
	pool *pgxpool.Pool

	// onQueueChange, when set, is called with the agent name whenever that
	// agent's queue state may have changed. See SetQueueObserver.
	onQueueChange func(agentName string)

	// taskExpiry is the pickup deadline stamped onto new tasks by EnqueueTask.
	// Zero (the default) disables expiry: such tasks get expires_at NULL and
	// the reaper never touches them. See SetTaskExpiry.
	taskExpiry time.Duration
}

// NewStore creates a Store using the given connection pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// DefaultRetention is how long finished queue rows are kept by default. It is
// deliberately longer than the transcript retention: events and tasks are the
// primary queue history, and open work is never part of this prune.
const DefaultRetention = 30 * 24 * time.Hour

const pruneBatchSize = 1000

// SetQueueObserver registers a callback fired whenever an agent's queue state
// may have changed: enqueue, ack, nack and expiry transitions.
//
// The callback must not block, because it runs inline on the request path that
// mutated the queue; the hub's queue-signal publisher only parks the agent name
// in a debounced queue and returns. It is also allowed to be racily redundant —
// two enqueues for one agent may produce one or two calls.
//
// This exists so the hub has a single choke point for "someone should probably
// wake an agent up", rather than every EnqueueTask call site (router, chat,
// cron, channel transfers) having to remember to publish a scaling signal.
func (s *Store) SetQueueObserver(fn func(agentName string)) {
	s.onQueueChange = fn
}

// SetTaskExpiry sets the pickup deadline stamped onto newly enqueued tasks.
// A task older than this while still pending is moved to the terminal status
// 'expired' by ExpirePendingTasks. Zero disables expiry — existing rows keep
// whatever deadline they were stamped with. Only EnqueueTask reads it, so
// changing it never retroactively expires or rescues existing tasks.
func (s *Store) SetTaskExpiry(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.taskExpiry = d
}

// observe reports a possible queue change. Nil-safe and non-blocking.
func (s *Store) observe(agentName string) {
	if s.onQueueChange != nil && agentName != "" {
		s.onQueueChange(agentName)
	}
}

// QueueCounts measures one agent's queue depth.
func (s *Store) QueueCounts(ctx context.Context, agentName string) (QueueDepth, error) {
	var d QueueDepth
	err := s.pool.QueryRow(ctx,
		`SELECT
		   count(*) FILTER (WHERE status = 'pending')::int,
		   count(*) FILTER (WHERE status = 'claimed')::int
		 FROM agent_tasks
		 WHERE agent_name = $1 AND status IN ('pending', 'claimed')`,
		agentName,
	).Scan(&d.Pending, &d.Active)
	if err != nil {
		return QueueDepth{}, fmt.Errorf("eventqueue: queue counts for %q: %w", agentName, err)
	}
	return d, nil
}

// AllQueueCounts measures every agent that has work waiting or in flight.
// Agents absent from the map have an empty queue; the hub uses this to refresh
// published state after a restart, when it no longer knows what it last said.
func (s *Store) AllQueueCounts(ctx context.Context) (map[string]QueueDepth, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT
		   agent_name,
		   count(*) FILTER (WHERE status = 'pending')::int,
		   count(*) FILTER (WHERE status = 'claimed')::int
		 FROM agent_tasks
		 WHERE status IN ('pending', 'claimed')
		 GROUP BY agent_name`)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: all queue counts: %w", err)
	}
	defer rows.Close()

	out := map[string]QueueDepth{}
	for rows.Next() {
		var name string
		var d QueueDepth
		if err := rows.Scan(&name, &d.Pending, &d.Active); err != nil {
			return nil, fmt.Errorf("eventqueue: scan all queue counts: %w", err)
		}
		out[name] = d
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("eventqueue: all queue counts iteration: %w", err)
	}
	return out, nil
}

// DueTaskIDs lists the ids of an agent's runnable pending tasks — those whose
// retry backoff has elapsed — oldest first. It is the work list the operator
// fans out into per-task Jobs; the cap keeps the Agent status object bounded,
// since a queue far deeper than the concurrency ceiling cannot be dispatched in
// one round anyway.
func (s *Store) DueTaskIDs(ctx context.Context, agentName string, limit int) ([]int64, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id FROM agent_tasks
		 WHERE agent_name = $1
		   AND status = 'pending'
		   AND (retry_after IS NULL OR retry_after <= now())
		 ORDER BY created_at ASC, id ASC
		 LIMIT $2`,
		agentName, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: due task ids for %q: %w", agentName, err)
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("eventqueue: scan due task id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("eventqueue: due task ids iteration: %w", err)
	}
	return ids, nil
}

// Pool returns the underlying connection pool. Exposed for tests that need to
// manipulate queue state directly.
func (s *Store) Pool() *pgxpool.Pool {
	return s.pool
}

// Prune deletes finished queue rows older than retention. Terminal tasks are
// removed first, then routed events with no remaining tasks. Each iteration
// deletes at most 1,000 rows from each table in one transaction, so a
// large backlog is drained without one unbounded delete. A non-positive
// retention is a no-op; callers use retentionOrDefault for the configured
// fallback.
//
// The row locks use SKIP LOCKED. If another hub replica has a batch locked,
// this sweep skips it and tries again on a later sweep rather than waiting for
// a long lock. The DELETE predicates are repeated after the locked selection,
// so a row whose state changed is not deleted merely because it was selected.
// The returned count includes deleted tasks and events.
func (s *Store) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	if retention <= 0 {
		return 0, nil
	}
	cutoff := time.Now().Add(-retention)
	var deleted int64
	for {
		n, err := s.pruneBatch(ctx, cutoff)
		if err != nil {
			return deleted, fmt.Errorf("eventqueue.Prune: %w", err)
		}
		deleted += n
		if n == 0 {
			return deleted, nil
		}
	}
}

// pruneBatch performs one bounded task-then-event pass. The transaction is
// important: the event selection must see tasks deleted by this batch, while
// concurrent writers can still be skipped with row locks.
func (s *Store) pruneBatch(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin prune: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Select and lock terminal tasks first. The outer DELETE re-checks both
	// eligibility predicates before removing any rows.
	taskTag, err := tx.Exec(ctx, `
		WITH batch AS (
			SELECT id
			FROM agent_tasks
			WHERE status IN ('completed', 'failed', 'expired')
			  AND created_at < $1
			ORDER BY created_at, id
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM agent_tasks
		WHERE id IN (SELECT id FROM batch)
		  AND status IN ('completed', 'failed', 'expired')
		  AND created_at < $1`, cutoff, pruneBatchSize)
	if err != nil {
		return 0, fmt.Errorf("delete terminal tasks: %w", err)
	}
	var deleted int64 = taskTag.RowsAffected()

	// An event is eligible only after routing and only when no task still
	// references it. Thus unmatched routed events are pruned, while unrouted
	// events and events with pending/claimed (or newer terminal) tasks remain.
	eventTag, err := tx.Exec(ctx, `
		WITH batch AS (
			SELECT e.id
			FROM events e
			WHERE e.routed_at IS NOT NULL
			  AND e.received_at < $1
			  AND NOT EXISTS (
				  SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id
			  )
			ORDER BY e.received_at, e.id
			LIMIT $2
			FOR UPDATE OF e SKIP LOCKED
		)
		DELETE FROM events
		WHERE id IN (SELECT id FROM batch)
		  AND routed_at IS NOT NULL
		  AND received_at < $1
		  AND NOT EXISTS (
			  SELECT 1 FROM agent_tasks t WHERE t.event_id = events.id
		  )`, cutoff, pruneBatchSize)
	if err != nil {
		return 0, fmt.Errorf("delete routed events: %w", err)
	}
	deleted += eventTag.RowsAffected()

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit prune: %w", err)
	}
	return deleted, nil
}

// InsertEvent stores a new event. Duplicate IDs are silently ignored. The
// birth channel is stamped by the caller — the ingest endpoint resolves the
// connector label to its channel, and the cron and chat publishers name the
// agent inbox the event is born in.
func (s *Store) InsertEvent(ctx context.Context, evt Event) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO events (id, connector, channel_id, headers, data, raw)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (id) DO NOTHING`,
		evt.ID, evt.Connector, nilIfEmpty(evt.ChannelID), evt.Headers, evt.Data, evt.Raw,
	)
	if err != nil {
		return fmt.Errorf("eventqueue: insert event %q: %w", evt.ID, err)
	}
	return nil
}

// nilIfEmpty maps an optional text FK to NULL so referential integrity is not
// violated by an empty string.
func nilIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// FetchUnrouted returns up to limit events that have not yet been routed,
// ordered by receive time.
func (s *Store) FetchUnrouted(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, connector, channel_id, headers, data, raw
		 FROM events
		 WHERE routed_at IS NULL
		 ORDER BY received_at ASC
		 LIMIT $1`, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: fetch unrouted: %w", err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		var channelID *string
		if err := rows.Scan(&e.ID, &e.Connector, &channelID, &e.Headers, &e.Data, &e.Raw); err != nil {
			return nil, fmt.Errorf("eventqueue: scan event: %w", err)
		}
		if channelID != nil {
			e.ChannelID = *channelID
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// MarkRouted stamps an event as routed so it is not picked up again.
func (s *Store) MarkRouted(ctx context.Context, eventID string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE events SET routed_at = now() WHERE id = $1`, eventID,
	)
	if err != nil {
		return fmt.Errorf("eventqueue: mark routed %q: %w", eventID, err)
	}
	return nil
}

// EnqueueTask inserts a task for an agent and reports the queue change to the
// observer, which publishes the agent's due tasks for Job dispatch.
// Duplicate (event_id, agent_name) pairs are silently ignored. When a pickup
// deadline is configured (SetTaskExpiry) the row is stamped with it, so the
// deadline a task gets is the one that was configured when it was enqueued.
func (s *Store) EnqueueTask(ctx context.Context, task Task) error {
	var expiresAt *time.Time
	if s.taskExpiry > 0 {
		t := time.Now().Add(s.taskExpiry)
		expiresAt = &t
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO agent_tasks (event_id, agent_name, trigger_name, invocation_id, headers, payload, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (event_id, agent_name) DO NOTHING`,
		task.EventID, task.AgentName, task.TriggerName, task.InvocationID, task.Headers, task.Payload, expiresAt,
	)
	if err != nil {
		return fmt.Errorf("eventqueue: enqueue task for %q: %w", task.AgentName, err)
	}
	s.observe(task.AgentName)
	return nil
}

// AckTask marks a task as completed.
func (s *Store) AckTask(ctx context.Context, taskID int64) error {
	var agentName string
	err := s.pool.QueryRow(ctx,
		`UPDATE agent_tasks SET status = 'completed', completed_at = now() WHERE id = $1
		 RETURNING agent_name`,
		taskID,
	).Scan(&agentName)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("eventqueue: ack task %d: %w", taskID, err)
	}
	// A re-acked or already-terminal task returns no rows; the queue state did
	// not change, so there is nothing to republish.
	s.observe(agentName)
	return nil
}

// NakTask returns a task to pending with a retry delay, or marks it failed
// if max_attempts is reached. The nack is where a failed attempt is counted:
// a per-task Job worker never claims, so the task stays pending until it acks.
func (s *Store) NakTask(ctx context.Context, taskID int64, delay time.Duration, errMsg string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE agent_tasks
		 SET status = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'pending' END,
		     attempts = attempts + 1,
		     retry_after = now() + make_interval(secs => $2),
		     error = $3
		 WHERE id = $1`,
		taskID, delay.Seconds(), errMsg,
	)
	if err != nil {
		return fmt.Errorf("eventqueue: nak task %d: %w", taskID, err)
	}
	s.observeAgentOfTask(ctx, taskID)
	return nil
}

// observeAgentOfTask resolves a task's agent and reports a queue change for it,
// for transitions whose caller only knows the task ID.
func (s *Store) observeAgentOfTask(ctx context.Context, taskID int64) {
	var agentName string
	err := s.pool.QueryRow(ctx, `SELECT agent_name FROM agent_tasks WHERE id = $1`, taskID).Scan(&agentName)
	if err != nil {
		return // best-effort: the next transition or the periodic sweep corrects it
	}
	s.observe(agentName)
}

// GetTask returns a task by ID, verifying it belongs to the given agent.
// It includes the row's current status so a per-task Job worker can recognise a
// task that another attempt already resolved and exit without doing the work.
func (s *Store) GetTask(ctx context.Context, taskID int64, agentName string) (*Task, error) {
	var t Task
	err := s.pool.QueryRow(ctx,
		`SELECT id, event_id, agent_name, trigger_name, invocation_id, headers, payload, attempts, status, COALESCE(error, ''), retry_after
		 FROM agent_tasks WHERE id = $1 AND agent_name = $2`,
		taskID, agentName,
	).Scan(&t.ID, &t.EventID, &t.AgentName, &t.TriggerName, &t.InvocationID, &t.Headers, &t.Payload, &t.Attempts, &t.Status, &t.Error, &t.RetryAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eventqueue: get task %d: %w", taskID, err)
	}
	return &t, nil
}

// EventConnector resolves the connector an event arrived through. Returns
// false when the event row no longer exists (pruned). Used to give
// re-recorded retry invocations the same source label as the original.
func (s *Store) EventConnector(ctx context.Context, eventID string) (string, bool, error) {
	var connector string
	err := s.pool.QueryRow(ctx,
		`SELECT connector FROM events WHERE id = $1`, eventID,
	).Scan(&connector)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("eventqueue: connector of event %q: %w", eventID, err)
	}
	return connector, true, nil
}

// UpdateTaskInvocation points a task at a different invocation row and
// rewrites its cached headers. Used when a retry claim records a fresh
// invocation so the task — and the runner's view of it — reference the
// attempt that is actually running, not the closed record of a failed one.
func (s *Store) UpdateTaskInvocation(ctx context.Context, taskID int64, invocationID string, headers json.RawMessage) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE agent_tasks SET invocation_id = $2, headers = $3 WHERE id = $1`,
		taskID, invocationID, headers,
	)
	if err != nil {
		return fmt.Errorf("eventqueue: update invocation of task %d: %w", taskID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("eventqueue: update invocation of task %d: task not found", taskID)
	}
	return nil
}

// ExpiredTask describes a task moved to 'expired' by ExpirePendingTasks. The
// caller uses InvocationID to close the invocation record and notify the
// sender through the same path that reports a failed task.
type ExpiredTask struct {
	ID           int64
	AgentName    string
	InvocationID string
}

// ExpirePendingTasks moves pending tasks whose pickup deadline (expires_at,
// stamped by EnqueueTask) has passed to the terminal status 'expired'. It is
// guarded on two fronts: rows stamped with no deadline (expiry disabled when
// they were enqueued) never match, and only rows still in 'pending' are
// considered. Returns the expired tasks so the caller can notify senders; fires the
// queue observer for each affected agent.
func (s *Store) ExpirePendingTasks(ctx context.Context) ([]ExpiredTask, error) {
	rows, err := s.pool.Query(ctx,
		`UPDATE agent_tasks
		 SET status = 'expired', completed_at = now(), error = 'not picked up in time'
		 WHERE status = 'pending'
		   AND expires_at IS NOT NULL
		   AND expires_at <= now()
		 RETURNING id, agent_name, invocation_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: expire pending tasks: %w", err)
	}
	defer rows.Close()

	var expired []ExpiredTask
	seen := map[string]bool{}
	for rows.Next() {
		var et ExpiredTask
		if err := rows.Scan(&et.ID, &et.AgentName, &et.InvocationID); err != nil {
			return nil, fmt.Errorf("eventqueue: scan expired task: %w", err)
		}
		expired = append(expired, et)
		if !seen[et.AgentName] {
			seen[et.AgentName] = true
			s.observe(et.AgentName)
		}
	}
	return expired, rows.Err()
}

// StalledTask is a pending task the hub failed because the operator reported that
// its pod never started — the task row is what the requester reads, so the reason
// has to reach it and not stay on the Agent.
type StalledTask struct {
	ID           int64
	AgentName    string
	InvocationID string
}

// FailStalledTask moves one pending task to the terminal 'failed' status with the
// operator's reason for why its pod never started. Guarded on 'pending': a row a
// worker has claimed, acked, or already ended is not this pass's to overrule, and
// the caller reports only what it actually changed. Fires the queue observer for
// the affected agent. Returns nil when the row was not pending.
func (s *Store) FailStalledTask(ctx context.Context, taskID int64, errMsg string) (*StalledTask, error) {
	row := s.pool.QueryRow(ctx,
		`UPDATE agent_tasks
		 SET status = 'failed', completed_at = now(), error = $2
		 WHERE id = $1
		   AND status = 'pending'
		 RETURNING id, agent_name, invocation_id`,
		taskID, errMsg,
	)
	var st StalledTask
	if err := row.Scan(&st.ID, &st.AgentName, &st.InvocationID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("eventqueue: fail stalled task: %w", err)
	}
	s.observe(st.AgentName)
	return &st, nil
}

// StreamInfo returns summary statistics for the event queue, used by
// observability endpoints.
type StreamInfo struct {
	EventsTotal    int64 `json:"events_total"`
	EventsUnrouted int64 `json:"events_unrouted"`
	TasksPending   int64 `json:"tasks_pending"`
	TasksClaimed   int64 `json:"tasks_claimed"`
	TasksCompleted int64 `json:"tasks_completed"`
	TasksFailed    int64 `json:"tasks_failed"`
	// TasksExpired counts tasks that reached the terminal 'expired' status: they
	// were never picked up before the pickup deadline (issue #236). Kept apart
	// from TasksFailed because the task itself never ran.
	TasksExpired int64 `json:"tasks_expired"`
}

// GetStreamInfo returns queue statistics.
func (s *Store) GetStreamInfo(ctx context.Context) (*StreamInfo, error) {
	var info StreamInfo
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM events) AS events_total,
			(SELECT count(*) FROM events WHERE routed_at IS NULL) AS events_unrouted,
			(SELECT count(*) FROM agent_tasks WHERE status = 'pending') AS tasks_pending,
			(SELECT count(*) FROM agent_tasks WHERE status = 'claimed') AS tasks_claimed,
			(SELECT count(*) FROM agent_tasks WHERE status = 'completed') AS tasks_completed,
			(SELECT count(*) FROM agent_tasks WHERE status = 'failed') AS tasks_failed,
			(SELECT count(*) FROM agent_tasks WHERE status = 'expired') AS tasks_expired
	`).Scan(&info.EventsTotal, &info.EventsUnrouted, &info.TasksPending, &info.TasksClaimed, &info.TasksCompleted, &info.TasksFailed, &info.TasksExpired)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: stream info: %w", err)
	}
	return &info, nil
}

// SubjectFilter constrains queries to events whose derived subject —
// "<connector>.<eventType>", where the event type comes from the webhook
// event-type header (any header ending in "-Event", falling back to a
// generic "type" header) — matches a pattern. The zero value matches all
// events.
type SubjectFilter struct {
	// Connector, if non-empty, restricts matches to this connector (case-insensitive).
	Connector string
	// EventType, if non-empty, restricts matches to this event type (case-insensitive).
	EventType string
	// None marks a pattern that can never match; queries can short-circuit.
	None bool
}

// ParseSubjectFilter parses a subject pattern such as "forgejo.push",
// "forgejo.*", "*.push" or "forgejo.>". Tokens are split on "."; "*"
// matches any single token and a trailing ">" matches any remainder.
// Subjects have exactly two levels (connector and event type), so patterns
// with extra non-wildcard tokens never match. An empty pattern matches
// everything.
func ParseSubjectFilter(pattern string) SubjectFilter {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" || pattern == ">" || pattern == "*" {
		return SubjectFilter{}
	}
	tokens := strings.Split(pattern, ".")
	var sf SubjectFilter
	for _, tok := range tokens {
		if tok == "" {
			return SubjectFilter{None: true}
		}
	}
	switch tokens[0] {
	case ">", "*":
	default:
		sf.Connector = tokens[0]
	}
	if len(tokens) == 1 {
		return sf
	}
	switch tokens[1] {
	case ">", "*":
	default:
		sf.EventType = tokens[1]
	}
	// Deeper subjects do not exist; extra tokens only match as wildcards.
	for _, tok := range tokens[2:] {
		if tok != ">" && tok != "*" {
			return SubjectFilter{None: true}
		}
	}
	return sf
}

// Matches reports whether an event with the given connector and derived
// event type satisfies the filter.
func (sf SubjectFilter) Matches(connector, eventType string) bool {
	if sf.None {
		return false
	}
	if sf.Connector != "" && !strings.EqualFold(sf.Connector, connector) {
		return false
	}
	if sf.EventType != "" && !strings.EqualFold(sf.EventType, eventType) {
		return false
	}
	return true
}

// EventFilter constrains QueryEvents/CountEvents queries. Zero values mean
// "no filter".
type EventFilter struct {
	// Connector limits results to events from this connector.
	Connector string
	// Channel limits results to events born in this channel (events.channel_id).
	Channel string
	// Channels limits results to events born in any of these channels — the
	// set a grouping channel reaches, so one query answers "what flowed through
	// this channel".
	Channels []string
	// Since limits results to events received at or after this time.
	Since time.Time
	// Match filters by the derived activity match result: "matched",
	// "unmatched" or "error" — did the event route to an agent, and did any of
	// its tasks fail? Any other value applies no filter; callers are expected
	// to validate.
	Match string
	// State filters by the derived run state: "queued", "running", "success",
	// "failure" or "timeout" — where the run is right now. Any other value
	// applies no filter; callers are expected to validate.
	//
	// "queued" and "running" are task-derived — they use the same started
	// predicate the rows render (claimed, or a conversation row exists), so
	// the filter and the rendered rows can never disagree, and they work in
	// per-task Job mode where the task row stays "pending" for the whole run.
	// "queued" is not started and not terminal; "running" is started and not
	// terminal. The terminal states stay invocation-derived via
	// agent_tasks → invocations; tasks whose invocation record was pruned or
	// never created match no terminal state. "timeout" covers both tasks the
	// pickup deadline expired and attempts the runner's turn timer killed
	// (IsTurnTimeoutError closes such an invocation as StatusTimeout); rows
	// nacked before that change stayed "failure", so the count is
	// discontinuous at deploy time.
	State string
	// Agent limits results to events routed to this agent.
	Agent string
	// Agents limits results to events routed to any of these agents. Combined
	// with Connectors as an OR group so an event is visible when the caller
	// can read either the connector that ingested it or any agent it reached.
	// Used to scope the activity feed to what a caller may read.
	Agents []string
	// Connectors limits results to events ingested by any of these connectors.
	Connectors []string
	// Subject is a subject pattern (see ParseSubjectFilter) of the form
	// "<connector>.<eventType>" with "*"/">" wildcards that filters events
	// by their derived event type from the webhook event-type header.
	Subject string
}

// conditions renders the filter as SQL conditions with positional parameters.
// The events table is aliased as e.
func (f EventFilter) conditions() (conds []string, args []any) {
	if f.Connector != "" {
		args = append(args, f.Connector)
		conds = append(conds, fmt.Sprintf("e.connector = $%d", len(args)))
	}
	if f.Channel != "" {
		args = append(args, f.Channel)
		conds = append(conds, fmt.Sprintf("e.channel_id = $%d", len(args)))
	}
	if len(f.Channels) > 0 {
		args = append(args, f.Channels)
		conds = append(conds, fmt.Sprintf("e.channel_id = ANY($%d)", len(args)))
	}
	if !f.Since.IsZero() {
		args = append(args, f.Since)
		conds = append(conds, fmt.Sprintf("e.received_at >= $%d", len(args)))
	}
	if f.Agent != "" {
		args = append(args, f.Agent)
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id AND t.agent_name = $%d)", len(args)))
	}
	// Access scope: an event is visible when the caller can read the connector
	// that ingested it, or any agent it was routed to. Keeping this in SQL
	// rather than filtering the result set means QueryEvents and CountEvents
	// agree, so pagination totals stay correct.
	if len(f.Connectors) > 0 || len(f.Agents) > 0 {
		var or []string
		if len(f.Connectors) > 0 {
			args = append(args, f.Connectors)
			or = append(or, fmt.Sprintf("e.connector = ANY($%d)", len(args)))
		}
		if len(f.Agents) > 0 {
			args = append(args, f.Agents)
			or = append(or, fmt.Sprintf(
				"EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id AND t.agent_name = ANY($%d))", len(args)))
		}
		conds = append(conds, "("+strings.Join(or, " OR ")+")")
	}
	switch f.Match {
	case "unmatched":
		conds = append(conds,
			"NOT EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id)")
	case "matched":
		conds = append(conds,
			"EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id)",
			"NOT EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id AND t.status = 'failed')")
	case "error":
		conds = append(conds,
			"EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id AND t.status = 'failed')")
	}
	// Run-state filter. "queued"/"running" partition the non-terminal tasks on
	// the started predicate (claim or first conversation row) — the same
	// evidence TasksForEvents loads, so the filter and the rendered rows can
	// never disagree. Terminal states join agent_tasks to invocations on the
	// stored id, as before.
	if f.State != "" {
		switch f.State {
		case "queued":
			conds = append(conds,
				`EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id
					AND t.status NOT IN ('completed', 'failed', 'expired')
					AND t.status <> 'claimed'
					AND t.claimed_at IS NULL
					AND NOT EXISTS (SELECT 1 FROM task_conversations tc
						WHERE tc.invocation_id = t.invocation_id AND t.invocation_id <> ''))`)
		case "running":
			conds = append(conds,
				`EXISTS (SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id
					AND t.status NOT IN ('completed', 'failed', 'expired')
					AND (t.status = 'claimed' OR t.claimed_at IS NOT NULL
						OR EXISTS (SELECT 1 FROM task_conversations tc
							WHERE tc.invocation_id = t.invocation_id AND t.invocation_id <> '')))`)
		default:
			args = append(args, f.State)
			conds = append(conds, fmt.Sprintf(
				`EXISTS (SELECT 1 FROM agent_tasks t JOIN invocations i ON i.id = t.invocation_id
					WHERE t.event_id = e.id AND i.status = $%d)`, len(args)))
		}
	}
	// Subject filter: parse a subject pattern of the form "<connector>.<eventType>"
	// with "*"/">" wildcards and add SQL conditions. A pattern that can never
	// match (e.g. three non-wildcard tokens) adds a literal false condition.
	if f.Subject != "" {
		sf := ParseSubjectFilter(f.Subject)
		if sf.None {
			conds = append(conds, "false")
		} else {
			if sf.Connector != "" {
				args = append(args, sf.Connector)
				conds = append(conds, fmt.Sprintf("lower(e.connector) = $%d", len(args)))
			}
			if sf.EventType != "" {
				// Mirrors triggerindex.CanonicalEventType: any header ending in "-Event",
				// falling back to a generic "type" entry.
				args = append(args, sf.EventType)
				conds = append(conds, fmt.Sprintf(
					`(EXISTS (SELECT 1 FROM jsonb_each_text(e.headers) kv WHERE kv.key ILIKE '%%-event' AND lower(kv.value) = $%d) OR lower(coalesce(e.headers->>'type', '')) = $%d)`,
					len(args), len(args)))
			}
		}
	}
	return conds, args
}

// QueryEvents returns a page of events matching the filter, newest first.
// Limit/offset pagination uses (received_at DESC, id DESC) ordering so pages
// are stable even for events sharing a timestamp.
func (s *Store) QueryEvents(ctx context.Context, f EventFilter, limit, offset int) ([]Event, error) {
	conds, args := f.conditions()
	query := `SELECT id, connector, channel_id, headers, data, raw, received_at FROM events e`
	if len(conds) > 0 {
		query += ` WHERE ` + strings.Join(conds, " AND ")
	}
	args = append(args, limit, offset)
	query += fmt.Sprintf(` ORDER BY e.received_at DESC, e.id DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: query events: %w", err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		var channelID *string
		if err := rows.Scan(&e.ID, &e.Connector, &channelID, &e.Headers, &e.Data, &e.Raw, &e.ReceivedAt); err != nil {
			return nil, fmt.Errorf("eventqueue: scan event: %w", err)
		}
		if channelID != nil {
			e.ChannelID = *channelID
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// CountEvents returns the number of events matching the filter.
func (s *Store) CountEvents(ctx context.Context, f EventFilter) (int, error) {
	conds, args := f.conditions()
	query := `SELECT count(*) FROM events e`
	if len(conds) > 0 {
		query += ` WHERE ` + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.pool.QueryRow(ctx, query, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("eventqueue: count events: %w", err)
	}
	return total, nil
}

// RecentEvents returns the most recent events, optionally filtered by connector
// and/or a subject pattern (see ParseSubjectFilter), and/or restricted to events
// received at or after since (a zero since means no lower bound).
func (s *Store) RecentEvents(ctx context.Context, count int, connector, subjectFilter string, since time.Time) ([]Event, error) {
	return s.QueryEvents(ctx, EventFilter{Connector: connector, Since: since, Subject: subjectFilter}, count, 0)
}

// GetEvent returns a single event by ID, or nil if it does not exist.
func (s *Store) GetEvent(ctx context.Context, id string) (*Event, error) {
	var e Event
	var channelID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, connector, channel_id, headers, data, raw, received_at FROM events WHERE id = $1`, id,
	).Scan(&e.ID, &e.Connector, &channelID, &e.Headers, &e.Data, &e.Raw, &e.ReceivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eventqueue: get event %q: %w", id, err)
	}
	if channelID != nil {
		e.ChannelID = *channelID
	}
	return &e, nil
}

// taskSelectColumns lists the agent_tasks columns the enrichment queries
// share, plus the derived started_at: the claim time when a resident agent
// claimed the row, otherwise the first conversation row the worker wrote.
// The lateral join is gated on a non-empty invocation_id so a task without an
// invocation can never match conversation rows written by other runs.
const taskSelectColumns = `t.id, t.event_id, t.agent_name, t.trigger_name, t.invocation_id, t.status,
	       t.attempts, t.error, t.created_at, t.completed_at,
	       COALESCE(t.claimed_at, conv.first_at) AS started_at`

// taskSelectFrom repeats the non-empty invocation_id test inside the lateral
// subquery. It is redundant for the result, but it is the predicate of
// idx_task_conversations_invocation (a partial index), and the planner only uses
// a partial index when the query states its predicate. Without it the subquery
// scans all of task_conversations once per task row: a 200-row invocations page
// cost seconds.
const taskSelectFrom = `FROM agent_tasks t
	 LEFT JOIN LATERAL (
	     SELECT min(tc.created_at) AS first_at
	     FROM task_conversations tc
	     WHERE tc.invocation_id = t.invocation_id AND tc.invocation_id <> ''
	 ) conv ON t.invocation_id <> ''`

// TasksForEvents returns all agent tasks for the given event IDs in a single
// query. The returned tasks carry their Status and InvocationID so callers
// can derive an activity status per event and look up the corresponding
// invocation for run-state information. StartedAt carries the start evidence
// (claim or first conversation row) so callers can tell "queued, no worker
// yet" from "a worker is mid-run" — one query per page, never per task.
func (s *Store) TasksForEvents(ctx context.Context, eventIDs []string) ([]Task, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	return s.queryTasks(ctx, "tasks for events",
		`SELECT `+taskSelectColumns+` `+taskSelectFrom+`
		 WHERE t.event_id = ANY($1)
		 ORDER BY t.id ASC`, eventIDs)
}

// TasksForInvocations returns the agent tasks matching the given invocation
// IDs in a single query, for enriching a page of invocations that was not
// requested through a single event. It attaches only tasks that exist — it
// never synthesizes rows — so list endpoints report the queue state of the
// rows the caller already sees without changing pagination totals.
func (s *Store) TasksForInvocations(ctx context.Context, invocationIDs []string) ([]Task, error) {
	if len(invocationIDs) == 0 {
		return nil, nil
	}
	return s.queryTasks(ctx, "tasks for invocations",
		`SELECT `+taskSelectColumns+` `+taskSelectFrom+`
		 WHERE t.invocation_id = ANY($1) AND t.invocation_id <> ''
		 ORDER BY t.id ASC`, invocationIDs)
}

func (s *Store) queryTasks(ctx context.Context, op, query string, ids []string) ([]Task, error) {
	rows, err := s.pool.Query(ctx, query, ids)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: %s: %w", op, err)
	}
	defer rows.Close()

	var tasks []Task
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.EventID, &t.AgentName, &t.TriggerName, &t.InvocationID, &t.Status,
			&t.Attempts, &t.Error, &t.CreatedAt, &t.CompletedAt, &t.StartedAt); err != nil {
			return nil, fmt.Errorf("eventqueue: scan task: %w", err)
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// ---------------------------------------------------------------------------
// Channel views
//
// The `channels` table itself belongs to internal/channels; the queries below
// answer "what happened to the events and tasks this package owns, grouped by
// the channel they relate to", which is why they live here.
// ---------------------------------------------------------------------------

// BirthStat counts the events a single channel received by birth — events
// that were born in it — within a time window.
type BirthStat struct {
	ChannelID string `json:"channelId"`
	Events    int    `json:"events"`
	// Unmatched are births no subscription transferred onward.
	Unmatched int `json:"unmatched"`
	// Failed are births whose delivery ended in a failed task.
	Failed int `json:"failed"`
}

// BirthStats counts events by birth channel from since onwards. Channels with
// no events in the window are absent from the result.
func (s *Store) BirthStats(ctx context.Context, since time.Time) ([]BirthStat, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT e.channel_id,
		        count(*) AS events,
		        count(*) FILTER (WHERE NOT EXISTS (
		            SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id)) AS unmatched,
		        count(*) FILTER (WHERE EXISTS (
		            SELECT 1 FROM agent_tasks t WHERE t.event_id = e.id AND t.status = 'failed')) AS failed
		   FROM events e
		  WHERE e.channel_id IS NOT NULL AND e.received_at >= $1
		  GROUP BY e.channel_id`, since)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: birth stats: %w", err)
	}
	defer rows.Close()

	var out []BirthStat
	for rows.Next() {
		var st BirthStat
		if err := rows.Scan(&st.ChannelID, &st.Events, &st.Unmatched, &st.Failed); err != nil {
			return nil, fmt.Errorf("eventqueue: birth stats: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// DeliveryStat counts the events delivered into one agent's inbox within a
// time window. Keyed by agent name because deliveries are recorded as tasks;
// the caller maps names back to channels.
type DeliveryStat struct {
	AgentName string `json:"agentName"`
	Events    int    `json:"events"`
	Failed    int    `json:"failed"`
}

// DeliveryStats counts tasks by agent from since onwards.
func (s *Store) DeliveryStats(ctx context.Context, since time.Time) ([]DeliveryStat, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT t.agent_name,
		        count(DISTINCT t.event_id) AS events,
		        count(DISTINCT t.event_id) FILTER (WHERE t.status = 'failed') AS failed
		   FROM agent_tasks t
		  WHERE t.created_at >= $1
		  GROUP BY t.agent_name`, since)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: delivery stats: %w", err)
	}
	defer rows.Close()

	var out []DeliveryStat
	for rows.Next() {
		var st DeliveryStat
		if err := rows.Scan(&st.AgentName, &st.Events, &st.Failed); err != nil {
			return nil, fmt.Errorf("eventqueue: delivery stats: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ChannelStamp pairs a label (a connector label, or an agent name for
// directly-published events) with the id of the channel that carries it.
type ChannelStamp struct {
	Label     string
	ChannelID string
}

// StampBirthChannels assigns a birth channel to events that have none yet,
// matched on their connector label. It runs once per reconcile pass so history
// written before channels existed becomes readable through them. Returns the
// number of events stamped.
func (s *Store) StampBirthChannels(ctx context.Context, stamps []ChannelStamp) (int64, error) {
	if len(stamps) == 0 {
		return 0, nil
	}
	labels := make([]string, len(stamps))
	ids := make([]string, len(stamps))
	for i, st := range stamps {
		labels[i], ids[i] = st.Label, st.ChannelID
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE events e
		    SET channel_id = m.channel_id
		   FROM (SELECT * FROM unnest($1::text[], $2::text[]) AS m(label, channel_id)) m
		  WHERE e.channel_id IS NULL AND e.connector = m.label`,
		labels, ids)
	if err != nil {
		return 0, fmt.Errorf("eventqueue: stamp birth channels: %w", err)
	}
	return tag.RowsAffected(), nil
}

// StampInboxBirthChannels assigns a birth channel to events the hub published
// directly into an agent's inbox — the labels in `directLabels`, which are
// cron ticks and chat messages. Their delivery record says which agent received
// them, which is the channel they were born in. Returns the number stamped.
func (s *Store) StampInboxBirthChannels(ctx context.Context, directLabels []string, stamps []ChannelStamp) (int64, error) {
	if len(stamps) == 0 || len(directLabels) == 0 {
		return 0, nil
	}
	names := make([]string, len(stamps))
	ids := make([]string, len(stamps))
	for i, st := range stamps {
		names[i], ids[i] = st.Label, st.ChannelID
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE events e
		    SET channel_id = m.channel_id
		   FROM (SELECT * FROM unnest($1::text[], $2::text[]) AS m(agent_name, channel_id)) m
		   JOIN agent_tasks t ON t.agent_name = m.agent_name
		  WHERE e.channel_id IS NULL AND t.event_id = e.id AND e.connector = ANY($3)`,
		names, ids, directLabels)
	if err != nil {
		return 0, fmt.Errorf("eventqueue: stamp inbox birth channels: %w", err)
	}
	return tag.RowsAffected(), nil
}

// UnstampedSourceLabels returns the distinct connector labels of events with no
// birth channel. The channel reconciler uses it to provision streams that
// history refers to but the registry no longer describes — a connector that was
// deleted before channels existed still has events that deserve a home.
func (s *Store) UnstampedSourceLabels(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT connector FROM events WHERE channel_id IS NULL ORDER BY connector`)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: unstamped source labels: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, fmt.Errorf("eventqueue: unstamped source labels: %w", err)
		}
		out = append(out, label)
	}
	return out, rows.Err()
}

// UnstampedInboxAgents returns the distinct agent names that received events
// published directly into an inbox (the given source labels) where those events
// still have no birth channel. Agents deleted before channels existed appear
// here, so their history keeps a stream instead of pointing at nothing.
func (s *Store) UnstampedInboxAgents(ctx context.Context, directLabels []string) ([]string, error) {
	if len(directLabels) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT t.agent_name
		   FROM agent_tasks t JOIN events e ON e.id = t.event_id
		  WHERE e.channel_id IS NULL AND e.connector = ANY($1)
		  ORDER BY t.agent_name`, directLabels)
	if err != nil {
		return nil, fmt.Errorf("eventqueue: unstamped inbox agents: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("eventqueue: unstamped inbox agents: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
