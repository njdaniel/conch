package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// DM file ownership and policy (#2023): an upload follows the send policy,
// and a file's id is its number within its conversation.

func (f *dmFixture) upload(t *testing.T, c DMConversation, who Principal, name string) DMFile {
	t.Helper()
	file, err := f.s.AddDMFile(context.Background(), NewDMFile{ConversationID: c.ID, UploaderID: who.ID,
		Filename: name, MediaType: "image/png", Size: 3, SHA256: fmt.Sprintf("%064d", 7)}, f.tick())
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return file
}

func TestAddDMFileRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *dmFixture, c DMConversation)
		who   func(f *dmFixture) Principal
		want  error
	}{
		{"an outsider", func(*testing.T, *dmFixture, DMConversation) {}, func(f *dmFixture) Principal { return f.carol }, ErrDMNotFound},
		{"an agent", func(*testing.T, *dmFixture, DMConversation) {}, func(f *dmFixture) Principal { return f.agent }, ErrDMNotFound},
		{"blocked by the peer", func(t *testing.T, f *dmFixture, _ DMConversation) { f.block(t, f.bob, f.alice) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMContactUnavailable},
		{"the uploader blocked the peer", func(t *testing.T, f *dmFixture, _ DMConversation) { f.block(t, f.alice, f.bob) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMContactUnavailable},
		{"the peer's preference is nobody", func(t *testing.T, f *dmFixture, _ DMConversation) { f.prefer(t, f.bob, "nobody") },
			func(f *dmFixture) Principal { return f.alice }, ErrDMContactUnavailable},
		{"the peer is switched off", func(t *testing.T, f *dmFixture, _ DMConversation) { f.switchOff(t, f.bob) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMContactUnavailable},
		{"the peer is disabled", func(t *testing.T, f *dmFixture, _ DMConversation) { f.disable(t, f.bob) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMContactUnavailable},
		{"the uploader is switched off", func(t *testing.T, f *dmFixture, _ DMConversation) { f.switchOff(t, f.alice) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMsOff},
		{"the server switch is off", func(t *testing.T, f *dmFixture, _ DMConversation) { f.serverOff(t) },
			func(f *dmFixture) Principal { return f.alice }, ErrDMsOff},
		{"the server switch is off for an outsider", func(t *testing.T, f *dmFixture, _ DMConversation) { f.serverOff(t) },
			func(f *dmFixture) Principal { return f.carol }, ErrDMsOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFixture(t)
			c := f.openPair(t, f.alice, f.bob)
			f.send(t, c, f.alice, "hello")
			tc.setup(t, f, c)
			placed := false
			_, err := f.s.AddDMFile(context.Background(), NewDMFile{ConversationID: c.ID, UploaderID: tc.who(f).ID,
				Filename: "a.png", MediaType: "image/png", Size: 3, SHA256: fmt.Sprintf("%064d", 7),
				Place: func() error { placed = true; return nil }}, f.tick())
			if !errors.Is(err, tc.want) {
				t.Fatalf("AddDMFile = %v, want %v", err, tc.want)
			}
			if placed {
				t.Error("the bytes were placed for a refused upload")
			}
			var n int
			if err := f.s.db.QueryRow("SELECT COUNT(*) FROM dm_files").Scan(&n); err != nil || n != 0 {
				t.Errorf("%d file rows after a refusal (%v)", n, err)
			}
		})
	}
}

func TestAddDMFileRollsBackWhenPlacingFails(t *testing.T) {
	f := newDMFixture(t)
	c := f.openPair(t, f.alice, f.bob)
	boom := errors.New("disk full")
	_, err := f.s.AddDMFile(context.Background(), NewDMFile{ConversationID: c.ID, UploaderID: f.alice.ID,
		Filename: "a.png", MediaType: "image/png", Size: 3, SHA256: fmt.Sprintf("%064d", 7),
		Place: func() error { return boom }}, f.tick())
	if !errors.Is(err, boom) {
		t.Fatalf("AddDMFile = %v, want the placing error", err)
	}
	var n int
	if err := f.s.db.QueryRow("SELECT COUNT(*) FROM dm_files").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d file rows after a failed placing (%v)", n, err)
	}
	// The failed upload did not use a number.
	if got := f.upload(t, c, f.alice, "b.png"); got.ID != 1 {
		t.Errorf("the next upload is %d, want 1", got.ID)
	}
}

// File ids are numbers within a conversation: one pair's uploads never move
// another pair's ids, so the ids sample nothing server-wide.
func TestDMFileIDsArePerConversation(t *testing.T) {
	ctx := context.Background()
	f := newDMFixture(t)
	ab := f.openPair(t, f.alice, f.bob)
	cd := f.openPair(t, f.carol, f.dave)
	var ids []int64
	for i := range 3 {
		ids = append(ids, f.upload(t, ab, f.alice, fmt.Sprintf("a%d.png", i)).ID)
		// Another pair uploads in between; it must not show in ab's ids.
		f.upload(t, cd, f.carol, "c.png")
	}
	if !slices.Equal(ids, []int64{1, 2, 3}) {
		t.Errorf("the pair's ids = %v, want [1 2 3]", ids)
	}
	if got := f.upload(t, cd, f.dave, "d.png"); got.ID != 4 {
		t.Errorf("the other pair's next id = %d, want 4", got.ID)
	}
	var rows []int64
	rs, err := f.s.db.QueryContext(ctx, `SELECT id FROM dm_files WHERE conversation_id = ? ORDER BY id`, ab.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	for rs.Next() {
		var id int64
		if err := rs.Scan(&id); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, id)
	}
	if slices.Equal(rows, ids) {
		t.Errorf("the fixture's row ids %v equal the public ids; the test cannot tell them apart", rows)
	}
	// A file id of one conversation names nothing in another, and a message
	// carries the public ids.
	if _, err := f.s.DMFileVisibleTo(ctx, f.alice.ID, ab.ID, 4); !errors.Is(err, ErrDMNotFound) {
		t.Errorf("an id that only the other pair issued: %v", err)
	}
	if _, err := f.s.DMFileVisibleTo(ctx, f.carol.ID, ab.ID, 1); !errors.Is(err, ErrDMNotFound) {
		t.Errorf("an outsider reads a pair's file: %v", err)
	}
	if _, _, err := f.s.InsertDMMessage(ctx, DMPost{ConversationID: ab.ID, AuthorID: f.alice.ID, Body: "x",
		FileIDs: []int64{4}, ClientNonce: "cross"}, f.tick()); !errors.Is(err, ErrDMFileNotAttachable) {
		t.Errorf("attaching another pair's id: %v", err)
	}
	msg := f.send(t, ab, f.alice, "pics", 3, 1)
	if !slices.Equal(msg.FileIDs, []int64{3, 1}) {
		t.Errorf("message files = %v, want [3 1]", msg.FileIDs)
	}
	for _, who := range []Principal{f.alice, f.bob} {
		got, err := f.s.DMFileVisibleTo(ctx, who.ID, ab.ID, 3)
		if err != nil || got.ID != 3 || got.ConversationID != ab.ID {
			t.Errorf("%s reads file 3: %+v, %v", who.Name, got, err)
		}
	}
}

// An upload that expires takes its number with it: the next upload gets a new
// one, so a message that still waits to be sent with the old number is refused
// and never carries another file (issue #3951).
func TestDMFileNumberIsGivenOnce(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// sent is how many of the three uploads a message carries; the rest
		// expire.
		sent int
		next func(f *dmFixture) Principal
	}{
		{"the newest upload expires", 2, func(f *dmFixture) Principal { return f.alice }},
		{"all uploads expire", 0, func(f *dmFixture) Principal { return f.alice }},
		{"the peer uploads next", 2, func(f *dmFixture) Principal { return f.bob }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFixture(t)
			c := f.openPair(t, f.alice, f.bob)
			for i := range 3 {
				file := f.upload(t, c, f.alice, "a.png")
				if file.ID != int64(i+1) {
					t.Fatalf("upload %d has the number %d", i+1, file.ID)
				}
				if i < tc.sent {
					f.send(t, c, f.alice, "pic", file.ID)
				}
			}
			if _, n, err := f.s.ExpirePendingUploads(ctx, f.now.Add(time.Hour)); err != nil || n != int64(3-tc.sent) {
				t.Fatalf("expired %d uploads, %v", n, err)
			}
			who := tc.next(f)
			next := f.upload(t, c, who, "b.png")
			if next.ID != 4 {
				t.Errorf("the next upload has the number %d, want 4", next.ID)
			}
			if _, _, err := f.s.InsertDMMessage(ctx, DMPost{ConversationID: c.ID, AuthorID: f.alice.ID, Body: "waiting",
				FileIDs: []int64{3}, ClientNonce: "waiting"}, f.tick()); !errors.Is(err, ErrDMFileNotAttachable) {
				t.Errorf("a message with the expired number: %v, want ErrDMFileNotAttachable", err)
			}
			f.send(t, c, who, "pic", next.ID)
		})
	}
}

