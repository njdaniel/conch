package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// Pending-upload quota and expiry (issue #2292).

func TestAddDMFileQuota(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quota UploadQuota
		sizes []int64
		want  []error // one per upload
	}{
		{"no cap", UploadQuota{}, []int64{5, 5, 5}, []error{nil, nil, nil}},
		{"count", UploadQuota{MaxCount: 2}, []int64{1, 1, 1}, []error{nil, nil, ErrUploadQuota}},
		{"bytes", UploadQuota{MaxBytes: 10}, []int64{6, 6, 4, 1}, []error{nil, ErrUploadQuota, nil, ErrUploadQuota}},
		{"either", UploadQuota{MaxCount: 5, MaxBytes: 3}, []int64{2, 2}, []error{nil, ErrUploadQuota}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFixture(t)
			c := f.openPair(t, f.alice, f.bob)
			for i, size := range tc.sizes {
				_, err := f.s.AddDMFile(context.Background(), NewDMFile{ConversationID: c.ID, UploaderID: f.alice.ID,
					Filename: "a.png", MediaType: "image/png", Size: size, SHA256: fmt.Sprintf("%064d", i), Quota: tc.quota}, f.tick())
				if !errors.Is(err, tc.want[i]) {
					t.Errorf("upload %d = %v, want %v", i, err, tc.want[i])
				}
			}
		})
	}
}

func TestUploadTotalQuotaConcurrent(t *testing.T) {
	const (
		uploads  = 12
		size     = 4
		maxTotal = 10
	)
	ctx := context.Background()
	run := func(t *testing.T, s *Store, uploader int64, upload func(int) error) {
		t.Helper()
		start := make(chan struct{})
		errs := make([]error, uploads)
		var wg sync.WaitGroup
		for i := range uploads {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = upload(i)
			}()
		}
		close(start)
		wg.Wait()

		succeeded := 0
		for i, err := range errs {
			switch {
			case err == nil:
				succeeded++
			case !errors.Is(err, ErrUploadQuota):
				t.Errorf("upload %d = %v, want success or ErrUploadQuota", i, err)
			}
		}
		if succeeded > maxTotal/size {
			t.Errorf("%d uploads succeeded, want at most %d", succeeded, maxTotal/size)
		}
		total, err := s.TotalUploadBytes(ctx, uploader)
		if err != nil {
			t.Fatal(err)
		}
		if total > maxTotal {
			t.Errorf("stored total = %d, want at most %d", total, maxTotal)
		}
		if want := int64(succeeded) * size; total != want {
			t.Errorf("stored total = %d, want %d for the successful uploads", total, want)
		}
	}

	t.Run("channel", func(t *testing.T) {
		f := newAudienceFixture(t)
		run(t, f.s, f.alice.ID, func(i int) error {
			_, err := f.s.InsertFile(ctx, NewFile{ChannelID: f.ch.ID, UploaderID: f.alice.ID,
				Filename: fmt.Sprintf("%d.png", i), MediaType: "image/png", Size: size, SHA256: fmt.Sprintf("%064x", i+1),
				Quota: UploadQuota{MaxTotalBytes: maxTotal}})
			return err
		})
	})
	t.Run("dm", func(t *testing.T) {
		f := newDMFixture(t)
		c := f.openPair(t, f.alice, f.bob)
		now := f.now
		run(t, f.s, f.alice.ID, func(i int) error {
			_, err := f.s.AddDMFile(ctx, NewDMFile{ConversationID: c.ID, UploaderID: f.alice.ID,
				Filename: fmt.Sprintf("%d.png", i), MediaType: "image/png", Size: size, SHA256: fmt.Sprintf("%064x", i+1),
				Quota: UploadQuota{MaxTotalBytes: maxTotal}}, now)
			return err
		})
	})
}

