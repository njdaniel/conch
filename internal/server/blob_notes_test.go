package server

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Bytes whose row is deleted and that a stop left on disk (issue #3709).

// putBlob writes content where an upload of it is stored.
func putBlob(t *testing.T, srv *Server, content string) (path string) {
	t.Helper()
	path, err := srv.blobPath(sha256Hex(content))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func onDisk(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// noteBlob writes the note that the bytes with this hash are to go, as a
// deletion of their row leaves it.
func noteBlob(t *testing.T, srv *Server, sum string) {
	t.Helper()
	if _, err := openTestDB(t, srv).Exec(`INSERT INTO server_settings (key, value, updated_at) VALUES (?, '', 0)`, "blob_delete/"+sum); err != nil {
		t.Fatal(err)
	}
}

func openNotes(t *testing.T, srv *Server) int {
	t.Helper()
	notes, err := srv.store.BlobNotes(t.Context(), "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(notes)
}

// stoppedInUploadSweep leaves the bytes of an expired upload behind as a server
// does that stops after it deleted their row and before it removed them, and
// returns a server that starts on the same data afterwards.
func stoppedInUploadSweep(upload func(t *testing.T, f *dmFixture, content string)) func(*testing.T, string) *Server {
	return func(t *testing.T, content string) *Server {
		f := newDMFileFixture(t)
		upload(t, f, content)
		// The first half of sweepUploads.
		if hashes, _, err := f.srv.store.ExpirePendingUploads(t.Context(), time.Now().Add(time.Hour)); err != nil || len(hashes) != 1 {
			t.Fatalf("expire = %v, %v", hashes, err)
		}
		return New(f.srv.cfg, f.srv.store)
	}
}

func channelUpload(t *testing.T, f *dmFixture, content string) {
	t.Helper()
	if rec := f.uploadChannel(t, f.join(t).tok, "x.png", content); rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
}

func conversationUpload(t *testing.T, f *dmFixture, content string) {
	t.Helper()
	a, b := f.join(t), f.join(t)
	f.mustUploadDM(t, f.mustOpen(t, a, b.p.ID).ID, a.tok, "x.png", content)
}

func stoppedInRoomPurge(t *testing.T, content string) *Server {
	f := newRoomRouteFixture(t)
	f.srv.cfg.DataDir, f.srv.cfg.MaxUploadBytes = t.TempDir(), testUploadLimit
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol)
	f.post(t, "den", f.carolTok, attachBody("see", "", f.uploadToRoom(t, room, f.carolTok, content)))
	if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	// The first half of purgeRoomsPart.
	hashes, _, _, err := f.srv.store.PurgeTemporaryRooms(t.Context(), time.Now().Add(store.TemporaryRoomRetention+time.Hour))
	if err != nil || len(hashes) != 1 {
		t.Fatalf("purge = %v, %v", hashes, err)
	}
	return New(f.srv.cfg, f.srv.store)
}

// TestNextStartRemovesBytesOfDeletedRows: a stop between deleting a row and
// removing its bytes leaves nothing for good, for each deletion that takes
// rows, and whether or not unsent uploads expire at all.
func TestNextStartRemovesBytesOfDeletedRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, content string) *Server
		ttl  time.Duration
	}{
		{"an expired channel upload", stoppedInUploadSweep(channelUpload), DefaultPendingUploadTTL},
		{"an expired conversation upload", stoppedInUploadSweep(conversationUpload), DefaultPendingUploadTTL},
		{"uploads kept for good since", stoppedInUploadSweep(channelUpload), 0},
		{"a closed room's file", stoppedInRoomPurge, DefaultPendingUploadTTL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := tc.stop(t, "LEFT")
			next.cfg.PendingUploadTTL = tc.ttl
			dir := next.cfg.DataDir
			if blobCount(t, dir) != 1 {
				t.Fatal("the stop left no bytes")
			}
			runServer(t, next)
			waitUntil(t, "the bytes and their note are gone", func() bool { return blobCount(t, dir) == 0 && openNotes(t, next) == 0 })
		})
	}
}

