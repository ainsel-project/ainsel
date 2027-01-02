// Package egress is the agent egress allow-list vocabulary shared by the hub,
// which stores and combines the lists, and the egress proxy, which enforces the
// result (issue #478).
//
// There are three levels: the platform, the agent's groups and the agent
// itself. Each holds a List. An empty List allows everything at its level, so
// a platform, group and agent with no lists leave the agent free to reach any
// HTTPS destination. Each level can only narrow what the levels above it allow:
//
//	groupAllowed(d) = no groups, OR any of the agent's groups allows d
//	                  (a group with an empty list allows everything)
//	effective(d)    = platform allows d AND groupAllowed(d) AND agent allows d
//
// A domain entry matches itself and every subdomain: "github.com" allows
// "api.github.com". There is no exact-match form, which is the semantics the
// chart-level allow-list (issue #356) had.
package egress

import (
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
)

// Presets are named domain sets an admin can switch on instead of typing the
// domains. Each preset lists only domains whose whole subtree is acceptable,
// because an entry always matches its subdomains too.
var Presets = map[string][]string{
	"github": {
		"github.com",
		"api.github.com",
		"codeload.github.com",
		"githubusercontent.com",
		"objects.githubusercontent.com",
		"raw.githubusercontent.com",
	},
	"npm":     {"registry.npmjs.org", "registry.yarnpkg.com"},
	"goproxy": {"proxy.golang.org", "sum.golang.org"},
	"pypi":    {"pypi.org", "files.pythonhosted.org"},
	"crates":  {"crates.io", "static.crates.io", "index.crates.io"},
}

// PresetNames returns the preset names, sorted.
func PresetNames() []string {
	names := make([]string, 0, len(Presets))
	for name := range Presets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// List is one level's allow-list: free-form domains plus preset names. Both
// empty means the level allows everything.
type List struct {
	Domains []string `json:"domains"`
	Presets []string `json:"presets"`
}

// Empty reports whether the list allows everything at its level.
func (l List) Empty() bool { return len(l.Domains) == 0 && len(l.Presets) == 0 }

// Normalize returns the list in canonical form, or an error naming the first
// entry that is not a domain or not a known preset. Domains are lowercased,
// lose a leading or trailing dot, and are deduplicated and sorted, as are the
// presets. An entry is refused rather than ignored: a typo that silently
// matched nothing would read as "the agent may reach this" in the console and
// deny it in the proxy.
func (l List) Normalize() (List, error) {
	out := List{Domains: []string{}, Presets: []string{}}
	for _, raw := range l.Domains {
		d, err := NormalizeDomain(raw)
		if err != nil {
			return List{}, err
		}
		out.Domains = append(out.Domains, d)
	}
	for _, raw := range l.Presets {
		p := strings.ToLower(strings.TrimSpace(raw))
		if _, ok := Presets[p]; !ok {
			return List{}, fmt.Errorf("unknown preset %q (known: %s)", raw, strings.Join(PresetNames(), ", "))
		}
		out.Presets = append(out.Presets, p)
	}
	sort.Strings(out.Domains)
	sort.Strings(out.Presets)
	out.Domains = slices.Compact(out.Domains)
	out.Presets = slices.Compact(out.Presets)
	return out, nil
}

// NormalizeDomain returns the canonical form of one domain entry: lowercase,
// no leading or trailing dot. It refuses anything that is not a host name — a
// URL, a port, a wildcard, an IP address — and says what to write instead.
func NormalizeDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.TrimPrefix(d, ".")
	d = strings.TrimSuffix(d, ".")
	switch {
	case d == "":
		return "", fmt.Errorf("empty domain entry")
	case strings.Contains(d, "://"), strings.ContainsAny(d, "/:"):
		return "", fmt.Errorf("domain %q: write the host name only, without scheme, port or path", raw)
	case strings.Contains(d, "*"):
		return "", fmt.Errorf("domain %q: no wildcards — an entry already matches every subdomain, so write %q", raw, strings.TrimPrefix(strings.TrimPrefix(d, "*"), "."))
	case net.ParseIP(d) != nil:
		return "", fmt.Errorf("domain %q: IP addresses are not supported, only host names", raw)
	case len(d) > 253:
		return "", fmt.Errorf("domain %q: longer than 253 characters", raw)
	}
	for _, label := range strings.Split(d, ".") {
		if !validLabel(label) {
			return "", fmt.Errorf("domain %q: %q is not a valid DNS label", raw, label)
		}
	}
	return d, nil
}

func validLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// Expand returns the list's domains with its presets resolved, deduplicated,
// sorted, and with every entry dropped that another entry already covers
// ("api.github.com" goes when "github.com" is there). The list must be
// normalized; unknown presets are skipped.
func (l List) Expand() []string {
	var all []string
	all = append(all, l.Domains...)
	for _, p := range l.Presets {
		all = append(all, Presets[p]...)
	}
	return minimal(all)
}

// Effective is what an agent can actually reach: everything, or the hosts the
// listed domains cover.
type Effective struct {
	AllowAll bool     `json:"allowAll"`
	Domains  []string `json:"domains"`
}

// Allows reports whether host may be reached under the effective policy.
func (e Effective) Allows(host string) bool {
	if e.AllowAll {
		return true
	}
	return MatchesAny(host, e.Domains)
}

// Combine computes an agent's effective policy from the platform list, the
// lists of the groups it belongs to, and its own list. All lists must be
// normalized.
func Combine(platform List, groups []List, agent List) Effective {
	// levels holds the levels that restrict anything; a level that allows all
	// does not narrow the result and is left out.
	levels := [][]string{}
	if !platform.Empty() {
		levels = append(levels, platform.Expand())
	}
	if g := groupUnion(groups); g != nil {
		levels = append(levels, g)
	}
	if !agent.Empty() {
		levels = append(levels, agent.Expand())
	}
	if len(levels) == 0 {
		return Effective{AllowAll: true, Domains: []string{}}
	}
	result := levels[0]
	for _, next := range levels[1:] {
		result = intersect(result, next)
	}
	if result == nil {
		result = []string{}
	}
	return Effective{Domains: result}
}

// groupUnion is the group level: nil (allow all) when the agent is in no group
// or any of its groups has an empty list, else the union of the groups' lists.
func groupUnion(groups []List) []string {
	if len(groups) == 0 {
		return nil
	}
	var all []string
	for _, g := range groups {
		if g.Empty() {
			return nil
		}
		all = append(all, g.Expand()...)
	}
	return minimal(all)
}

// intersect returns the domains both sets allow. Each entry stands for a
// subtree, and two subtrees overlap only when one contains the other, in which
// case the overlap is the deeper one.
func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		for _, y := range b {
			switch {
			case Matches(x, y):
				out = append(out, x)
			case Matches(y, x):
				out = append(out, y)
			}
		}
	}
	return minimal(out)
}

// minimal deduplicates and sorts domains and drops every entry another entry
// covers.
func minimal(domains []string) []string {
	sorted := slices.Clone(domains)
	sort.Strings(sorted)
	sorted = slices.Compact(sorted)
	out := []string{}
	for _, d := range sorted {
		covered := false
		for _, other := range sorted {
			if other != d && Matches(d, other) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, d)
		}
	}
	return out
}

// Matches reports whether host is domain or one of its subdomains. host is
// compared case-insensitively and may carry a trailing dot; domain must be
// normalized.
func Matches(host, domain string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	return h == domain || strings.HasSuffix(h, "."+domain)
}

// MatchesAny reports whether host matches any of the domains.
func MatchesAny(host string, domains []string) bool {
	for _, d := range domains {
		if Matches(host, d) {
			return true
		}
	}
	return false
}

// AgentPolicy is the hub's answer to the egress proxy for one agent: who the
// verified caller is, and what it may reach.
type AgentPolicy struct {
	Agent string `json:"agent"`
	Effective
}

// InternalPath is the hub route the egress proxy reads an agent's policy
// from, authenticated with that agent's own token.
func InternalPath(agent string) string {
	return "/api/internal/agents/" + agent + "/egress"
}