func TestPendingUploadsCountChannelAndDMFilesUntilAttached(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	c := f.openPair(t, f.alice, f.bob)
	dm := f.upload(t, c, f.alice, "a.png") // 3 bytes
	count, bytes, err := f.s.PendingUploads(ctx, f.alice.ID)
	if err != nil || count != 1 || bytes != 3 {
		t.Fatalf("pending = %d, %d, %v; want 1, 3", count, bytes, err)
	}
	f.send(t, c, f.alice, "pic", dm.ID)
	if count, bytes, err = f.s.PendingUploads(ctx, f.alice.ID); err != nil || count != 0 || bytes != 0 {
		t.Fatalf("pending after attach = %d, %d, %v; want 0, 0", count, bytes, err)
	}
}

func TestUploadBytesByPrincipal(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	ch, err := f.s.CreateChannel(ctx, "files")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AddChannelMember(ctx, "system", ch.ID, f.alice.ID, 0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"attached.png", "pending.png"} {
		file, err := f.s.InsertFile(ctx, NewFile{ChannelID: ch.ID, UploaderID: f.alice.ID,
			Filename: name, MediaType: "image/png", Size: 3, SHA256: fmt.Sprintf("%064d", 9)})
		if err != nil {
			t.Fatal(err)
		}
		if name == "attached.png" {
			if _, err := f.s.InsertMessageV1(ctx, ch.ID, f.alice.ID, "channel file", attachment(file.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	dm := f.openPair(t, f.alice, f.bob)
	attached := f.upload(t, dm, f.alice, "attached.png")
	f.send(t, dm, f.alice, "DM file", attached.ID)
	f.upload(t, dm, f.alice, "pending.png")
	f.upload(t, dm, f.bob, "other.png")

	for _, tc := range []struct {
		name string
		ids  []int64
		want map[int64]int64
	}{
		{"both uploaders", []int64{f.alice.ID, f.bob.ID}, map[int64]int64{f.alice.ID: 12, f.bob.ID: 3}},
		{"only selected uploaders", []int64{f.bob.ID, f.carol.ID}, map[int64]int64{f.bob.ID: 3}},
		{"empty page", nil, map[int64]int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.s.UploadBytesByPrincipal(ctx, tc.ids)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("upload bytes = %v, %v; want %v", got, err, tc.want)
			}
			for _, id := range tc.ids {
				total, err := f.s.TotalUploadBytes(ctx, id)
				if err != nil || got[id] != total {
					t.Errorf("principal %d: list = %d, quota = %d, %v", id, got[id], total, err)
				}
			}
		})
	}
}

func TestExpirePendingUploads(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	c := f.openPair(t, f.alice, f.bob)
	f.send(t, c, f.alice, "hello")
	sent := f.upload(t, c, f.alice, "sent.png")
	f.send(t, c, f.alice, "pic", sent.ID)
	pending := f.upload(t, c, f.alice, "pending.png") // same hash as the sent file

	// Before the cutoff nothing is old enough.
	hashes, rows, err := f.s.ExpirePendingUploads(ctx, f.now.Add(-time.Hour))
	if err != nil || rows != 0 || len(hashes) != 0 {
		t.Fatalf("early expiry = %v, %d, %v", hashes, rows, err)
	}
	hashes, rows, err = f.s.ExpirePendingUploads(ctx, f.now.Add(time.Hour))
	if err != nil || rows != 1 || len(hashes) != 1 {
		t.Fatalf("expiry = %v, %d, %v; want one pending row", hashes, rows, err)
	}
	if notes, err := f.s.BlobNotes(ctx, "", 10); err != nil || !slices.Equal(notes, hashes) {
		t.Errorf("notes = %v, %v; want %v", notes, err, hashes)
	}
	// The pending row's bytes are the sent file's too, so they are not free.
	if free, err := f.s.UnreferencedBlobs(ctx, hashes); err != nil || len(free) != 0 {
		t.Errorf("free = %v, %v; want none", free, err)
	}
	if free, err := f.s.UnreferencedBlobs(ctx, []string{fmt.Sprintf("%064d", 9)}); err != nil || len(free) != 1 {
		t.Errorf("free of an unknown hash = %v, %v; want it", free, err)
	}
	var actor, subject, detail string
	if err := f.s.db.QueryRow(`SELECT actor, subject, detail FROM audit_events WHERE action = ?`, AuditFileExpired).Scan(&actor, &subject, &detail); err != nil {
		t.Fatalf("expiry audit: %v", err)
	}
	wantSubject := fmt.Sprintf("dm_file:%d:%d", c.ID, pending.ID)
	wantDetail := fmt.Sprintf("conversation=%d size=3 sha256=%s", c.ID, pending.SHA256)
	if actor != hostActor || subject != wantSubject || detail != wantDetail {
		t.Errorf("expiry audit = %q, %q, %q; want %q, %q, %q", actor, subject, detail, hostActor, wantSubject, wantDetail)
	}
	// A file a message carries is never deleted.
	if _, err := f.s.db.Exec(`DELETE FROM dm_files WHERE message_id IS NOT NULL`); err == nil {
		t.Error("deleted a file a message carries")
	}
	if count, _, err := f.s.PendingUploads(ctx, f.alice.ID); err != nil || count != 0 {
		t.Errorf("pending after expiry = %d, %v", count, err)
	}
}

// TestBlobNoteAndRowGoTogether: when the note cannot be written, the rows of
// expired uploads and of a purged room stay.
func TestBlobNoteAndRowGoTogether(t *testing.T) {
	const refuse = `CREATE TRIGGER no_notes BEFORE INSERT ON server_settings WHEN NEW.key LIKE 'blob_delete/%' BEGIN SELECT RAISE(ABORT, 'injected'); END`
	t.Run("expired uploads", func(t *testing.T) {
		f := newDMFixture(t)
		ctx := context.Background()
		f.upload(t, f.openPair(t, f.alice, f.bob), f.alice, "pending.png")
		if _, err := f.s.db.Exec(refuse); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.s.ExpirePendingUploads(ctx, f.now.Add(time.Hour)); err == nil {
			t.Fatal("the expiry did not fail")
		}
		if n := countRows(t, f.s, "dm_files"); n != 1 {
			t.Errorf("%d rows are left, want 1", n)
		}
	})
	t.Run("a purged room", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den")
		_, file := f.chat(room)
		f.close(room)
		f.exec(refuse)
		at := f.now.Add(TemporaryRoomRetention)
		if _, n, _, err := f.s.PurgeTemporaryRooms(f.ctx, at); err == nil || n != 0 || countRows(t, f.s, "files") != 1 {
			t.Fatalf("purge = %d rooms, %v, %d files left", n, err, countRows(t, f.s, "files"))
		}
		f.exec("DROP TRIGGER no_notes")
		if _, n, _, err := f.s.PurgeTemporaryRooms(f.ctx, at); err != nil || n != 1 {
			t.Fatalf("purge = %d rooms, %v", n, err)
		}
		if notes, err := f.s.BlobNotes(f.ctx, "", 10); err != nil || !slices.Equal(notes, []string{file.SHA256}) {
			t.Errorf("notes = %v, %v; want %s", notes, err, file.SHA256)
		}
	})
}

func TestChannelFileIDNotReusedAfterExpiryAndAudited(t *testing.T) {
	f := newAudienceFixture(t)
	ctx := context.Background()
	first := f.file(t, f.alice, "private-name.txt")
	hashes, rows, err := f.s.ExpirePendingUploads(ctx, time.Now().Add(time.Hour))
	if err != nil || rows != 1 || len(hashes) != 1 || hashes[0] != first.SHA256 {
		t.Fatalf("expiry = %v, %d, %v; want the pending file", hashes, rows, err)
	}
	var actor, subject, detail string
	if err := f.s.db.QueryRow(`SELECT actor, subject, detail FROM audit_events WHERE action = ?`, AuditFileExpired).Scan(&actor, &subject, &detail); err != nil {
		t.Fatalf("expiry audit: %v", err)
	}
	wantDetail := fmt.Sprintf("channel=%d size=3 sha256=%s", f.ch.ID, first.SHA256)
	if actor != hostActor || subject != fileSubject(first.ID) || detail != wantDetail {
		t.Errorf("expiry audit = %q, %q, %q; want system, %q, %q", actor, subject, detail, fileSubject(first.ID), wantDetail)
	}

	second := f.file(t, f.alice, "next.txt")
	if second.ID <= first.ID {
		t.Errorf("file id after expiry = %d, want greater than expired id %d", second.ID, first.ID)
	}
}
