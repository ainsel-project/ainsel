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

// Agents publish token usage as agent_tokens_used_total{agent,repo,event_type,token_type,model}.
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

// tokenRanges is the token-specific range set (issue #417). It deliberately
// does not widen the shared supportedRanges: the event panels still offer only
// the windows the raw event tables retain, while the token endpoints can reach
// past the raw retention because token_rollups keeps the daily aggregates.
var tokenRanges = map[string]time.Duration{
	"1h":  1 * time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"90d": 90 * 24 * time.Hour,
}

const tokenRangesHelp = "unsupported range; allowed values: 1h, 6h, 24h, 7d, 30d, 90d"

// tokensWindow is the resolved query window of a token endpoint, from either
// ?range= (ending now) or explicit ?from= / ?to= RFC 3339 bounds — the same
// convention GET /api/v1/tokens uses. cacheKey is the source-independent part
// of the observability cache key: two windows must never share a cached
// response.
type tokensWindow struct {
	since    time.Time
	until    time.Time
	rangeKey string // the range token, or "custom" when from/to drove the window
	cacheKey string
}

// parseTokensWindow resolves the window parameters, writing a 400 and
// returning ok=false when they are invalid. Explicit from/to bounds win over
// range; either bound alone is an error rather than an implicit "now"/"-inf".
func (s *Server) parseTokensWindow(q url.Values, w http.ResponseWriter) (tokensWindow, bool) {
	fromRaw, toRaw := q.Get("from"), q.Get("to")
	if fromRaw != "" || toRaw != "" {
		var since, until time.Time
		if fromRaw != "" {
			t, err := time.Parse(time.RFC3339, fromRaw)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "from must be an RFC 3339 timestamp")
				return tokensWindow{}, false
			}
			since = t.UTC()
		}
		if toRaw != "" {
			t, err := time.Parse(time.RFC3339, toRaw)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "to must be an RFC 3339 timestamp")
				return tokensWindow{}, false
			}
			until = t.UTC()
		}
		if fromRaw == "" || toRaw == "" {
			httpx.WriteError(w, http.StatusBadRequest, "from and to must be given together")
			return tokensWindow{}, false
		}
		if !since.Before(until) {
			httpx.WriteError(w, http.StatusBadRequest, "from must be before to")
			return tokensWindow{}, false
		}
		return tokensWindow{since: since, until: until, rangeKey: "custom",
			cacheKey: "f:" + fromRaw + ",t:" + toRaw}, true
	}
	rangeKey := q.Get("range")
	if rangeKey == "" {
		rangeKey = defaultSummaryRange
	}
	dur, ok := tokenRanges[rangeKey]
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, tokenRangesHelp)
		return tokensWindow{}, false
	}
	now := time.Now().UTC()
	return tokensWindow{since: now.Add(-dur), until: now, rangeKey: rangeKey, cacheKey: rangeKey}, true
}

// tokenHorizonDay is the UTC-day floor of the raw-retention horizon: complete
// days before it are answered from token_rollups, days at or after it from
// task_conversations, whose rows still exist.
func (s *Server) tokenHorizonDay(now time.Time) time.Time {
	return now.Add(-s.tokenRawRetention).Truncate(24 * time.Hour)
}

// splitTokenWindow splits [since, until) into its two sources: the rollup day
// range [rollupSince, rollupUntil) (UTC days, end exclusive) and the raw row
// range [rawSince, rawUntil). RollupSince is the window's first day floored to
// midnight — a rollup holds whole days, so a window starting mid-day includes
// that whole day from the rollup; documented day-granularity approximation.
// A part whose start is not before its end is skipped by the callers.
func (s *Server) splitTokenWindow(since, until time.Time) (rollupSince, rollupUntil, rawSince, rawUntil time.Time) {
	horizon := s.tokenHorizonDay(time.Now().UTC())
	rollupSince = since.Truncate(24 * time.Hour)
	rollupUntil = until.Truncate(24 * time.Hour)
	if rollupUntil.After(horizon) {
		rollupUntil = horizon
	}
	rawSince = since
	if rawSince.Before(rollupUntil) {
		rawSince = rollupUntil
	}
	rawUntil = until
	return rollupSince, rollupUntil, rawSince, rawUntil
}

