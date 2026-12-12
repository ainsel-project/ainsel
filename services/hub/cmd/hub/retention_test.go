package main

import (
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/tasklogs"
)

// TestEnvRetentionDays pins the parsing contract of the retention env vars
// (issue #417): unlike envIntOrDefault, a 0 is a valid parsed value — the
// rollup retention reads it as "keep forever" and the raw retentions clamp it
// back to their defaults downstream. Negative and unparsable fall back.
func TestEnvRetentionDays(t *testing.T) {
	cases := []struct {
		env  string // "" means unset
		want int
	}{
		{"", 400},
		{"0", 0},
		{"30", 30},
		{"-3", 400},
		{"abc", 400},
	}
	for _, c := range cases {
		if c.env == "" {
			t.Setenv("TEST_RETENTION_DAYS", "")
		} else {
			t.Setenv("TEST_RETENTION_DAYS", c.env)
		}
		if got := envRetentionDays("TEST_RETENTION_DAYS", 400); got != c.want {
			t.Errorf("envRetentionDays(%q) = %d, want %d", c.env, got, c.want)
		}
	}
}

// TestRetentionOrDefault: the raw retentions never read a non-positive value
// as "delete everything now" — a 0 or negative falls back to the default.
func TestRetentionOrDefault(t *testing.T) {
	if got := retentionOrDefault(0, tasklogs.ConversationRetention); got != tasklogs.ConversationRetention {
		t.Errorf("0 should clamp to the default, got %v", got)
	}
	if got := retentionOrDefault(-5, tasklogs.ConversationRetention); got != tasklogs.ConversationRetention {
		t.Errorf("negative should clamp to the default, got %v", got)
	}
	if got := retentionOrDefault(30, tasklogs.ConversationRetention); got != 30*24*time.Hour {
		t.Errorf("30 days = %v, want 720h", got)
	}
}
