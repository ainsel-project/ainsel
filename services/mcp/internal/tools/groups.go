package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// GroupTools wraps the hub's /api/v1/groups endpoints. A group is the
// access-control container resources belong to, and its id is what the
// groupId argument of create_agent, create_trigger and friends expects — so a
// session standing resources up from scratch needs these tools, not just the
// reads.
//
// Reads, create (issue #326, PR-4), and the owner-only writes — update,
// delete, membership — plus the group's resource view (issue #359), so a
// session that creates a resource can also place it and grant access to it
// without leaving MCP. As with every hub-backed tool there is no MCP-side
// permission check — the forwarded bearer token and the hub's own
// authorization (owner checks included) decide what the caller may do.
type GroupTools struct {
	HubURL     string
	HTTPClient *http.Client
}

// NewGroupTools returns GroupTools pointed at hubURL, with a 10 s request
// timeout.
func NewGroupTools(hubURL string) *GroupTools {
	return &GroupTools{
		HubURL:     hubURL,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func (t *GroupTools) ListGroupsTool() mcp.Tool {
	return mcp.NewTool("list_groups",
		mcp.WithDescription("List the groups on the hub. A group is the access-control container agents, triggers, connectors and other resources belong to; its id is the value groupId arguments expect. Hubs running with access control disabled report no groups. Default limit: 50."),
		mcp.WithNumber("limit", mcp.Description("Maximum number of groups to return (default: 50)")),
	)
}

func (t *GroupTools) ListGroups(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	limit := defaultArgInt(args, "limit", 50)
	// The hub lists groups as a bare array and understands no pagination
	// parameters, so the cap is applied here rather than forwarded.
	body, err := hubGet(ctx, t.HTTPClient, t.HubURL, "/api/v1/groups")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list groups: %v", err)), nil
	}
	body = capBareArray(body, limit, "more groups available — pass limit=N to fetch more")
	return mcp.NewToolResultText(string(body)), nil
}

func (t *GroupTools) GetGroupTool() mcp.Tool {
	return mcp.NewTool("get_group",
		mcp.WithDescription("One group by id, together with its members and roles, as {\"group\": {...}, \"members\": [{\"user\": ..., \"role\": ...}]}. Any authenticated caller may read a group; only an owner may change it."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id (as returned by list_groups or create_group)")),
	)
}

func (t *GroupTools) GetGroup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	if id == "" {
		return mcp.NewToolResultError("id is required"), nil
	}
	body, err := hubGet(ctx, t.HTTPClient, t.HubURL, "/api/v1/groups/"+id)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get group %s: %v", id, err)), nil
	}
	return mcp.NewToolResultText(string(body)), nil
}

func (t *GroupTools) CreateGroupTool() mcp.Tool {
	return mcp.NewTool("create_group",
		mcp.WithDescription("Create a group. The calling user becomes its owner. The response carries the new group, whose id is what groupId arguments on create_agent, create_trigger and friends expect. Names are unique — the hub rejects a duplicate. Hubs with access control disabled refuse the request. Change it with update_group, fill it with add_group_members."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Unique group name")),
		mcp.WithString("description", mcp.Description("Optional description of what belongs in the group")),
	)
}

func (t *GroupTools) CreateGroup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	name, _ := args["name"].(string)
	if name == "" {
		return mcp.NewToolResultError("name is required"), nil
	}
	// Presence-based, not zero-value based: an absent description is omitted
	// (the hub stores ""), a present one — including "" — is sent.
	payload := map[string]any{"name": name}
	if desc, ok := args["description"].(string); ok {
		payload["description"] = desc
	}
	bodyData, err := json.Marshal(payload)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to encode request: %v", err)), nil
	}
	respBody, err := hubPost(ctx, t.HTTPClient, t.HubURL, "/api/v1/groups", bytes.NewReader(bodyData))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to create group: %v", err)), nil
	}
	return mcp.NewToolResultText(string(respBody)), nil
}

// groupPath is the hub path for one group, with the id escaped.
func groupPath(id string) string {
	return "/api/v1/groups/" + url.PathEscape(id)
}

