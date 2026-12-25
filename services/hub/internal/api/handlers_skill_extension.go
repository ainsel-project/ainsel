package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"gopkg.in/yaml.v3"

	"github.com/ainsel-project/ainsel/services/hub/internal/skills"
)

// The MCP Skills extension (io.modelcontextprotocol/skills, SEP-2640) is a
// second interface on the same read-only catalogue that serves
// search_skills / get_skill. Any MCP host implementing the extension can
// browse and load the skill library without learning an ainsel-specific
// tool surface; hosts without the extension keep using the tools, which
// stay exactly as they were.
//
// mark3labs/mcp-go v1.2.1 cannot register a custom JSON-RPC method:
// MCPServer.HandleMessage is a fixed switch whose default arm answers
// METHOD_NOT_FOUND. So skills/list and skills/get are answered here, in the
// hub's own HTTP layer, ahead of the StreamableHTTPServer; everything else
// (initialize, tools/*, resources/read) is passed through untouched, and
// mcp-go keeps owning those semantics. resources/read for skill URIs is
// registered as a resource template on the mcp-go server (see
// skillMCPServer), which is why the capability advertisement and the read
// handler live there while the two custom methods live here.
//
// Spec: https://modelcontextprotocol.io/extensions/skills/overview
// Normative text:
// https://github.com/modelcontextprotocol/ext-skills/blob/main/specification/beta/skills.mdx
const (
	// skillsExtensionName is the extension id advertised in initialize.
	skillsExtensionName = "io.modelcontextprotocol/skills"
	// skillURIPrefix and skillURISuffix define our skill URI convention,
	// skill://<id>/SKILL.md. The spec is explicit that the scheme is only a
	// convention hosts must not rely on; the URI is the identity, so we
	// parse it strictly on input but never treat the scheme as privileged
	// beyond producing that identity.
	skillURIPrefix = "skill://"
	skillURISuffix = "/SKILL.md"
	// skillResourceMIMEType is what resources/read reports for a SKILL.md.
	skillResourceMIMEType = "text/markdown"

	// skillListDefaultLimit and skillListMaxLimit bound one skills/list
	// page. A page is a manifest per skill (frontmatter plus one
	// resource entry), so it is metadata-cheap; the bound exists so one
	// response cannot drag the whole catalogue into a host's cache in a
	// single call. The default mirrors skillSearchDefaultLimit's role; the
	// cap mirrors skillSearchMaxLimit's headroom.
	skillListDefaultLimit = 50
	skillListMaxLimit     = 100
	// skillRouteProbeLimit bounds how much of a POST body the router reads to
	// decide whether the request is for it. skills/list and skills/get carry
	// a cursor and a URI, so they fit with room to spare; anything larger is
	// a tool-path payload the router must not buffer in memory just to rule
	// out. A request over the limit is passed through unread-but-intact.
	skillRouteProbeLimit = 64 << 10
	// skillCacheTTLMs is the freshness hint on skills/list and skills/get.
	// It also bounds the digest-vs-read skew window: a skill edited after
	// a listing serves new bytes under the old digest until the host
	// re-lists, which ttlMs tells it to do within five minutes.
	skillCacheTTLMs = 300_000
)

// skillCatalogueHandler is the single composition point for the catalogue
// endpoint: the extension router in front of the streamable MCP server,
// both behind requireCatalogueToken at the call site. The router holds no
// per-session state, matching the stateless StreamableHTTPServer behind it.
func skillCatalogueHandler(d SkillDiscovery) http.Handler {
	return skillSkillsRouter(d, skillMCPServer(d).ServeHTTP)
}

