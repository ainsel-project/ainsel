// Package plugin parses and validates the AInsel plugin manifest — the
// well-known document (`GET /ainsel-plugin.json`) a plugin image serves to
// describe itself: identity, the plugin API version it targets, its UI bundle,
// its backend base path, its MCP endpoint and the audience of its tools, the
// skills it contributes, and the AInsel permissions it asks for.
//
// The reconciler that installs a Plugin resource and the hub that serves the
// console both need the exact same reading of this document, so the schema,
// the permission/slot vocabulary and the compatibility rule live here instead
// of being duplicated in each consumer.
//
// Only the standard library is used: this package is imported by the hub, by
// operators, and by anything else that must judge a manifest without pulling
// in Kubernetes dependencies.
package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HostAPIVersion is the plugin API version this build of AInsel implements.
// It is the host side of Compatible: a manifest targeting a newer minor than
// this is incompatible.
//
// 1.2 adds the signed caller context: the hub signs X-Ainsel-Context-Token
// with the plugin's own key from its key Secret, and a plugin declaring 1.2
// verifies the caller from the token instead of trusting the network. The
// minor bump is purely additive — plugins below 1.2 keep the unsigned
// context headers and the hub keeps serving them.
const HostAPIVersion = "1.2"

// PageVisibilityAdmin is the visibility value for pages that should only be
// accessible to administrators.
const PageVisibilityAdmin = "admin"

// Tool audiences. A plugin declares the audience of each of its MCP tools so
// the host knows where the tool may be exposed: agent tools are reachable only
// through the agent runtime's MCP endpoint, operator tools only through
// AInsel's own MCP server, and both tools through either. A tool the manifest
// does not list is treated as AudienceBoth.
const (
	AudienceAgent    = "agent"
	AudienceOperator = "operator"
	AudienceBoth     = "both"
)

// MaxSkills caps how many skills a manifest may declare, and
// MaxSkillDescriptionLength caps one skill's description. Both are bounds on
// untrusted input: the rows these produce are rendered in the console and the
// agent runtime, so a plugin cannot inflate either.
const (
	MaxSkills                 = 20
	MaxSkillDescriptionLength = 500
)

// ManifestPath is the path a plugin serves its manifest at, relative to the
// root of its in-cluster Service.
const ManifestPath = "/ainsel-plugin.json"

// MaxManifestBytes caps how much of a manifest body a fetcher will accept.
// Plugins are untrusted code, so the cap is enforced before parsing.
const MaxManifestBytes = 256 << 10

// Permissions is the closed v1 vocabulary of AInsel permissions a manifest may
// declare. Anything else is rejected, so a plugin cannot silently widen what it
// asks for by inventing a name. Entries are grouped by resource, read before
// write within each resource.
var Permissions = []string{
	"agents:read",
	"agents:write",
	"agent-images:read",
	"agent-images:write",
	"connectors:read",
	"connectors:write",
	"invocations:read",
	// llm:check gates POST /api/v1/llm/check. Write-side even though it
	// creates nothing: a check spends a stored provider API key and quota.
	"llm:check",
	"mcp-servers:read",
	"mcp-servers:write",
	"observability:read",
	"personas:read",
	"personas:write",
	"skills:read",
	"skills:write",
	"triggers:read",
	"triggers:write",
}

// Slots is the closed v1 vocabulary of console extension points a manifest may
// fill. Slot keys outside this set are rejected.
var Slots = []string{
	"observability.section",
	"invocation.panel",
	"agent.panel",
	"persona.panel",
}

// idPattern is the plugin id shape: a lowercase slug that is safe to use as a
// URL segment and as a tool-name prefix. It must end alphanumeric — the id is
// also the Plugin object's name, and a Kubernetes name may not end in '-'
// (the hub's install validation uses the same pattern).
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}[a-z0-9]$`)

// componentNamePattern matches a valid JavaScript export name: must start with
// a letter, underscore, or dollar sign, and continue with alphanumerics,
// underscores, or dollar signs.
var componentNamePattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// skillNamePattern is the skill name shape: a lowercase slug, safe to embed in
// the registry row id (<plugin id>-<skill name>) and in a URL segment.
var skillNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,48}[a-z0-9]$`)

