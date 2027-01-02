package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestDMFileNumberMigration: each conversation starts at the largest number it
// still has, with files and without, keeps its numbers, and counts on through
// an expiry and a restart.
func TestDMFileNumberMigration(t *testing.T) {
	ctx := context.Background()
	pre := slices.IndexFunc(namedMigrations, func(m migration) bool { return m.name == "dm_file_numbers" })
	if pre < 0 {
		t.Fatal("no migration is named dm_file_numbers")
	}
	file := func(id, conv, number, uploader int, message string) string {
		return fmt.Sprintf(`INSERT INTO dm_files (id, conversation_id, sequence, uploader_id, filename, media_type, size, sha256, created_at, message_id)
			VALUES (%d, %d, %d, %d, 'f%d', 'image/png', 1, '%064d', 3, %s)`, id, conv, number, uploader, number, id, message)
	}
	s, path := migrateTo(t, pre, []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'alice', 'alice', 'alice', 'member', 0, 1, 1, 1), (2, 'human', 'bob', 'bob', 'bob', 'member', 0, 1, 1, 1),
			(3, 'human', 'carol', 'carol', 'carol', 'member', 0, 1, 1, 1)`,
		// 41 has a sent file, a gap and a pending one; 42 only a sent file; 43 none.
		`INSERT INTO dm_conversations (id, lo, hi, created_at) VALUES (41, 1, 2, 1), (42, 1, 3, 1), (43, 2, 3, 1)`,
		`INSERT INTO direct_messages (id, conversation_id, sequence, author_id, body, created_at, client_nonce, revision) VALUES
			(7, 41, 1, 1, 'x', 2, 'n', 1), (8, 42, 1, 1, 'x', 2, 'n', 1)`,
		file(1, 41, 1, 1, "7"), file(2, 41, 5, 2, "NULL"), file(3, 42, 2, 1, "8"),
	})
	defer func() { _ = s.Close() }()
	if got, want := tableDump(t, s, "SELECT id, newest_file FROM dm_conversations ORDER BY id"), "41=5\n42=2\n43=0\n"; got != want {
		t.Errorf("newest files = %q, want %q", got, want)
	}
	if got, want := tableDump(t, s, "SELECT id, sequence FROM dm_files ORDER BY id"), "1=1\n2=5\n3=2\n"; got != want {
		t.Errorf("file numbers = %q, want %q", got, want)
	}

	for what, stmt := range map[string]string{
		"the pair changes":       `UPDATE dm_conversations SET hi = 3 WHERE id = 41`,
		"the number goes back":   `UPDATE dm_conversations SET newest_file = 4 WHERE id = 41`,
		"both change":            `UPDATE dm_conversations SET newest_file = 9, created_at = 2 WHERE id = 41`,
		"a conversation is gone": `DELETE FROM dm_conversations WHERE id = 43`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err == nil {
			t.Errorf("%s: no error", what)
		}
	}

	if _, n, err := s.ExpirePendingUploads(ctx, time.UnixMilli(4)); err != nil || n != 1 {
		t.Fatalf("expired %d uploads, %v; want 1", n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	for _, tc := range []struct{ conv, uploader, want int64 }{{41, 2, 6}, {42, 1, 3}, {43, 2, 1}} {
		var got int64
		err := again.withImmediateTx(ctx, func(tx execer) (err error) {
			got, err = dmNextFileIDTx(ctx, tx, tc.conv)
			return err
		})
		if err != nil || got != tc.want {
			t.Errorf("the next number of conversation %d = %d, %v; want %d", tc.conv, got, err, tc.want)
		}
	}
}