// skillSkillsRouter answers skills/list and skills/get and passes everything
// else through to next byte-for-byte. Dispatch is deliberately narrow: an
// exact method-name match on a well-formed JSON-RPC request object.
// Malformed JSON, notifications (no id), batch arrays, and unknown methods
// all reach mcp-go untouched, so its parse-error, method-not-found, and
// handshake behaviour is unchanged — the existing tool-path tests passing
// unmodified is the regression check for that.
func skillSkillsRouter(d SkillDiscovery, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next(w, r)
			return
		}
		// The probe read is bounded (see skillRouteProbeLimit) and the bytes it
		// consumed go straight back in front of whatever is still unread, so
		// `next` always sees the request body whole — including on the
		// read-error path, where mcp-go stays the one producing the canonical
		// error rather than the router inventing its own.
		head, err := io.ReadAll(io.LimitReader(r.Body, skillRouteProbeLimit+1))
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), r.Body))
		if err != nil || len(head) > skillRouteProbeLimit {
			next(w, r)
			return
		}

		var probe jsonRPCRequest
		if err := json.Unmarshal(head, &probe); err != nil {
			next(w, r)
			return
		}
		switch probe.Method {
		case "skills/list":
		case "skills/get":
		default:
			next(w, r)
			return
		}
		// A request without an id is a notification; there is no response
		// to write, and mcp-go owns notification semantics. Pass it through.
		if len(probe.ID) == 0 || string(probe.ID) == "null" {
			next(w, r)
			return
		}

		var result any
		var rpcErr *jsonRPCErrorBody
		switch probe.Method {
		case "skills/list":
			result, rpcErr = listSkillsResult(r.Context(), d, probe.Params)
		case "skills/get":
			result, rpcErr = getSkillResult(r.Context(), d, probe.Params)
		}
		writeSkillJSONRPC(w, probe.ID, result, rpcErr)
	}
}

// --- JSON-RPC plumbing -----------------------------------------------------

// jsonRPCRequest is the envelope subset the router dispatches on. ID stays
// raw so any valid JSON-RPC id (number or string) echoes back unmodified.
type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// jsonRPCInvalidParams is the code the spec requires for a skills/get URI
// that does not identify a served skill — the same code resources/read uses
// for unknown resources.
const jsonRPCInvalidParams = -32602

func writeSkillJSONRPC(w http.ResponseWriter, id json.RawMessage, result any, rpcErr *jsonRPCErrorBody) {
	resp := struct {
		JSONRPC string            `json:"jsonrpc"`
		ID      json.RawMessage   `json:"id"`
		Result  any               `json:"result,omitempty"`
		Error   *jsonRPCErrorBody `json:"error,omitempty"`
	}{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr}
	// A result is always a struct built from fixed fields and store rows;
	// an encode failure here would be a bug, not input, and the router has
	// no better answer than saying so. The status line is already written,
	// so the http.Error below only truncates the body — the log line is what
	// makes the failure visible at all.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		slog.Error("encode JSON-RPC skill response", "error", err)
		http.Error(w, "failed to encode JSON-RPC response", http.StatusInternalServerError)
	}
}

// --- skills/list ------------------------------------------------------------

// listSkillsParams is the subset of PaginatedRequestParams the router
// understands. An unrecognised shape (or a non-object) is invalid params.
type listSkillsParams struct {
	Cursor string `json:"cursor"`
	Limit  *int   `json:"limit"`
}

type skillManifestEntry struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

// skillEntry is the spec's Skill shape: uri plus verbatim frontmatter plus
// a complete manifest of the skill's files. Identical in shape between
// skills/list and skills/get, as the spec requires.
type skillEntry struct {
	URI         string               `json:"uri"`
	Frontmatter map[string]any       `json:"frontmatter"`
	Resources   []skillManifestEntry `json:"resources"`
}

