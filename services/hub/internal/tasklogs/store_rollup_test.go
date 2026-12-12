package tasklogs

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// backdate moves a conversation row to a fixed instant so a test can build a
// completed UTC day in the past. created_at is set by the database on insert
// (issue #417's rollup folds whole days), so the test rewrites it directly —
// the same thing the prune loop eventually does by deletion.
func backdate(t *testing.T, s *Store, id int64, at time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		`UPDATE task_conversations SET created_at = $2 WHERE id = $1`, id, at); err != nil {
		t.Fatalf("backdate: %v", err)
	}
}

// TestTokenRollupIdempotentAndPruneStable is the acceptance test of issue
// #417: a day's token and cost totals — components, cost and the #75
// reported/not-reported flags — are identical after that day's conversation
// rows are pruned, and a second rollup run never double-counts.
func TestTokenRollupIdempotentAndPruneStable(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agent := fmt.Sprintf("rollup-agent-%d", suffix)

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -10)
	dayEnd := day.AddDate(0, 0, 1)

	msgs := []*ConversationMessage{
		{AgentName: agent, Role: "assistant", Content: "a", Model: "kimi",
			Org: "acme", Repo: "acme/web", EventType: "pull_request.opened",
			InputTokens: 100, OutputTokens: 10, CacheReadTokens: iptr(500), CacheWriteTokens: iptr(50), CostUSD: fptr(0.1)},
		// NULL cost: the group's cost flag must stay false through the rollup
		// (issue #75) — a summed NULL must not become a measured $0.
		{AgentName: agent, Role: "assistant", Content: "b", Model: "kimi",
			Org: "acme", Repo: "acme/web", EventType: "pull_request.opened",
			InputTokens: 20, OutputTokens: 5},
		// Reported zero cost is a measured free run, not "not reported".
		{AgentName: agent, Role: "assistant", Content: "c", Model: "gpt",
			Org: "acme", Repo: "acme/api", InputTokens: 7, OutputTokens: 3,
			CacheReadTokens: iptr(0), CostUSD: fptr(0)},
	}
	for _, m := range msgs {
		if err := s.InsertConversation(ctx, m); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
		backdate(t, s, m.ID, day.Add(12*time.Hour))
	}

	raw, err := s.TokenUsageSince(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("TokenUsageSince: %v", err)
	}
	if raw.InputTokens != 127 || raw.OutputTokens != 18 || raw.CacheReadTokens != 500 {
		t.Fatalf("unexpected raw totals: %+v", raw)
	}
	if !raw.CacheReported || raw.CostReported {
		t.Fatalf("unexpected raw flags: %+v", raw)
	}

	// Roll the day, then roll it again: the second pass must insert nothing
	// (ON CONFLICT DO NOTHING — the restart/re-run regression guard).
	if _, err := s.RollupCompletedDays(ctx, time.Time{}); err != nil {
		t.Fatalf("first rollup: %v", err)
	}
	n, err := s.RollupCompletedDays(ctx, time.Time{})
	if err != nil {
		t.Fatalf("second rollup: %v", err)
	}
	if n != 0 {
		t.Errorf("second rollup inserted %d rows, want 0 (double counting)", n)
	}

	rolled, err := s.TokenUsageRollupSince(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("TokenUsageRollupSince: %v", err)
	}
	if rolled.InputTokens != raw.InputTokens || rolled.OutputTokens != raw.OutputTokens ||
		rolled.CacheReadTokens != raw.CacheReadTokens || rolled.CacheWriteTokens != raw.CacheWriteTokens ||
		rolled.CostUSD != raw.CostUSD || rolled.CacheReported != raw.CacheReported ||
		rolled.CostReported != raw.CostReported {
		t.Errorf("rollup %v != raw %v", rolled, raw)
	}

	// Prune the day's conversation rows, then the rollup must still answer the
	// day exactly as before.
	if _, err := s.pool.Exec(ctx, `DELETE FROM task_conversations WHERE created_at >= $1 AND created_at < $2`, day, dayEnd); err != nil {
		t.Fatalf("delete day rows: %v", err)
	}
	after, err := s.TokenUsageRollupSince(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("TokenUsageRollupSince after prune: %v", err)
	}
	if after != rolled {
		t.Errorf("rollup changed after pruning the day's rows: %v != %v", after, rolled)
	}

	// by-subject rollup: same grain as the raw path, flags ORed.
	subjects, err := s.TokenUsageBySubjectRollup(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("TokenUsageBySubjectRollup: %v", err)
	}
	if len(subjects) != 2 {
		t.Fatalf("want 2 subject groups, got %d: %+v", len(subjects), subjects)
	}
	for _, row := range subjects {
		if row.Org != "acme" || row.AgentName != agent {
			t.Errorf("unexpected subject row: %+v", row)
		}
		if row.Repo == "acme/api" && row.CostReported {
			t.Errorf("reported zero cost must read reported: %+v", row)
		}
		if row.Repo == "acme/web" && row.CostReported {
			t.Errorf("NULL-backed cost must read not reported: %+v", row)
		}
	}

	// Day buckets: the pruned day still charts.
	buckets, err := s.TokenUsageRollupDayBuckets(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("TokenUsageRollupDayBuckets: %v", err)
	}
	if len(buckets) != 1 || buckets[0].TotalTokens != int64(raw.Total()) {
		t.Errorf("unexpected day buckets: %+v (want total %v)", buckets, raw.Total())
	}

	// Prune: retention shorter than the day's age removes it; longer keeps it.
	if n, err := s.PruneTokenRollups(ctx, 24*time.Hour); err != nil {
		t.Fatalf("PruneTokenRollups: %v", err)
	} else if n == 0 {
		t.Error("expected the 10-day-old rollup row to be pruned")
	}
	if n, err := s.PruneTokenRollups(ctx, 3650*24*time.Hour); err != nil || n != 0 {
		t.Errorf("long retention must keep the row: n=%d err=%v", n, err)
	}

	// Cleanup so the day-index assertions of other tests stay stable.
	if _, err := s.pool.Exec(ctx, `DELETE FROM token_rollups`); err != nil {
		t.Fatalf("cleanup rollups: %v", err)
	}
}

// TestRollupCompletedDaysNotBefore covers the retention bound: a notBefore of
// today leaves no complete day to roll and inserts nothing.
func TestRollupCompletedDaysNotBefore(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	n, err := s.RollupCompletedDays(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("rollup: %v", err)
	}
	if n != 0 {
		t.Errorf("notBefore=today inserted %d rows, want 0", n)
	}
}
