package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func newSkillTools(hub *httptest.Server) *SkillTools {
	st := NewSkillTools(hub.URL)
	st.HTTPClient = hub.Client()
	return st
}

func callSkill(handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) *mcp.CallToolResult {
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	res, _ := handler(context.Background(), req)
	return res
}

func TestListSkillAssignments(t *testing.T) {
	hub, rec := stubHub(t, http.StatusOK, `{"items":[{"agentName":"reviewer","agentId":"reviewer"}]}`)
	st := newSkillTools(hub)
	result := callSkill(st.ListSkillAssignments, map[string]any{"id": "go-style"})
	text := groupText(t, result)
	if rec.method != http.MethodGet || rec.path != "/api/v1/skills/go-style/assignments" {
		t.Errorf("unexpected request %s %s", rec.method, rec.path)
	}
	var out struct {
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
		Returned  int              `json:"returned"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil || len(out.Items) != 1 || out.Truncated || out.Returned != 1 {
		t.Errorf("unexpected result %s", text)
	}
	groupErrorText(t, callSkill(st.ListSkillAssignments, map[string]any{}))
}

func TestAssignSkillToAgent_PUTs(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	st := newSkillTools(hub)
	text := groupText(t, callSkill(st.AssignSkillToAgent, map[string]any{"id": "go-style", "agent": "reviewer"}))
	if rec.method != http.MethodPut || rec.path != "/api/v1/skills/go-style/assignments/reviewer" {
		t.Errorf("unexpected request %s %s", rec.method, rec.path)
	}
	if !strings.Contains(text, "assigned") {
		t.Errorf("unexpected result %q", text)
	}
}

func TestRemoveSkillFromAgent_DELETEs(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	st := newSkillTools(hub)
	groupText(t, callSkill(st.RemoveSkillFromAgent, map[string]any{"id": "go-style", "agent": "reviewer"}))
	if rec.method != http.MethodDelete || rec.path != "/api/v1/skills/go-style/assignments/reviewer" {
		t.Errorf("unexpected request %s %s", rec.method, rec.path)
	}
}

func TestSkillAssignment_RequiresBothArgs(t *testing.T) {
	hub, _ := stubHub(t, http.StatusNoContent, ``)
	st := newSkillTools(hub)
	for _, h := range []func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error){st.AssignSkillToAgent, st.RemoveSkillFromAgent} {
		groupErrorText(t, callSkill(h, map[string]any{"id": "go-style"}))
		groupErrorText(t, callSkill(h, map[string]any{"agent": "reviewer"}))
	}
}

func TestAssignSkillToAgent_PassesForbiddenThrough(t *testing.T) {
	hub, _ := stubHub(t, http.StatusForbidden, `{"error":"agents:write required"}`)
	st := newSkillTools(hub)
	msg := groupErrorText(t, callSkill(st.AssignSkillToAgent, map[string]any{"id": "go-style", "agent": "reviewer"}))
	if !strings.Contains(msg, "403") || !strings.Contains(msg, "agents:write") {
		t.Errorf("expected the hub's 403 passed through; got %q", msg)
	}
}