// addTokenUsage folds r into total, ORing the presence flags: a window is
// "reported" when any of its parts reported (the same rule
// aggregateTokensByEvent applies across invocations, issue #75).
func addTokenUsage(total *tasklogs.TokenUsageRow, r tasklogs.TokenUsageRow) {
	total.InputTokens += r.InputTokens
	total.OutputTokens += r.OutputTokens
	total.CacheReadTokens += r.CacheReadTokens
	total.CacheWriteTokens += r.CacheWriteTokens
	total.CostUSD += r.CostUSD
	total.CacheReported = total.CacheReported || r.CacheReported
	total.CostReported = total.CostReported || r.CostReported
}

// tokenUsageWindow sums [since, until): complete days before the raw horizon
// from token_rollups, the rest from task_conversations. This is the records
// path's answer for any window length — the acceptance property of issue
// #417 is that a day's totals are identical after its conversation rows are
// pruned, which holds by construction because the rollup is summed from the
// same rows before they age out.
func (s *Server) tokenUsageWindow(ctx context.Context, since, until time.Time) (tasklogs.TokenUsageRow, error) {
	var total tasklogs.TokenUsageRow
	rollupSince, rollupUntil, rawSince, rawUntil := s.splitTokenWindow(since, until)
	if rollupSince.Before(rollupUntil) {
		r, err := s.taskLogs.TokenUsageRollupSince(ctx, rollupSince, rollupUntil)
		if err != nil {
			return total, fmt.Errorf("failed to query token records: %s", err)
		}
		addTokenUsage(&total, r)
	}
	if rawSince.Before(rawUntil) {
		w, err := s.taskLogs.TokenUsageSince(ctx, rawSince, rawUntil)
		if err != nil {
			return total, fmt.Errorf("failed to query token records: %s", err)
		}
		addTokenUsage(&total, w)
	}
	return total, nil
}

// tokenSubjectUsageWindow merges the rollup and raw halves of [since, until)
// into one list of (agent, repo, event_type, model) groups — the same
// grain TokenUsageBySubject produces — with the presence flags ORed.
func (s *Server) tokenSubjectUsageWindow(ctx context.Context, since, until time.Time) ([]tasklogs.TokenSubjectUsageRow, error) {
	type key struct{ agent, repo, eventType, model string }
	merged := map[key]*tasklogs.TokenSubjectUsageRow{}
	order := make([]key, 0, 16)
	add := func(rows []tasklogs.TokenSubjectUsageRow) {
		for _, r := range rows {
			k := key{r.AgentName, r.Repo, r.EventType, r.Model}
			row, ok := merged[k]
			if !ok {
				row = &tasklogs.TokenSubjectUsageRow{
					AgentName: r.AgentName, Repo: r.Repo,
					EventType: r.EventType, Model: r.Model,
				}
				merged[k] = row
				order = append(order, k)
			}
			row.InputTokens += r.InputTokens
			row.OutputTokens += r.OutputTokens
			row.CacheReadTokens += r.CacheReadTokens
			row.CacheWriteTokens += r.CacheWriteTokens
			row.CostUSD += r.CostUSD
			row.CacheReported = row.CacheReported || r.CacheReported
			row.CostReported = row.CostReported || r.CostReported
		}
	}
	rollupSince, rollupUntil, rawSince, rawUntil := s.splitTokenWindow(since, until)
	if rollupSince.Before(rollupUntil) {
		rows, err := s.taskLogs.TokenUsageBySubjectRollup(ctx, rollupSince, rollupUntil)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		add(rows)
	}
	if rawSince.Before(rawUntil) {
		rows, err := s.taskLogs.TokenUsageBySubject(ctx, rawSince, rawUntil)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		add(rows)
	}
	out := make([]tasklogs.TokenSubjectUsageRow, 0, len(order))
	for _, k := range order {
		out = append(out, *merged[k])
	}
	return out, nil
}

