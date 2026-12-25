package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// pagedInvocationHub mirrors the hub's limit-then-page behavior while
// recording the queries sent by the MCP tools.
type pagedInvocationHub struct {
	server  *httptest.Server
	queries []url.Values
}

func newPagedInvocationHub(t *testing.T, total int) *pagedInvocationHub {
	t.Helper()
	h := &pagedInvocationHub{}
	invs := make([]hubInvocation, total)
	for idx := range invs {
		invs[idx] = hubInvocation{
			ID:        fmt.Sprintf("inv-%04d", idx),
			AgentName: "tester",
			Status:    "success",
		}
	}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/invocations" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		q := r.URL.Query()
		h.queries = append(h.queries, q)

		page := 1
		if v := q.Get("page"); v != "" {
			page, _ = strconv.Atoi(v)
		}
		if page < 1 {
			page = 1
		}
		pageSize := 50
		if v := q.Get("pageSize"); v != "" {
			pageSize, _ = strconv.Atoi(v)
		}
		if pageSize > 200 {
			pageSize = 200
		}

		available := total
		if v := q.Get("limit"); v != "" {
			limit, _ := strconv.Atoi(v)
			if limit > 0 && limit < available {
				available = limit
				if available > 500 {
					available = 500
				}
			}
		}
		lo := (page - 1) * pageSize
		if lo > available {
			lo = available
		}
		hi := lo + pageSize
		if hi > available {
			hi = available
		}
		items := invs[lo:hi]
		if items == nil {
			items = []hubInvocation{}
		}
		totalPages := 0
		if available > 0 {
			totalPages = (available + pageSize - 1) / pageSize
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"invocations": items,
			"total":       total,
			"capacity":    1000,
			"page":        page,
			"pageSize":    pageSize,
			"totalPages":  totalPages,
		}); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	t.Cleanup(h.server.Close)
	return h
}

func TestSummarizeAgentActivityReadsEveryPage(t *testing.T) {
	hub := newPagedInvocationHub(t, 450)

	text, out := callSummarize(t, hub.server.URL)
	if len(out.Agents) != 1 || out.Agents[0].Invocations["total"] != 450 {
		t.Fatalf("activity total = %+v, want 450 (%s)", out.Agents, text)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if _, ok := fields["invocationsCapped"]; ok {
		t.Errorf("450 invocations must not be marked capped: %s", text)
	}
	if len(hub.queries) != 3 {
		t.Fatalf("request count = %d, want 3 pages", len(hub.queries))
	}
	for idx, q := range hub.queries {
		if q.Get("pageSize") != "200" || q.Get("page") != strconv.Itoa(idx+1) {
			t.Errorf("page %d query = %v, want page=%d&pageSize=200", idx+1, q, idx+1)
		}
		if q.Has("limit") {
			t.Errorf("paging request must not send limit: %v", q)
		}
	}
}

func TestSummarizeAgentActivityMarksCapWhenTotalExceedsIt(t *testing.T) {
	hub := newPagedInvocationHub(t, 1500)

	text, out := callSummarize(t, hub.server.URL)
	if len(out.Agents) != 1 || out.Agents[0].Invocations["total"] != activityInvocationCap {
		t.Fatalf("activity total = %+v, want %d (%s)", out.Agents, activityInvocationCap, text)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if capped, _ := fields["invocationsCapped"].(bool); !capped {
		t.Errorf("invocationsCapped = false, want true (%s)", text)
	}
	if len(hub.queries) != 5 {
		t.Errorf("request count = %d, want 5 pages", len(hub.queries))
	}
}

func TestListInvocationsHonoursLimitAcrossPages(t *testing.T) {
	hub := newPagedInvocationHub(t, 450)
	it := &InvocationTools{HubURL: hub.server.URL, HTTPClient: hub.server.Client()}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"limit": float64(300)}

	result, err := it.ListInvocations(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %s", result.Content[0].(mcp.TextContent).Text)
	}
	var out struct {
		Invocations []map[string]any `json:"invocations"`
		Total       int              `json:"total"`
		Capacity    int              `json:"capacity"`
		Truncated   bool             `json:"truncated"`
		Hint        string           `json:"hint"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(out.Invocations) != 300 {
		t.Errorf("returned %d invocations, want 300", len(out.Invocations))
	}
	if out.Total != 450 || out.Capacity != 1000 || !out.Truncated || out.Hint == "" {
		t.Errorf("response metadata = %+v, want total=450 capacity=1000 truncated with hint", out)
	}
	if len(hub.queries) != 2 {
		t.Fatalf("request count = %d, want 2 pages", len(hub.queries))
	}
	for idx, q := range hub.queries {
		if q.Get("pageSize") != "200" || q.Get("page") != strconv.Itoa(idx+1) {
			t.Errorf("page %d query = %v, want page=%d&pageSize=200", idx+1, q, idx+1)
		}
		if q.Has("limit") {
			t.Errorf("paging request must not send limit: %v", q)
		}
	}
}

func TestListInvocationsDefaultLimit(t *testing.T) {
	hub := newPagedInvocationHub(t, 450)
	it := &InvocationTools{HubURL: hub.server.URL, HTTPClient: hub.server.Client()}

	result, err := it.ListInvocations(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %s", result.Content[0].(mcp.TextContent).Text)
	}
	var out struct {
		Invocations []map[string]any `json:"invocations"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(out.Invocations) != 50 {
		t.Errorf("returned %d invocations, want 50", len(out.Invocations))
	}
	if len(hub.queries) != 1 {
		t.Fatalf("request count = %d, want 1", len(hub.queries))
	}
	q := hub.queries[0]
	if q.Get("pageSize") != "50" || q.Get("page") != "1" || q.Has("limit") {
		t.Errorf("default query = %v, want page=1&pageSize=50 without limit", q)
	}
}