// TestSweepBlobNotes: what becomes of a note, and of the bytes it names.
func TestSweepBlobNotes(t *testing.T) {
	const content = "NOTED"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *dmFixture)
		blobs int
	}{
		{"bytes that no row names", func(t *testing.T, f *dmFixture) { putBlob(t, f.srv, content) }, 0},
		{"a channel's file has the bytes", func(t *testing.T, f *dmFixture) { channelUpload(t, f, content) }, 1},
		{"a conversation's file has the bytes", func(t *testing.T, f *dmFixture) { conversationUpload(t, f, content) }, 1},
		{"no bytes", func(t *testing.T, f *dmFixture) {
			if err := os.Remove(putBlob(t, f.srv, content)); err != nil {
				t.Fatal(err)
			}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFileFixture(t)
			tc.setup(t, f)
			noteBlob(t, f.srv, sha256Hex(content))
			f.srv.sweepBlobNotes(t.Context())
			if n, open := blobCount(t, f.srv.cfg.DataDir), openNotes(t, f.srv); n != tc.blobs || open != 0 {
				t.Errorf("after the pass: %d blobs and %d notes, want %d and none", n, open, tc.blobs)
			}
		})
	}
	t.Run("not a hash", func(t *testing.T) {
		f := newDMFileFixture(t)
		path := putBlob(t, f.srv, content)
		outside := filepath.Join(f.srv.cfg.DataDir, "outside")
		if err := os.WriteFile(outside, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"", "xx/../../../outside", strings.ToUpper(sha256Hex(content)), sha256Hex(content)[:63]} {
			noteBlob(t, f.srv, bad)
		}
		f.srv.sweepBlobNotes(t.Context())
		if !onDisk(path) || !onDisk(outside) {
			t.Error("a note that is no hash removed a file")
		}
	})
	t.Run("more than one batch", func(t *testing.T) {
		f := newDMFileFixture(t)
		for i := range 2*blobNoteBatch + 1 {
			content := strings.Repeat("x", i+1)
			putBlob(t, f.srv, content)
			noteBlob(t, f.srv, sha256Hex(content))
		}
		f.srv.sweepBlobNotes(t.Context())
		if n, open := blobCount(t, f.srv.cfg.DataDir), openNotes(t, f.srv); n != 0 || open != 0 {
			t.Errorf("after the pass: %d blobs and %d notes, want none", n, open)
		}
	})
}

// TestFailedRemovalIsTriedAgain: bytes that cannot be removed, or not be
// checked, keep their note, and a later pass removes them.
func TestFailedRemovalIsTriedAgain(t *testing.T) {
	const content = "STUCK"
	for _, tc := range []struct {
		name, log string
		// fail breaks something, and returns what mends it.
		fail func(t *testing.T, srv *Server, path string) (mend func())
	}{
		{"the file cannot be removed", "remove expired bytes failed", func(t *testing.T, _ *Server, path string) func() {
			// A directory with something in it, in the place of the file.
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			in := filepath.Join(path, "in")
			if err := os.MkdirAll(in, 0o750); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(in) }
		}},
		{"the files directory is away", "files directory cannot be read", func(t *testing.T, srv *Server, _ string) func() {
			away := filepath.Join(t.TempDir(), "away")
			if err := os.Rename(srv.filesDir(), away); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Rename(away, srv.filesDir()); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"channel files cannot be read", "find unreferenced bytes failed", hideTable("files")},
		{"conversation files cannot be read", "find unreferenced bytes failed", hideTable("dm_files")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFileFixture(t)
			path := putBlob(t, f.srv, content)
			noteBlob(t, f.srv, sha256Hex(content))
			mend := tc.fail(t, f.srv, path)
			logs := captureLogs(t)
			f.srv.sweepBlobNotes(t.Context())
			out := logs.buf.String()
			if openNotes(t, f.srv) != 1 {
				t.Error("the note is gone")
			}
			if strings.Count(out, "level=ERROR") != 1 || !strings.Contains(out, tc.log) {
				t.Errorf("want one line in the log with %q: %s", tc.log, out)
			}
			if strings.Contains(out, f.srv.cfg.DataDir) || strings.Contains(out, sha256Hex(content)) {
				t.Errorf("the log has a path or a hash: %s", out)
			}
			mend()
			if !onDisk(path) {
				t.Fatal("the bytes are gone")
			}
			f.srv.sweepBlobNotes(t.Context())
			if onDisk(path) || openNotes(t, f.srv) != 0 {
				t.Error("the next pass did not finish the removal")
			}
		})
	}
}

