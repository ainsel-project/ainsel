package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type egressCall struct {
	method, path string
	body         map[string][]string
}

func newEgressStub(t *testing.T) (*EgressTools, *[]egressCall) {
	t.Helper()
	var calls []egressCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := egressCall{method: r.Method, path: r.URL.Path}
		if r.Method == http.MethodPut {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &c.body)
		}
		calls = append(calls, c)
		_, _ = io.WriteString(w, `{"effective":{"allowAll":false,"domains":["pypi.org"]}}`)
	}))
	t.Cleanup(srv.Close)
	return &EgressTools{HubURL: srv.URL, HTTPClient: srv.Client()}, &calls
}

func TestEgressToolsHitTheirRoutes(t *testing.T) {
	e, calls := newEgressStub(t)
	userToolText(t, e.GetPlatformEgress, map[string]any{})
	userToolText(t, e.GetGroupEgress, map[string]any{"id": "g-1"})
	text := userToolText(t, e.GetAgentEgress, map[string]any{"name": "a-1"})
	userToolText(t, e.UpdateAgentEgress, map[string]any{"name": "a-1", "domains": []any{"pypi.org"}})
	userToolText(t, e.UpdateGroupEgress, map[string]any{"id": "g-1", "presets": []any{"github"}})
	userToolText(t, e.UpdatePlatformEgress, map[string]any{"domains": []any{}, "presets": []any{}})

	want := []egressCall{
		{method: "GET", path: "/api/v1/egress/platform"},
		{method: "GET", path: "/api/v1/groups/g-1/egress"},
		{method: "GET", path: "/api/v1/agents/a-1/egress"},
		{method: "PUT", path: "/api/v1/agents/a-1/egress", body: map[string][]string{"domains": {"pypi.org"}}},
		{method: "PUT", path: "/api/v1/groups/g-1/egress", body: map[string][]string{"presets": {"github"}}},
		// Clearing takes both lists, sent empty.
		{method: "PUT", path: "/api/v1/egress/platform", body: map[string][]string{"domains": {}, "presets": {}}},
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %+v\nwant  %+v", *calls, want)
	}
	if !strings.Contains(text, "pypi.org") {
		t.Errorf("answer not passed through: %s", text)
	}
}

func TestEgressToolsRequireTheirTarget(t *testing.T) {
	e, calls := newEgressStub(t)
	for _, h := range []func() string{
		func() string { return userToolError(t, e.GetAgentEgress, map[string]any{}) },
		func() string { return userToolError(t, e.UpdateGroupEgress, map[string]any{}) },
	} {
		if msg := h(); !strings.Contains(msg, "required") {
			t.Errorf("error = %q", msg)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("called the hub without a target: %+v", *calls)
	}
}

// An empty list allows everything, so a malformed or missing argument must not
// turn into one.
func TestEgressToolsNeverClearByAccident(t *testing.T) {
	e, calls := newEgressStub(t)
	for _, args := range []map[string]any{
		{},
		{"domains": "pypi.org"},
		{"domains": "pypi.org", "presets": []any{}},
		{"domains": []any{"pypi.org", 7.0}},
		{"domains": nil, "presets": nil},
		{"domains": []any{}},
		{"presets": []any{}},
		{"domain": []any{"pypi.org"}},
	} {
		if msg := userToolError(t, e.UpdatePlatformEgress, args); !strings.Contains(msg, "nothing was changed") {
			t.Errorf("%v: error = %q", args, msg)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("called the hub with a bad list: %+v", *calls)
	}
}
