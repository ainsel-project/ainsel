package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/ainsel-project/ainsel/services/hub/internal/skills"
)

// --- helpers ---------------------------------------------------------------

// trickyDescription is the RenderSkillMD escaping case: a plain YAML scalar
// breaks on ": " and on bare quotes, and this is how skill descriptions are
// routinely written. Every test that compares bytes across surfaces uses it,
// because that is where a second renderer would drift.
const trickyDescription = `Reads pull requests: metadata, "quotes", and a backslash \\ inside`

func extensionFixture() *stubDiscovery {
	return &stubDiscovery{
		all: []skills.SkillSummary{
			{ID: "pr-reader", Name: "PR Reader", Description: trickyDescription, Tags: []string{"git"}},
			{ID: "hint-ladder", Name: "Hint Ladder", Description: "Graduated hint sequences", Tags: []string{"education"}},
		},
		byID: map[string]*skills.Skill{
			"pr-reader":   {ID: "pr-reader", Name: "PR Reader", Description: trickyDescription, Body: "body A\nline two", Tags: []string{"git"}},
			"hint-ladder": {ID: "hint-ladder", Name: "Hint Ladder", Description: "Graduated hint sequences", Body: "second body", Tags: []string{"education"}},
		},
	}
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// postSkillRPC sends a raw JSON-RPC request through the full catalogue stack
// the way a host would: as an application/json POST with the catalogue token.
func postSkillRPC(t *testing.T, h http.Handler, req string) (rpcResponse, http.Header, int) {
	t.Helper()
	httpReq := httptest.NewRequest(http.MethodPost, skillMCPPath, strings.NewReader(req))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	httpReq.Header.Set("X-Internal-Token", catalogueToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httpReq)
	var parsed rpcResponse
	body := rec.Body.Bytes()
	if len(body) > 0 && body[0] == '{' {
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("response is not a JSON object: %v\n%s", err, body)
		}
	}
	return parsed, rec.Header(), rec.Code
}

func mustResult[T any](t *testing.T, resp rpcResponse) T {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	var out T
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("result does not decode: %v\n%s", err, resp.Result)
	}
	return out
}

func rpcReq(id int, method string, params any) string {
	var p string
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			panic(err)
		}
		p = string(b)
	} else {
		p = "{}"
	}
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, p)
}

// --- the acceptance anchor: one skill, byte-identical on every surface -----