type listSkillsResultBody struct {
	ResultType string       `json:"resultType"`
	Skills     []skillEntry `json:"skills"`
	NextCursor string       `json:"nextCursor,omitempty"`
	TTLMS      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

func listSkillsResult(ctx context.Context, d SkillDiscovery, raw json.RawMessage) (any, *jsonRPCErrorBody) {
	params := listSkillsParams{Limit: nil}
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&params); err != nil {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "invalid skills/list params: " + err.Error()}
		}
	}
	limit := skillListDefaultLimit
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > skillListMaxLimit {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams,
				Message: fmt.Sprintf("limit must be between 1 and %d", skillListMaxLimit)}
		}
		limit = *params.Limit
	}
	// The cursor is the last id of the previous page, so it must be a skill id
	// in the store's own grammar; anything else is not a cursor this server
	// handed out.
	after := ""
	if params.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(params.Cursor)
		if err != nil {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "invalid cursor"}
		}
		after = string(decoded)
		if !skills.ValidID.MatchString(after) {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "invalid cursor"}
		}
	}

	// The detail stays in the log: an MCP host gets a generic message, the
	// same shape getSkillResult uses, so a driver or DB string is never
	// echoed to whatever is fronting this endpoint.
	found, err := d.SearchForDiscovery(ctx, "", nil)
	if err != nil {
		slog.Error("skill listing failed", "error", err)
		return nil, &jsonRPCErrorBody{Code: -32603, Message: "skill listing failed"}
	}

	// The listing is re-sorted because the store's default order is
	// created_at DESC, which a new skill inserts into — no cursor over it
	// means anything. Ids are unique and immutable, so id-ascending is a
	// deterministic keyset order, and the cursor is a keyset cursor: the last
	// id on the page, with the next page being the ids strictly after it. An
	// insert or delete at the front therefore shifts nothing, which is what
	// an offset cursor could not promise.
	sorted := make([]skills.SkillSummary, len(found))
	copy(sorted, found)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	page := sorted[sort.Search(len(sorted), func(i int) bool { return sorted[i].ID > after }):]
	truncated := len(page) > limit
	if truncated {
		page = page[:limit]
	}

	entries := make([]skillEntry, 0, len(page))
	for _, sum := range page {
		sk, err := d.Get(ctx, sum.ID)
		if err != nil {
			// Entry atomicity is a spec MUST, and a skill deleted between
			// the search and this point-lookup is legitimately gone: skip
			// the entry, never fail the page. Any other error is the same
			// call to skip — one unreadable row must not poison the whole
			// listing a host builds its registry from.
			continue
		}
		entry, err := renderSkillEntry(sk)
		if err != nil {
			continue
		}
		entries = append(entries, entry)
	}

	next := ""
	if truncated && len(page) > 0 {
		next = base64.RawURLEncoding.EncodeToString([]byte(page[len(page)-1].ID))
	}
	return listSkillsResultBody{
		ResultType: "complete",
		Skills:     entries,
		NextCursor: next,
		TTLMS:      skillCacheTTLMs,
		CacheScope: "private",
	}, nil
}

// --- skills/get ------------------------------------------------------------

// getSkillParams is the spec's GetSkillRequestParams: the URI of a skill's
// SKILL.md. Unknown fields are rejected so a typo'd parameter fails loudly
// instead of silently answering for a different skill.
type getSkillParams struct {
	URI string `json:"uri"`
}

type getSkillResultBody struct {
	ResultType string     `json:"resultType"`
	Skill      skillEntry `json:"skill"`
	TTLMS      int        `json:"ttlMs"`
	CacheScope string     `json:"cacheScope"`
}

func getSkillResult(ctx context.Context, d SkillDiscovery, raw json.RawMessage) (any, *jsonRPCErrorBody) {
	var params getSkillParams
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&params); err != nil {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "invalid skills/get params: " + err.Error()}
		}
	}
	id, ok := parseSkillURI(params.URI)
	if !ok {
		// Spec: a URI that does not identify a served skill is -32602,
		// the same code resources/read uses for unknown resources.
		return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "unknown skill URI"}
	}
	// Load-by-URI must work for every served skill, listed or not — which
	// it does, because answering is just a Get by the URI's id.
	sk, err := d.Get(ctx, id)
	if err != nil {
		if errors.Is(err, skills.ErrNotFound) {
			return nil, &jsonRPCErrorBody{Code: jsonRPCInvalidParams, Message: "unknown skill URI"}
		}
		return nil, &jsonRPCErrorBody{Code: -32603, Message: "failed to load skill " + id}
	}
	entry, err := renderSkillEntry(sk)
	if err != nil {
		return nil, &jsonRPCErrorBody{Code: -32603, Message: "failed to render skill " + id}
	}
	return getSkillResultBody{
		ResultType: "complete",
		Skill:      entry,
		TTLMS:      skillCacheTTLMs,
		CacheScope: "private",
	}, nil
}

// parseSkillURI maps a skill URI back to its store id, strictly: exact
// scheme prefix, exact SKILL.md suffix, and an id in the store's slug
// grammar. Anything else is not a URI this server can serve.
func parseSkillURI(uri string) (string, bool) {
	if !strings.HasPrefix(uri, skillURIPrefix) || !strings.HasSuffix(uri, skillURISuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(uri, skillURIPrefix), skillURISuffix)
	if !skills.ValidID.MatchString(id) {
		return "", false
	}
	return id, true
}