// tokenSubjectSelector is the by-subject endpoint's optional pattern pair
// (issues #417, #418): match= keeps only the rows whose subject matches, and
// group= folds the kept rows into one row per (agent, captured segment).
// Both are string patterns over the opaque subject — the hub learns no
// owner, repository or other forge dimension from them.
type tokenSubjectSelector struct {
	match, group       string
	matchPat, groupPat subjectPattern
}

// parseTokenSubjectSelector reads ?match= and ?group=. An empty value means
// "no filter" / "no grouping"; a malformed pattern is the caller's error.
func parseTokenSubjectSelector(match, group string) (tokenSubjectSelector, error) {
	sel := tokenSubjectSelector{match: match, group: group}
	if match != "" {
		p, err := parseSubjectPattern(match, false)
		if err != nil {
			return sel, fmt.Errorf("invalid match: %w", err)
		}
		sel.matchPat = p
	}
	if group != "" {
		p, err := parseSubjectPattern(group, true)
		if err != nil {
			return sel, fmt.Errorf("invalid group: %w", err)
		}
		sel.groupPat = p
	}
	return sel, nil
}

// cacheKey scopes a cached answer to its selector, so a grouped or filtered
// answer is never served under a per-subject key or another pattern's key.
func (sel tokenSubjectSelector) cacheKey() string {
	return ":m:" + sel.match + ":g:" + sel.group
}

