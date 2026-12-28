package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/auditevents"
	"github.com/ainsel-project/ainsel/services/hub/internal/authz"
	"github.com/ainsel-project/ainsel/services/hub/internal/httpx"
	"github.com/ainsel-project/ainsel/services/hub/internal/mcpservers"
	agentv1alpha1 "github.com/ainsel-project/ainsel/shared/api/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// envVarNamePattern matches POSIX-style uppercase env-var names. Stricter than
// the Kubernetes EnvVar.Name regex so users get clear errors on typos like
// "forgejo_pat" instead of silent runtime failures.
var envVarNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

const envVarNameMaxLen = 64

type mcpServerDTO struct {
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	Description  string `json:"description,omitempty"`
	URL          string `json:"url"`
	TokenFromEnv string `json:"tokenFromEnv,omitempty"`
	// ManagedBy names the row's author ("user", "helm", "plugin", "plugin-<id>",
	// ...). Read-only on update: the hub always preserves the stored value. The
	// one way in is create, where a plugin caller may stamp its own
	// "plugin-<id>" value (see mcpServerWriteRequest).
	ManagedBy string    `json:"managedBy"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type mcpServerWriteRequest struct {
	Name         string `json:"name"`
	GroupID      string `json:"groupId"`
	DisplayName  string `json:"displayName"`
	Description  string `json:"description,omitempty"`
	URL          string `json:"url"`
	TokenFromEnv string `json:"tokenFromEnv,omitempty"`
	// ManagedBy stamps this row's author at create. A plugin-authenticated
	// caller may name itself ("plugin-<its id>"); any other value is a 400 and
	// every other caller's value is ignored (the row stays console-owned). It is
	// ignored on update — the stored value is always preserved.
	ManagedBy string `json:"managedBy,omitempty"`
}

func toMCPDTO(m *mcpservers.MCPServer) mcpServerDTO {
	return mcpServerDTO{
		Name:         m.Name,
		DisplayName:  m.DisplayName,
		Description:  m.Description,
		URL:          m.URL,
		TokenFromEnv: m.TokenFromEnv,
		ManagedBy:    m.ManagedBy,
		CreatedAt:    m.CreatedAt,
		UpdatedAt:    m.UpdatedAt,
	}
}

// validateTokenFromEnv enforces the env-var-name shape. Empty is allowed and
// means "this MCP server is anonymous; no bearer token is forwarded".
func validateTokenFromEnv(v string) error {
	if v == "" {
		return nil
	}
	if len(v) > envVarNameMaxLen {
		return errors.New("tokenFromEnv must be at most 64 characters")
	}
	if !envVarNamePattern.MatchString(v) {
		return errors.New("tokenFromEnv must match ^[A-Z_][A-Z0-9_]*$")
	}
	return nil
}

func (s *Server) handleMCPServers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		servers, err := s.mcp.List(r.Context())
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// Filter to resources the caller can access.
		if !s.callerIsAdmin(r) {
			names := make([]string, len(servers))
			for i, m := range servers {
				names[i] = m.Name
			}
			set := toAccessSet(s.filterByAccess(r, "mcp-server", names))
			filtered := servers[:0]
			for _, m := range servers {
				if set[m.Name] {
					filtered = append(filtered, m)
				}
			}
			servers = filtered
		}
		out := make([]mcpServerDTO, 0, len(servers))
		for _, m := range servers {
			out = append(out, toMCPDTO(m))
		}
		httpx.WriteJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var req mcpServerWriteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
		if req.URL == "" {
			httpx.WriteError(w, http.StatusBadRequest, "url is required")
			return
		}
		if err := validateTokenFromEnv(req.TokenFromEnv); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		// Validate group membership for resource creation.
		req.GroupID = s.resolveGroupID(req.GroupID)
		if req.GroupID == "" {
			httpx.WriteError(w, http.StatusBadRequest, "groupId is required")
			return
		}
		if !s.requireGroupWrite(w, r, req.GroupID) {
			return
		}
		// Author stamping (issue #190): only a plugin caller naming itself gets a
		// managed row; every other caller stays "user" as before.
		managedBy, mbErr := resolveCreateManagedBy(requestCaller(r), req.ManagedBy)
		if writeCreateManagedBy(w, mbErr) {
			return
		}
		m := &mcpservers.MCPServer{
			Name:         req.Name,
			DisplayName:  req.DisplayName,
			Description:  req.Description,
			URL:          req.URL,
			TokenFromEnv: req.TokenFromEnv,
			ManagedBy:    managedBy,
		}
		if err := s.mcp.Create(r.Context(), m); err != nil {
			if errors.Is(err, mcpservers.ErrAlreadyExists) {
				httpx.WriteError(w, http.StatusConflict, err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}

		s.assignGroup(r.Context(), authz.ResourceMCPServer, m.Name, req.GroupID)

		saved, _ := s.mcp.Get(r.Context(), m.Name)
		httpx.WriteJSON(w, http.StatusCreated, toMCPDTO(saved))
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleMCPServer(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/mcp-servers/")

	// Handle sub-route /:name/tools
	if idx := strings.LastIndex(rest, "/"); idx > 0 {
		name := rest[:idx]
		sub := rest[idx+1:]
		if sub == "tools" && r.Method == http.MethodGet {
			s.handleMCPServerTools(w, r, name)
			return
		}
	}

	name := rest
	if name == "" || strings.Contains(name, "/") {
		httpx.WriteError(w, http.StatusBadRequest, "missing or invalid name")
		return
	}

	// Enforce access control before dispatching to the method handler.
	switch r.Method {
	case http.MethodGet:
		if !s.requireRead(w, r, "mcp-server", name) {
			return
		}
	default:
		if !s.requireWrite(w, r, "mcp-server", name) {
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		m, err := s.mcp.Get(r.Context(), name)
		if err != nil {
			if errors.Is(err, mcpservers.ErrNotFound) {
				httpx.WriteError(w, http.StatusNotFound, err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, toMCPDTO(m))
	case http.MethodPut:
		var req mcpServerWriteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
		existing, err := s.mcp.Get(r.Context(), name)
		if err != nil {
			if errors.Is(err, mcpservers.ErrNotFound) {
				httpx.WriteError(w, http.StatusNotFound, err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if mcpservers.RefusesWrite(r.Context(), existing) {
			// The row and the endpoint it points at both belong to their author:
			// rewriting them would send every agent that attached the server to
			// somewhere the author never served. The plugin the row names is that
			// author, so it passes.
			httpx.WriteError(w, http.StatusConflict, managedMessage(existing))
			return
		}
		if err := validateTokenFromEnv(req.TokenFromEnv); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		existing.DisplayName = req.DisplayName
		existing.Description = req.Description
		existing.URL = req.URL
		// tokenFromEnv is not a secret; PUT fully replaces it (empty unsets).
		existing.TokenFromEnv = req.TokenFromEnv
		if err := s.mcp.Update(r.Context(), existing); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		saved, _ := s.mcp.Get(r.Context(), name)
		httpx.WriteJSON(w, http.StatusOK, toMCPDTO(saved))
	case http.MethodDelete:
		// Plugin ownership is answered before the agent-image reference check.
		// The row cannot be deleted either way, and naming the owning plugin is
		// the useful half: the images pointing at the row are the plugin's
		// business, not something the caller gets to detach by hand.
		existing, err := s.mcp.Get(r.Context(), name)
		if err != nil {
			if errors.Is(err, mcpservers.ErrNotFound) {
				httpx.WriteError(w, http.StatusNotFound, err.Error())
				return
			}
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// Admin force-delete (issue #427): a plugin-managed row whose plugin has
		// stopped managing it can never be removed otherwise. force=true lifts
		// ONLY the plugin-ownership guard, and only for an admin caller: in
		// permissive authz mode ("none") every subject reads as admin, exactly
		// like every other admin-gated action in that mode. Plugin credentials
		// carry no console user, so callerIsAdmin answers false for them — a
		// plugin can never force. helm/hub-managed rows keep the refusal, and
		// the AgentImage-attachment refusal below applies even under force.
		forceDelete := r.URL.Query().Get("force") == "true" &&
			mcpservers.IsPluginManaged(existing.ManagedBy) &&
			s.callerIsAdmin(r)
		if mcpservers.IsManaged(existing.ManagedBy) && !forceDelete {
			httpx.WriteError(w, http.StatusConflict, managedMessage(existing))
			return
		}
		affectedImages, err := s.agentImagesReferencingMCPServer(r.Context(), name)
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(affectedImages) > 0 {
			httpx.WriteJSON(w, http.StatusConflict, map[string]interface{}{
				"error":          "mcp server referenced by agent image(s)",
				"affectedImages": affectedImages,
			})
			return
		}
		// Service.Delete refuses managed rows, so the force path deletes through
		// DeleteManaged — the same no-check entry the plugin syncer uses.
		var deleteErr error
		if forceDelete {
			deleteErr = s.mcp.DeleteManaged(r.Context(), name)
		} else {
			deleteErr = s.mcp.Delete(r.Context(), name)
		}
		if deleteErr != nil {
			switch {
			case errors.Is(deleteErr, mcpservers.ErrNotFound):
				httpx.WriteError(w, http.StatusNotFound, deleteErr.Error())
			case errors.Is(deleteErr, mcpservers.ErrManaged):
				httpx.WriteError(w, http.StatusConflict, deleteErr.Error())
			case errors.Is(deleteErr, mcpservers.ErrPluginManaged):
				httpx.WriteError(w, http.StatusConflict, deleteErr.Error())
			default:
				httpx.WriteError(w, http.StatusInternalServerError, deleteErr.Error())
			}
			return
		}
		if forceDelete {
			// The override is recorded, best-effort, like every audit row.
			slog.Info("admin force-deleted plugin-managed mcp server",
				"name", name, "managedBy", existing.ManagedBy)
			s.recordAuthEvent(r, auditevents.TypeMCPServerForceDeleted, callerSub(r), name, auditevents.OutcomeSuccess)
		}
		if err := s.authzStore.DeleteResourceGroup(r.Context(), "mcp-server", name); err != nil {
			slog.Error("delete ownership", "error", err, "resource", name)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// pluginManagedMessage is the 409 body a plugin-owned row is refused with. The
// service returns the same wording as an error; the handlers that check
// ownership before doing anything else need it as a string.
func pluginManagedMessage(rowName string) string {
	return mcpservers.PluginManagedError{PluginID: mcpservers.PluginIDFromName(rowName)}.Error()
}

// managedMessage is the 409 body any externally managed row is refused with:
// the plugin wording for plugin-owned rows, the generic manager wording
// otherwise — the same text the service layer returns as an error.
func managedMessage(row *mcpservers.MCPServer) string {
	if row.ManagedBy == mcpservers.ManagedByPlugin {
		return pluginManagedMessage(row.Name)
	}
	return mcpservers.ManagedError{Manager: row.ManagedBy}.Error()
}

// agentImagesAttachingMCPServer returns the AgentImages in the server namespace
// that have the given MCP server name in their Spec.MCPServers, sorted by name so
// callers get a deterministic answer. One definition of "which images attach this
// row" for both the reference check and the credential resolution below.
func (s *Server) agentImagesAttachingMCPServer(ctx context.Context, name string) ([]agentv1alpha1.AgentImage, error) {
	var list agentv1alpha1.AgentImageList
	if err := s.client.List(ctx, &list, client.InNamespace(s.ns)); err != nil {
		return nil, err
	}
	var images []agentv1alpha1.AgentImage
	for _, img := range list.Items {
		for _, m := range img.Spec.MCPServers {
			if m.Name == name {
				images = append(images, img)
				break
			}
		}
	}
	sort.Slice(images, func(i, j int) bool { return images[i].Name < images[j].Name })
	return images, nil
}

// agentImagesReferencingMCPServer returns the names of all AgentImages in the
// server namespace that have the given MCP server name in their Spec.MCPServers.
func (s *Server) agentImagesReferencingMCPServer(ctx context.Context, name string) ([]string, error) {
	images, err := s.agentImagesAttachingMCPServer(ctx, name)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(images))
	for _, img := range images {
		names = append(names, img.Name)
	}
	return names, nil
}

// mcpBearerForServer resolves the credential named by a registry row's
// tokenFromEnv when no image is in hand. The registry stores only the name; the
// value lives on the images that attach the row, so the first image (by name)
// carrying it supplies it. A row nothing attaches yet, or an image that never got
// the var, answers "" and the row is listed anonymously — what happened in every
// case before.
//
// The image's snapshot must name the row's *current* variable. A registry edit
// changes the row's tokenFromEnv without rewriting existing images (the agent CR
// holds a snapshot — docs/api-reference.md), so an image whose reference names a
// different variable holds a credential the row no longer claims: sending it would
// hand the row's URL a secret the registry never pointed there. Such a candidate
// is skipped, and the row is listed anonymously.
//
// A plugin-managed row keeps answering "" here for a different reason: its
// tokenFromEnv names HUB_INTERNAL_VALIDATE_SECRET, which the operator injects into
// the agent pod rather than the image env, and the endpoint also demands the
// per-agent headers a refresh has no business claiming.
func (s *Server) mcpBearerForServer(ctx context.Context, name, tokenFromEnv string) string {
	if tokenFromEnv == "" {
		return ""
	}
	images, err := s.agentImagesAttachingMCPServer(ctx, name)
	if err != nil {
		// The listing still works anonymously, so this is a degraded read rather
		// than a failed one: report it, do not fail the request over it.
		slog.Warn("mcp tools: image lookup failed, listing anonymously", "server", name, "error", err)
		return ""
	}
	for i := range images {
		for _, ref := range images[i].Spec.MCPServers {
			if ref.Name != name || ref.TokenFromEnv != tokenFromEnv {
				continue
			}
			if token := mcpBearerForImage(&images[i], ref); token != "" {
				return token
			}
		}
	}
	return ""
}

// handleMCPServerTools proxies a tools/list request to the named MCP server
// and returns the discovered tools. The row names the env var whose value the
// agent runtime sends as the bearer, and this resolves it the way a refresh does
// (see mcpBearerForServer): a server that requires a token answers here as it does
// for an agent, instead of refusing the request it would accept from a pod.
func (s *Server) handleMCPServerTools(w http.ResponseWriter, r *http.Request, name string) {
	m, err := s.mcp.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, mcpservers.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	tools, err := listMCPTools(r.Context(), m.URL, s.mcpBearerForServer(r.Context(), m.Name, m.TokenFromEnv))
	if err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "failed to list tools: "+err.Error())
		return
	}

	type toolDTO struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	}
	out := make([]toolDTO, 0, len(tools))
	for _, t := range tools {
		out = append(out, toolDTO(t))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