// TestNoFilesDirectoryYet: a server that never stored a file has no files
// directory and no notes, and its passes say nothing and make nothing.
func TestNoFilesDirectoryYet(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.PendingUploadTTL = DefaultPendingUploadTTL
	logs := captureLogs(t)
	f.srv.sweepBlobNotes(t.Context())
	f.srv.sweepUploads(t.Context())
	f.srv.purgeTemporaryRooms(t.Context())
	if out := logs.buf.String(); out != "" {
		t.Errorf("logged %s", out)
	}
	if onDisk(f.srv.filesDir()) {
		t.Error("a pass made the files directory")
	}
}

func hideTable(table string) func(*testing.T, *Server, string) func() {
	return func(t *testing.T, srv *Server, _ string) func() {
		rename := func(from, to string) {
			if _, err := openTestDB(t, srv).Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
				t.Fatal(err)
			}
		}
		rename(table, "hidden")
		return func() { rename("hidden", table) }
	}
}

// loseRow deletes the rows that name content by hand, as a repair of a damaged
// database may lose them. The audit log stays whole.
func loseRow(t *testing.T, srv *Server, content string) {
	t.Helper()
	db := openTestDB(t, srv)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'dm_files'`)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	for _, name := range triggers {
		if _, err := db.Exec("DROP TRIGGER " + name); err != nil {
			t.Fatal(err)
		}
	}
	var lost int64
	for _, stmt := range []string{"DELETE FROM files WHERE sha256 = ?", "DELETE FROM dm_files WHERE sha256 = ?"} {
		res, err := db.Exec(stmt, sha256Hex(content))
		if err != nil {
			t.Fatal(err)
		}
		n, _ := res.RowsAffected()
		lost += n
	}
	if lost == 0 {
		t.Fatal("no row names the content")
	}
}

// TestBytesWithoutANoteStay: that no row names some bytes says nothing about
// who needs them. The database may have lost the row, or be an older one or
// another server's.
func TestBytesWithoutANoteStay(t *testing.T) {
	// other is a server on the database at path, beside f's files.
	other := func(t *testing.T, f *dmFixture, path string) *Server {
		st, err := store.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return New(f.srv.cfg, st)
	}
	const content = "KEEP"
	for _, tc := range []struct {
		name string
		// start leaves content in f's files, and returns the server to run.
		start func(t *testing.T, f *dmFixture) *Server
	}{
		{"a channel's file whose row is lost", func(t *testing.T, f *dmFixture) *Server {
			channelUpload(t, f, content)
			loseRow(t, f.srv, content)
			return f.srv
		}},
		{"a conversation's file whose row is lost", func(t *testing.T, f *dmFixture) *Server {
			conversationUpload(t, f, content)
			loseRow(t, f.srv, content)
			return f.srv
		}},
		{"the same, after another upload of the bytes expired", func(t *testing.T, f *dmFixture) *Server {
			conversationUpload(t, f, content)
			f.srv.now = func() time.Time { return time.Now().Add(2 * DefaultPendingUploadTTL) }
			f.srv.sweepUploads(t.Context())
			if blobCount(t, f.srv.cfg.DataDir) != 0 {
				t.Fatal("the upload did not expire")
			}
			conversationUpload(t, f, content)
			loseRow(t, f.srv, content)
			return f.srv
		}},
		{"an empty database", func(t *testing.T, f *dmFixture) *Server {
			channelUpload(t, f, content)
			return other(t, f, newTestDBPath(t))
		}},
		{"an older database", func(t *testing.T, f *dmFixture) *Server {
			backup := filepath.Join(t.TempDir(), "conch.db")
			if _, err := openTestDB(t, f.srv).Exec("VACUUM INTO ?", backup); err != nil {
				t.Fatal(err)
			}
			channelUpload(t, f, content)
			return other(t, f, backup)
		}},
		{"another server's files behind a link", func(t *testing.T, f *dmFixture) *Server {
			channelUpload(t, f, content)
			g := newDMFileFixture(t)
			if err := os.Symlink(f.srv.filesDir(), g.srv.filesDir()); err != nil {
				t.Fatal(err)
			}
			return g.srv
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFileFixture(t)
			f.srv.cfg.PendingUploadTTL = DefaultPendingUploadTTL
			srv := tc.start(t, f)
			srv.now = func() time.Time { return time.Now().Add(90 * 24 * time.Hour) }
			srv.sweepBlobNotes(t.Context())
			srv.sweepUploads(t.Context())
			srv.purgeTemporaryRooms(t.Context())
			if n := blobCount(t, f.srv.cfg.DataDir); n != 1 {
				t.Errorf("%d files are left, want the one that no row names", n)
			}
		})
	}
}

// TestUploadRacingABlobNote: an upload places its bytes while a note says that
// the same bytes are to go. The pass waits for its row, on every route that
// uploads.
func TestUploadRacingABlobNote(t *testing.T) {
	content := string(pngOfSize(64, 'r'))
	race := func(t *testing.T, srv *Server, upload func()) {
		t.Helper()
		sum := sha256Hex(content)
		noteBlob(t, srv, sum)
		placed, swept := make(chan struct{}), make(chan struct{})
		var early atomic.Bool
		srv.renameFile = func(from, to string) error {
			if err := os.Rename(from, to); err != nil {
				return err
			}
			close(placed)
			// Long enough for the pass to get as far as it can.
			select {
			case <-swept:
				early.Store(true)
			case <-time.After(500 * time.Millisecond):
			}
			return nil
		}
		go func() {
			defer close(swept)
			<-placed
			srv.sweepBlobNotes(t.Context())
		}()
		upload()
		<-swept
		if early.Load() {
			t.Error("the pass did not wait for the upload")
		}
		if path, _ := srv.blobPath(sum); !onDisk(path) {
			t.Error("the pass removed the bytes of an upload in progress")
		}
		if n := openNotes(t, srv); n != 0 {
			t.Errorf("%d notes are open after the pass, want none", n)
		}
	}
	t.Run("channel", func(t *testing.T) {
		f := newDMFileFixture(t)
		a := f.join(t)
		race(t, f.srv, func() {
			if rec := f.uploadChannel(t, a.tok, "x.png", content); rec.Code != http.StatusCreated {
				t.Errorf("upload: %d %s", rec.Code, rec.Body)
			}
		})
	})
	t.Run("conversation", func(t *testing.T) {
		f := newDMFileFixture(t)
		a, b := f.join(t), f.join(t)
		conv := f.mustOpen(t, a, b.p.ID)
		race(t, f.srv, func() {
			if rec := f.uploadDM(t, conv.ID, a.tok, "x.png", content); rec.Code != http.StatusCreated {
				t.Errorf("upload: %d %s", rec.Code, rec.Body)
			}
		})
	})
	t.Run("agent, REST", func(t *testing.T) {
		f := newAgentUploadFixture(t)
		f.grant(t, "aria")
		race(t, f.srv, func() {
			if res := f.upload(t, "aria", "x.png", schema.MediaTypePNG, []byte(content)); res.status != http.StatusCreated {
				t.Errorf("upload = %s", res)
			}
		})
	})
	t.Run("agent, MCP", func(t *testing.T) {
		f := newAgentUploadFixture(t)
		f.grant(t, "aria")
		race(t, f.srv, func() {
			posted(t, f.mcpCall(t, f.p("aria").token, "post_message", postWith(attachment("x.png", schema.MediaTypePNG, []byte(content)))))
		})
	})
}
