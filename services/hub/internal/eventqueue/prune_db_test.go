package eventqueue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// setupPruneChannel keeps these fixtures out of the channel reconciler's
// unstamped-history queries when packages share TEST_DB_URL.
func setupPruneChannel(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO channels (id, kind, name)
		VALUES ('test-reap-prune-channel', 'custom', 'test-reap-prune-channel')
		ON CONFLICT (id) DO NOTHING`)
	if err != nil {
		t.Fatalf("insert prune channel: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM agent_tasks WHERE event_id LIKE 'test-reap-prune-%'`)
		_, _ = pool.Exec(ctx, `DELETE FROM events WHERE id LIKE 'test-reap-prune-%'`)
		_, _ = pool.Exec(ctx, `DELETE FROM channels WHERE id = 'test-reap-prune-channel'`)
	})
}

// insertPruneEvent inserts an event with an explicit age and routing state.
// The queue prune uses those creation timestamps, rather than terminal
// timestamps, because a failed task need not have completed_at set.
func insertPruneEvent(t *testing.T, pool *pgxpool.Pool, id string, age time.Duration, routed bool) {
	t.Helper()
	var routedAt *time.Time
	if routed {
		now := time.Now()
		routedAt = &now
	}
	_, err := pool.Exec(context.Background(), `
		INSERT INTO events (id, connector, channel_id, data, received_at, routed_at)
		VALUES ($1, 'test-connector', 'test-reap-prune-channel', '{}', $2, $3)`, id, time.Now().Add(-age), routedAt)
	if err != nil {
		t.Fatalf("insert prune event %s: %v", id, err)
	}
}

func insertPruneTask(t *testing.T, pool *pgxpool.Pool, eventID, agentName, status string, age time.Duration) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(), `
		INSERT INTO agent_tasks (event_id, agent_name, status, created_at, payload)
		VALUES ($1, $2, $3, $4, '{}')
		RETURNING id`, eventID, agentName, status, time.Now().Add(-age)).Scan(&id)
	if err != nil {
		t.Fatalf("insert prune task %s: %v", agentName, err)
	}
	return id
}

func requirePruneRow(t *testing.T, pool *pgxpool.Pool, table, id string, want bool) {
	t.Helper()
	var query string
	switch table {
	case "events":
		query = `SELECT count(*) FROM events WHERE id = $1`
	case "agent_tasks":
		query = `SELECT count(*) FROM agent_tasks WHERE id::text = $1`
	default:
		t.Fatalf("unknown table %q", table)
	}
	var count int
	if err := pool.QueryRow(context.Background(), query, id).Scan(&count); err != nil {
		t.Fatalf("count %s row %s: %v", table, id, err)
	}
	if got := count == 1; got != want {
		t.Errorf("%s row %s exists = %v, want %v", table, id, got, want)
	}
}

func TestPruneQueueRetention(t *testing.T) {
	pool := migratePool(t)
	setupPruneChannel(t, pool)
	ctx := context.Background()
	store := NewStore(pool)
	const old = 31 * 24 * time.Hour

	// Each terminal status is eligible. The event goes with its last task.
	for _, status := range []string{"completed", "failed", "expired"} {
		eventID := "test-reap-prune-" + status
		insertPruneEvent(t, pool, eventID, old, true)
		insertPruneTask(t, pool, eventID, "test-reap-prune-agent-"+status, status, old)
	}

	// Open tasks keep both themselves and their event, regardless of age.
	for _, status := range []string{"pending", "claimed"} {
		eventID := "test-reap-prune-open-" + status
		insertPruneEvent(t, pool, eventID, old, true)
		insertPruneTask(t, pool, eventID, "test-reap-prune-agent-open-"+status, status, old)
	}

	// An unmatched but routed event is eligible; an unrouted event is not.
	insertPruneEvent(t, pool, "test-reap-prune-unmatched", old, true)
	insertPruneEvent(t, pool, "test-reap-prune-unrouted", old, false)
	insertPruneEvent(t, pool, "test-reap-prune-young", time.Hour, true)

	// A young terminal task is not eligible, and its old event must stay.
	insertPruneEvent(t, pool, "test-reap-prune-young-task", old, true)
	youngTask := insertPruneTask(t, pool, "test-reap-prune-young-task", "test-reap-prune-agent-young", "completed", time.Hour)

	// Deleting an old terminal child must not delete an event that still has
	// an open child.
	insertPruneEvent(t, pool, "test-reap-prune-mixed", old, true)
	insertPruneTask(t, pool, "test-reap-prune-mixed", "test-reap-prune-agent-mixed-old", "completed", old)
	openTask := insertPruneTask(t, pool, "test-reap-prune-mixed", "test-reap-prune-agent-mixed-open", "completed", time.Hour)

	if _, err := store.Prune(ctx, 30*24*time.Hour); err != nil {
		t.Fatalf("Prune: %v", err)
	}

	for _, status := range []string{"completed", "failed", "expired"} {
		eventID := "test-reap-prune-" + status
		requirePruneRow(t, pool, "events", eventID, false)
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent_tasks WHERE event_id = $1`, eventID).Scan(&count); err != nil {
			t.Fatalf("count terminal tasks for %s: %v", eventID, err)
		}
		if count != 0 {
			t.Errorf("%s has %d tasks left, want none", eventID, count)
		}
	}
	for _, status := range []string{"pending", "claimed"} {
		eventID := "test-reap-prune-open-" + status
		requirePruneRow(t, pool, "events", eventID, true)
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent_tasks WHERE event_id = $1`, eventID).Scan(&count); err != nil {
			t.Fatalf("count open tasks for %s: %v", eventID, err)
		}
		if count != 1 {
			t.Errorf("%s has %d tasks left, want one open task", eventID, count)
		}
	}
	requirePruneRow(t, pool, "events", "test-reap-prune-unmatched", false)
	requirePruneRow(t, pool, "events", "test-reap-prune-unrouted", true)
	requirePruneRow(t, pool, "events", "test-reap-prune-young", true)
	requirePruneRow(t, pool, "events", "test-reap-prune-young-task", true)
	requirePruneRow(t, pool, "agent_tasks", fmt.Sprint(youngTask), true)
	requirePruneRow(t, pool, "events", "test-reap-prune-mixed", true)
	requirePruneRow(t, pool, "agent_tasks", fmt.Sprint(openTask), true)
}

