// Package egressrules stores the platform, group and agent egress allow-lists
// (issue #478) and resolves an agent's effective policy from them. The
// combining rule itself lives in shared/api/egress, which the egress proxy
// shares.
package egressrules

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ainsel-project/ainsel/shared/api/egress"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Scope is the level a list is set on.
type Scope string

const (
	ScopePlatform Scope = "platform"
	ScopeGroup    Scope = "group"
	ScopeAgent    Scope = "agent"
)

// Rule is one level's stored list. A level with no stored list reads as an
// empty Rule (allow all) with a zero UpdatedAt.
type Rule struct {
	egress.List
	UpdatedBy string    `json:"updatedBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

// Store reads and writes the lists in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore wires a Store against the given pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Get returns the list stored for one level; id is "" for the platform.
func (s *Store) Get(ctx context.Context, scope Scope, id string) (Rule, error) {
	var r Rule
	err := s.pool.QueryRow(ctx, `
		SELECT domains, presets, updated_by, updated_at
		FROM egress_allow_lists WHERE scope = $1 AND scope_id = $2`,
		string(scope), id).Scan(&r.Domains, &r.Presets, &r.UpdatedBy, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{List: egress.List{Domains: []string{}, Presets: []string{}}}, nil
	}
	if err != nil {
		return Rule{}, fmt.Errorf("egressrules.Get: %w", err)
	}
	return r, nil
}

// Put stores a normalized list for one level. An empty list removes the row:
// empty and absent mean the same thing, so there is only one way to store it.
func (s *Store) Put(ctx context.Context, scope Scope, id string, list egress.List, actor string) error {
	if list.Empty() {
		return s.Delete(ctx, scope, id)
	}
	// The columns are NOT NULL; a nil slice would bind as NULL.
	domains, presets := list.Domains, list.Presets
	if domains == nil {
		domains = []string{}
	}
	if presets == nil {
		presets = []string{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO egress_allow_lists (scope, scope_id, domains, presets, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (scope, scope_id) DO UPDATE
		SET domains = $3, presets = $4, updated_by = $5, updated_at = now()`,
		string(scope), id, domains, presets, actor)
	if err != nil {
		return fmt.Errorf("egressrules.Put: %w", err)
	}
	return nil
}

// Delete removes one level's list. Removing a list that is not there is not
// an error.
func (s *Store) Delete(ctx context.Context, scope Scope, id string) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM egress_allow_lists WHERE scope = $1 AND scope_id = $2`, string(scope), id); err != nil {
		return fmt.Errorf("egressrules.Delete: %w", err)
	}
	return nil
}
