package store

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// profileMemberCells is profile p's member column, from the literal table.
func profileMemberCells(t *testing.T, p schema.MemberProfile) map[schema.Permission]bool {
	t.Helper()
	table, ok := profileTableOf(p)
	if !ok {
		t.Fatalf("no table for profile %q", p)
	}
	out := make(map[schema.Permission]bool, len(table.member))
	for _, c := range table.member {
		out[schema.Permission(c.permission)] = c.granted
	}
	return out
}

// ptr64 is a pointer to n.
func ptr64(n int64) *int64 { return &n }

// storedLimitValue is l's stored value, nil when no row is stored.
func storedLimitValue(t *testing.T, s *Store, l schema.PermissionLimit) *int64 {
	t.Helper()
	var n int64
	switch err := s.db.QueryRow(`SELECT value FROM permission_limits WHERE name = ?`, string(l)).Scan(&n); {
	case err == nil:
		return &n
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		t.Fatal(err)
		return nil
	}
}