// apply filters and groups by-subject rows. Without group= the rows stay per
// full subject. With it, each group keeps its agent, the summed tokens and
// cost, and the captured segment in Group; the subject dimensions collapse
// to "". Rows the group pattern does not match are left out, exactly as
// match= would leave them out — group=acme/{} answers for acme/ only. The
// presence flags are ORed, so the issue #75 "not reported" semantics survive
// the grouping.
func (sel tokenSubjectSelector) apply(rows []TokenSubjectRow) []TokenSubjectRow {
	if sel.match != "" {
		kept := rows[:0:0]
		for _, row := range rows {
			if _, ok := sel.matchPat.match(row.Repo); ok {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	if sel.group == "" {
		return rows
	}
	type key struct{ agent, value string }
	merged := map[key]*TokenSubjectRow{}
	for i := range rows {
		row := rows[i]
		captured, ok := sel.groupPat.match(row.Repo)
		if !ok {
			continue
		}
		k := key{row.Agent, captured}
		out, ok := merged[k]
		if !ok {
			out = &TokenSubjectRow{
				Agent: row.Agent, AgentName: row.AgentName, AgentID: row.AgentID,
				Group:         captured,
				CacheReported: row.CacheReported, CostReported: row.CostReported,
			}
			merged[k] = out
		}
		out.InputTokens += row.InputTokens
		out.OutputTokens += row.OutputTokens
		out.CacheReadTokens += row.CacheReadTokens
		out.CacheWriteTokens += row.CacheWriteTokens
		out.TotalTokens += row.TotalTokens
		out.CostUSD += row.CostUSD
		out.CacheReported = out.CacheReported || row.CacheReported
		out.CostReported = out.CostReported || row.CostReported
	}
	out := make([]TokenSubjectRow, 0, len(merged))
	for _, row := range merged {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Agent < out[j].Agent
	})
	return out
}

// promStepString renders a step duration as a Prometheus range string.
func promStepString(step time.Duration) string {
	if step >= 24*time.Hour {
		return "1d"
	}
	return fmt.Sprintf("%dm", int64(step/time.Minute))
}

// promSpanString renders an arbitrary window length as a Prometheus range:
// whole seconds, so a custom from/to window is exact whatever its length.
// promStepString is for the fixed sub-day/day steps; rendering a window span
// with it would truncate any span of 24h or more to a single "1d" and silently
// under-report (review of issue #417).
func promSpanString(span time.Duration) string {
	return fmt.Sprintf("%ds", int64(span/time.Second))
}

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
	// Repo is the opaque subject the runner reported. Empty means unknown —
	// rows written before migration 0024 — and readers render it as such,
	// never dropping the row.
	Repo      string `json:"repo"`
	EventType string `json:"eventType"`
	Model     string `json:"model"`
	// Group is the segment a ?group= pattern captured (issue #418). Set only
	// on grouped rows, where Repo, EventType and Model are "".
	Group            string  `json:"group,omitempty"`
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
	Range     string            `json:"range"`
	Rows      []TokenSubjectRow `json:"rows"`
	UpdatedAt time.Time         `json:"updatedAt"`
	Source    string            `json:"source"`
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
// Accepts ?range= (1h|6h|24h|7d|30d|90d) or explicit ?from= / ?to= RFC 3339
// bounds; defaults to 24h when omitted for backward compatibility. Windows
// older than the raw retention are answered from token_rollups (issue #417).
func (s *Server) getTokensSummary(w http.ResponseWriter, r *http.Request) {
	win, ok := s.parseTokensWindow(r.URL.Query(), w)
	if !ok {
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}

	// Keyed by source, as the event summary does: a hub that gains (or loses)
	// a backend cannot serve the other backend's figures under this one's name
	// for the length of the TTL. The window is part of the key: 30d and 7d
	// answers must never collide.
	cacheKey := "tokens-summary:" + source + ":" + win.cacheKey
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	ctx := r.Context()

	// Records path: sum the four components over the window — rollup days
	// plus raw rows, splitTokenWindow decides the boundary. The window is
	// [now-range, now) and the prior one the range before it — the same shape
	// the increase(...)/offset queries give on Prometheus.
	if source == metricsSourcePostgres {
		cur, err := s.tokenUsageWindow(ctx, win.since, win.until)
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, err.Error())
			return
		}
		span := win.until.Sub(win.since)
		prior, err := s.tokenUsageWindow(ctx, win.since.Add(-span), win.since)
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

	// The PromQL range string is the range token; a custom from/to window has
	// none, so its span is rendered as an exact duration instead — the span
	// itself, not a step (a >=24h span must not collapse to "1d").
	promRange := win.rangeKey
	if win.rangeKey == "custom" {
		promRange = promSpanString(win.until.Sub(win.since))
	}
	totals, err := tokenTotalsByType(ctx, s.prom, promRange)
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to query token metrics: "+err.Error())
		return
	}
	// The prior window is compared as a single total, so it needs no breakdown.
	prior, err := singleScalar(ctx, s.prom,
		fmt.Sprintf(`sum(increase(%s[%s] offset %s))`, metricTokensUsed, promRange, promRange))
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
		fmt.Sprintf(`sum(increase(%s[%s]))`, metricCostUsed, promRange))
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

