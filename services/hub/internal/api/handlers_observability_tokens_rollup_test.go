package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/prometheus"
)

// --- window resolution ---------------------------------------------------------

func TestResolveTokenWindow_Range(t *testing.T) {
	q := url.Values{"range": []string{"30d"}}
	win, err := resolveTokenWindow(q)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if win.RangeKey != "30d" {
		t.Errorf("expected RangeKey 30d, got %q", win.RangeKey)
	}
	if d := win.End.Sub(win.Start); d != 30*24*time.Hour {
		t.Errorf("expected a 30d window, got %v", d)
	}
}

func TestResolveTokenWindow_DefaultIs24h(t *testing.T) {
	win, err := resolveTokenWindow(url.Values{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d := win.End.Sub(win.Start); d != 24*time.Hour {
		t.Errorf("expected the 24h default, got %v", d)
	}
}

func TestResolveTokenWindow_FromTo(t *testing.T) {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	q := url.Values{
		"from": []string{from.Format(time.RFC3339)},
		"to":   []string{to.Format(time.RFC3339)},
	}
	win, err := resolveTokenWindow(q)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !win.Start.Equal(from) || !win.End.Equal(to) {
		t.Errorf("window = [%v, %v), want [%v, %v)", win.Start, win.End, from, to)
	}
	if win.RangeKey != "" {
		t.Errorf("from/to must not carry a RangeKey, got %q", win.RangeKey)
	}
}

func TestResolveTokenWindow_RejectsBadInput(t *testing.T) {
	cases := []url.Values{
		{"range": []string{"14d"}},
		{"to": []string{"2026-12-01T00:00:00Z"}}, // to without from
		{"from": []string{"not-a-date"}},
		{"from": []string{"2026-12-01T00:00:00Z"}, "to": []string{"yesterday-ish"}},
		{"from": []string{"2026-12-02T00:00:00Z"}, "to": []string{"2026-12-01T00:00:00Z"}},
		{"from": []string{"2026-12-01T00:00:00Z"}, "to": []string{"2026-12-01T00:00:00Z"}},
	}
	for _, q := range cases {
		if _, err := resolveTokenWindow(q); err == nil {
			t.Errorf("expected an error for %v", q)
		}
	}
}

func TestTokenRollupSplit(t *testing.T) {
	today := utcDay(time.Now().UTC())

	// A window entirely inside today: nothing comes from the rollup.
	start := today.Add(3 * time.Hour)
	end := today.Add(5 * time.Hour)
	rollupFrom, split, rawFrom := tokenRollupSplit(start, end)
	if rollupFrom.Before(split) {
		t.Errorf("today-only window must not read the rollup: rollupFrom=%v split=%v", rollupFrom, split)
	}
	if !rawFrom.Equal(start) {
		t.Errorf("raw part must start at the window start, got %v", rawFrom)
	}

	// A window reaching back days: complete days before today come from the
	// rollup, from today's midnight on from the raw table.
	start = today.AddDate(0, 0, -30).Add(6 * time.Hour)
	rollupFrom, split, rawFrom = tokenRollupSplit(start, time.Now().UTC())
	if !rollupFrom.Equal(utcDay(start)) {
		t.Errorf("rollup must start at the window's UTC day, got %v", rollupFrom)
	}
	if !split.Equal(today) {
		t.Errorf("split must be today's midnight, got %v", split)
	}
	if !rawFrom.Equal(today) {
		t.Errorf("raw part must start at the split, got %v", rawFrom)
	}

	// A fully historical window (end before today): the split is end's day,
	// so the rollup covers every complete day and the raw tail is the
	// (possibly pruned) partial end day.
	end = today.AddDate(0, 0, -10).Add(4 * time.Hour)
	start = today.AddDate(0, 0, -40)
	rollupFrom, split, rawFrom = tokenRollupSplit(start, end)
	if !split.Equal(utcDay(end)) {
		t.Errorf("historical split must be end's UTC day, got %v", split)
	}
	if !rawFrom.Equal(split) {
		t.Errorf("raw tail must start at the split, got %v", rawFrom)
	}
}

// --- groupBy collapse ----------------------------------------------------------

func TestCollapseTokenSubjectRows(t *testing.T) {
	rows := []TokenSubjectRow{
		{Agent: "a1", Org: "acme", Repo: "acme/web", EventType: "pr", Model: "m", InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CostUSD: 0.5, CostReported: true},
		{Agent: "a2", Org: "acme", Repo: "acme/api", EventType: "issue", Model: "m", InputTokens: 50, OutputTokens: 5, TotalTokens: 55, CacheReported: true},
		{Agent: "a3", Org: "other", Repo: "x/y", EventType: "pr", Model: "m", InputTokens: 7, OutputTokens: 3, TotalTokens: 10},
	}

	byOrg := collapseTokenSubjectRows(rows, "org")
	if len(byOrg) != 2 {
		t.Fatalf("expected 2 org buckets, got %d: %+v", len(byOrg), byOrg)
	}
	byKey := map[string]TokenSubjectRow{}
	for _, r := range byOrg {
		byKey[r.Org] = r
	}
	acme := byKey["acme"]
	if acme.InputTokens != 150 || acme.OutputTokens != 15 || acme.TotalTokens != 165 {
		t.Errorf("acme bucket wrong: %+v", acme)
	}
	if acme.CostUSD != 0.5 || !acme.CostReported || !acme.CacheReported {
		t.Errorf("acme bucket presence/cost wrong: %+v", acme)
	}
	if acme.Agent != "" || acme.Repo != "" || acme.EventType != "" || acme.Model != "" {
		t.Errorf("collapsed rows must clear the non-grouped dimensions: %+v", acme)
	}
	if other := byKey["other"]; other.CostReported || other.CacheReported {
		t.Errorf("other bucket must stay unreported: %+v", other)
	}

	byRepo := collapseTokenSubjectRows(rows, "repo")
	if len(byRepo) != 3 {
		t.Fatalf("expected 3 repo buckets, got %d: %+v", len(byRepo), byRepo)
	}
}

// --- endpoint validation on the Prometheus path ---------------------------------

func TestTokensSummary_RejectsBadWindowParams(t *testing.T) {
	srv := fakePromServer(t, func(string, url.Values) interface{} { return vectorResponse(nil) })
	defer srv.Close()
	s := newServerWithTokensProm(t, prometheus.NewClient(srv.URL, nil))

	for _, qs := range []string{
		"?range=14d",
		"?to=2026-12-01T00:00:00Z",
		"?from=garbage",
		"?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/metrics/tokens/summary"+qs, nil)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d: %s", qs, rec.Code, rec.Body.String())
		}
	}
}

