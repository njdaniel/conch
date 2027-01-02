package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// DM file routes (#2023): upload, metadata and bytes follow the pair and the
// send policy, with ids numbered within the conversation.

func newDMFileFixture(t *testing.T) *dmFixture {
	t.Helper()
	f := newDMFixture(t)
	if f.srv.cfg.DataDir == "" {
		f.srv.cfg.DataDir = t.TempDir()
	}
	f.srv.cfg.MaxUploadBytes = testUploadLimit
	return f
}

func (f *dmFixture) uploadDM(t *testing.T, conv int64, token, name, content string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/v1/dms/%d/files?filename=%s", conv, name), strings.NewReader(content))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "image/png")
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *dmFixture) mustUploadDM(t *testing.T, conv int64, token, name, content string) schema.DMFileV1 {
	t.Helper()
	rec := f.uploadDM(t, conv, token, name, content)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var out schema.DMFileV1
	dmDecode(t, rec, &out)
	if err := out.Validate(); err != nil {
		t.Fatal(err)
	}
	return out
}

// blobCount is how many content-addressed files the files directory holds.
func blobCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(dir, filesDirName), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDMFileLifecycle(t *testing.T) {
	f := newDMFileFixture(t)
	a, b, c := f.join(t), f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	other := f.mustOpen(t, a, c.p.ID)
	base := fmt.Sprintf("/v1/dms/%d/files", conv.ID)

	file := f.mustUploadDM(t, conv.ID, a.tok, "pic.png", "PNGDATA")
	if file.ID != 1 || file.ConversationID != conv.ID || file.UploaderID != a.p.ID || file.Size != 7 {
		t.Fatalf("upload = %+v", file)
	}
	// Another conversation numbers from 1 as well: ids are per conversation.
	if o := f.mustUploadDM(t, other.ID, a.tok, "other.png", "OTHER"); o.ID != 1 || o.ConversationID != other.ID {
		t.Fatalf("other conversation upload = %+v", o)
	}
	item := fmt.Sprintf("%s/%d", base, file.ID)

	// Pending: the uploader alone reads it, the peer is told nothing.
	for _, tc := range []struct {
		name, tok string
		status    int
	}{{"uploader meta", a.tok, 200}, {"peer meta", b.tok, 404}, {"outsider meta", c.tok, 404}, {"operator meta", f.rootTok, 404}} {
		if rec := f.do(t, http.MethodGet, item, tc.tok, ""); rec.Code != tc.status {
			t.Errorf("pending, %s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
	}
	if rec := f.do(t, http.MethodGet, item+"/content", b.tok, ""); rec.Code != http.StatusNotFound {
		t.Errorf("pending bytes for the peer: %d", rec.Code)
	}
	rec := f.do(t, http.MethodGet, item+"/content", a.tok, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "PNGDATA" || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Content-Type") != schema.FileDownloadMediaType {
		t.Errorf("uploader bytes: %d %q %v", rec.Code, rec.Body, rec.Header())
	}

	// The other conversation's file is not attachable here by its id, and the
	// same id in this conversation is the pending file.
	body, _ := json.Marshal(schema.PostDMMessageRequestV1{Body: "pic", ClientNonce: "n1", FileIDs: []int64{file.ID}})
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", conv.ID), a.tok, string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	// The peer's own upload is theirs to attach, not the author's.
	theirs := f.mustUploadDM(t, conv.ID, b.tok, "b.png", "BDATA")
	body, _ = json.Marshal(schema.PostDMMessageRequestV1{Body: "steal", ClientNonce: "n2", FileIDs: []int64{theirs.ID}})
	f.wantError(t, f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", conv.ID), a.tok, string(body)), http.StatusConflict, schema.ErrorCodeDMFileNotAttachable)

	// Attached: the peer reads metadata and bytes; an outsider still does not.
	if rec := f.do(t, http.MethodGet, item, b.tok, ""); rec.Code != http.StatusOK {
		t.Errorf("peer meta after send: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodGet, item+"/content", b.tok, ""); rec.Code != http.StatusOK || rec.Body.String() != "PNGDATA" {
		t.Errorf("peer bytes after send: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodGet, item+"/content", c.tok, ""); rec.Code != http.StatusNotFound {
		t.Errorf("outsider bytes after send: %d", rec.Code)
	}
	// No channel route reaches a DM file, whatever the number.
	for _, tok := range []string{a.tok, b.tok, f.rootTok} {
		for _, p := range []string{"/v2/files/1/meta", "/v2/files/1"} {
			if rec := f.do(t, http.MethodGet, p, tok, ""); rec.Code != http.StatusNotFound {
				t.Errorf("channel route %s answered %d %s", p, rec.Code, rec.Body)
			}
		}
	}
	// Removing the message takes the file from both readers.
	if rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/dms/%d/messages/1", conv.ID), a.tok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	for _, tok := range []string{a.tok, b.tok} {
		for _, p := range []string{item, item + "/content"} {
			if rec := f.do(t, http.MethodGet, p, tok, ""); rec.Code != http.StatusNotFound {
				t.Errorf("removed message's file %s: %d", p, rec.Code)
			}
		}
	}
}

func TestDMFileRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, f *dmFixture, a, b dmMember)
		who    func(t *testing.T, f *dmFixture, a, b, c dmMember) string
		status int
		code   string
	}{
		{"outsider", func(*testing.T, *dmFixture, dmMember, dmMember) {},
			func(_ *testing.T, _ *dmFixture, _, _, c dmMember) string { return c.tok }, 404, schema.ErrorCodeDMNotFound},
		{"operator", func(*testing.T, *dmFixture, dmMember, dmMember) {},
			func(_ *testing.T, f *dmFixture, _, _, _ dmMember) string { return f.rootTok }, 404, schema.ErrorCodeDMNotFound},
		{"act-as the uploader", func(t *testing.T, f *dmFixture, a, _ dmMember) {},
			func(t *testing.T, f *dmFixture, a, _, _ dmMember) string {
				_, tok, err := f.srv.store.CreateCredential(t.Context(), fmt.Sprintf("principal:%d", f.root.ID), a.p.ID, "act as", nil)
				if err != nil {
					t.Fatal(err)
				}
				return tok
			}, 403, schema.ErrorCodeOwnSignInRequired},
		{"revoked session", func(t *testing.T, f *dmFixture, a, _ dmMember) {
			_, id, err := f.srv.store.ResolveCredentialDetail(t.Context(), a.tok)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.srv.store.RevokeCredential(t.Context(), "system", id); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 401, "unauthenticated"},
		{"blocked by the peer", func(t *testing.T, f *dmFixture, a, b dmMember) {
			if _, _, err := f.srv.store.PutBlock(t.Context(), b.p.ID, a.p.ID, true, f.srv.now()); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 403, schema.ErrorCodeContactUnavailable},
		{"peer hidden", func(t *testing.T, f *dmFixture, _, b dmMember) {
			if _, err := f.srv.store.HidePrincipal(t.Context(), "system", b.p.ID, store.HideOptions{}); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 403, schema.ErrorCodeContactUnavailable},
		{"uploader switched off", func(t *testing.T, f *dmFixture, a, _ dmMember) {
			if _, err := f.srv.store.SetDMAllowed(t.Context(), "system", 0, a.p.ID, false, f.srv.now()); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 403, schema.ErrorCodeDMsOff},
		{"peer switched off", func(t *testing.T, f *dmFixture, _, b dmMember) {
			if _, err := f.srv.store.SetDMAllowed(t.Context(), "system", 0, b.p.ID, false, f.srv.now()); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 403, schema.ErrorCodeContactUnavailable},
		{"server switch off", func(t *testing.T, f *dmFixture, _, _ dmMember) {
			if _, err := f.srv.store.SetDMServerSettings(t.Context(), "system", 0, schema.DMServerSettingsV1{DMsEnabled: false}, f.srv.now()); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, _ *dmFixture, a, _, _ dmMember) string { return a.tok }, 403, schema.ErrorCodeDMsOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDMFileFixture(t)
			a, b, c := f.join(t), f.join(t), f.join(t)
			conv := f.mustOpen(t, a, b.p.ID)
			f.send(t, conv.ID, a.p.ID, f.srv.now())
			tc.setup(t, f, a, b)
			before := blobCount(t, f.srv.cfg.DataDir)
			rec := f.uploadDM(t, conv.ID, tc.who(t, f, a, b, c), "a.png", "NEWBYTES")
			f.wantError(t, rec, tc.status, tc.code)
			if got := blobCount(t, f.srv.cfg.DataDir); got != before {
				t.Errorf("a refused upload left %d new blobs", got-before)
			}
			// The same actor reads nothing either, except where reads stay
			// open by design (a block or a switch refuses writes only).
		})
	}
}

// A block or a switch refuses the writes and not the reads (design §3.2): a
// file already sent stays readable by both.
func TestDMFileReadsStayOpenAfterABlock(t *testing.T) {
	f := newDMFileFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	file := f.mustUploadDM(t, conv.ID, a.tok, "a.png", "BYTES")
	body, _ := json.Marshal(schema.PostDMMessageRequestV1{Body: "pic", ClientNonce: "n", FileIDs: []int64{file.ID}})
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", conv.ID), a.tok, string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	if _, _, err := f.srv.store.PutBlock(t.Context(), b.p.ID, a.p.ID, true, f.srv.now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.SetDMServerSettings(t.Context(), "system", 0, schema.DMServerSettingsV1{DMsEnabled: false}, f.srv.now()); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{a.tok, b.tok} {
		if rec := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/files/%d/content", conv.ID, file.ID), tok, ""); rec.Code != http.StatusOK {
			t.Errorf("read after the block and the switch: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestDMFileUploadValidation(t *testing.T) {
	f := newDMFileFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	path := fmt.Sprintf("/v1/dms/%d/files", conv.ID)
	for _, tc := range []struct {
		name, query string
		body        []byte
		status      int
	}{
		{"no filename", "", []byte("x"), 400},
		{"two filenames", "?filename=a.png&filename=b.png", []byte("x"), 400},
		{"a path as a filename", "?filename=..%2Fa.png", []byte("x"), 400},
		{"over the limit", "?filename=a.png", bytes.Repeat([]byte("x"), testUploadLimit+1), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path+tc.query, bytes.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+a.tok)
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("%d %s, want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
	if n := blobCount(t, f.srv.cfg.DataDir); n != 0 {
		t.Errorf("%d blobs after refused uploads", n)
	}
	f.srv.cfg.MaxUploadBytes = 0
	f.wantError(t, f.uploadDM(t, conv.ID, a.tok, "a.png", "x"), http.StatusForbidden, errUploadsDisabled.Code)
}

// A message that waits to be sent, in another tab or on another device, names
// an upload that has expired. The same person uploads another file before it
// is sent: the message is refused and does not take that file (issue #3951).
func TestWaitingDMMessageDoesNotTakeANewerUpload(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.PendingUploadTTL = time.Hour
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	send := func(nonce string, file int64) *httptest.ResponseRecorder {
		body, _ := json.Marshal(schema.PostDMMessageRequestV1{Body: "pic", ClientNonce: nonce, FileIDs: []int64{file}})
		return f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", conv.ID), a.tok, string(body))
	}
	expired := f.mustUploadDM(t, conv.ID, a.tok, "first.png", "FIRST")
	f.srv.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	f.srv.sweepUploads(t.Context())
	newer := f.mustUploadDM(t, conv.ID, a.tok, "second.png", "SECOND")
	if newer.ID <= expired.ID {
		t.Errorf("the newer upload has the number %d, after %d", newer.ID, expired.ID)
	}
	f.wantError(t, send("waiting", expired.ID), http.StatusConflict, schema.ErrorCodeDMFileNotAttachable)
	// The newer upload still waits for its own message.
	if rec := send("own", newer.ID); rec.Code != http.StatusCreated {
		t.Errorf("sending the newer upload: %d %s", rec.Code, rec.Body)
	}
}
