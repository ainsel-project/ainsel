package egress

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	got, err := List{
		Domains: []string{" GitHub.com ", ".example.org", "example.org.", "api.example.org"},
		Presets: []string{"npm", "NPM"},
	}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	want := List{Domains: []string{"api.example.org", "example.org", "github.com"}, Presets: []string{"npm"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeRefuses(t *testing.T) {
	for _, tc := range []struct{ domain, preset, wantErr string }{
		{domain: "https://github.com", wantErr: "host name only"},
		{domain: "github.com:443", wantErr: "host name only"},
		{domain: "github.com/foo", wantErr: "host name only"},
		{domain: "*.github.com", wantErr: "no wildcards"},
		{domain: "10.0.0.1", wantErr: "IP addresses"},
		{domain: "::1", wantErr: "host name only"},
		{domain: "", wantErr: "empty"},
		{domain: "-bad.com", wantErr: "not a valid DNS label"},
		{domain: "a..b", wantErr: "not a valid DNS label"},
		{preset: "maven", wantErr: "unknown preset"},
	} {
		l := List{}
		if tc.preset != "" {
			l.Presets = []string{tc.preset}
		} else {
			l.Domains = []string{tc.domain}
		}
		_, err := l.Normalize()
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%+v: err = %v, want it to contain %q", l, err, tc.wantErr)
		}
	}
}

func TestExpandResolvesPresetsAndDropsCoveredEntries(t *testing.T) {
	got := List{Domains: []string{"example.org", "api.github.com"}, Presets: []string{"github"}}.Expand()
	want := []string{"example.org", "github.com", "githubusercontent.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMatches(t *testing.T) {
	for _, tc := range []struct {
		host, domain string
		want         bool
	}{
		{"github.com", "github.com", true},
		{"api.github.com", "github.com", true},
		{"API.GitHub.com.", "github.com", true},
		{"notgithub.com", "github.com", false},
		{"github.com.evil.io", "github.com", false},
		{"github.com", "api.github.com", false},
	} {
		if got := Matches(tc.host, tc.domain); got != tc.want {
			t.Errorf("Matches(%q, %q) = %v, want %v", tc.host, tc.domain, got, tc.want)
		}
	}
}

func list(domains ...string) List { return List{Domains: domains} }

func TestCombine(t *testing.T) {
	all := Effective{AllowAll: true, Domains: []string{}}
	for _, tc := range []struct {
		name     string
		platform List
		groups   []List
		agent    List
		want     Effective
	}{
		{name: "nothing set allows all", want: all},
		{name: "empty group lists allow all", groups: []List{{}, {}}, want: all},
		{name: "platform only", platform: list("github.com"),
			want: Effective{Domains: []string{"github.com"}}},
		{name: "agent only", agent: list("pypi.org"),
			want: Effective{Domains: []string{"pypi.org"}}},
		{name: "agent narrows platform to a subdomain", platform: list("github.com"), agent: list("api.github.com"),
			want: Effective{Domains: []string{"api.github.com"}}},
		{name: "agent cannot widen platform", platform: list("api.github.com"), agent: list("github.com", "npmjs.org"),
			want: Effective{Domains: []string{"api.github.com"}}},
		{name: "disjoint levels allow nothing", platform: list("github.com"), agent: list("pypi.org"),
			want: Effective{Domains: []string{}}},
		{name: "groups combine as a union", groups: []List{list("github.com"), list("pypi.org")}, agent: list("github.com", "pypi.org", "npmjs.org"),
			want: Effective{Domains: []string{"github.com", "pypi.org"}}},
		{name: "one empty group makes the group level allow all", groups: []List{list("github.com"), {}}, agent: list("pypi.org"),
			want: Effective{Domains: []string{"pypi.org"}}},
		{name: "presets expand before matching", platform: List{Presets: []string{"github"}}, agent: list("raw.githubusercontent.com", "example.org"),
			want: Effective{Domains: []string{"raw.githubusercontent.com"}}},
		{name: "all three levels", platform: list("github.com", "pypi.org", "npmjs.org"), groups: []List{list("github.com", "pypi.org")}, agent: list("api.github.com", "npmjs.org"),
			want: Effective{Domains: []string{"api.github.com"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Combine(tc.platform, tc.groups, tc.agent)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEffectiveAllows(t *testing.T) {
	e := Combine(list("github.com"), nil, List{})
	if !e.Allows("api.github.com") || e.Allows("pypi.org") {
		t.Fatalf("allows: %+v", e)
	}
	if !(Effective{AllowAll: true}).Allows("anything.example") {
		t.Fatal("allow-all denied a host")
	}
}
