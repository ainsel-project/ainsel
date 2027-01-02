package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ainsel-project/ainsel/services/hub/internal/auditevents"
	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/egressrules"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	agentv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"github.com/ainsel-project/ainsel/shared/api/egress"
	"k8s.io/apimachinery/pkg/types"
)

// Egress allow-lists (issue #478): which HTTPS destinations an agent may reach
// through the egress proxy, set on three levels.
//
//	platform  GET/PUT /api/v1/egress/platform      — admins edit, everyone reads
//	group     GET/PUT /api/v1/groups/{id}/egress   — group owners and admins edit
//	agent     GET/PUT /api/v1/agents/{name}/egress — whoever may edit the agent
//
// Every GET answers with the level's own list and the levels above it, so a
// console can show the inherited rows read-only; the agent GET also carries
// the effective result. The proxy reads that result from
// /api/internal/agents/{name}/egress with the agent's own token. The combining
// rule is egress.Combine, shared with nothing else, so the console, the API,
// MCP and the proxy cannot disagree about what an agent may reach.

// egressStore is the allow-list store surface the API depends on. Satisfied
// by *egressrules.Store and test doubles.
type egressStore interface {
	Get(ctx context.Context, scope egressrules.Scope, id string) (egressrules.Rule, error)
	Put(ctx context.Context, scope egressrules.Scope, id string, list egress.List, actor string) error
	Delete(ctx context.Context, scope egressrules.Scope, id string) error
}

// PlatformEgressView is the answer of GET /api/v1/egress/platform.
type PlatformEgressView struct {
	// Enforced reports whether the chart deployed the egress proxy. Without
	// it the lists are stored but nothing applies them, and a console must
	// say so rather than suggest the agents are restricted.
	Enforced bool             `json:"enforced"`
	Platform egressrules.Rule `json:"platform"`
	// Presets are the named domain sets an entry may switch on.
	Presets map[string][]string `json:"presets"`
}

// GroupEgressView is the answer of GET /api/v1/groups/{id}/egress.
type GroupEgressView struct {
	Enforced bool             `json:"enforced"`
	Group    egressrules.Rule `json:"group"`
	Platform egressrules.Rule `json:"platform"`
}

// AgentEgressGroup is one of an agent's groups with its list.
type AgentEgressGroup struct {
	ID   string           `json:"id"`
	Name string           `json:"name"`
	Rule egressrules.Rule `json:"rule"`
}

// AgentEgressView is the answer of GET /api/v1/agents/{name}/egress.
type AgentEgressView struct {
	Enforced bool               `json:"enforced"`
	Agent    egressrules.Rule   `json:"agent"`
	Groups   []AgentEgressGroup `json:"groups"`
	Platform egressrules.Rule   `json:"platform"`
	// Effective is what the agent can actually reach: the three levels
	// combined (see egress.Combine).
	Effective egress.Effective `json:"effective"`
}

// handlePlatformEgress serves /api/v1/egress/platform.
func (s *Server) handlePlatformEgress(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		if !s.requireAdmin(w, r) {
			return
		}
		if !s.putEgress(w, r, egressrules.ScopePlatform, "") {
			return
		}
	default:
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	platform, err := s.egress.Get(r.Context(), egressrules.ScopePlatform, "")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, PlatformEgressView{Enforced: s.egressEnforced, Platform: platform, Presets: egress.Presets})
}

// handleGroupEgress serves /api/v1/groups/{id}/egress.
func (s *Server) handleGroupEgress(w http.ResponseWriter, r *http.Request, groupID string) {
	if _, err := s.authzStore.GetGroup(r.Context(), groupID); writeAuthzError(w, err, "group") {
		return
	} else if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		if !s.requireGroupOwner(w, r, groupID) {
			return
		}
		if !s.putEgress(w, r, egressrules.ScopeGroup, groupID) {
			return
		}
	default:
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx := r.Context()
	group, err := s.egress.Get(ctx, egressrules.ScopeGroup, groupID)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	platform, err := s.egress.Get(ctx, egressrules.ScopePlatform, "")
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, GroupEgressView{Enforced: s.egressEnforced, Group: group, Platform: platform})
}