// TestSkillExtensionByteIdentityAcrossSurfaces is the crown jewel: the
// skills/list digest, the bytes resources/read returns, the get_skill tool
// result, and RenderSkillMD itself must all agree byte for byte for a skill
// whose description contains ": " and quotes — the %q escaping case. This is
// what a conforming host verifies before it will use served content, and
// the failure mode it prevents is "works when mounted, subtly broken when
// fetched".
func TestSkillExtensionByteIdentityAcrossSurfaces(t *testing.T) {
	d := extensionFixture()
	want := skills.RenderSkillMD(d.byID["pr-reader"])

	// Surface 1: RenderSkillMD itself.
	sum := sha256.Sum256([]byte(want))
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])

	// Surface 2: skills/list manifest (digest, size, frontmatter).
	h := skillCatalogueHandler(d)
	resp, _, _ := postSkillRPC(t, h, rpcReq(1, "skills/list", nil))
	list := mustResult[struct {
		ResultType string `json:"resultType"`
		Skills     []struct {
			URI         string         `json:"uri"`
			Frontmatter map[string]any `json:"frontmatter"`
			Resources   []struct {
				URI    string `json:"uri"`
				Digest string `json:"digest"`
				Size   int    `json:"size"`
			} `json:"resources"`
		} `json:"skills"`
		TTLMS      int    `json:"ttlMs"`
		CacheScope string `json:"cacheScope"`
	}](t, resp)

	if list.ResultType != "complete" || list.TTLMS != skillCacheTTLMs || list.CacheScope != "private" {
		t.Errorf("list caching/meta fields: resultType=%q ttlMs=%d cacheScope=%q, want complete/%d/private",
			list.ResultType, list.TTLMS, list.CacheScope, skillCacheTTLMs)
	}
	var entry *struct {
		URI         string         `json:"uri"`
		Frontmatter map[string]any `json:"frontmatter"`
		Resources   []struct {
			URI    string `json:"uri"`
			Digest string `json:"digest"`
			Size   int    `json:"size"`
		} `json:"resources"`
	}
	for i, s := range list.Skills {
		if s.URI == "skill://pr-reader/SKILL.md" {
			entry = &list.Skills[i]
		}
	}
	if entry == nil {
		t.Fatalf("skills/list did not include skill://pr-reader/SKILL.md: %+v", list.Skills)
	}
	if len(entry.Resources) != 1 {
		t.Fatalf("single-file skill must carry a one-entry manifest, got %d", len(entry.Resources))
	}
	gotDigest := entry.Resources[0].Digest
	if gotDigest != wantDigest {
		t.Errorf("skills/list digest = %s, want %s", gotDigest, wantDigest)
	}
	if entry.Resources[0].Size != len(want) {
		t.Errorf("skills/list size = %d, want %d", entry.Resources[0].Size, len(want))
	}
	if entry.Resources[0].URI != entry.URI {
		t.Errorf("manifest must list the SKILL.md itself: %q vs %q", entry.Resources[0].URI, entry.URI)
	}
	// Frontmatter is parsed back out of the rendered bytes, so the tricky
	// description must survive the %q round-trip intact — and the final URI
	// segment must equal frontmatter.name (spec MUST), which for us is the id.
	if fm, _ := entry.Frontmatter["description"].(string); fm != trickyDescription {
		t.Errorf("frontmatter description = %q, want %q", fm, trickyDescription)
	}
	if fm, _ := entry.Frontmatter["name"].(string); fm != "pr-reader" {
		t.Errorf("frontmatter name = %q, want the skill id %q", fm, "pr-reader")
	}

	// Surface 3: resources/read (over the real MCP protocol, through mcp-go).
	cc := connectCatalogue(t, d, catalogueToken)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	read, err := cc.c.ReadResource(ctx, mcp.ReadResourceRequest{
		Params: mcp.ReadResourceParams{URI: "skill://pr-reader/SKILL.md"},
	})
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	if len(read.Contents) != 1 {
		t.Fatalf("want exactly one content item, got %d", len(read.Contents))
	}
	tc, ok := read.Contents[0].(mcp.TextResourceContents)
	if !ok {
		t.Fatalf("content is %T, want text", read.Contents[0])
	}
	if tc.Text != want {
		t.Errorf("resources/read bytes differ from RenderSkillMD:\n got %q\nwant %q", tc.Text, want)
	}
	readSum := sha256.Sum256([]byte(tc.Text))
	if got := "sha256:" + hex.EncodeToString(readSum[:]); got != wantDigest {
		t.Errorf("sha256(resources/read bytes) = %s, manifest says %s", got, wantDigest)
	}

	// Surface 4: the get_skill tool, unchanged and still byte-identical.
	toolText := textOf(t, cc.call(t, "get_skill", map[string]any{"id": "pr-reader"}))
	if toolText != want {
		t.Errorf("get_skill bytes differ from RenderSkillMD:\n got %q\nwant %q", toolText, want)
	}
}

// --- capability advertisement ----------------------------------------------