// A restored backup does not know the numbers given after it was taken. None
// of them is given again, in a conversation that had files and in one that had
// none.
func TestDMFileNumberIsGivenOnceAfterARestore(t *testing.T) {
	ctx := context.Background()
	f := newDMFixture(t)
	ab, cd := f.openPair(t, f.alice, f.bob), f.openPair(t, f.carol, f.dave)
	kept := f.upload(t, ab, f.alice, "a.png")
	f.send(t, ab, f.alice, "pic", kept.ID)
	path := backup(t, f.s)
	after := map[int64]int64{}
	for range 3 {
		after[ab.ID] = f.upload(t, ab, f.alice, "a.png").ID
		after[cd.ID] = f.upload(t, cd, f.carol, "c.png").ID
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.InvalidateRestored(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	r := *f
	r.s = s
	for _, up := range []struct {
		c   DMConversation
		who Principal
	}{{ab, f.alice}, {cd, f.carol}} {
		if got := r.upload(t, up.c, up.who, "b.png"); got.ID <= after[up.c.ID] {
			t.Errorf("the next upload has the number %d; %d was given after the backup", got.ID, after[up.c.ID])
		}
	}
	if got, err := s.DMFileVisibleTo(ctx, f.bob.ID, ab.ID, kept.ID); err != nil || got.Filename != "a.png" {
		t.Errorf("a file sent before the backup: %+v, %v", got, err)
	}
}

// Reads stay open when the switches or a block refuse the uploader's writes
// (design §3.2): a file already sent is still the conversation's.
func TestDMFileReadsOutliveThePolicy(t *testing.T) {
	ctx := context.Background()
	f := newDMFixture(t)
	c := f.openPair(t, f.alice, f.bob)
	file := f.upload(t, c, f.alice, "a.png")
	f.send(t, c, f.alice, "pic", file.ID)
	f.block(t, f.bob, f.alice)
	f.serverOff(t)
	for _, who := range []Principal{f.alice, f.bob} {
		if _, err := f.s.DMFileVisibleTo(ctx, who.ID, c.ID, file.ID); err != nil {
			t.Errorf("%s reads after the block and the switch: %v", who.Name, err)
		}
	}
}

// Migration 59 numbers existing files within their conversation, in upload
// order, and keeps their attachment and bytes.
func TestDMFileMigrationNumbersFilesPerConversation(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, t.TempDir()+"/conch.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var p [4]int64
	for i, name := range []string{"alice", "bob", "carol", "dave"} {
		pr, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		p[i] = pr.ID
	}
	dropDMObjects(t, s, 52)
	for i := 52; i < 58; i++ { // migrations 53 to 58
		if err := s.applyMigration(ctx, i); err != nil {
			t.Fatalf("installing migration %d in the fixture: %v", i+1, err)
		}
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	at := int64(1_700_000_000_000)
	exec(`INSERT INTO dm_conversations (id, lo, hi, created_at) VALUES (41, ?, ?, ?), (42, ?, ?, ?)`, p[0], p[1], at, p[2], p[3], at)
	exec(`INSERT INTO direct_messages (id, conversation_id, sequence, author_id, body, created_at, client_nonce, revision) VALUES (30, 41, 1, ?, 'x', ?, 'n', 1)`, p[0], at)
	for _, r := range []struct{ id, conv, up int64 }{{5, 41, p[0]}, {6, 42, p[2]}, {9, 41, p[1]}, {12, 41, p[0]}} {
		exec(`INSERT INTO dm_files (id, conversation_id, uploader_id, filename, media_type, size, sha256, created_at)
			VALUES (?, ?, ?, 'a.png', 'image/png', 1, ?, ?)`, r.id, r.conv, r.up, fmt.Sprintf("%064d", r.id), at)
	}
	exec(`UPDATE dm_files SET message_id = 30 WHERE id = 5`)
	if err := s.applyMigration(ctx, 58); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, sequence FROM dm_files ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got [][2]int64
	for rows.Next() {
		var r [2]int64
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := [][2]int64{{5, 1}, {6, 1}, {9, 2}, {12, 3}}
	if !slices.Equal(got, want) {
		t.Errorf("(row, sequence) = %v, want %v", got, want)
	}
	// The sequence is fixed once issued.
	if _, err := s.db.ExecContext(ctx, `UPDATE dm_files SET sequence = 9 WHERE id = 9`); err == nil {
		t.Error("a file's sequence changed")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO dm_files (conversation_id, sequence, uploader_id, filename, media_type, size, sha256, created_at)
		VALUES (41, 3, ?, 'dup', 'image/png', 1, ?, ?)`, p[0], fmt.Sprintf("%064d", 99), at); err == nil {
		t.Error("two files of a conversation share a sequence")
	}
}
