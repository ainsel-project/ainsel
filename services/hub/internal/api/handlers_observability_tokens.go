package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/services/hub/internal/invocations"
	"github.com/ainsel-project/ainsel/services/hub/internal/prometheus"
	"github.com/ainsel-project/ainsel/services/hub/internal/tasklogs"
)

// Agents publish token usage as agent_tokens_used_total{agent,repo,org,event_type,token_type,model}.
// The handlers in this file expose those metrics to the observability dashboard.
const (
	metricTokensUsed = "agent_tokens_used_total"

	// metricCostUsed is the USD counterpart of metricTokensUsed, raised by the
	// runtime from pi's usage.cost.total (priced via the model's cost block in
	// the generated models.json, spec.llm.cost). Presence is meaningful (issue
	// #75): an agent whose model carries no cost block raises nothing, while a
	// priced model that costs nothing raises 0 — so a series that exists with
	// value 0 is a measured free run, and no series means "not reported".
	metricCostUsed = "agent_cost_usd_total"

	// defaultSummaryRange is the range used when the caller does not supply one.
	// Kept at 24h for backward compatibility with the original "Tokens last 24h" tile.
	defaultSummaryRange = "24h"

	// summaryWindow is the duration form of defaultSummaryRange, used by the
	// tokens timeseries endpoint which still renders a fixed 24h sparkline.
	summaryWindow = 24 * time.Hour

	// timeseriesStep determines how many sparkline points the 24h tile renders.
	// 30 minutes → ~48 points across 24h. Matches the spec.
	timeseriesStep = 30 * time.Minute
)

// Values of the token_type label the agent runtime publishes. Pi reports
// prompt-cache traffic separately from billable input: usage.input excludes
// cacheRead/cacheWrite, and usage.totalTokens is the sum of all four. An agent
// loop with prompt caching enabled sends the large majority of its prompt as
// cache reads, so counting only input + output under-reports consumption by
// roughly an order of magnitude.
const (
	tokenTypeInput      = "input"
	tokenTypeOutput     = "output"
	tokenTypeCacheRead  = "cache_read"
	tokenTypeCacheWrite = "cache_write"
)

// tokenTotal sums every token component the runtime publishes. This is the one
// place the accounting rule lives — callers must not re-derive it, because
// omitting the cache components is exactly the bug this guards against.
func tokenTotal(input, output, cacheRead, cacheWrite float64) float64 {
	return input + output + cacheRead + cacheWrite
}

// tokenTotalsByType returns per-token_type totals for a window in a single
// grouped query. A component the runtime never published is absent from the
// map; a component it published with value 0 is present with value 0. Callers
// use that distinction (issue #75): presence of a cache_read/cache_write key
// means the runtime reports cache figures — a real 0% hit rate — while its
// absence means "not reported" and must not render as a measured zero.
func tokenTotalsByType(ctx context.Context, p *prometheus.Client, rangeKey string) (map[string]float64, error) {
	result, err := p.Query(ctx,
		fmt.Sprintf(`sum by (token_type) (increase(%s[%s]))`, metricTokensUsed, rangeKey))
	if err != nil {
		return nil, err
	}
	totals := make(map[string]float64, len(result.Data))
	for _, m := range result.Data {
		totals[m.Labels["token_type"]] += m.Value
	}
	return totals, nil
}

