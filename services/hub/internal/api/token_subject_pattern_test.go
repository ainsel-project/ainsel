package api

import "testing"

func TestSubjectPatternMatch(t *testing.T) {
	cases := []struct {
		pattern, subject string
		capture          bool
		want             string
		ok               bool
	}{
		{"{}/**", "acme/web", true, "acme", true},
		{"{}/**", "acme", true, "acme", true},
		{"{}/**", "", true, "", true},
		{"{}/**", "acme/web/deep", true, "acme", true},
		{"acme/{}", "acme/web", true, "web", true},
		{"acme/{}", "other/web", true, "", false},
		{"acme/{}", "acme/web/deep", true, "", false},
		{"**/{}", "a/b/c", true, "c", true},
		{"{}", "acme/web", true, "", false},
		{"acme/**", "acme/web", false, "", true},
		{"acme/**", "acme", false, "", true},
		{"acme/**", "acmex/web", false, "", false},
		{"*/web", "acme/web", false, "", true},
		{"*", "acme/web", false, "", false},
		{"ac*/w?b", "acme/web", false, "", true},
		{"**", "", false, "", true},
	}
	for _, c := range cases {
		p, err := parseSubjectPattern(c.pattern, c.capture)
		if err != nil {
			t.Fatalf("parse %q: %v", c.pattern, err)
		}
		got, ok := p.match(c.subject)
		if ok != c.ok || got != c.want {
			t.Errorf("%q on %q = (%q, %v), want (%q, %v)", c.pattern, c.subject, got, ok, c.want, c.ok)
		}
	}
}

func TestParseSubjectPatternRejects(t *testing.T) {
	cases := []struct {
		pattern string
		capture bool
	}{
		{"acme/**", true}, // group without a capture
		{"{}/{}", true},   // two captures
		{"{}/**", false},  // match with a capture
		{"a{}/**", true},  // capture inside a segment
		{"a**/{}", true},  // ** inside a segment
		{"[/{}", true},    // bad path.Match syntax
		{"acme/[", false}, // bad path.Match syntax
	}
	for _, c := range cases {
		if _, err := parseSubjectPattern(c.pattern, c.capture); err == nil {
			t.Errorf("parse %q (capture=%v) must fail", c.pattern, c.capture)
		}
	}
}