// getTokensTimeseries returns a sparkline of total tokens consumed. Ranges
// within a day step at 30-minute intervals (the tile's historical shape);
// ranges past 24h — and custom windows wider than a day — step at one-day
// intervals, answered from token_rollups for the days the raw retention has
// already pruned (issue #417).
func (s *Server) getTokensTimeseries(w http.ResponseWriter, r *http.Request) {
	win, ok := s.parseTokensWindow(r.URL.Query(), w)
	if !ok {
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}

	cacheKey := "tokens-timeseries-" + source + "-" + win.cacheKey
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	step := timeseriesStep
	if win.until.Sub(win.since) > 24*time.Hour {
		step = 24 * time.Hour
	}

	if source == metricsSourcePostgres {
		byBucket, err := s.tokenBucketTotals(r.Context(), win.since, win.until, step)
		if err != nil {
			httpx.WriteError(w, http.StatusBadGateway, err.Error())
			return
		}
		// Dense output, same contract as the event timeseries: the sparkline
		// places points by index, so a sparse response would stretch a few
		// populated buckets across the whole window. Buckets are aligned to
		// the step on the UTC epoch, matching the store's floor().
		points := make([]TimeseriesPoint, 0)
		for ts := win.since.Truncate(step); ts.Before(win.until); ts = ts.Add(step) {
			points = append(points, TimeseriesPoint{Timestamp: ts, Value: byBucket[ts.Unix()]})
		}
		resp := TokensTimeseries{
			Source: source,
			Range:  win.rangeKey,
			Step:   step.String(),
			Points: points,
		}
		s.observabilityCache.set(cacheKey, resp)
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	// Each point's range is the step itself: 30m within a day, one UTC day
	// beyond (promStepString is correct here — the step, not the window span).
	query := fmt.Sprintf(`sum(increase(%s[%s]))`, metricTokensUsed, promStepString(step))

	result, err := s.prom.QueryRange(r.Context(), query, win.since, win.until, step)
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
		Range:  win.rangeKey,
		Step:   step.String(),
		Points: points,
	}
	s.observabilityCache.set(cacheKey, resp)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// tokenBucketTotals sums the token components into fixed-width buckets of
// step over [since, until), from the rollup for complete days before the raw
// horizon and from task_conversations inside it. Sub-day steps read raw rows
// only — the rollup has no intraday grain, and a sub-day step over a pruned
// window is the caller asking for more detail the hub no longer has.
func (s *Server) tokenBucketTotals(ctx context.Context, since, until time.Time, step time.Duration) (map[int64]float64, error) {
	byBucket := map[int64]float64{}
	if step < 24*time.Hour {
		buckets, err := s.taskLogs.TokenUsageBuckets(ctx, since, until, step)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		for _, b := range buckets {
			byBucket[b.Bucket.Unix()] = float64(b.TotalTokens)
		}
		return byBucket, nil
	}
	rollupSince, rollupUntil, rawSince, rawUntil := s.splitTokenWindow(since, until)
	if rollupSince.Before(rollupUntil) {
		buckets, err := s.taskLogs.TokenUsageRollupDayBuckets(ctx, rollupSince, rollupUntil)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		for _, b := range buckets {
			byBucket[b.Bucket.Truncate(24*time.Hour).Unix()] = float64(b.TotalTokens)
		}
	}
	if rawSince.Before(rawUntil) {
		buckets, err := s.taskLogs.TokenUsageBuckets(ctx, rawSince, rawUntil, 24*time.Hour)
		if err != nil {
			return nil, fmt.Errorf("failed to query token records: %s", err)
		}
		for _, b := range buckets {
			byBucket[b.Bucket.Unix()] = float64(b.TotalTokens)
		}
	}
	return byBucket, nil
}

// getTokensBySubject returns one row per (agent, repo, event_type, model) with
// input/output token totals and the priced cost. Honors the page-level range
// selector via ?range=. Records by default (task_conversations grouped by the
// subject columns migration 0024 landed); the PromQL path answers when the
// counters are pinned or the hub has no database — see tokensBackend.
func (s *Server) getTokensBySubject(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	win, ok := s.parseTokensWindow(q, w)
	if !ok {
		return
	}
	// groupBy=org|repo shipped in v0.5.0 and was replaced by group= (issue
	// #418). Refuse it loudly: silently ignoring it would hand an old caller
	// ungrouped rows it would read as grouped ones.
	if q.Has("groupBy") {
		httpx.WriteError(w, http.StatusBadRequest, "groupBy was removed; use group=<pattern>, e.g. group={}/** for the first subject segment")
		return
	}
	sel, err := parseTokenSubjectSelector(q.Get("match"), q.Get("group"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	source, reason := s.tokensBackend()
	if source == "" {
		httpx.WriteError(w, http.StatusServiceUnavailable, reason)
		return
	}

	// Keyed by source, as the summary and timeseries do: a hub that gains (or
	// loses) a backend within the TTL cannot serve the other backend's figures
	// under this one's name. Window and selector are part of the key too, so a
	// grouped answer can never be served under a per-subject cache key.
	cacheKey := "tokens-by-subject:" + source + ":" + win.cacheKey + sel.cacheKey()
	if cached, ok := s.observabilityCache.get(cacheKey); ok {
		httpx.WriteJSON(w, http.StatusOK, cached)
		return
	}

	ctx := r.Context()

	var rows []TokenSubjectRow
	if source == metricsSourcePostgres {
		rows, err = s.tokensBySubjectFromRecords(ctx, win.since, win.until)
	} else {
		promRange := win.rangeKey
		if win.rangeKey == "custom" {
			promRange = promSpanString(win.until.Sub(win.since))
		}
		rows, err = s.tokensBySubjectFromPrometheus(ctx, promRange)
	}
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	rows = sel.apply(rows)
	s.writeTokensBySubject(w, cacheKey, win.rangeKey, source, rows)
}

// tokensBySubjectFromRecords builds the by-subject rows from the Postgres
// records path: group the conversation rows by the subject the runner reported
// with each turn over [since, until) — rollup days plus raw rows, split by
// tokenSubjectUsageWindow — so the table's total equals the summary tile's
// for the same window whatever its length. Rows with no agent name stay out,
// as on the PromQL path: they would render as a blank row. AgentName comes
// from the store row itself.
func (s *Server) tokensBySubjectFromRecords(ctx context.Context, since, until time.Time) ([]TokenSubjectRow, error) {
	storeRows, err := s.tokenSubjectUsageWindow(ctx, since, until)
	if err != nil {
		return nil, err
	}
	out := make([]TokenSubjectRow, 0, len(storeRows))
	for _, row := range storeRows {
		if row.AgentName == "" {
			continue
		}
		out = append(out, TokenSubjectRow{
			Agent:            row.AgentName,
			AgentName:        row.AgentName,
			AgentID:          row.AgentName,
			Repo:             row.Repo,
			EventType:        row.EventType,
			Model:            row.Model,
			InputTokens:      float64(row.InputTokens),
			OutputTokens:     float64(row.OutputTokens),
			CacheReadTokens:  float64(row.CacheReadTokens),
			CacheWriteTokens: float64(row.CacheWriteTokens),
			TotalTokens:      tokenTotal(float64(row.InputTokens), float64(row.OutputTokens), float64(row.CacheReadTokens), float64(row.CacheWriteTokens)),
			CostUSD:          row.CostUSD,
			CacheReported:    row.CacheReported,
			CostReported:     row.CostReported,
		})
	}
	sortTokenSubjectRows(out)
	return out, nil
}

// tokensBySubjectFromPrometheus builds the by-subject rows from the two
// PromQL counters (tokens and cost). AgentName is resolved through
// agentNameMap here — unlike the records path, which takes it from the store
// row — because the metric only carries the agent ID label. The returned error
// carries the exact user-facing message ("failed to query token metrics: " /
// "failed to query cost metrics: "); the frontend surfaces it.
func (s *Server) tokensBySubjectFromPrometheus(ctx context.Context, rangeKey string) ([]TokenSubjectRow, error) {
	tokensQ := fmt.Sprintf(`sum by (agent, repo, event_type, model, token_type) (increase(%s[%s]))`, metricTokensUsed, rangeKey)
	tokensResult, err := s.prom.Query(ctx, tokensQ)
	if err != nil {
		return nil, fmt.Errorf("failed to query token metrics: %s", err)
	}

	// Cost rides the same subject labels as the token counter, as its own
	// series (no token_type). Presence of the series is the report (issue
	// #75): agents on unpriced models raise no series and their rows read
	// costReported false — "not reported", not a measured $0.
	costQ := fmt.Sprintf(`sum by (agent, repo, event_type, model) (increase(%s[%s]))`, metricCostUsed, rangeKey)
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
			row = &TokenSubjectRow{Agent: key.Agent, Repo: key.Repo, EventType: key.EventType, Model: key.Model}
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
			row = &TokenSubjectRow{Agent: key.Agent, Repo: key.Repo, EventType: key.EventType, Model: key.Model}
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
func (s *Server) writeTokensBySubject(w http.ResponseWriter, cacheKey, rangeKey, source string, rows []TokenSubjectRow) {
	resp := TokensBySubject{
		Range:     rangeKey,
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
