package tools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newGroupTools(hub *httptest.Server) *GroupTools {
	gt := NewGroupTools(hub.URL)
	gt.HTTPClient = hub.Client()
	return gt
}

func TestUpdateGroup_BothFieldsSkipsRead(t *testing.T) {
	hub, seen := stubHubMethods(t, map[string]stubReply{
		http.MethodPatch: {status: http.StatusOK, body: `{"id":"grp-1","name":"apps","description":""}`},
	})
	gt := newGroupTools(hub)
	result, err := callGroup(t, gt.UpdateGroup, map[string]any{"id": "grp-1", "name": "apps", "description": ""})
	if err != nil {
		t.Fatal(err)
	}
	groupText(t, result)
	if seen[http.MethodGet] != nil {
		t.Errorf("both fields given: expected no read, got GET %s", seen[http.MethodGet].path)
	}
	patch := seen[http.MethodPatch]
	if patch == nil || patch.path != "/api/v1/groups/grp-1" {
		t.Fatalf("expected PATCH /api/v1/groups/grp-1; got %+v", patch)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(patch.body), &body)
	if body["name"] != "apps" || body["description"] != "" {
		t.Errorf("description=\"\" must be sent to clear it; body %s", patch.body)
	}
}

func TestUpdateGroup_AbsentFieldKeepsStoredValue(t *testing.T) {
	hub, seen := stubHubMethods(t, map[string]stubReply{
		http.MethodGet:   {status: http.StatusOK, body: `{"group":{"id":"grp-1","name":"platform","description":"shared resources"},"members":[]}`},
		http.MethodPatch: {status: http.StatusOK, body: `{"id":"grp-1","name":"platform","description":"new text"}`},
	})
	gt := newGroupTools(hub)
	result, err := callGroup(t, gt.UpdateGroup, map[string]any{"id": "grp-1", "description": "new text"})
	if err != nil {
		t.Fatal(err)
	}
	groupText(t, result)
	var body map[string]any
	_ = json.Unmarshal([]byte(seen[http.MethodPatch].body), &body)
	if body["name"] != "platform" || body["description"] != "new text" {
		t.Errorf("absent name must be resent from the stored row; body %s", seen[http.MethodPatch].body)
	}
}

func TestUpdateGroup_RefusesNoFieldsAndEmptyName(t *testing.T) {
	hub, _ := stubHub(t, http.StatusOK, `{}`)
	gt := newGroupTools(hub)
	for _, args := range []map[string]any{{"id": "grp-1"}, {"id": "grp-1", "name": ""}, {"name": "x"}} {
		result, _ := callGroup(t, gt.UpdateGroup, args)
		groupErrorText(t, result)
	}
}

func TestUpdateGroup_PassesForbiddenThrough(t *testing.T) {
	hub, _ := stubHub(t, http.StatusForbidden, `{"error":"group owner required"}`)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.UpdateGroup, map[string]any{"id": "grp-1", "name": "a", "description": "b"})
	if msg := groupErrorText(t, result); !strings.Contains(msg, "403") || !strings.Contains(msg, "group owner required") {
		t.Errorf("expected the hub's 403 passed through; got %q", msg)
	}
}

func TestDeleteGroup(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.DeleteGroup, map[string]any{"id": "grp-1"})
	if text := groupText(t, result); !strings.Contains(text, "grp-1 deleted") {
		t.Errorf("unexpected result %q", text)
	}
	if rec.method != http.MethodDelete || rec.path != "/api/v1/groups/grp-1" {
		t.Errorf("expected DELETE /api/v1/groups/grp-1; got %s %s", rec.method, rec.path)
	}
	result, _ = callGroup(t, gt.DeleteGroup, map[string]any{})
	groupErrorText(t, result)
}

func TestAddGroupMembers_SendsHubShape(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.AddGroupMembers, map[string]any{
		"id": "grp-1", "user_ids": []any{"u-1", "u-2"}, "role": "writer",
	})
	if text := groupText(t, result); !strings.Contains(text, "added 2 user(s)") || !strings.Contains(text, "writer") {
		t.Errorf("unexpected result %q", text)
	}
	if rec.method != http.MethodPost || rec.path != "/api/v1/groups/grp-1/members" {
		t.Errorf("expected POST /api/v1/groups/grp-1/members; got %s %s", rec.method, rec.path)
	}
	var body struct {
		UserIDs []string `json:"userIds"`
		Role    string   `json:"role"`
	}
	if err := json.Unmarshal([]byte(rec.body), &body); err != nil || len(body.UserIDs) != 2 || body.Role != "writer" {
		t.Errorf("expected {userIds:[u-1,u-2], role:writer}; got %s", rec.body)
	}
}

