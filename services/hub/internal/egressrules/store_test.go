package egressrules

import (
	"context"
	"reflect"
	"testing"

	"github.com/ainsel-project/ainsel/services/hub/internal/dbtest"
	"github.com/ainsel-project/ainsel/shared/api/egress"
)

func TestStoreRoundTrip(t *testing.T) {
	pool := dbtest.Open(t)
	s := NewStore(pool)
	ctx := context.Background()

	r, err := s.Get(ctx, ScopeAgent, "a-1")
	if err != nil || !r.Empty() || !r.UpdatedAt.IsZero() {
		t.Fatalf("missing list = %+v, %v; want empty", r, err)
	}
	list := egress.List{Domains: []string{"github.com", "pypi.org"}, Presets: []string{"npm"}}
	if err := s.Put(ctx, ScopeAgent, "a-1", list, "u-1"); err != nil {
		t.Fatal(err)
	}
	r, err = s.Get(ctx, ScopeAgent, "a-1")
	if err != nil || !reflect.DeepEqual(r.List, list) || r.UpdatedBy != "u-1" || r.UpdatedAt.IsZero() {
		t.Fatalf("stored list = %+v, %v", r, err)
	}
	// An empty list removes the row: empty and absent are one state.
	if err := s.Put(ctx, ScopeAgent, "a-1", egress.List{}, "u-1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM egress_allow_lists`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after clearing = %d, %v", n, err)
	}
}

func TestPlatformRowNeedsEmptyID(t *testing.T) {
	s := NewStore(dbtest.Open(t))
	if err := s.Put(context.Background(), ScopePlatform, "x", egress.List{Domains: []string{"a.com"}}, ""); err == nil {
		t.Fatal("a platform list with an id was stored")
	}
}

func TestGroupListGoesWithTheGroup(t *testing.T) {
	pool := dbtest.Open(t)
	s := NewStore(pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO groups (id, name) VALUES ('g-1', 'team')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, ScopeGroup, "g-1", egress.List{Domains: []string{"github.com"}}, "u-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM groups WHERE id = 'g-1'`); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get(ctx, ScopeGroup, "g-1")
	if err != nil || !r.Empty() {
		t.Fatalf("group list survived its group: %+v, %v", r, err)
	}
}

func TestAuditEventTypeIsAllowed(t *testing.T) {
	pool := dbtest.Open(t)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO auth_events (actor_sub, event_type, target, source_ip, outcome)
		VALUES ('u-1', 'egress_allow_list_changed', 'platform', '10.0.0.1', 'success')`); err != nil {
		t.Fatalf("the migration does not admit the audit event: %v", err)
	}
}