// handleAgentEgress serves /api/v1/agents/{name}/egress.
func (s *Server) handleAgentEgress(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodGet:
		if !s.requireRead(w, r, "agent", name) {
			return
		}
	case http.MethodPut:
		if !s.requireWrite(w, r, "agent", name) {
			return
		}
	default:
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var agent agentv1alpha1.Agent
	if err := s.client.Get(r.Context(), types.NamespacedName{Name: name, Namespace: s.ns}, &agent); err != nil {
		httpx.WriteError(w, http.StatusNotFound, "agent not found")
		return
	}
	if r.Method == http.MethodPut && !s.putEgress(w, r, egressrules.ScopeAgent, name) {
		return
	}
	view, err := s.agentEgressView(r.Context(), name)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

// handleInternalAgentEgress serves GET /api/internal/agents/{name}/egress to
// the egress proxy. The proxy relays the token the agent logged in to it with,
// so only an agent's own token opens this route: the shared secret names no
// agent, and an answer for an unverified name would let any holder of it read
// any agent's policy.
func (s *Server) handleInternalAgentEgress(w http.ResponseWriter, r *http.Request, caller agentCaller, name string) {
	if r.Method != http.MethodGet {
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !caller.verified() {
		httpx.WriteError(w, http.StatusUnauthorized, "agent token required")
		return
	}
	view, err := s.agentEgressView(r.Context(), name)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, egress.AgentPolicy{Agent: name, Effective: view.Effective})
}

// agentEgressView reads the three levels for an agent and combines them.
func (s *Server) agentEgressView(ctx context.Context, name string) (AgentEgressView, error) {
	agent, err := s.egress.Get(ctx, egressrules.ScopeAgent, name)
	if err != nil {
		return AgentEgressView{}, err
	}
	platform, err := s.egress.Get(ctx, egressrules.ScopePlatform, "")
	if err != nil {
		return AgentEgressView{}, err
	}
	groups, err := s.agentEgressGroups(ctx, name)
	if err != nil {
		return AgentEgressView{}, err
	}
	lists := make([]egress.List, 0, len(groups))
	for _, g := range groups {
		lists = append(lists, g.Rule.List)
	}
	return AgentEgressView{
		Enforced:  s.egressEnforced,
		Agent:     agent,
		Groups:    groups,
		Platform:  platform,
		Effective: egress.Combine(platform.List, lists, agent.List),
	}, nil
}

// agentEgressGroups returns the agent's groups with their lists. An agent
// belongs to at most one group today (resource_groups is keyed by resource);
// the list shape is what lets egress.Combine take the union the issue asks
// for if that ever widens.
func (s *Server) agentEgressGroups(ctx context.Context, name string) ([]AgentEgressGroup, error) {
	rg, err := s.authzStore.GetResourceGroup(ctx, "agent", name)
	if errors.Is(err, authz.ErrNotFound) || (err == nil && (rg == nil || rg.GroupID == "")) {
		return []AgentEgressGroup{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("agent group: %w", err)
	}
	rule, err := s.egress.Get(ctx, egressrules.ScopeGroup, rg.GroupID)
	if err != nil {
		return nil, err
	}
	g := AgentEgressGroup{ID: rg.GroupID, Name: rg.GroupID, Rule: rule}
	if group, err := s.authzStore.GetGroup(ctx, rg.GroupID); err == nil && group != nil {
		g.Name = group.Name
	}
	return []AgentEgressGroup{g}, nil
}

// decodeEgressList reads and normalizes a list from a request body. An empty
// list allows everything, so a caller has to ask for it: both fields sent as
// empty arrays. Otherwise a misspelled, missing or null field would silently
// lift a restriction.
func decodeEgressList(r io.Reader) (egress.List, error) {
	var body struct {
		Domains *[]string `json:"domains"`
		Presets *[]string `json:"presets"`
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return egress.List{}, fmt.Errorf("invalid egress list: %w", err)
	}
	var in egress.List
	if body.Domains != nil {
		in.Domains = *body.Domains
	}
	if body.Presets != nil {
		in.Presets = *body.Presets
	}
	if in.Empty() && (body.Domains == nil || body.Presets == nil) {
		return egress.List{}, errors.New("an empty list allows every destination: to clear it, send both domains and presets as empty arrays")
	}
	return in.Normalize()
}

// putEgress decodes, validates and stores one level's list, and records the
// change in the audit trail. It writes the error response and returns false
// when the list is not stored.
func (s *Server) putEgress(w http.ResponseWriter, r *http.Request, scope egressrules.Scope, id string) bool {
	list, err := decodeEgressList(r.Body)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return false
	}
	ctx := r.Context()
	before, err := s.egress.Get(ctx, scope, id)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	actor := callerSub(r)
	if err := s.egress.Put(ctx, scope, id, list, actor); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	target := egressAuditTarget(scope, id)
	// The audit row is deliberately narrow (no payload, see auditevents); the
	// before and after lists go to the log line, which correlates by target.
	s.recordAuthEvent(r, auditevents.TypeEgressAllowListChanged, actor, target, auditevents.OutcomeSuccess)
	slog.Info(auditevents.TypeEgressAllowListChanged,
		"actor", actor, "target", target,
		"before_domains", before.Domains, "before_presets", before.Presets,
		"after_domains", list.Domains, "after_presets", list.Presets)
	return true
}

// egressAuditTarget names a level in the audit trail: "platform",
// "group:<id>" or "agent:<name>".
func egressAuditTarget(scope egressrules.Scope, id string) string {
	if scope == egressrules.ScopePlatform {
		return string(scope)
	}
	return string(scope) + ":" + id
}

// egressSuffix is the path suffix of the per-agent and per-group egress
// routes.
const egressSuffix = "/egress"

// cutEgressSuffix returns the resource name of an ".../{name}/egress" path
// remainder, and whether it was one.
func cutEgressSuffix(rest string) (string, bool) {
	name, ok := strings.CutSuffix(rest, egressSuffix)
	return name, ok && name != "" && !strings.Contains(name, "/")
}