func TestAddGroupMembers_AbsentRoleIsOmitted(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.AddGroupMembers, map[string]any{"id": "grp-1", "user_ids": []any{"u-1"}})
	if text := groupText(t, result); !strings.Contains(text, "as reader") {
		t.Errorf("expected the hub default reported; got %q", text)
	}
	if strings.Contains(rec.body, "role") {
		t.Errorf("absent role must be omitted so the hub default applies; body %s", rec.body)
	}
}

func TestAddGroupMembers_RequiresUsers(t *testing.T) {
	hub, _ := stubHub(t, http.StatusNoContent, ``)
	gt := newGroupTools(hub)
	for _, args := range []map[string]any{
		{"id": "grp-1"}, {"id": "grp-1", "user_ids": []any{}}, {"id": "grp-1", "user_ids": "u-1"}, {"user_ids": []any{"u-1"}},
	} {
		result, _ := callGroup(t, gt.AddGroupMembers, args)
		groupErrorText(t, result)
	}
}

func TestAddGroupMembers_PassesForbiddenThrough(t *testing.T) {
	hub, _ := stubHub(t, http.StatusForbidden, `{"error":"group owner required"}`)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.AddGroupMembers, map[string]any{"id": "grp-1", "user_ids": []any{"u-1"}})
	if msg := groupErrorText(t, result); !strings.Contains(msg, "403") {
		t.Errorf("expected 403 passed through; got %q", msg)
	}
}

func TestRemoveGroupMember_DeletesMember(t *testing.T) {
	hub, rec := stubHub(t, http.StatusNoContent, ``)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.RemoveGroupMember, map[string]any{"id": "grp-1", "user_id": "auth0|abc/def"})
	groupText(t, result)
	if rec.method != http.MethodDelete || rec.path != "/api/v1/groups/grp-1/members/auth0|abc/def" {
		t.Errorf("unexpected request %s %s", rec.method, rec.path)
	}
	result, _ = callGroup(t, gt.RemoveGroupMember, map[string]any{"id": "grp-1"})
	groupErrorText(t, result)
}

func TestRemoveGroupMember_PassesNotFoundThrough(t *testing.T) {
	hub, _ := stubHub(t, http.StatusNotFound, `{"error":"member not found"}`)
	gt := newGroupTools(hub)
	result, _ := callGroup(t, gt.RemoveGroupMember, map[string]any{"id": "grp-1", "user_id": "u-9"})
	if msg := groupErrorText(t, result); !strings.Contains(msg, "404") {
		t.Errorf("expected 404 passed through; got %q", msg)
	}
}

func TestGetGroupResources_ForwardsIncludePublicAndCaps(t *testing.T) {
	var gotPath, gotQuery string
	items := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		items = append(items, `{"resourceType":"agent","resourceName":"a","groupId":"grp-1","visibility":"private"}`)
	}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.EscapedPath(), r.URL.RawQuery
		_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
	}))
	t.Cleanup(hub.Close)
	gt := newGroupTools(hub)

	result, _ := callGroup(t, gt.GetGroupResources, map[string]any{"id": "grp-1", "include_public": true})
	if gotPath != "/api/v1/groups/grp-1/resources" || gotQuery != "includePublic=true" {
		t.Errorf("unexpected request %s?%s", gotPath, gotQuery)
	}
	var out struct {
		Items     []any `json:"items"`
		Truncated bool  `json:"truncated"`
		Total     int   `json:"total"`
	}
	_ = json.Unmarshal([]byte(groupText(t, result)), &out)
	if len(out.Items) != 50 || !out.Truncated || out.Total != 60 {
		t.Errorf("expected default cap 50 of 60 with truncated; got %d items truncated=%v total=%d", len(out.Items), out.Truncated, out.Total)
	}

	_, _ = callGroup(t, gt.GetGroupResources, map[string]any{"id": "grp-1"})
	if gotQuery != "" {
		t.Errorf("absent include_public must not be sent; query %q", gotQuery)
	}
}