func TestPruneQueueDrainsMultipleBatches(t *testing.T) {
	pool := migratePool(t)
	setupPruneChannel(t, pool)
	ctx := context.Background()
	const count = 1005

	_, err := pool.Exec(ctx, `
		INSERT INTO events (id, connector, channel_id, data, received_at, routed_at)
		SELECT 'test-reap-prune-batch-' || g, 'test-connector', 'test-reap-prune-channel', '{}', now() - interval '31 days', now()
		FROM generate_series(1, $1) AS g`, count)
	if err != nil {
		t.Fatalf("insert batch events: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO agent_tasks (event_id, agent_name, status, created_at, payload)
		SELECT 'test-reap-prune-batch-' || g, 'test-reap-prune-batch-agent-' || g,
		       'completed', now() - interval '31 days', '{}'
		FROM generate_series(1, $1) AS g`, count)
	if err != nil {
		t.Fatalf("insert batch tasks: %v", err)
	}

	if _, err := NewStore(pool).Prune(ctx, 30*24*time.Hour); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	var events, tasks int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE id LIKE 'test-reap-prune-batch-%'`).Scan(&events); err != nil {
		t.Fatalf("count batch events: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent_tasks WHERE agent_name LIKE 'test-reap-prune-batch-agent-%'`).Scan(&tasks); err != nil {
		t.Fatalf("count batch tasks: %v", err)
	}
	if events != 0 || tasks != 0 {
		t.Errorf("after prune: %d events and %d tasks remain, want zero", events, tasks)
	}
}

func TestPruneQueueSkipsLockedRows(t *testing.T) {
	pool := migratePool(t)
	setupPruneChannel(t, pool)
	ctx := context.Background()
	const eventID = "test-reap-prune-locked"
	insertPruneEvent(t, pool, eventID, 31*24*time.Hour, true)
	taskID := insertPruneTask(t, pool, eventID, "test-reap-prune-agent-locked", "completed", 31*24*time.Hour)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock transaction: %v", err)
	}
	var lockedID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM agent_tasks WHERE id = $1 FOR UPDATE`, taskID).Scan(&lockedID); err != nil {
		t.Fatalf("lock task: %v", err)
	}
	if _, err := NewStore(pool).Prune(ctx, 30*24*time.Hour); err != nil {
		t.Fatalf("Prune with locked row: %v", err)
	}
	requirePruneRow(t, pool, "agent_tasks", fmt.Sprint(taskID), true)
	requirePruneRow(t, pool, "events", eventID, true)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback lock transaction: %v", err)
	}

	if _, err := NewStore(pool).Prune(ctx, 30*24*time.Hour); err != nil {
		t.Fatalf("Prune after unlock: %v", err)
	}
	requirePruneRow(t, pool, "agent_tasks", fmt.Sprint(taskID), false)
	requirePruneRow(t, pool, "events", eventID, false)
}

func TestPruneQueueNonPositiveRetentionIsNoOp(t *testing.T) {
	pool := migratePool(t)
	setupPruneChannel(t, pool)
	ctx := context.Background()
	const eventID = "test-reap-prune-noop"
	insertPruneEvent(t, pool, eventID, 31*24*time.Hour, true)
	for _, retention := range []time.Duration{0, -time.Hour} {
		if _, err := NewStore(pool).Prune(ctx, retention); err != nil {
			t.Fatalf("Prune(%v): %v", retention, err)
		}
		requirePruneRow(t, pool, "events", eventID, true)
	}
}
