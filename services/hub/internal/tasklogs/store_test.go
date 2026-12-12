package tasklogs

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ainsel-project/ainsel/services/hub/internal/db"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("HUB_DB_URL")
	if dsn == "" {
		t.Skip("HUB_DB_URL not set, skipping integration test")
	}
	ctx := context.Background()
	if err := db.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pool.Close)
	return NewStore(pool)
}

// TestTokenUsageBySubject covers the by-subject group-by (issue #411): the
// four components and the cost summed per (agent, repo, event_type, model),
// the [since, until) window semantics shared with TokenUsageSince, and the
// empty-subject rows migration 0024 leaves behind — kept, not dropped, so the
// table's total still equals the summary tile's.
func TestTokenUsageBySubject(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agent := fmt.Sprintf("subj-agent-%d", suffix)

	msgs := []*ConversationMessage{
		// Same subject, two turns: must collapse into one group.
		{AgentName: agent, Role: "assistant", Content: "a", Model: "kimi",
			Repo: "org/repo", EventType: "pull_request.opened",
			InputTokens: 100, OutputTokens: 10, CacheReadTokens: iptr(500), CacheWriteTokens: iptr(50), CostUSD: fptr(0.1)},
		{AgentName: agent, Role: "assistant", Content: "b", Model: "kimi",
			Repo: "org/repo", EventType: "pull_request.opened",
			InputTokens: 20, OutputTokens: 5, CostUSD: fptr(0.025)},
		// Different model: its own group.
		{AgentName: agent, Role: "assistant", Content: "c", Model: "gpt",
			Repo: "org/repo", EventType: "pull_request.opened",
			InputTokens: 7, OutputTokens: 3},
		// Pre-migration subject: empty repo/event_type, must still be returned.
		{AgentName: agent, Role: "assistant", Content: "d", Model: "kimi",
			InputTokens: 40, OutputTokens: 8},
	}
	for _, m := range msgs {
		if err := s.InsertConversation(ctx, m); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}

	rows, err := s.TokenUsageBySubject(ctx, time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour))
	if err != nil {
		t.Fatalf("TokenUsageBySubject: %v", err)
	}
	type key struct{ agent, repo, eventType, model string }
	byKey := map[key]TokenSubjectUsageRow{}
	for _, r := range rows {
		if r.AgentName != agent {
			continue
		}
		byKey[key{r.AgentName, r.Repo, r.EventType, r.Model}] = r
	}

	main, ok := byKey[key{agent, "org/repo", "pull_request.opened", "kimi"}]
	if !ok {
		t.Fatalf("main subject group missing from %+v", rows)
	}
	if main.InputTokens != 120 || main.OutputTokens != 15 || main.CacheReadTokens != 500 || main.CacheWriteTokens != 50 {
		t.Errorf("main components = %+v, want 120/15/500/50", main)
	}
	if main.CostUSD != 0.125 {
		t.Errorf("main cost = %v, want 0.125", main.CostUSD)
	}
	// The kimi group carries rows with reported cache and cost, so both flags
	// must read true even though the second row reports neither (issue #75).
	if !main.CacheReported || !main.CostReported {
		t.Errorf("main presence = %v/%v, want true/true", main.CacheReported, main.CostReported)
	}
	gpt, ok := byKey[key{agent, "org/repo", "pull_request.opened", "gpt"}]
	if !ok {
		t.Fatalf("model split missing; groups must be per model: %+v", rows)
	}
	// The gpt group's row reported no cache and no cost: the summed zeros are
	// placeholders for "not reported", and the flags must say so (issue #75).
	if gpt.CacheReported || gpt.CostReported {
		t.Errorf("gpt presence = %v/%v, want false/false", gpt.CacheReported, gpt.CostReported)
	}
	empty, ok := byKey[key{agent, "", "", "kimi"}]
	if !ok {
		t.Fatalf("empty-subject group must not be dropped: %+v", rows)
	}
	if empty.InputTokens != 40 || empty.OutputTokens != 8 || empty.CostUSD != 0 {
		t.Errorf("empty-subject group = %+v, want 40/8/0", empty)
	}

	// A window starting in the future excludes every row: the bounds are
	// [since, until) like TokenUsageSince's.
	rows, err = s.TokenUsageBySubject(ctx, time.Now().UTC().Add(time.Hour), time.Time{})
	if err != nil {
		t.Fatalf("TokenUsageBySubject windowed: %v", err)
	}
	for _, r := range rows {
		if r.AgentName == agent {
			t.Fatalf("seeded agent must not appear in a future window: %+v", rows)
		}
	}
}