// TokensSummary powers the "Tokens last 24h" tile.
//
// Source names the backend the figures came from: prometheus, or postgres when
// the hub answered from its own conversation rows.
//
// CacheReported/CostReported say whether the window held any *reported*
// cache/cost figure (issue #75). When false, the corresponding numerics are
// sums over rows that never carried the figure — readers must render them as
// "not reported", never as a measured 0 / 0% / $0.00. A reported zero counts
// as reported, so a provider that genuinely reports cached_tokens: 0 keeps
// its real 0%.
type TokensSummary struct {
	Source              string  `json:"source"`
	InputTokens         float64 `json:"inputTokens"`
	OutputTokens        float64 `json:"outputTokens"`
	CacheReadTokens     float64 `json:"cacheReadTokens"`
	CacheWriteTokens    float64 `json:"cacheWriteTokens"`
	TotalTokens         float64 `json:"totalTokens"`
	PreviousTotalTokens float64 `json:"previousTotalTokens"`
	// CostUSD is the priced consumption over the window, summed from pi's
	// per-message usage.cost. It is only meaningful when CostReported is
	// true: an unpriced model reports nothing (issue #75), which is not the
	// same fact as a run that cost nothing.
	CostUSD       float64   `json:"costUsd"`
	CacheReported bool      `json:"cacheReported"`
	CostReported  bool      `json:"costReported"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// TokensTimeseries powers the sparkline embedded in the tile.
type TokensTimeseries struct {
	Source string            `json:"source"`
	Range  string            `json:"range"`
	Step   string            `json:"step"`
	Points []TimeseriesPoint `json:"points"`
}

// TokenSubjectRow is one row in the Agent activity table — a unique
// (agent, repo, eventType, model) tuple with its tokens.
//
// CacheReported/CostReported are per-row presence flags (issue #75): false
// means no conversation in that group ever carried the figure, so the summed
// cache/cost numerics are placeholders and readers must render them as "not
// reported" rather than 0 / $0.00.
type TokenSubjectRow struct {
	Agent     string `json:"agent"`
	AgentName string `json:"agentName"`
	// AgentID is the agent's API id (its resource name) — the route key the
	// console links a row onto. Both backends fill it from the agent label /
	// reported agent name; empty means the row cannot be linked.
	AgentID string `json:"agentId,omitempty"`
	// Org is the opaque org segment of the subject (the runner's normalised
	// event context, migration 0024). "" means the subject carried no org —
	// pre-0024 rows and subject-less events land there. It is additive: the
	// default response gains a field, no existing field changes meaning.
	Org              string  `json:"org"`
	Repo             string  `json:"repo"`
	EventType        string  `json:"eventType"`
	Model            string  `json:"model"`
	InputTokens      float64 `json:"inputTokens"`
	OutputTokens     float64 `json:"outputTokens"`
	CacheReadTokens  float64 `json:"cacheReadTokens"`
	CacheWriteTokens float64 `json:"cacheWriteTokens"`
	TotalTokens      float64 `json:"totalTokens"`
	CostUSD          float64 `json:"costUsd"`
	CacheReported    bool    `json:"cacheReported"`
	CostReported     bool    `json:"costReported"`
}

// TokensBySubject is the response for the /metrics/tokens/by-subject endpoint.
//
// Source names the backend the figures came from: postgres when the hub
// answered from its own conversation rows, prometheus when it read the agent
// token counters. The two differ in coverage, not units: a scale-to-zero agent
// invisible to a scrape still has conversation rows, and rows written before
// migration 0024 carry no subject on the records path (they group under "").
type TokensBySubject struct {
	Range string `json:"range"`
	// GroupBy echoes the ?groupBy= the rows were collapsed by ("" when the
	// rows are per full subject, "org" or "repo" otherwise).
	GroupBy   string            `json:"groupBy,omitempty"`
	Rows      []TokenSubjectRow `json:"rows"`
	UpdatedAt time.Time         `json:"updatedAt"`
	Source    string            `json:"source"`
}

// --- window resolution shared by the token endpoints --------------------------

// tokenRanges is the token endpoints' range set. It deliberately does not
// widen the shared supportedRanges map (which still backs the event panels,
// whose raw tables are pruned at the short retention): the token panels can
// offer 30d and 90d because token_rollups keeps daily aggregates far beyond
// raw retention, and no event panel may promise data the hub no longer has.
var tokenRanges = map[string]time.Duration{
	"1h":  1 * time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"90d": 90 * 24 * time.Hour,
}

// tokenRangeError is the 400 for a range outside tokenRanges.
var tokenRangeError = fmt.Errorf("unsupported range; allowed values: 1h, 6h, 24h, 7d, 30d, 90d")

// tokenWindow is a resolved [Start, End) window for a token endpoint.
type tokenWindow struct {
	Start time.Time
	End   time.Time
	// RangeKey is the range token the window came from, "" when from/to
	// defined it. The Prometheus paths need the token to build a range
	// vector; the records paths only need the bounds.
	RangeKey string
	// CacheSuffix is a stable string over the window-defining params, so the
	// observability cache never serves one window's figures under another's.
	CacheSuffix string
}

// resolveTokenWindow turns the query params into a window. With from set
// (and optional to) the window is [from, to-or-now); otherwise range
// selects [now-range, now). from/to are RFC 3339 timestamps — the same
// convention GET /api/v1/tokens uses for since/until, so the API carries one
// timestamp parsing rule.
func resolveTokenWindow(q url.Values) (tokenWindow, error) {
	fromRaw, toRaw := q.Get("from"), q.Get("to")
	if fromRaw != "" || toRaw != "" {
		if fromRaw == "" {
			return tokenWindow{}, fmt.Errorf("from is required when to is set")
		}
		start, err := time.Parse(time.RFC3339, fromRaw)
		if err != nil {
			return tokenWindow{}, fmt.Errorf("from must be an RFC 3339 timestamp")
		}
		end := time.Now().UTC()
		if toRaw != "" {
			end, err = time.Parse(time.RFC3339, toRaw)
			if err != nil {
				return tokenWindow{}, fmt.Errorf("to must be an RFC 3339 timestamp")
			}
		}
		if !end.After(start) {
			return tokenWindow{}, fmt.Errorf("from must be before to")
		}
		return tokenWindow{
			Start: start.UTC(), End: end.UTC(),
			CacheSuffix: "from=" + fromRaw + ",to=" + toRaw,
		}, nil
	}
	rangeKey := q.Get("range")
	if rangeKey == "" {
		rangeKey = defaultSummaryRange
	}
	d, ok := tokenRanges[rangeKey]
	if !ok {
		return tokenWindow{}, tokenRangeError
	}
	end := time.Now().UTC()
	return tokenWindow{
		Start: end.Add(-d), End: end,
		RangeKey: rangeKey, CacheSuffix: "range=" + rangeKey,
	}, nil
}

// utcDay truncates t to UTC midnight.
func utcDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// tokenRollupSplit decides which part of [start, end) the rollup answers and
// which part the raw conversation rows must: complete UTC days before today
// come from token_rollups — raw rows that old may already be pruned — and
// everything from the split on comes from task_conversations, which still
// holds the current partial day (and, at default retentions, a little more).
// The split is the earlier of end's UTC midnight and today's UTC midnight;
// the two halves are disjoint by construction, so they add without double
// counting.
func tokenRollupSplit(start, end time.Time) (rollupFrom, split, rawFrom time.Time) {
	today := utcDay(time.Now().UTC())
	split = utcDay(end)
	if today.Before(split) {
		split = today
	}
	rollupFrom = utcDay(start)
	rawFrom = start
	if split.After(rawFrom) {
		rawFrom = split
	}
	return rollupFrom, split, rawFrom
}

// tokensBackend chooses the source that answers a token-metric query, on the
// same rule metricsBackend applies to the event metrics: the hub's own records
// win by default, Prometheus answers when it is pinned or the records are not
// there.
//
// The records win for tokens for a sharper reason than they do for the event
// counters. The agent token series is scraped from agent pods that routinely
// finish before the first scrape — a scale-to-zero agent's consumption can be
// invisible to Prometheus forever, while its conversation rows are written the
// moment a turn ends. Since migration 0022 the conversations table carries the
// cache components too, so the records are now a complete ledger: input,
// output, cache_read and cache_write, the same four the Prometheus counter
// publishes as token_type series — and since migration 0024 they carry the
// subject labels (repo, event type) the by-subject table groups by, so every
// token panel this function routes to is served by the same rule.
func (s *Server) tokensBackend() (source, reason string) {
	if s.metricsSource == MetricsSourcePrometheus {
		if s.prom != nil {
			return metricsSourcePrometheus, ""
		}
		return "", promRequiredMessage
	}
	switch {
	case s.taskLogs.Ready():
		return metricsSourcePostgres, ""
	case s.prom != nil:
		return metricsSourcePrometheus, ""
	default:
		return "", metricsRequiredMessage
	}
}

// getTokensSummary aggregates token totals over a configurable window.
// Accepts ?range= (1h|6h|24h|7d|30d|90d, default 24h) or an explicit
// ?from=/&to= RFC 3339 window, which wins over range when both are present.
// On the records path, complete days before today are answered from
// token_rollups, so the figures survive the raw conversation retention.
func (s *Server) getTokensSummary(w http.ResponseWriter, r *http.Request) {
	win, err := resolveTokenWindow(r.URL.Query())
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}
	if source == metricsSourcePrometheus && win.RangeKey == "" {
		httpx.WriteError(w, http.StatusBadRequest, "from/to are only supported when the hub answers token metrics from its own records")
		return
	}

	// Keyed by source, as the event summary does: a hub that gains (or loses)
	// a backend cannot serve the other backend's figures under this one's name
	// for the length of the TTL. The window params are part of the key too —
	// the cache must never serve one window's figures under another's.
	cacheKey := "tokens-summary:" + source + ":" + win.CacheSuffix
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	ctx := r.Context()

	// Records path: sum the four components over the window — the complete-
	// day part from token_rollups, the rest from the conversation rows (see
	// tokenUsageWindow). The prior window is the same length immediately
	// before this one — the shape the increase(...)/offset queries give on
	// Prometheus.
	if source == metricsSourcePostgres {
		cur, err := s.tokenUsageWindow(ctx, win.Start, win.End)
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, err.Error())
			return
		}
		prior, err := s.tokenUsageWindow(ctx, win.Start.Add(-win.End.Sub(win.Start)), win.Start)
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, err.Error())
			return
		}
		resp := TokensSummary{
			Source:              source,
			InputTokens:         float64(cur.InputTokens),
			OutputTokens:        float64(cur.OutputTokens),
			CacheReadTokens:     float64(cur.CacheReadTokens),
			CacheWriteTokens:    float64(cur.CacheWriteTokens),
			TotalTokens:         cur.Total(),
			PreviousTotalTokens: prior.Total(),
			CostUSD:             cur.CostUSD,
			CacheReported:       cur.CacheReported,
			CostReported:        cur.CostReported,
			UpdatedAt:           time.Now().UTC(),
		}
		s.observabilityCache.set(cacheKey, resp)
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	totals, err := tokenTotalsByType(ctx, s.prom, win.RangeKey)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query token metrics: "+err.Error())
		return
	}
	// The prior window is compared as a single total, so it needs no breakdown.
	prior, err := singleScalar(ctx, s.prom,
		fmt.Sprintf(`sum(increase(%s[%s] offset %s))`, metricTokensUsed, win.RangeKey, win.RangeKey))
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query token metrics: "+err.Error())
		return
	}

	input := totals[tokenTypeInput]
	output := totals[tokenTypeOutput]
	cacheRead := totals[tokenTypeCacheRead]
	cacheWrite := totals[tokenTypeCacheWrite]
	// Presence of the series is the report (issue #75): a cache_read or
	// cache_write series that exists — even with value 0 — means the runtime
	// reports cache figures, so the zeros are measured; absence means the
	// upstream is silent and the tile must say "not reported".
	_, cacheReadSeries := totals[tokenTypeCacheRead]
	_, cacheWriteSeries := totals[tokenTypeCacheWrite]
	cacheReported := cacheReadSeries || cacheWriteSeries

	// Cost has no token_type breakdown: the runtime raises one USD total per
	// message. A hub whose agents run unpriced models simply has no series —
	// that is "not reported", not a measured $0 (issue #75), so the query
	// reports vector emptiness instead of coercing it to zero.
	cost, costReported, err := singleScalarReported(ctx, s.prom,
		fmt.Sprintf(`sum(increase(%s[%s]))`, metricCostUsed, win.RangeKey))
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query cost metrics: "+err.Error())
		return
	}

	resp := TokensSummary{
		Source:              source,
		InputTokens:         input,
		OutputTokens:        output,
		CacheReadTokens:     cacheRead,
		CacheWriteTokens:    cacheWrite,
		TotalTokens:         tokenTotal(input, output, cacheRead, cacheWrite),
		PreviousTotalTokens: prior,
		CostUSD:             cost,
		CacheReported:       cacheReported,
		CostReported:        costReported,
		UpdatedAt:           time.Now().UTC(),
	}
	s.observabilityCache.set(cacheKey, resp)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// tokenTimeseriesStep picks the sparkline step for a range: the 30-minute
// step the 24h tile was designed around for ranges up to 24h, day
// granularity beyond it (the rollup's own grain).
func tokenTimeseriesStep(rangeKey string) time.Duration {
	if d, ok := tokenRanges[rangeKey]; ok && d > 24*time.Hour {
		return 24 * time.Hour
	}
	return timeseriesStep
}

// getTokensTimeseries returns a sparkline of total tokens consumed. Ranges up
// to 24h step at 30 minutes as before; 7d, 30d and 90d step at one day, the
// grain token_rollups keeps — complete days come from the rollup and today
// from the conversation rows.
func (s *Server) getTokensTimeseries(w http.ResponseWriter, r *http.Request) {
	rangeKey := r.URL.Query().Get("range")
	if rangeKey == "" {
		rangeKey = defaultSummaryRange
	}
	if _, ok := tokenRanges[rangeKey]; !ok {
		httpx.WriteError(w, http.StatusBadRequest, tokenRangeError.Error())
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}

	cacheKey := "tokens-timeseries-" + source + "-" + rangeKey
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	step := tokenTimeseriesStep(rangeKey)
	end := time.Now().UTC()
	start := end.Add(-tokenRanges[rangeKey])

	if source == metricsSourcePostgres {
		byBucket := make(map[int64]float64)
		rollupFrom, split, rawFrom := tokenRollupSplit(start, end)
		if step > timeseriesStep {
			// Day-granularity ranges: complete days from the rollup, today
			// from the conversation rows.
			if rollupFrom.Before(split) {
				daily, err := s.taskLogs.TokenUsageDailyRollups(r.Context(), rollupFrom, split)
				if err != nil {
					httpx.WriteError(w, http.StatusBadGateway, "failed to query token rollups: "+err.Error())
					return
				}
				for _, b := range daily {
					byBucket[b.Day.Unix()] = float64(b.TotalTokens)
				}
			}
			if end.After(rawFrom) {
				buckets, err := s.taskLogs.TokenUsageBuckets(r.Context(), rawFrom, end, 24*time.Hour)
				if err != nil {
					httpx.WriteError(w, http.StatusBadGateway, "failed to query token records: "+err.Error())
					return
				}
				for _, b := range buckets {
					byBucket[b.Bucket.Unix()] = float64(b.TotalTokens)
				}
			}
		} else {
			buckets, err := s.taskLogs.TokenUsageBuckets(r.Context(), start, end, step)
			if err != nil {
				httpx.WriteError(w, http.StatusBadGateway, "failed to query token records: "+err.Error())
				return
			}
			for _, b := range buckets {
				byBucket[b.Bucket.Unix()] = float64(b.TotalTokens)
			}
		}
		// Dense output, same contract as the event timeseries: the sparkline
		// places points by index, so a sparse response would stretch a few
		// populated buckets across the whole window. Buckets are aligned to
		// the step on the UTC epoch, matching the store's floor().
		gridStart := start.Truncate(step)
		points := make([]TimeseriesPoint, 0)
		for ts := gridStart; ts.Before(end); ts = ts.Add(step) {
			points = append(points, TimeseriesPoint{Timestamp: ts, Value: byBucket[ts.Unix()]})
		}
		resp := TokensTimeseries{
			Source: source,
			Range:  rangeKey,
			Step:   step.String(),
			Points: points,
		}
		s.observabilityCache.set(cacheKey, resp)
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	query := fmt.Sprintf(`sum(increase(%s[%s]))`, metricTokensUsed, step.String())

	result, err := s.prom.QueryRange(r.Context(), query, start, end, step)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query token timeseries: "+err.Error())
		return
	}

	points := make([]TimeseriesPoint, 0)
	if len(result.Series) > 0 {
		for _, sample := range result.Series[0].Samples {
			points = append(points, TimeseriesPoint{
				Timestamp: sample.Timestamp.UTC(),
				Value:     sample.Value,
			})
		}
	}

	resp := TokensTimeseries{
		Source: source,
		Range:  rangeKey,
		Step:   step.String(),
		Points: points,
	}
	s.observabilityCache.set(cacheKey, resp)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// getTokensBySubject returns one row per (agent, org, repo, event_type,
// model) with input/output token totals and the priced cost. Honors the
// page-level range selector via ?range= (1h|6h|24h|7d|30d|90d) or an explicit
// ?from=/&to= RFC 3339 window, and collapses rows server-side with
// ?groupBy=org|repo. Records by default (token_rollups for complete days
// before today, task_conversations for the rest); the PromQL path answers
// when the counters are pinned or the hub has no database — see
// tokensBackend. The PromQL path is range-only: counters cannot express an
// explicit from/to window.
func (s *Server) getTokensBySubject(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	win, err := resolveTokenWindow(q)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	groupBy := q.Get("groupBy")
	if groupBy != "" && groupBy != "org" && groupBy != "repo" {
		httpx.WriteError(w, http.StatusBadRequest, "unsupported groupBy; allowed values: org, repo")
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}
	if source == metricsSourcePrometheus && win.RangeKey == "" {
		httpx.WriteError(w, http.StatusBadRequest, "from/to are only supported when the hub answers token metrics from its own records")
		return
	}

	// Keyed by source, as the summary and timeseries do: a hub that gains (or
	// loses) a backend within the TTL cannot serve the other backend's figures
	// under this one's name. The window and grouping params are part of the
	// key too.
	cacheKey := "tokens-by-subject:" + source + ":" + win.CacheSuffix + ":groupBy=" + groupBy
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	ctx := r.Context()

	var rows []TokenSubjectRow
	if source == metricsSourcePostgres {
		rows, err = s.tokensBySubjectWindow(ctx, win.Start, win.End)
	} else {
		rows, err = s.tokensBySubjectFromPrometheus(ctx, win.RangeKey)
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if groupBy != "" {
		rows = collapseTokenSubjectRows(rows, groupBy)
	}
	s.writeTokensBySubject(w, cacheKey, win, groupBy, source, rows)
}

// tokenUsageWindow sums the token components over [start, end): the
// complete-day part from token_rollups, the remainder from the raw
// conversation rows (tokenRollupSplit). The halves are disjoint, so they add
// without double counting; the presence flags OR across the halves, so a
// reported figure anywhere in the window keeps the window "reported"
// (issue #75) — a summed NULL never becomes a measured zero.
func (s *Server) tokenUsageWindow(ctx context.Context, start, end time.Time) (tasklogs.TokenUsageRow, error) {
	out := tasklogs.TokenUsageRow{}
	if !end.After(start) {
		return out, nil
	}
	rollupFrom, split, rawFrom := tokenRollupSplit(start, end)
	if rollupFrom.Before(split) {
		r, err := s.taskLogs.TokenUsageRollups(ctx, rollupFrom, split)
		if err != nil {
			return out, fmt.Errorf("failed to query token rollups: %s", err)
		}
		out.InputTokens += r.InputTokens
		out.OutputTokens += r.OutputTokens
		out.CacheReadTokens += r.CacheReadTokens
		out.CacheWriteTokens += r.CacheWriteTokens
		out.CostUSD += r.CostUSD
		out.CacheReported = out.CacheReported || r.CacheReported
		out.CostReported = out.CostReported || r.CostReported
	}
	if end.After(rawFrom) {
		r, err := s.taskLogs.TokenUsageSince(ctx, rawFrom, end)
		if err != nil {
			return out, fmt.Errorf("failed to query token records: %s", err)
		}
		out.InputTokens += r.InputTokens
		out.OutputTokens += r.OutputTokens
		out.CacheReadTokens += r.CacheReadTokens
		out.CacheWriteTokens += r.CacheWriteTokens
		out.CostUSD += r.CostUSD
		out.CacheReported = out.CacheReported || r.CacheReported
		out.CostReported = out.CostReported || r.CostReported
	}
	return out, nil
}

// tokensBySubjectWindow builds the by-subject rows over [start, end): the
// complete-day part grouped from token_rollups, the remainder from
// task_conversations (tokenRollupSplit), merged per subject key so a subject
// that spans the split is one row. This is the records path of the
// by-subject table; its total equals the summary tile's for the same window
// by construction, because both sum the same rows through the same split.
// Rows with no agent name stay out, as on the PromQL path: they would render
// as a blank row.
func (s *Server) tokensBySubjectWindow(ctx context.Context, start, end time.Time) ([]TokenSubjectRow, error) {
	type subjectKeyWithOrg struct {
		Agent     string
		Org       string
		Repo      string
		EventType string
		Model     string
	}
	merged := map[subjectKeyWithOrg]*TokenSubjectRow{}
	add := func(agent, org, repo, eventType, model string,
		in, out, cr, cw int64, cost float64, cacheReported, costReported bool) {
		if agent == "" {
			return
		}
		key := subjectKeyWithOrg{Agent: agent, Org: org, Repo: repo, EventType: eventType, Model: model}
		row, ok := merged[key]
		if !ok {
			row = &TokenSubjectRow{
				Agent: agent, AgentName: agent, AgentID: agent,
				Org: org, Repo: repo, EventType: eventType, Model: model,
			}
			merged[key] = row
		}
		row.InputTokens += float64(in)
		row.OutputTokens += float64(out)
		row.CacheReadTokens += float64(cr)
		row.CacheWriteTokens += float64(cw)
		row.CostUSD += cost
		row.CacheReported = row.CacheReported || cacheReported
		row.CostReported = row.CostReported || costReported
	}

	rollupFrom, split, rawFrom := tokenRollupSplit(start, end)
	if rollupFrom.Before(split) {
		rollupRows, err := s.taskLogs.TokenUsageBySubjectRollups(ctx, rollupFrom, split)
		if err != nil {
			return nil, fmt.Errorf("failed to query token rollups: %s", err)
		}
		for _, row := range rollupRows {
			add(row.AgentName, row.Org, row.Repo, row.EventType, row.Model,
				row.InputTokens, row.OutputTokens, row.CacheReadTokens, row.CacheWriteTokens,
				row.CostUSD, row.CacheReported, row.CostReported)
		}
	}
	if end.After(rawFrom) {
		storeRows, err := s.taskLogs.TokenUsageBySubject(ctx, rawFrom, end)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		for _, row := range storeRows {
			add(row.AgentName, row.Org, row.Repo, row.EventType, row.Model,
				row.InputTokens, row.OutputTokens, row.CacheReadTokens, row.CacheWriteTokens,
				row.CostUSD, row.CacheReported, row.CostReported)
		}
	}

	out := make([]TokenSubjectRow, 0, len(merged))
	for _, row := range merged {
		row.TotalTokens = tokenTotal(row.InputTokens, row.OutputTokens, row.CacheReadTokens, row.CacheWriteTokens)
		out = append(out, *row)
	}
	sortTokenSubjectRows(out)
	return out, nil
}

// collapseTokenSubjectRows folds rows into one per value of the chosen
// subject dimension: groupBy=org buckets by the org segment, groupBy=repo by
// the repo segment, each across every other dimension (agent, event type,
// model). The hub does string matching only — it does not know what an org
// is — so a caller that owns the subject vocabulary maps the bucket names
// back to its own. The summed numerics add, the presence flags OR (issue
// #75), and every non-grouped dimension field reads empty on the result.
func collapseTokenSubjectRows(rows []TokenSubjectRow, groupBy string) []TokenSubjectRow {
	merged := map[string]*TokenSubjectRow{}
	for _, row := range rows {
		key := row.Repo
		if groupBy == "org" {
			key = row.Org
		}
		dst, ok := merged[key]
		if !ok {
			dst = &TokenSubjectRow{}
			if groupBy == "org" {
				dst.Org = row.Org
			} else {
				dst.Repo = row.Repo
			}
			merged[key] = dst
		}
		dst.InputTokens += row.InputTokens
		dst.OutputTokens += row.OutputTokens
		dst.CacheReadTokens += row.CacheReadTokens
		dst.CacheWriteTokens += row.CacheWriteTokens
		dst.TotalTokens += row.TotalTokens
		dst.CostUSD += row.CostUSD
		dst.CacheReported = dst.CacheReported || row.CacheReported
		dst.CostReported = dst.CostReported || row.CostReported
	}
	out := make([]TokenSubjectRow, 0, len(merged))
	for _, dst := range merged {
		out = append(out, *dst)
	}
	sortTokenSubjectRows(out)
	return out
}

// tokensBySubjectFromPrometheus builds the by-subject rows from the two
// PromQL counters (tokens and cost). AgentName is resolved through
// agentNameMap here — unlike the records path, which takes it from the store
// row — because the metric only carries the agent ID label. The returned error
// carries the exact user-facing message ("failed to query token metrics: " /
// "failed to query cost metrics: "); the frontend surfaces it.
func (s *Server) tokensBySubjectFromPrometheus(ctx context.Context, rangeKey string) ([]TokenSubjectRow, error) {
	tokensQ := fmt.Sprintf(`sum by (agent, org, repo, event_type, model, token_type) (increase(%s[%s]))`, metricTokensUsed, rangeKey)
	tokensResult, err := s.prom.Query(ctx, tokensQ)
	if err != nil {
		return nil, fmt.Errorf("failed to query token metrics: %s", err)
	}

	// Cost rides the same subject labels as the token counter, as its own
	// series (no token_type). Presence of the series is the report (issue
	// #75): agents on unpriced models raise no series and their rows read
	// costReported false — "not reported", not a measured $0.
	costQ := fmt.Sprintf(`sum by (agent, org, repo, event_type, model) (increase(%s[%s]))`, metricCostUsed, rangeKey)
	costResult, err := s.prom.Query(ctx, costQ)
	if err != nil {
		return nil, fmt.Errorf("failed to query cost metrics: %s", err)
	}

	rows := map[subjectKey]*TokenSubjectRow{}
	for _, m := range tokensResult.Data {
		key := subjectKeyFromLabels(m.Labels)
		// Skip rows where the agent label is missing — these are usually a
		// stale series or a malformed exporter and would render as a blank row.
		if key.Agent == "" {
			continue
		}
		row, ok := rows[key]
		if !ok {
			row = &TokenSubjectRow{Agent: key.Agent, Org: key.Org, Repo: key.Repo, EventType: key.EventType, Model: key.Model}
			rows[key] = row
		}
		switch m.Labels["token_type"] {
		case tokenTypeInput:
			row.InputTokens += m.Value
		case tokenTypeOutput:
			row.OutputTokens += m.Value
		case tokenTypeCacheRead:
			row.CacheReadTokens += m.Value
			row.CacheReported = true
		case tokenTypeCacheWrite:
			row.CacheWriteTokens += m.Value
			row.CacheReported = true
		}
	}
	for _, m := range costResult.Data {
		key := subjectKeyFromLabels(m.Labels)
		if key.Agent == "" {
			continue
		}
		row, ok := rows[key]
		if !ok {
			row = &TokenSubjectRow{Agent: key.Agent, Org: key.Org, Repo: key.Repo, EventType: key.EventType, Model: key.Model}
			rows[key] = row
		}
		row.CostUSD += m.Value
		row.CostReported = true
	}

	nameMap := s.agentNameMap(ctx)
	out := make([]TokenSubjectRow, 0, len(rows))
	for _, row := range rows {
		row.TotalTokens = tokenTotal(row.InputTokens, row.OutputTokens, row.CacheReadTokens, row.CacheWriteTokens)
		row.AgentID = row.Agent
		if name, ok := nameMap[row.Agent]; ok && name != "" {
			row.AgentName = name
		} else {
			row.AgentName = row.Agent
		}
		out = append(out, *row)
	}
	// Stable order so polling on the frontend doesn't shuffle the table.
	sortTokenSubjectRows(out)
	return out, nil
}

// writeTokensBySubject is the shared response tail for both backends: build
// the response, cache it under the source-scoped cacheKey, and write it.
func (s *Server) writeTokensBySubject(w http.ResponseWriter, cacheKey string, win tokenWindow, groupBy, source string, rows []TokenSubjectRow) {
	resp := TokensBySubject{
		Range:     win.RangeKey,
		GroupBy:   groupBy,
		Rows:      rows,
		UpdatedAt: time.Now().UTC(),
		Source:    source,
	}
	s.observabilityCache.set(cacheKey, resp)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// sortTokenSubjectRows orders by-subject rows by (repo, event_type, agent) so
// polling doesn't shuffle the table. Both backends use it: the frontend
// re-sorts by totalTokens client-side, and a shared order keeps rows from
// jumping when the response's source switches backends.
func sortTokenSubjectRows(out []TokenSubjectRow) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		if out[i].EventType != out[j].EventType {
			return out[i].EventType < out[j].EventType
		}
		return out[i].Agent < out[j].Agent
	})
}

// subjectKey identifies a row in the by-subject response.
type subjectKey struct {
	Agent     string
	Org       string
	Repo      string
	EventType string
	Model     string
}

// subjectKeyFromLabels extracts the subject labels from a Prometheus metric.
// It does not validate: callers must still skip metrics whose agent label is
// empty, as both by-subject loops do.
func subjectKeyFromLabels(labels map[string]string) subjectKey {
	return subjectKey{
		Agent:     labels["agent"],
		Org:       labels["org"],
		Repo:      labels["repo"],
		EventType: labels["event_type"],
		Model:     labels["model"],
	}
}

// TokenEventRow is one row in the tokens-by-event response — a unique event
// with its aggregated token totals.
//
// Backed by the task_conversations table: since migration 0022 it persists all
// four components pi reports, so TotalTokens here follows the same accounting
// rule as the summary tile (tokenTotal over every component) and the two views
// are comparable for conversations reported by cache-aware runtimes. Since
// migration 0025 the cache/cost columns are NULL for figures the runtime never
// reported, and CacheReported/CostReported carry that distinction per event
// (issue #75): false means the summed figure is a placeholder for "not
// reported", not a measured zero.
type TokenEventRow struct {
	Event            string  `json:"event"`
	InputTokens      float64 `json:"inputTokens"`
	OutputTokens     float64 `json:"outputTokens"`
	CacheReadTokens  float64 `json:"cacheReadTokens"`
	CacheWriteTokens float64 `json:"cacheWriteTokens"`
	TotalTokens      float64 `json:"totalTokens"`
	CostUSD          float64 `json:"costUsd"`
	CacheReported    bool    `json:"cacheReported"`
	CostReported     bool    `json:"costReported"`
}

// TokensByEvent is the response for the /metrics/tokens/by-event endpoint.
type TokensByEvent struct {
	Range     string          `json:"range"`
	Rows      []TokenEventRow `json:"rows"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// getTokensByEvent returns token totals grouped by event ID. It queries
// task_conversations grouped by invocation_id, then maps each invocation to
// its originating event via the in-memory invocations store.
func (s *Server) getTokensByEvent(w http.ResponseWriter, r *http.Request) {
	rangeKey := r.URL.Query().Get("range")
	if rangeKey == "" {
		rangeKey = defaultSummaryRange
	}
	if _, ok := supportedRanges[rangeKey]; !ok {
		httpx.WriteError(w, http.StatusBadRequest, "unsupported range; allowed values: 1h, 6h, 24h, 7d")
		return
	}

	cacheKey := "tokens-by-event-" + rangeKey
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	if !s.taskLogs.Ready() {
		httpx.WriteError(w, http.StatusServiceUnavailable, logStoreRequiredMessage)
		return
	}

	rng := supportedRanges[rangeKey]
	since := time.Now().UTC().Add(-rng.Duration)

	invRows, err := s.taskLogs.TokensByInvocationSince(r.Context(), since)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query token data: "+err.Error())
		return
	}

	out := aggregateTokensByEvent(invRows, s.invocations)

	resp := TokensByEvent{
		Range:     rangeKey,
		Rows:      out,
		UpdatedAt: time.Now().UTC(),
	}
	s.observabilityCache.set(cacheKey, resp)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// invocationGetter is the subset of invocations.Store used by
// aggregateTokensByEvent, allowing tests to supply a fake.
type invocationGetter interface {
	Get(id string) (invocations.Invocation, bool)
}

// aggregateTokensByEvent maps invocation-level token rows to event-level
// totals via the invocations store, then returns a stable-sorted slice.
func aggregateTokensByEvent(invRows []tasklogs.InvocationTokenRow, invStore invocationGetter) []TokenEventRow {
	eventTokens := map[string]*TokenEventRow{}
	for _, row := range invRows {
		inv, ok := invStore.Get(row.InvocationID)
		if !ok || inv.EventID == "" {
			continue
		}
		er, ok := eventTokens[inv.EventID]
		if !ok {
			er = &TokenEventRow{Event: inv.EventID}
			eventTokens[inv.EventID] = er
		}
		er.InputTokens += float64(row.InputTokens)
		er.OutputTokens += float64(row.OutputTokens)
		er.CacheReadTokens += float64(row.CacheReadTokens)
		er.CacheWriteTokens += float64(row.CacheWriteTokens)
		er.CostUSD += row.CostUSD
		// An event is "reported" if any of its invocations reported (issue #75).
		er.CacheReported = er.CacheReported || row.CacheReported
		er.CostReported = er.CostReported || row.CostReported
	}

	out := make([]TokenEventRow, 0, len(eventTokens))
	for _, row := range eventTokens {
		row.TotalTokens = tokenTotal(row.InputTokens, row.OutputTokens, row.CacheReadTokens, row.CacheWriteTokens)
		out = append(out, *row)
	}
	// Stable order by event ID so polling doesn't shuffle the table.
	sort.Slice(out, func(i, j int) bool { return out[i].Event < out[j].Event })
	return out
}
