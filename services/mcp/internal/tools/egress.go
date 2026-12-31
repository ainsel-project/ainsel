package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// EgressTools wraps the hub's egress allow-list endpoints (issue #478):
// /api/v1/egress/platform, /api/v1/groups/{id}/egress and
// /api/v1/agents/{name}/egress. Each level's list can only narrow the levels
// above it; an empty list allows every HTTPS destination at its level.
type EgressTools struct {
	HubURL     string
	HTTPClient *http.Client
}

// NewEgressTools returns EgressTools pointed at hubURL, with a 10 s request
// timeout.
func NewEgressTools(hubURL string) *EgressTools {
	return &EgressTools{HubURL: hubURL, HTTPClient: &http.Client{Timeout: 10 * time.Second}}
}

const egressListHelp = "domains: host names; each also allows its subdomains (github.com covers api.github.com). No scheme, port, path, wildcard or IP. presets: named sets — github, npm, goproxy, pypi, crates. Send both empty to allow everything at this level. The list replaces the stored one; a running task picks up the change within 30 seconds."

func egressListOptions() []mcp.ToolOption {
	return []mcp.ToolOption{
		mcp.WithArray("domains", mcp.WithStringItems(), mcp.Description("Allowed host names (and their subdomains)")),
		mcp.WithArray("presets", mcp.WithStringItems(), mcp.Description("Preset names: github, npm, goproxy, pypi, crates")),
	}
}

func (e *EgressTools) GetPlatformEgressTool() mcp.Tool {
	return mcp.NewTool("get_platform_egress",
		mcp.WithDescription("The platform egress allow-list (which HTTPS hosts any agent may reach through the egress proxy) and the domains each preset stands for. Empty allows everything at the platform level."),
	)
}

func (e *EgressTools) UpdatePlatformEgressTool() mcp.Tool {
	opts := append([]mcp.ToolOption{mcp.WithDescription("Replace the platform egress allow-list (admins only). " + egressListHelp)}, egressListOptions()...)
	return mcp.NewTool("update_platform_egress", opts...)
}

func (e *EgressTools) GetGroupEgressTool() mcp.Tool {
	return mcp.NewTool("get_group_egress",
		mcp.WithDescription("A group's egress allow-list, with the platform list above it. An agent may reach a domain when any of its groups allows it (a group with an empty list allows everything)."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id (as returned by list_groups)")),
	)
}

func (e *EgressTools) UpdateGroupEgressTool() mcp.Tool {
	opts := append([]mcp.ToolOption{
		mcp.WithDescription("Replace a group's egress allow-list (group owners and admins). " + egressListHelp),
		mcp.WithString("id", mcp.Required(), mcp.Description("Group id (as returned by list_groups)")),
	}, egressListOptions()...)
	return mcp.NewTool("update_group_egress", opts...)
}

func (e *EgressTools) GetAgentEgressTool() mcp.Tool {
	return mcp.NewTool("get_agent_egress",
		mcp.WithDescription("An agent's own egress allow-list, its groups' and the platform's lists, and `effective`: what the agent can actually reach (allowAll, or the domains whose subtrees it may reach)."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Agent name")),
	)
}

func (e *EgressTools) UpdateAgentEgressTool() mcp.Tool {
	opts := append([]mcp.ToolOption{
		mcp.WithDescription("Replace an agent's own egress allow-list. It can only narrow what the platform and the agent's groups allow; the answer's `effective` shows the result. " + egressListHelp),
		mcp.WithString("name", mcp.Required(), mcp.Description("Agent name")),
	}, egressListOptions()...)
	return mcp.NewTool("update_agent_egress", opts...)
}

func (e *EgressTools) GetPlatformEgress(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return e.get(ctx, "/api/v1/egress/platform", "platform egress allow-list")
}

func (e *EgressTools) UpdatePlatformEgress(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return e.put(ctx, req, "/api/v1/egress/platform", "platform egress allow-list")
}

func (e *EgressTools) GetGroupEgress(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, errResult := requiredArg(req, "id")
	if errResult != nil {
		return errResult, nil
	}
	return e.get(ctx, "/api/v1/groups/"+url.PathEscape(id)+"/egress", "group egress allow-list")
}

func (e *EgressTools) UpdateGroupEgress(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, errResult := requiredArg(req, "id")
	if errResult != nil {
		return errResult, nil
	}
	return e.put(ctx, req, "/api/v1/groups/"+url.PathEscape(id)+"/egress", "group egress allow-list")
}

func (e *EgressTools) GetAgentEgress(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, errResult := requiredArg(req, "name")
	if errResult != nil {
		return errResult, nil
	}
	return e.get(ctx, "/api/v1/agents/"+url.PathEscape(name)+"/egress", "agent egress allow-list")
}

func (e *EgressTools) UpdateAgentEgress(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, errResult := requiredArg(req, "name")
	if errResult != nil {
		return errResult, nil
	}
	return e.put(ctx, req, "/api/v1/agents/"+url.PathEscape(name)+"/egress", "agent egress allow-list")
}

func (e *EgressTools) get(ctx context.Context, path, what string) (*mcp.CallToolResult, error) {
	body, err := hubGet(ctx, e.HTTPClient, e.HubURL, path)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get the %s: %v", what, err)), nil
	}
	return mcp.NewToolResultText(string(body)), nil
}

// put sends the list as given. An omitted argument is sent as an empty list:
// the route replaces the whole list, so there is no "leave unchanged".
func (e *EgressTools) put(ctx context.Context, req mcp.CallToolRequest, path, what string) (*mcp.CallToolResult, error) {
	args, _ := req.Params.Arguments.(map[string]any)
	list := struct {
		Domains []string `json:"domains"`
		Presets []string `json:"presets"`
	}{Domains: []string{}, Presets: []string{}}
	if v, ok := stringSliceArg(args, "domains"); ok {
		list.Domains = v
	}
	if v, ok := stringSliceArg(args, "presets"); ok {
		list.Presets = v
	}
	payload, err := json.Marshal(list)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	body, err := hubPut(ctx, e.HTTPClient, e.HubURL, path, bytes.NewReader(payload))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to update the %s: %v", what, err)), nil
	}
	return mcp.NewToolResultText(string(body)), nil
}

// requiredArg reads a non-empty string argument, or returns the error result
// to send back.
func requiredArg(req mcp.CallToolRequest, key string) (string, *mcp.CallToolResult) {
	args, _ := req.Params.Arguments.(map[string]any)
	v, _ := args[key].(string)
	if v == "" {
		return "", mcp.NewToolResultError(key + " is required")
	}
	return v, nil
}