// iptr/fptr build ConversationMessage pointer fields. Nil cache/cost means
// "not reported" (issue #75), so tests must be able to tell nil from &0.
func iptr(v int) *int         { return &v }
func fptr(v float64) *float64 { return &v }

// TestTokenUsagePresenceFlags pins issue #75 at the store: COUNT(col) over
// the group decides the flags, so absent columns read "not reported" (flag
// false) while reported zeros — a literal cached_tokens: 0 and a free run —
// read "reported" (flag true). The user/toolResult rows must not flip the
// flags: the runtime no longer defaults their cache/cost to 0, and even
// legacy-shaped rows without usage must not masquerade as measured zeros.
func TestTokenUsagePresenceFlags(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	silent := fmt.Sprintf("presence-silent-%d", suffix)
	reported := fmt.Sprintf("presence-reported-%d", suffix)

	msgs := []*ConversationMessage{
		// Silent agent: user and toolResult rows carry no usage at all, and
		// the assistant row's provider reported neither cache nor cost.
		{AgentName: silent, Role: "user", Content: "u", InputTokens: 10},
		{AgentName: silent, Role: "toolResult", Content: "t", OutputTokens: 4},
		{AgentName: silent, Role: "assistant", Content: "a", Model: "kimi",
			InputTokens: 100, OutputTokens: 20},
		// Reported agent: a provider with a real zero hit rate and a free
		// (0-cost) run. Presence must hold despite the zeros.
		{AgentName: reported, Role: "assistant", Content: "a", Model: "kimi",
			InputTokens: 100, OutputTokens: 20,
			CacheReadTokens: iptr(0), CacheWriteTokens: iptr(0), CostUSD: fptr(0)},
	}
	for _, m := range msgs {
		if err := s.InsertConversation(ctx, m); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}

	rows, err := s.TokenUsageBySubject(ctx, time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour))
	if err != nil {
		t.Fatalf("TokenUsageBySubject: %v", err)
	}
	byAgent := map[string]TokenSubjectUsageRow{}
	for _, r := range rows {
		byAgent[r.AgentName] = r
	}

	silentRow, ok := byAgent[silent]
	if !ok {
		t.Fatalf("silent agent missing from %+v", rows)
	}
	if silentRow.CacheReported || silentRow.CostReported {
		t.Errorf("silent agent presence = %v/%v, want false/false (no row carried a figure)",
			silentRow.CacheReported, silentRow.CostReported)
	}
	if silentRow.CacheReadTokens != 0 || silentRow.CostUSD != 0 {
		t.Errorf("silent agent summed figures = %v/%v, want 0/0 placeholders", silentRow.CacheReadTokens, silentRow.CostUSD)
	}

	reportedRow, ok := byAgent[reported]
	if !ok {
		t.Fatalf("reported agent missing from %+v", rows)
	}
	if !reportedRow.CacheReported || !reportedRow.CostReported {
		t.Errorf("reported agent presence = %v/%v, want true/true (reported zeros count as reported)",
			reportedRow.CacheReported, reportedRow.CostReported)
	}
}