func TestCatalogueAdvertisesSkillsExtension(t *testing.T) {
	s := newCatalogueServer(t, extensionFixture(), catalogueToken)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)

	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` +
		mcp.LATEST_PROTOCOL_VERSION + `","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	req := httptest.NewRequest(http.MethodPost, skillMCPPath, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Internal-Token", catalogueToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("initialize: %d %s", rec.Code, rec.Body.String())
	}
	var init struct {
		Result struct {
			Capabilities struct {
				Resources  *json.RawMessage `json:"resources"`
				Extensions map[string]struct {
					DirectoryRead *bool `json:"directoryRead"`
				} `json:"extensions"`
			} `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &init); err != nil {
		t.Fatalf("initialize result is not JSON: %v\n%s", err, rec.Body.String())
	}
	if init.Result.Capabilities.Resources == nil {
		t.Error("initialize must advertise the resources capability (skills/read depends on it)")
	}
	ext, ok := init.Result.Capabilities.Extensions[skillsExtensionName]
	if !ok {
		t.Fatalf("initialize must advertise %q; got %+v", skillsExtensionName, init.Result.Capabilities.Extensions)
	}
	if ext.DirectoryRead == nil || *ext.DirectoryRead {
		t.Errorf("directoryRead must be declared false for single-file skills, got %v", ext.DirectoryRead)
	}
}

// --- router behaviour --------------------------------------------------------

func TestSkillsListPaging(t *testing.T) {
	d := &stubDiscovery{byID: map[string]*skills.Skill{}}
	for _, id := range []string{"one", "two", "three", "four", "five"} {
		d.all = append(d.all, skills.SkillSummary{ID: id, Name: strings.ToUpper(id)})
		d.byID[id] = &skills.Skill{ID: id, Description: "d-" + id, Body: "b-" + id}
	}
	h := skillCatalogueHandler(d)

	type page struct {
		Skills     []struct{ URI string } `json:"skills"`
		NextCursor string                 `json:"nextCursor"`
	}
	collect := func(cursor string) page {
		params := map[string]any{"limit": 2}
		if cursor != "" {
			params["cursor"] = cursor
		}
		resp, hdr, code := postSkillRPC(t, h, rpcReq(2, "skills/list", params))
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		if ct := hdr.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		return mustResult[page](t, resp)
	}

	// Paging must walk a deterministic id-ascending order, not the store's
	// created_at DESC default, and the cursor is a keyset cursor over that
	// order: the last id of the page.
	var seen []string
	p := collect("")
	for _, s := range p.Skills {
		seen = append(seen, s.URI)
	}
	if len(p.Skills) != 2 || p.NextCursor == "" {
		t.Fatalf("first page: %d skills, nextCursor=%q", len(p.Skills), p.NextCursor)
	}
	for page := 0; p.NextCursor != ""; page++ {
		if page > 10 {
			t.Fatal("cursor never terminates")
		}
		p = collect(p.NextCursor)
		for _, s := range p.Skills {
			seen = append(seen, s.URI)
		}
	}
	want := []string{
		"skill://five/SKILL.md", "skill://four/SKILL.md", "skill://one/SKILL.md",
		"skill://three/SKILL.md", "skill://two/SKILL.md",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Errorf("paged walk = %v, want id-ascending %v", seen, want)
	}

	// A cursor past the end answers with an empty page, not an error.
	past := base64.RawURLEncoding.EncodeToString([]byte("zzz-past-the-end"))
	resp, _, _ := postSkillRPC(t, h, rpcReq(3, "skills/list", map[string]any{"cursor": past}))
	pEnd := mustResult[page](t, resp)
	if len(pEnd.Skills) != 0 || pEnd.NextCursor != "" {
		t.Errorf("cursor past end: %d skills, nextCursor=%q; want empty page", len(pEnd.Skills), pEnd.NextCursor)
	}

	// A cursor that is not a skill id is invalid params, not a silent restart.
	resp, _, _ = postSkillRPC(t, h, rpcReq(4, "skills/list", map[string]any{"cursor": "not-a-cursor!!"}))
	if resp.Error == nil || resp.Error.Code != jsonRPCInvalidParams {
		t.Errorf("garbage cursor: got %+v, want %d", resp.Error, jsonRPCInvalidParams)
	}
	resp, _, _ = postSkillRPC(t, h, rpcReq(6, "skills/list", map[string]any{"cursor": base64.RawURLEncoding.EncodeToString([]byte("Not A Skill Id"))}))
	if resp.Error == nil || resp.Error.Code != jsonRPCInvalidParams {
		t.Errorf("non-id cursor: got %+v, want %d", resp.Error, jsonRPCInvalidParams)
	}
	// Out-of-range limit is invalid params rather than a silent clamp.
	resp, _, _ = postSkillRPC(t, h, rpcReq(5, "skills/list", map[string]any{"limit": 9999}))
	if resp.Error == nil || resp.Error.Code != jsonRPCInvalidParams {
		t.Errorf("limit=9999: got %+v, want %d", resp.Error, jsonRPCInvalidParams)
	}
}

func TestSkillsListSkipsEntriesDeletedMidPage(t *testing.T) {
	d := extensionFixture()
	// Between the match set and the per-entry Get, "hint-ladder" disappears.
	d.onSearch = func() { delete(d.byID, "hint-ladder") }
	h := skillCatalogueHandler(d)

	resp, _, _ := postSkillRPC(t, h, rpcReq(1, "skills/list", nil))
	list := mustResult[struct {
		Skills []struct {
			URI       string `json:"uri"`
			Resources []struct {
				Digest string `json:"digest"`
				Size   int    `json:"size"`
			} `json:"resources"`
		} `json:"skills"`
	}](t, resp)
	if len(list.Skills) != 1 || list.Skills[0].URI != "skill://pr-reader/SKILL.md" {
		t.Fatalf("deleted-mid-page entry must be skipped without failing the page, got %+v", list.Skills)
	}
	// Entry atomicity: whatever survives is complete — uri, digest, size.
	if len(list.Skills[0].Resources) != 1 || list.Skills[0].Resources[0].Digest == "" || list.Skills[0].Resources[0].Size == 0 {
		t.Errorf("surviving entry is not a complete manifest: %+v", list.Skills[0])
	}
}

func TestSkillsGet(t *testing.T) {
	d := extensionFixture()
	h := skillCatalogueHandler(d)

	cases := []struct {
		name    string
		uri     any
		wantErr int // 0 = expect a result
	}{
		{"known", "skill://pr-reader/SKILL.md", 0},
		{"unknown but well-formed", "skill://ghost/SKILL.md", jsonRPCInvalidParams},
		{"missing SKILL.md suffix", "skill://pr-reader", jsonRPCInvalidParams},
		{"bad scheme", "https://pr-reader/SKILL.md", jsonRPCInvalidParams},
		{"uppercase id", "skill://PR-Reader/SKILL.md", jsonRPCInvalidParams},
		{"injected path", "skill://../../etc/passwd/SKILL.md", jsonRPCInvalidParams},
		{"nested path rejected (single-file skills)", "skill://a/b/SKILL.md", jsonRPCInvalidParams},
		{"empty", "", jsonRPCInvalidParams},
		{"wrong type", 42, jsonRPCInvalidParams},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _, _ := postSkillRPC(t, h, rpcReq(1, "skills/get", map[string]any{"uri": tc.uri}))
			if tc.wantErr != 0 {
				if resp.Error == nil || resp.Error.Code != tc.wantErr {
					t.Fatalf("got %+v, want error %d", resp, tc.wantErr)
				}
				return
			}
			got := mustResult[struct {
				ResultType string `json:"resultType"`
				Skill      struct {
					URI         string         `json:"uri"`
					Frontmatter map[string]any `json:"frontmatter"`
					Resources   []struct {
						Digest string `json:"digest"`
						Size   int    `json:"size"`
					} `json:"resources"`
				} `json:"skill"`
				TTLMS      int    `json:"ttlMs"`
				CacheScope string `json:"cacheScope"`
			}](t, resp)
			if got.ResultType != "complete" || got.TTLMS != skillCacheTTLMs || got.CacheScope != "private" {
				t.Errorf("get result: resultType=%q ttlMs=%d cacheScope=%q, want complete/%d/private",
					got.ResultType, got.TTLMS, got.CacheScope, skillCacheTTLMs)
			}
			if got.Skill.URI != "skill://pr-reader/SKILL.md" {
				t.Errorf("uri = %q", got.Skill.URI)
			}
			want := skills.RenderSkillMD(d.byID["pr-reader"])
			sum := sha256.Sum256([]byte(want))
			if len(got.Skill.Resources) != 1 ||
				got.Skill.Resources[0].Digest != "sha256:"+hex.EncodeToString(sum[:]) ||
				got.Skill.Resources[0].Size != len(want) {
				t.Errorf("entry must match the rendered bytes: %+v", got.Skill.Resources)
			}
		})
	}
}

func TestSkillsGetLoadsUnlistedSkill(t *testing.T) {
	// Hosts MUST be able to load by URI a skill they never saw listed.
	d := extensionFixture()
	d.hidden = map[string]bool{"hint-ladder": true}
	h := skillCatalogueHandler(d)

	resp, _, _ := postSkillRPC(t, h, rpcReq(1, "skills/list", nil))
	list := mustResult[struct {
		Skills []struct{ URI string } `json:"skills"`
	}](t, resp)
	if len(list.Skills) != 1 {
		t.Fatalf("fixture should list exactly one visible skill, got %+v", list.Skills)
	}

	resp, _, _ = postSkillRPC(t, h, rpcReq(2, "skills/get", map[string]any{"uri": "skill://hint-ladder/SKILL.md"}))
	got := mustResult[struct {
		Skill struct {
			URI string `json:"uri"`
		} `json:"skill"`
	}](t, resp)
	if got.Skill.URI != "skill://hint-ladder/SKILL.md" {
		t.Errorf("unlisted skill must still answer skills/get, got %+v", got)
	}
}

// --- pass-through regression -------------------------------------------------

// TestSkillsRouterPassesThroughEverythingElse pins the interception contract:
// every non-skills request is answered byte-identically to the unwrapped
// streamable handler, so mcp-go still owns parse errors, the handshake,
// tools/*, and unknown-method behaviour exactly as before.
func TestSkillsRouterPassesThroughEverythingElse(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + mcp.LATEST_PROTOCOL_VERSION + `","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`},
		{"tools/list", `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`},
		{"tools/call get_skill", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_skill","arguments":{"id":"pr-reader"}}}`},
		{"tools/call search_skills", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_skills","arguments":{"query":"rubric"}}}`},
		{"resources/read", `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"skill://pr-reader/SKILL.md"}}`},
		{"malformed json", `{"jsonrpc":`},
		{"unknown method", `{"jsonrpc":"2.0","id":6,"method":"nope/thing","params":{}}`},
		{"notification without id", `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"skills/list"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d1 := extensionFixture()
			d2 := extensionFixture()
			wrapped := skillCatalogueHandler(d1)
			unwrapped := http.HandlerFunc(skillMCPServer(d2).ServeHTTP)

			post := func(h http.Handler) (int, string, string) {
				req := httptest.NewRequest(http.MethodPost, skillMCPPath, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("X-Internal-Token", catalogueToken)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
			}
			// Deterministic pass-through cases compare byte-for-byte; the
			// two handlers got identical fixtures, so any difference is the
			// router's doing.
			c1, ct1, b1 := post(wrapped)
			c2, ct2, b2 := post(unwrapped)
			if c1 != c2 || b1 != b2 {
				t.Errorf("router changed the response for %q:\n wrapped:   %d %s %s\n unwrapped: %d %s %s",
					tc.name, c1, ct1, b1, c2, ct2, b2)
			}
		})
	}
}

func TestSkillsRouterOnlyInterceptsExactMethods(t *testing.T) {
	// A method that merely looks close must reach mcp-go, which answers
	// METHOD_NOT_FOUND — proving dispatch is on exact names, not prefixes.
	for _, method := range []string{"skills/listing", "skills/list/extra", "other/list", "skill/get"} {
		d := extensionFixture()
		wrapped := skillCatalogueHandler(d)
		unwrapped := http.HandlerFunc(skillMCPServer(d).ServeHTTP)
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{}}`, method)
		post := func(h http.Handler) (int, string) {
			req := httptest.NewRequest(http.MethodPost, skillMCPPath, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("X-Internal-Token", catalogueToken)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec.Code, rec.Body.String()
		}
		c1, b1 := post(wrapped)
		c2, b2 := post(unwrapped)
		if c1 != c2 || b1 != b2 {
			t.Errorf("%q was intercepted: %s vs %s", method, b1, b2)
		}
	}
}

// --- cross-package invariants --------------------------------------------------

// TestSkillURIGrammarMatchesStoreGrammar pins the skill:// URI to the store's
// own id grammar: skills.ValidID is the single expression, so this asserts
// parseSkillURI accepts a URI exactly when its id part satisfies that grammar.
func TestSkillURIGrammarMatchesStoreGrammar(t *testing.T) {
	for _, id := range []string{"a", "pr-reader", "a-b-c", "skill-2", "x9",
		"", "-a", "a-", "a--b", "A", "a_b", "a b", "a/b", "a.b"} {
		uri := skillURIPrefix + id + skillURISuffix
		_, ok := parseSkillURI(uri)
		if ok != skills.ValidID.MatchString(id) {
			t.Errorf("parseSkillURI(%q) accepted=%v but the store grammar says %v", uri, ok, skills.ValidID.MatchString(id))
		}
	}
	// Non-SKILL.md and non-skill shapes never parse, whatever the id.
	for _, uri := range []string{"", "skill://", "skill:///SKILL.md", "skill://x/README.md", "https://x/SKILL.md", "skill://x/SKILL.md/"} {
		if _, ok := parseSkillURI(uri); ok {
			t.Errorf("parseSkillURI(%q) accepted a URI it must reject", uri)
		}
	}
}

// TestSkillsListCursorIsStableUnderFrontInsert is the regression for the
// pagination guarantee the listing documents: a keyset cursor is unaffected by
// a skill whose id sorts before it, where an offset cursor would repeat (or,
// on a delete, skip) an entry mid-walk.
func TestSkillsListCursorIsStableUnderFrontInsert(t *testing.T) {
	d := &stubDiscovery{byID: map[string]*skills.Skill{}}
	for _, id := range []string{"b-one", "c-two", "d-three", "e-four"} {
		d.all = append(d.all, skills.SkillSummary{ID: id})
		d.byID[id] = &skills.Skill{ID: id, Description: "d-" + id, Body: "b-" + id}
	}
	h := skillCatalogueHandler(d)

	type page struct {
		Skills     []struct{ URI string } `json:"skills"`
		NextCursor string                 `json:"nextCursor"`
	}
	collect := func(cursor string) page {
		params := map[string]any{"limit": 2}
		if cursor != "" {
			params["cursor"] = cursor
		}
		resp, _, _ := postSkillRPC(t, h, rpcReq(2, "skills/list", params))
		return mustResult[page](t, resp)
	}

	first := collect("")
	if len(first.Skills) != 2 || first.NextCursor == "" {
		t.Fatalf("first page: %+v", first)
	}
	seen := []string{first.Skills[0].URI, first.Skills[1].URI}

	// Insert a skill whose id sorts before the cursor, then finish the walk.
	d.all = append(d.all, skills.SkillSummary{ID: "a-zero"})
	d.byID["a-zero"] = &skills.Skill{ID: "a-zero", Description: "d-a-zero", Body: "b-a-zero"}
	for p := first; p.NextCursor != ""; {
		p = collect(p.NextCursor)
		for _, s := range p.Skills {
			seen = append(seen, s.URI)
		}
		if len(seen) > 10 {
			t.Fatal("walk does not terminate")
		}
	}
	// The inserted skill sorts before the cursor, so it belongs to the page
	// already served and must not reappear; nothing after the cursor is lost.
	want := []string{
		"skill://b-one/SKILL.md", "skill://c-two/SKILL.md",
		"skill://d-three/SKILL.md", "skill://e-four/SKILL.md",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Errorf("paged walk = %v, want %v", seen, want)
	}
}

// TestSkillsListStoreErrorIsNotEchoedToHost pins that a store failure keeps its
// detail in the hub's log and reaches the MCP host as a generic message, the
// same shape skills/get uses for an unreadable skill.
func TestSkillsListStoreErrorIsNotEchoedToHost(t *testing.T) {
	d := extensionFixture()
	d.searchE = errors.New("dial postgres: connect: connection refused at 10.0.0.7:5432")
	resp, _, _ := postSkillRPC(t, skillCatalogueHandler(d), rpcReq(1, "skills/list", nil))
	if resp.Error == nil || resp.Error.Code != -32603 {
		t.Fatalf("error = %+v, want code -32603", resp.Error)
	}
	if strings.Contains(resp.Error.Message, "postgres") || strings.Contains(resp.Error.Message, "10.0.0.7") {
		t.Errorf("internal detail leaked to the host: %q", resp.Error.Message)
	}
}

// TestSkillsRouterPassesThroughOversizedBody pins the bounded probe: a body the
// router refuses to buffer still reaches mcp-go whole, so a large tools/call is
// answered exactly as it is by the unwrapped streamable handler.
func TestSkillsRouterPassesThroughOversizedBody(t *testing.T) {
	big := strings.Repeat("x", skillRouteProbeLimit+4096)
	body := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_skill","arguments":{"id":"` + big + `"}}}`

	post := func(h http.Handler) (int, string) {
		req := httptest.NewRequest(http.MethodPost, skillMCPPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-Internal-Token", catalogueToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	d1, d2 := extensionFixture(), extensionFixture()
	c1, b1 := post(skillCatalogueHandler(d1))
	c2, b2 := post(http.HandlerFunc(skillMCPServer(d2).ServeHTTP))
	if c1 != c2 || b1 != b2 {
		t.Errorf("router altered the oversized request:\n wrapped:   %d %s\n unwrapped: %d %s", c1, b1, c2, b2)
	}
	if d1.calls != d2.calls {
		t.Errorf("router changed what mcp-go saw: %d searches vs %d", d1.calls, d2.calls)
	}
}