// audiences is the closed vocabulary of mcp.audience values.
var audiences = []string{AudienceAgent, AudienceOperator, AudienceBoth}

// Manifest is a parsed plugin manifest. Only identity fields and pluginApi are
// required; the ui, api and mcp specs and the skills list are each optional and
// nil when absent.
type Manifest struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"displayName"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	PluginAPI   string   `json:"pluginApi"`
	UI          *UISpec  `json:"ui,omitempty"`
	API         *APISpec `json:"api,omitempty"`
	MCP         *MCPSpec `json:"mcp,omitempty"`

	// Skills are the skill documents the plugin contributes to the platform
	// skill registry. Names are unique slugs and their paths follow the same
	// rules as every other manifest path.
	Skills []SkillSpec `json:"skills,omitempty"`

	// Permissions are the AInsel permissions the plugin needs. Every entry
	// must be in Permissions; the admin grants them on install.
	Permissions []string `json:"permissions,omitempty"`
}

// UISpec describes the console extension a plugin contributes: the ES module
// to load, the pages it owns, and the slots it fills.
type UISpec struct {
	// Entry is the plugin-relative path of its UI bundle, e.g.
	// "/plugins/mem0/index.js".
	Entry string `json:"entry"`

	// Pages are navigation entries rendered under the plugin's namespace.
	Pages []Page `json:"pages,omitempty"`

	// Slots maps a slot id (see Slots) to the exported component name that
	// fills it.
	Slots map[string]string `json:"slots,omitempty"`
}

// Page is one navigation entry contributed by a plugin.
type Page struct {
	// Path is the route path, relative to the plugin's namespace.
	Path string `json:"path"`

	// Label is the navigation text shown in the console sidebar.
	Label string `json:"label"`

	// Section groups the page under a navigation heading.
	Section string `json:"section,omitempty"`

	// Icon names an icon from the console's icon set.
	Icon string `json:"icon,omitempty"`

	// Component is the exported name of the component that renders this page.
	// If empty, the module's default export is used.
	Component string `json:"component,omitempty"`

	// Visibility controls who can access this page. Empty string means public;
	// "admin" means administrators only.
	Visibility string `json:"visibility,omitempty"`
}

// APISpec marks that a plugin exposes a backend API, reachable only through
// the hub proxy.
type APISpec struct {
	// BasePath is the plugin-relative prefix the API is served under.
	BasePath string `json:"basePath"`
}

// MCPSpec marks that a plugin exposes an MCP endpoint over streamable HTTP.
type MCPSpec struct {
	// Path is the plugin-relative path of the MCP endpoint.
	Path string `json:"path"`

	// Audience maps a tool name to the audience allowed to see and call it:
	// "agent", "operator" or "both". Tools absent from the map are "both".
	Audience map[string]string `json:"audience,omitempty"`
}

// SkillSpec is one skill document a plugin contributes, served by the plugin
// itself and registered as a platform skill owned by that plugin.
type SkillSpec struct {
	// Name is the skill's slug, unique within the manifest.
	Name string `json:"name"`

	// Description is the one-line summary shown in the skill list, at most
	// MaxSkillDescriptionLength characters.
	Description string `json:"description"`

	// Path is the plugin-relative path the skill body is served at.
	Path string `json:"path"`
}

