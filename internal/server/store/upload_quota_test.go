package store

import (
	"context"
	"errors"
	"fmt"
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