func TestInsertAndList(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	e := &Entry{
		AgentName: "reviewer",
		Level:     LevelInfo,
		Message:   "started review",
		Fields:    map[string]any{"repo": "test/repo"},
	}
	if err := s.Insert(ctx, e); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if e.ID == 0 {
		t.Fatal("expected non-zero ID after insert")
	}
	if e.CreatedAt.IsZero() {
		t.Fatal("expected non-zero CreatedAt after insert")
	}

	entries, err := s.List(ctx, ListOptions{AgentName: "reviewer", Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("expected at least one entry")
	}
	found := false
	for _, entry := range entries {
		if entry.Message == "started review" {
			found = true
			if entry.Fields["repo"] != "test/repo" {
				t.Errorf("expected fields.repo='test/repo', got %v", entry.Fields["repo"])
			}
		}
	}
	if !found {
		t.Error("expected to find 'started review' entry")
	}
}

func TestListFiltersByLevel(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	_ = s.Insert(ctx, &Entry{AgentName: "level-test", Level: LevelInfo, Message: "info msg"})
	_ = s.Insert(ctx, &Entry{AgentName: "level-test", Level: LevelError, Message: "error msg"})

	entries, err := s.List(ctx, ListOptions{AgentName: "level-test", Level: LevelError})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, e := range entries {
		if e.Level != LevelError {
			t.Errorf("expected only error entries, got level %q", e.Level)
		}
	}
}

func TestListDefaultLimit(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	// Insert with no explicit limit — should default to 500.
	entries, err := s.List(ctx, ListOptions{AgentName: "nonexistent-agent"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if entries == nil {
		// nil is fine for no results; just verify no error.
		return
	}
	if len(entries) > 500 {
		t.Errorf("expected at most 500 entries, got %d", len(entries))
	}
}

func TestPrune(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	_ = s.Insert(ctx, &Entry{AgentName: "prune-test", Level: LevelInfo, Message: "to be pruned"})

	// Prune with zero retention deletes everything.
	n, err := s.Prune(ctx, 0)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n < 1 {
		t.Errorf("expected at least 1 pruned row, got %d", n)
	}
}

func TestAgentTokenUsageSince(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agentA := fmt.Sprintf("agent-a-%d", suffix)
	agentB := fmt.Sprintf("agent-b-%d", suffix)

	msgs := []*ConversationMessage{
		{AgentName: agentA, Role: "user", Content: "hi",
			InputTokens: 100, OutputTokens: 10, CacheReadTokens: iptr(500), CacheWriteTokens: iptr(50), CostUSD: fptr(0.1)},
		{AgentName: agentA, Role: "assistant", Content: "yo",
			InputTokens: 20, OutputTokens: 5, CostUSD: fptr(0.025)},
		{AgentName: agentB, Role: "user", Content: "hi",
			InputTokens: 7, OutputTokens: 3},
	}
	for _, m := range msgs {
		if err := s.InsertConversation(ctx, m); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}

	rows, err := s.AgentTokenUsageSince(ctx, time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("AgentTokenUsageSince: %v", err)
	}
	byAgent := map[string]AgentTokenRow{}
	for _, r := range rows {
		byAgent[r.AgentName] = r
	}
	a, ok := byAgent[agentA]
	if !ok {
		t.Fatalf("agent-a row missing from %+v", rows)
	}
	if a.InputTokens != 120 || a.OutputTokens != 15 || a.CacheReadTokens != 500 || a.CacheWriteTokens != 50 {
		t.Errorf("agent-a components = %+v, want 120/15/500/50", a)
	}
	// The per-agent rows carry the priced cost and its reported flag, so a
	// per-agent answer to "what did this cost" agrees with the aggregate one
	// instead of reading as a measured zero (issue #75).
	if !a.CostReported || a.CostUSD != 0.125 {
		t.Errorf("agent-a cost = %v (reported %v), want 0.125 reported", a.CostUSD, a.CostReported)
	}
	b, ok := byAgent[agentB]
	if !ok {
		t.Fatalf("agent-b row missing from %+v", rows)
	}
	if b.InputTokens != 7 || b.OutputTokens != 3 || b.CacheReadTokens != 0 || b.CacheWriteTokens != 0 {
		t.Errorf("agent-b components = %+v, want 7/3/0/0", b)
	}
	if b.CostReported || b.CostUSD != 0 {
		t.Errorf("agent-b cost = %v (reported %v), want 0 with costReported false", b.CostUSD, b.CostReported)
	}

	// A window starting in the future excludes every row: the bounds are
	// [since, until) like TokenUsageSince.
	rows, err = s.AgentTokenUsageSince(ctx, time.Now().UTC().Add(time.Hour), time.Time{})
	if err != nil {
		t.Fatalf("AgentTokenUsageSince windowed: %v", err)
	}
	for _, r := range rows {
		if r.AgentName == agentA || r.AgentName == agentB {
			t.Fatalf("seeded agents must not appear in a future window: %+v", rows)
		}
	}
}

// --- token rollups (issue #417) -------------------------------------------------

// seedConversation inserts a conversation row and stamps its created_at so
// the rollup sweep can be exercised on a chosen UTC day.
func seedConversation(t *testing.T, s *Store, m *ConversationMessage, at time.Time) {
	t.Helper()
	if err := s.InsertConversation(context.Background(), m); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := s.pool.Exec(context.Background(),
		`UPDATE task_conversations SET created_at = $1 WHERE id = $2`, at, m.ID); err != nil {
		t.Fatalf("stamp created_at: %v", err)
	}
}

func utcDayOf(daysFromToday int) time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, daysFromToday)
}

// TestRollupTokenDays covers the acceptance criterion of issue #417: the
// day's token and cost totals stay identical after that day's conversation
// rows are pruned, the sweep is idempotent per day, and the #75 presence
// semantics survive the rollup (all-NULL cost reads cost_reported false,
// never a measured $0).
func TestRollupTokenDays(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agent := fmt.Sprintf("rollup-agent-%d", suffix)
	day := utcDayOf(-3)
	dayEnd := day.AddDate(0, 0, 1)

	// A reported day: cache and cost present on the first row, absent on
	// the second — the group must still read reported, like the raw queries.
	seedConversation(t, s, &ConversationMessage{
		AgentName: agent, InvocationID: "inv-r1", Role: "assistant", Content: "a", Model: "kimi",
		Org: "acme", Repo: "acme/web", EventType: "pull_request.opened",
		InputTokens: 100, OutputTokens: 10, CacheReadTokens: iptr(500), CacheWriteTokens: iptr(50), CostUSD: fptr(0.1),
	}, day.Add(2*time.Hour))
	seedConversation(t, s, &ConversationMessage{
		AgentName: agent, InvocationID: "inv-r1", Role: "assistant", Content: "b", Model: "kimi",
		Org: "acme", Repo: "acme/web", EventType: "pull_request.opened",
		InputTokens: 20, OutputTokens: 5,
	}, day.Add(5*time.Hour))

	// An unreported day: every cost/cache figure NULL. Rolls up to
	// cost_reported=false / cache_reported=false — not measured zeros.
	unrep := fmt.Sprintf("rollup-unrep-%d", suffix)
	seedConversation(t, s, &ConversationMessage{
		AgentName: unrep, InvocationID: "inv-r2", Role: "assistant", Content: "c", Model: "gpt",
		Org: "other", Repo: "other/api",
		InputTokens: 7, OutputTokens: 3,
	}, day.Add(9*time.Hour))

	raw, err := s.TokenUsageSince(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("raw totals: %v", err)
	}

	n, err := s.RollupTokenDays(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup: %v", err)
	}
	if n < 2 {
		t.Fatalf("expected at least 2 rollup rows, got %d", n)
	}
	rolled, err := s.TokenUsageRollups(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup totals: %v", err)
	}
	if rolled.InputTokens != raw.InputTokens || rolled.OutputTokens != raw.OutputTokens ||
		rolled.CacheReadTokens != raw.CacheReadTokens || rolled.CacheWriteTokens != raw.CacheWriteTokens ||
		rolled.CostUSD != raw.CostUSD || rolled.CacheReported != raw.CacheReported ||
		rolled.CostReported != raw.CostReported {
		t.Errorf("rollup totals diverge from raw:\n raw=%+v\nrolled=%+v", raw, rolled)
	}
	if !rolled.CacheReported || !rolled.CostReported {
		t.Errorf("expected the reported day's presence to survive, got %+v", rolled)
	}

	// Idempotency: a re-run (restart, overlapping sweep) inserts nothing and
	// changes nothing.
	n2, err := s.RollupTokenDays(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup re-run: %v", err)
	}
	if n2 != 0 {
		t.Errorf("re-run must insert nothing, got %d rows", n2)
	}
	rolled2, err := s.TokenUsageRollups(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup totals after re-run: %v", err)
	}
	if rolled2 != rolled {
		t.Errorf("re-run changed the rollup:\n before=%+v\n after=%+v", rolled, rolled2)
	}

	// The per-subject rollup carries org and the invocation count.
	subjects, err := s.TokenUsageBySubjectRollups(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup by subject: %v", err)
	}
	var acme, other *TokenSubjectUsageRow
	for i := range subjects {
		if subjects[i].AgentName == agent {
			acme = &subjects[i]
		}
		if subjects[i].AgentName == unrep {
			other = &subjects[i]
		}
	}
	if acme == nil || acme.Org != "acme" || acme.CostReported || acme.CacheReported {
		t.Errorf("unexpected acme subject row: %+v (cost/cache must be unreported)", acme)
	}
	if other == nil || other.Org != "other" || other.CostReported || other.CacheReported {
		t.Errorf("unexpected other subject row: %+v", other)
	}
	if other != nil && other.CostUSD != 0 {
		t.Errorf("unreported cost must roll up to 0 with the flag false, got %v", other.CostUSD)
	}
	var invCount int64
	if err := s.pool.QueryRow(ctx,
		`SELECT invocations FROM token_rollups WHERE agent_name = $1 AND day = $2`, agent, day).
		Scan(&invCount); err != nil {
		t.Fatalf("read invocations count: %v", err)
	}
	if invCount != 1 {
		t.Errorf("expected 1 distinct invocation for the agent day, got %d", invCount)
	}

	// The acceptance criterion: prune the day's conversation rows, the
	// rollup-backed totals must be identical.
	if _, err := s.pool.Exec(ctx, `DELETE FROM task_conversations WHERE agent_name = ANY($1)`, []string{agent, unrep}); err != nil {
		t.Fatalf("prune conversations: %v", err)
	}
	after, err := s.TokenUsageSince(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("raw totals after prune: %v", err)
	}
	if after != (TokenUsageRow{}) {
		t.Errorf("expected pruned raw window to be empty, got %+v", after)
	}
	afterRolled, err := s.TokenUsageRollups(ctx, day, dayEnd)
	if err != nil {
		t.Fatalf("rollup totals after prune: %v", err)
	}
	if afterRolled != rolled {
		t.Errorf("rollup totals changed after prune:\n before=%+v\n after=%+v", rolled, afterRolled)
	}
}

func TestRollupTokenDaysDailyBuckets(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agent := fmt.Sprintf("rollup-bucket-%d", suffix)
	day := utcDayOf(-2)

	seedConversation(t, s, &ConversationMessage{
		AgentName: agent, Role: "assistant", Content: "a", Model: "kimi",
		InputTokens: 10, OutputTokens: 5, CacheReadTokens: iptr(100),
	}, day.Add(time.Hour))

	if _, err := s.RollupTokenDays(ctx, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatalf("rollup: %v", err)
	}
	buckets, err := s.TokenUsageDailyRollups(ctx, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("daily rollups: %v", err)
	}
	if len(buckets) != 1 || buckets[0].TotalTokens != 115 {
		t.Fatalf("expected one bucket of 115 tokens, got %+v", buckets)
	}
	if !buckets[0].Day.Equal(day) {
		t.Errorf("expected bucket day %v, got %v", day, buckets[0].Day)
	}
}

func TestPruneTokenRollups(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	agent := fmt.Sprintf("rollup-prune-%d", suffix)
	day := utcDayOf(-30)

	seedConversation(t, s, &ConversationMessage{
		AgentName: agent, Role: "assistant", Content: "a", Model: "kimi",
		InputTokens: 1, OutputTokens: 1,
	}, day.Add(time.Hour))
	if _, err := s.RollupTokenDays(ctx, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatalf("rollup: %v", err)
	}

	// 0 = keep forever: deletes nothing.
	if n, err := s.PruneTokenRollups(ctx, 0); err != nil || n != 0 {
		t.Fatalf("PruneTokenRollups(0) = %d, %v; want 0, nil", n, err)
	}
	// A retention that still covers the day deletes nothing.
	if n, err := s.PruneTokenRollups(ctx, 60); err != nil || n != 0 {
		t.Fatalf("PruneTokenRollups(60) = %d, %v; want 0, nil", n, err)
	}
	// A retention shorter than the day's age deletes it.
	if n, err := s.PruneTokenRollups(ctx, 7); err != nil || n < 1 {
		t.Fatalf("PruneTokenRollups(7) = %d, %v; want >= 1, nil", n, err)
	}
	rows, err := s.TokenUsageRollups(ctx, day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatalf("rollup totals after prune: %v", err)
	}
	if rows != (TokenUsageRow{}) {
		t.Errorf("expected the pruned day to be gone, got %+v", rows)
	}
}