func (t *GroupTools) UpdateGroupTool() mcp.Tool {
	return mcp.NewTool("update_group",
		mcp.WithDescription("Rename a group or change its description. Owner only — the hub answers 403 to anyone else. Omitted arguments are unchanged: the hub's update replaces both fields, so the tool reads the group first and resends what you did not pass. Pass description=\"\" to clear it. The group id never changes."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id (as returned by list_groups)")),
		mcp.WithString("name", mcp.Description("New unique group name")),
		mcp.WithString("description", mcp.Description("New description; \"\" clears it")),
	)
}

func (t *GroupTools) UpdateGroup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	if id == "" {
		return mcp.NewToolResultError("id is required"), nil
	}
	name, hasName := args["name"].(string)
	desc, hasDesc := args["description"].(string)
	if !hasName && !hasDesc {
		return mcp.NewToolResultError("pass name, description or both"), nil
	}
	if hasName && name == "" {
		return mcp.NewToolResultError("name cannot be empty"), nil
	}
	// PATCH /api/v1/groups/{id} writes both columns from the body, so an absent
	// field would be stored as "". Read the current row and fill the gaps.
	if !hasName || !hasDesc {
		body, err := hubGet(ctx, t.HTTPClient, t.HubURL, groupPath(id))
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to read group %s: %v", id, err)), nil
		}
		var current struct {
			Group struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"group"`
		}
		if err := json.Unmarshal(body, &current); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to read group %s: unexpected response", id)), nil
		}
		if !hasName {
			name = current.Group.Name
		}
		if !hasDesc {
			desc = current.Group.Description
		}
	}
	bodyData, err := json.Marshal(map[string]any{"name": name, "description": desc})
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to encode request: %v", err)), nil
	}
	respBody, err := hubPatch(ctx, t.HTTPClient, t.HubURL, groupPath(id), bytes.NewReader(bodyData))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to update group %s: %v", id, err)), nil
	}
	return mcp.NewToolResultText(string(respBody)), nil
}

func (t *GroupTools) DeleteGroupTool() mcp.Tool {
	return mcp.NewTool("delete_group",
		mcp.WithDescription("Delete a group by exact id. Owner only. Final: the group, its memberships and every resource's mapping to it are removed. The resources themselves (agents, triggers, connectors, …) are not deleted, but they no longer belong to this group, so members lose the access it gave them."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Exact group id")),
	)
}

func (t *GroupTools) DeleteGroup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	if id == "" {
		return mcp.NewToolResultError("id is required"), nil
	}
	if _, err := hubDelete(ctx, t.HTTPClient, t.HubURL, groupPath(id)); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to delete group %s: %v", id, err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("group %s deleted", id)), nil
}

func (t *GroupTools) AddGroupMembersTool() mcp.Tool {
	return mcp.NewTool("add_group_members",
		mcp.WithDescription("Add users to a group with one role. Owner only. Roles: reader (default), writer, owner. Adding a user who is already a member sets their role. Users are added one at a time, so a failure part-way leaves the earlier ones added — read the group with get_group to see where it stopped."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id")),
		mcp.WithArray("user_ids", mcp.Required(), mcp.WithStringItems(), mcp.Description("User ids (OIDC sub, as list_users returns them)")),
		mcp.WithString("role", mcp.Enum("reader", "writer", "owner"), mcp.Description("Role for every user in this call (default: reader)")),
	)
}

func (t *GroupTools) AddGroupMembers(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	if id == "" {
		return mcp.NewToolResultError("id is required"), nil
	}
	userIDs, ok := stringSliceArg(args, "user_ids")
	if !ok || len(userIDs) == 0 {
		return mcp.NewToolResultError("user_ids must be a non-empty array of user ids"), nil
	}
	payload := map[string]any{"userIds": userIDs}
	if role, ok := args["role"].(string); ok {
		payload["role"] = role
	}
	bodyData, err := json.Marshal(payload)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to encode request: %v", err)), nil
	}
	if _, err := hubRequestWithCodes(ctx, t.HTTPClient, http.MethodPost, t.HubURL, groupPath(id)+"/members", bytes.NewReader(bodyData), http.StatusNoContent, http.StatusOK); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to add members to group %s: %v", id, err)), nil
	}
	role, _ := payload["role"].(string)
	if role == "" {
		role = "reader"
	}
	return mcp.NewToolResultText(fmt.Sprintf("added %d user(s) to group %s as %s", len(userIDs), id, role)), nil
}

func (t *GroupTools) RemoveGroupMemberTool() mcp.Tool {
	return mcp.NewTool("remove_group_member",
		mcp.WithDescription("Remove one user from a group by exact user id. Owner only. Final: the user loses whatever access the group gave them. The hub answers 404 if the user is not a member."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id")),
		mcp.WithString("user_id", mcp.Required(), mcp.Description("Exact user id of the member to remove")),
	)
}

func (t *GroupTools) RemoveGroupMember(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	userID, _ := args["user_id"].(string)
	if id == "" || userID == "" {
		return mcp.NewToolResultError("id and user_id are required"), nil
	}
	if _, err := hubDelete(ctx, t.HTTPClient, t.HubURL, groupPath(id)+"/members/"+url.PathEscape(userID)); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to remove %s from group %s: %v", userID, id, err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("removed %s from group %s", userID, id)), nil
}

func (t *GroupTools) GetGroupResourcesTool() mcp.Tool {
	return mcp.NewTool("get_group_resources",
		mcp.WithDescription("Every resource that belongs to a group — agents, triggers, connectors, skills and the other group-scoped types — as {\"items\": [{resourceType, resourceName, groupId, visibility, …}]}. You see only what you may read; a non-member sees the same set the per-type list tools show. Derived channels and agent-owned personas are not listed. Default limit: 50."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id")),
		mcp.WithBoolean("include_public", mcp.Description("Also list public resources, which a non-member may read")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of resources to return (default: 50)")),
	)
}

func (t *GroupTools) GetGroupResources(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	id, _ := args["id"].(string)
	if id == "" {
		return mcp.NewToolResultError("id is required"), nil
	}
	path := groupPath(id) + "/resources"
	if v, ok := args["include_public"].(bool); ok {
		path += "?includePublic=" + strconv.FormatBool(v)
	}
	body, err := hubGet(ctx, t.HTTPClient, t.HubURL, path)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list resources of group %s: %v", id, err)), nil
	}
	limit := defaultArgInt(args, "limit", 50)
	body = capAndAnnotateArray(body, "items", limit, "more resources in this group — pass limit=N to fetch more")
	return mcp.NewToolResultText(string(body)), nil
}