func TestTokensBySubject_RejectsBadGroupBy(t *testing.T) {
	srv := fakePromServer(t, func(string, url.Values) interface{} { return vectorResponse(nil) })
	defer srv.Close()
	s := newServerWithTokensProm(t, prometheus.NewClient(srv.URL, nil))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/metrics/tokens/by-subject?groupBy=namespace", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTokensBySubject_GroupByOrgOnPromPath(t *testing.T) {
	srv := fakePromServer(t, func(_ string, params url.Values) interface{} {
		q := params.Get("query")
		switch {
		case q != "" && containsTokens(q):
			return vectorResponse([]vectorSample{
				{Labels: map[string]string{"agent": "a1", "org": "acme", "repo": "acme/web", "event_type": "pr", "model": "m", "token_type": "input"}, Value: "100"},
				{Labels: map[string]string{"agent": "a2", "org": "acme", "repo": "acme/api", "event_type": "issue", "model": "m", "token_type": "input"}, Value: "50"},
				{Labels: map[string]string{"agent": "a3", "org": "other", "repo": "x/y", "event_type": "pr", "model": "m", "token_type": "input"}, Value: "10"},
			})
		default:
			return vectorResponse(nil)
		}
	})
	defer srv.Close()
	s := newServerWithTokensProm(t, prometheus.NewClient(srv.URL, nil))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/metrics/tokens/by-subject?range=24h&groupBy=org", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body TokensBySubject
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.GroupBy != "org" {
		t.Errorf("expected groupBy echo, got %q", body.GroupBy)
	}
	totals := map[string]float64{}
	for _, row := range body.Rows {
		totals[row.Org] = row.TotalTokens
	}
	if totals["acme"] != 150 || totals["other"] != 10 || len(body.Rows) != 2 {
		t.Errorf("unexpected org buckets: %+v", body.Rows)
	}
}

// containsTokens distinguishes the token counter query from the cost one in
// the fake server dispatch.
func containsTokens(q string) bool {
	return strings.Contains(q, metricTokensUsed)
}
