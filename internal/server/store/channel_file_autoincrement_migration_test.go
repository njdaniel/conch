package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestChannelFileAutoincrementMigration(t *testing.T) {
	seed := []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'alice', 'alice', 'alice', 'member', 0, 1, 1, 1)`,
		`INSERT INTO channels (id, name, name_key, name_skel, created_at) VALUES (1, 'general', 'general', 'general', 1)`,
		`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at) VALUES (1, 1, NULL, 1)`,
		`INSERT INTO messages (id, channel_id, author_id, body, created_at) VALUES (1, 1, 1, 'kept', 2)`,
		fmt.Sprintf(`INSERT INTO files (id, channel_id, uploader_id, filename, media_type, size, sha256, created_at, message_id) VALUES
			(7, 1, 1, 'attached.txt', 'text/plain', 11, '%064d', 3, 1),
			(12, 1, 1, 'pending.txt', 'text/plain', 13, '%064d', 4, NULL)`, 7, 12),
	}
	s, _ := migrateTo(t, 61, seed)
	defer func() { _ = s.Close() }()
	ctx := context.Background()

	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(namedMigrations) {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(namedMigrations))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, filename, size, COALESCE(message_id, 0) FROM files ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	type row struct {
		id, size, message int64
		name              string
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.size, &r.message); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []row{{7, 11, 1, "attached.txt"}, {12, 13, 0, "pending.txt"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("files after migration = %+v, want %+v", got, want)
	}

	var createSQL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'files'`).Scan(&createSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(createSQL, "INTEGER PRIMARY KEY AUTOINCREMENT") {
		t.Errorf("files schema lacks AUTOINCREMENT: %s", createSQL)
	}
	var indexSQL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'files_by_message'`).Scan(&indexSQL); err != nil {
		t.Fatal(err)
	}
	if indexSQL != `CREATE INDEX files_by_message ON files (message_id) WHERE message_id IS NOT NULL` {
		t.Errorf("files_by_message = %q", indexSQL)
	}
	var triggers int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'files'`).Scan(&triggers); err != nil || triggers != 0 {
		t.Errorf("file triggers = %d, %v; want none", triggers, err)
	}
	foreignKeys, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_list(files)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreignKeys.Close() }()
	var references []string
	for foreignKeys.Next() {
		var id, seq int
		var table, from, to, onUpdate, onDelete, match string
		if err := foreignKeys.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			t.Fatal(err)
		}
		references = append(references, from+"->"+table+"."+to)
	}
	if err := foreignKeys.Err(); err != nil {
		t.Fatal(err)
	}
	if len(references) != 3 || !strings.Contains(strings.Join(references, ","), "channel_id->channels.id") ||
		!strings.Contains(strings.Join(references, ","), "uploader_id->principals.id") ||
		!strings.Contains(strings.Join(references, ","), "message_id->messages.id") {
		t.Errorf("file foreign keys = %v", references)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE id = 12`); err != nil {
		t.Fatal(err)
	}
	next, err := s.InsertFile(ctx, NewFile{ChannelID: 1, UploaderID: 1, Filename: "next.txt", MediaType: "text/plain", Size: 1,
		SHA256: fmt.Sprintf("%064d", 13)})
	if err != nil {
		t.Fatal(err)
	}
	if next.ID <= 12 {
		t.Errorf("id after deleting the old maximum = %d, want greater than 12", next.ID)
	}
}