// --- the shared rendering ----------------------------------------------------

// renderSkillEntry turns a row into the spec's Skill entry. Everything the
// entry claims — frontmatter, digest, size — is derived from the exact
// bytes RenderSkillMD produces, which are the bytes resources/read serves,
// which are the bytes the ConfigMap mount writes and get_skill returns.
// That is the invariant this whole file hangs on: one skill, one
// byte-identical rendering across every surface. Two renderers would
// drift, and the drift would show up as "works when mounted, subtly
// broken when fetched".
func renderSkillEntry(sk *skills.Skill) (skillEntry, error) {
	rendered := skills.RenderSkillMD(sk)
	fm, err := parseSkillFrontmatter(rendered)
	if err != nil {
		return skillEntry{}, err
	}
	sum := sha256.Sum256([]byte(rendered))
	uri := skillURIPrefix + sk.ID + skillURISuffix
	return skillEntry{
		URI:         uri,
		Frontmatter: fm,
		Resources: []skillManifestEntry{{
			URI:    uri,
			Digest: "sha256:" + hex.EncodeToString(sum[:]),
			Size:   len(rendered),
		}},
	}, nil
}

// parseSkillFrontmatter extracts the YAML frontmatter from a rendered
// SKILL.md. Serving the frontmatter parsed back out of the rendered bytes
// is what makes the spec's "verbatim" requirement true by construction:
// whatever the file says is exactly what the manifest says, and if
// RenderSkillMD ever gains fields the extension follows automatically.
// (Which fields exist today is deliberate: name carries the skill id, not
// the display name — same as every mounted skill reads. Do not "fix" it
// here; that would change the mounted file for every agent.)
func parseSkillFrontmatter(rendered string) (map[string]any, error) {
	unquoted, ok := strings.CutPrefix(rendered, "---\n")
	if !ok {
		return nil, fmt.Errorf("rendered SKILL.md does not open with frontmatter")
	}
	fmText, _, found := strings.Cut(unquoted, "\n---\n")
	if !found {
		return nil, fmt.Errorf("rendered SKILL.md has no closing frontmatter fence")
	}
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
		return nil, fmt.Errorf("rendered SKILL.md frontmatter is not valid YAML: %w", err)
	}
	return fm, nil
}

// --- the resources/read half ---------------------------------------------

// skillResourceTemplate is the URI template resources/read matches
// skill://<id>/SKILL.md against. mcp-go v1.2.1's uritemplate matcher accepts
// the scheme-plus-empty-authority shape (verified against yosida95/
// uritemplate v3.0.2).
func skillResourceTemplate() mcp.ResourceTemplate {
	return mcp.NewResourceTemplate(skillURIPrefix+"{id}"+skillURISuffix, "Ainsel skill SKILL.md")
}

// skillTemplateVar extracts the {id} variable a matched template produced.
// mcp-go stores yosida95/uritemplate match values as []string, but a
// handler registered with a plain string must work too, so both spellings
// are accepted.
func skillTemplateVar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []string:
		if len(t) == 1 {
			return t[0]
		}
	}
	return ""
}

// readSkillResource serves a SKILL.md for resources/read. The bytes are the
// RenderSkillMD output — the same string skills/get's digest covers — so a
// conforming host's verification passes by construction.
func readSkillResource(d SkillDiscovery) server.ResourceTemplateHandlerFunc {
	return func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		id := skillTemplateVar(req.Params.Arguments["id"])
		if id == "" || !skills.ValidID.MatchString(id) {
			return nil, fmt.Errorf("%w: no skill with id %q", server.ErrResourceNotFound, req.Params.URI)
		}
		sk, err := d.Get(ctx, id)
		if err != nil {
			if errors.Is(err, skills.ErrNotFound) {
				return nil, fmt.Errorf("%w: no skill with id %q", server.ErrResourceNotFound, id)
			}
			return nil, err
		}
		return []mcp.ResourceContents{
			mcp.TextResourceContents{
				URI:      req.Params.URI,
				MIMEType: skillResourceMIMEType,
				Text:     skills.RenderSkillMD(sk),
			},
		}, nil
	}
}