// Parse decodes a manifest body and validates it. It rejects bodies larger
// than MaxManifestBytes, input that is not JSON, and unknown fields — a
// manifest must not carry keys this package does not understand, because they
// would be silently dropped. The decoded manifest is returned only when it is
// valid.
func Parse(data []byte) (*Manifest, error) {
	if len(data) > MaxManifestBytes {
		return nil, fmt.Errorf("plugin: manifest too large: %d bytes, maximum is %d bytes",
			len(data), MaxManifestBytes)
	}

	// Label malformed input as invalid JSON up front, with the decoder's
	// positional detail. Doing it here keeps the strict decode below free to
	// report schema problems ("unknown field") with their own wording.
	if !json.Valid(data) {
		var discard any
		if err := json.Unmarshal(data, &discard); err != nil {
			return nil, fmt.Errorf("plugin: invalid JSON manifest: %w", err)
		}
		return nil, errors.New("plugin: invalid JSON manifest")
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("plugin: cannot decode manifest: %w", err)
	}

	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks a manifest against the platform rules and returns every
// problem it found, joined into one error (see errors.Join) so a plugin author
// sees all of them at once.
func (m *Manifest) Validate() error {
	var errs []error

	if !idPattern.MatchString(m.ID) {
		errs = append(errs, fmt.Errorf("plugin: invalid id %q: must match %s", m.ID, idPattern))
	}
	if strings.TrimSpace(m.DisplayName) == "" {
		errs = append(errs, errors.New("plugin: displayName is required"))
	}
	if strings.TrimSpace(m.Version) == "" {
		errs = append(errs, errors.New("plugin: version is required"))
	}
	if _, _, verr := parseAPIVersion(m.PluginAPI); verr != nil {
		errs = append(errs, fmt.Errorf("plugin: invalid pluginApi %q: %w", m.PluginAPI, verr))
	}

	for _, p := range m.Permissions {
		if !slices.Contains(Permissions, p) {
			errs = append(errs, fmt.Errorf("plugin: unknown permission %q: not in the v1 permission vocabulary", p))
		}
	}

	if m.UI != nil {
		errs = append(errs, validatePath("ui.entry", m.UI.Entry))

		seen := make(map[string]bool, len(m.UI.Pages))
		for i, page := range m.UI.Pages {
			errs = append(errs, validatePath(fmt.Sprintf("ui.pages[%d].path", i), page.Path))
			if page.Path == "" {
				continue
			}
			if seen[page.Path] {
				errs = append(errs, fmt.Errorf("plugin: duplicate page path %q: page paths must be unique", page.Path))
			}
			seen[page.Path] = true

			// Validate component name if provided
			if page.Component != "" && !componentNamePattern.MatchString(page.Component) {
				errs = append(errs, fmt.Errorf("plugin: invalid ui.pages[%d].component %q: must match %s", i, page.Component, componentNamePattern))
			}

			// Validate visibility value
			if page.Visibility != "" && page.Visibility != PageVisibilityAdmin {
				errs = append(errs, fmt.Errorf("plugin: invalid ui.pages[%d].visibility %q: must be empty or %q", i, page.Visibility, PageVisibilityAdmin))
			}
		}

		// Slots is a map, so iterate its keys in sorted order: Validate's
		// error is stored verbatim on the Plugin status by the reconciler,
		// and a message whose parts flap between reconciles because Go
		// randomised map order would look like the plugin kept changing.
		for _, slot := range sortedKeys(m.UI.Slots) {
			if !slices.Contains(Slots, slot) {
				errs = append(errs, fmt.Errorf("plugin: unknown slot %q: not in the v1 slot vocabulary", slot))
			}
		}
	}

	if m.API != nil {
		errs = append(errs, validatePath("api.basePath", m.API.BasePath))
	}
	if m.MCP != nil {
		errs = append(errs, validatePath("mcp.path", m.MCP.Path))

		// Audience is a map, so iterate its keys in sorted order for the same
		// reason as Slots: the message is stored verbatim on the Plugin status.
		for _, tool := range sortedKeys(m.MCP.Audience) {
			if tool == "" {
				errs = append(errs, fmt.Errorf("plugin: invalid %s: tool name is required", audienceField(tool)))
				continue
			}
			if !slices.Contains(audiences, m.MCP.Audience[tool]) {
				errs = append(errs, fmt.Errorf("plugin: invalid %s value %q: must be %q, %q, or %q",
					audienceField(tool), m.MCP.Audience[tool], AudienceAgent, AudienceOperator, AudienceBoth))
			}
		}
	}

	if len(m.Skills) > MaxSkills {
		errs = append(errs, fmt.Errorf("plugin: too many skills: %d, maximum is %d", len(m.Skills), MaxSkills))
	}
	seenSkills := make(map[string]bool, len(m.Skills))
	for i, sk := range m.Skills {
		if !skillNamePattern.MatchString(sk.Name) {
			errs = append(errs, fmt.Errorf("plugin: invalid skills[%d].name %q: must match %s", i, sk.Name, skillNamePattern))
		} else if seenSkills[sk.Name] {
			errs = append(errs, fmt.Errorf("plugin: duplicate skill name %q: skill names must be unique", sk.Name))
		}
		seenSkills[sk.Name] = true

		if n := utf8.RuneCountInString(sk.Description); n > MaxSkillDescriptionLength {
			errs = append(errs, fmt.Errorf("plugin: invalid skills[%d].description: must be at most %d characters, got %d",
				i, MaxSkillDescriptionLength, n))
		}

		errs = append(errs, validatePath(fmt.Sprintf("skills[%d].path", i), sk.Path))
	}

	return errors.Join(errs...)
}

// audienceField names the manifest field declaring one tool's audience, in the
// shape used by every other validation message.
func audienceField(tool string) string {
	return fmt.Sprintf("mcp.audience[%q]", tool)
}

// ToolAudience returns the audience declared for tool: the value from
// mcp.audience when the manifest lists it, and AudienceBoth otherwise —
// including for a manifest with no MCP spec at all, so callers never have to
// branch on it.
func (m *Manifest) ToolAudience(tool string) string {
	if m == nil || m.MCP == nil {
		return AudienceBoth
	}
	if audience, ok := m.MCP.Audience[tool]; ok {
		return audience
	}
	return AudienceBoth
}

// Compatible reports whether a manifest targeting pluginAPI can run against a
// host implementing the host version: the majors must be equal and the
// manifest's minor must not exceed the host's minor. Both versions must be
// "MAJOR.MINOR".
func Compatible(pluginAPI, host string) (bool, error) {
	pluginMajor, pluginMinor, err := parseAPIVersion(pluginAPI)
	if err != nil {
		return false, fmt.Errorf("plugin: invalid pluginApi %q: %w", pluginAPI, err)
	}
	hostMajor, hostMinor, err := parseAPIVersion(host)
	if err != nil {
		return false, fmt.Errorf("plugin: invalid host plugin api version %q: %w", host, err)
	}
	return pluginMajor == hostMajor && pluginMinor <= hostMinor, nil
}

// MissingApprovals returns the entries of declared that are not in approved —
// that is, what still needs an admin's approval. Duplicates are collapsed and
// the result is sorted, so it is stable enough to store or compare.
func MissingApprovals(declared, approved []string) []string {
	granted := make(map[string]struct{}, len(approved))
	for _, a := range approved {
		granted[a] = struct{}{}
	}

	var missing []string
	seen := make(map[string]struct{}, len(declared))
	for _, d := range declared {
		if _, ok := granted[d]; ok {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		missing = append(missing, d)
	}
	sort.Strings(missing)
	return missing
}

// sortedKeys returns the keys of m in ascending order, for deterministic
// iteration over a map.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// parseAPIVersion splits a "MAJOR.MINOR" version into its parts. Both parts
// must be plain non-negative decimal numbers — no patch component, no
// prerelease suffix, no sign.
func parseAPIVersion(v string) (major, minor int, err error) {
	parts := strings.Split(v, ".")
	if len(parts) != 2 {
		return 0, 0, errors.New(`must be "MAJOR.MINOR"`)
	}
	if major, err = parseVersionPart(parts[0]); err != nil {
		return 0, 0, fmt.Errorf("major %q: %w", parts[0], err)
	}
	if minor, err = parseVersionPart(parts[1]); err != nil {
		return 0, 0, fmt.Errorf("minor %q: %w", parts[1], err)
	}
	return major, minor, nil
}

func parseVersionPart(s string) (int, error) {
	if s == "" {
		return 0, errors.New("is empty")
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, errors.New("must be a non-negative integer")
	}
	// Guaranteed to fit an int by the digit check above unless the number is
	// absurdly long, which Atoi reports as a range error.
	return strconv.Atoi(s)
}

// validatePath checks one path-ish manifest field. Paths are plugin-relative
// and are later joined onto a mount prefix or used as a route, so they must be
// absolute-within-the-plugin and must not escape via "..". A nil spec is not
// passed here at all: an empty path is only rejected once its parent spec is
// present. Allowed characters are A-Z a-z 0-9 . _ ~ - /. Rejected: % (any
// encoding), \, .. or . segments, empty segments (//), ? or # in path. A
// single trailing / is allowed for basePath.
func validatePath(field, path string) error {
	if path == "" {
		return fmt.Errorf("plugin: %s is required", field)
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("plugin: invalid %s %q: must start with %q", field, path, "/")
	}

	// Reject % outright to prevent encoded traversal
	if strings.Contains(path, "%") {
		return fmt.Errorf("plugin: invalid %s %q: invalid character", field, path)
	}

	// Reject ? and #
	if strings.ContainsAny(path, "?#") {
		return fmt.Errorf("plugin: invalid %s %q: invalid character", field, path)
	}

	// Reject backslash
	if strings.Contains(path, "\\") {
		return fmt.Errorf("plugin: invalid %s %q: invalid character", field, path)
	}

	// Reject double slashes (empty segments)
	if strings.Contains(path, "//") {
		return fmt.Errorf("plugin: invalid %s %q: invalid path", field, path)
	}

	// Check characters - allowed: A-Z a-z 0-9 . _ ~ - /
	for _, r := range path {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '~' || r == '-' || r == '/':
		default:
			// Invalid character (space, non-ASCII, etc.)
			return fmt.Errorf("plugin: invalid %s %q: invalid character", field, path)
		}
	}

	// Check segments for . and .. (and empty trailing / for non-basePath)
	// For basePath, allow a single trailing /
	checkPath := path
	if strings.HasSuffix(path, "/") && field == "api.basePath" {
		checkPath = path[:len(path)-1]
	}

	segments := strings.Split(checkPath, "/")
	for _, seg := range segments {
		// Skip empty segments (from leading /)
		if seg == "" {
			continue
		}
		// . segment is invalid
		if seg == "." {
			return fmt.Errorf("plugin: invalid %s %q: must not contain %q", field, path, ".")
		}
		// .. segment is invalid
		if seg == ".." {
			return fmt.Errorf("plugin: invalid %s %q: must not contain %q", field, path, "..")
		}
	}

	return nil
}

// AtLeast reports whether the manifest's pluginApi version is at least
// version — both must be "MAJOR.MINOR". The hub uses it to recognise the
// plugins that opted into the signed caller context (pluginApi >= 1.2) and
// can therefore be refused routing rather than forwarded to unverified.
func AtLeast(pluginAPI, version string) (bool, error) {
	pm, pn, err := parseAPIVersion(pluginAPI)
	if err != nil {
		return false, fmt.Errorf("plugin: invalid pluginApi %q: %w", pluginAPI, err)
	}
	vm, vn, err := parseAPIVersion(version)
	if err != nil {
		return false, fmt.Errorf("plugin: invalid version %q: %w", version, err)
	}
	if pm != vm {
		return pm > vm, nil
	}
	return pn >= vn, nil
}
