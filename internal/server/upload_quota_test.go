package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Pending-upload quota, expiry and the filename transport (issue #2292).

const quotaCode = "upload_quota_exceeded"

// uploadAs posts an upload to path as token with exactly the given headers.
func (f *dmFixture) uploadAs(t *testing.T, path, token, content string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(content))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "image/png")
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *dmFixture) uploadChannel(t *testing.T, token, name, content string) *httptest.ResponseRecorder {
	t.Helper()
	return f.uploadAs(t, "/v2/channels/general/files?filename="+name, token, content, nil)
}

func (f *dmFixture) sendWithFile(t *testing.T, conv int64, token string, nonce string, fileID int64) {
	t.Helper()
	body, _ := json.Marshal(schema.PostDMMessageRequestV1{Body: "pic", ClientNonce: nonce, FileIDs: []int64{fileID}})
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", conv), token, string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
}

func TestUploadQuotaCountSharedByDMAndChannel(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxPendingUploads = 3
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	dmPath := fmt.Sprintf("/v1/dms/%d/files?filename=x.png", conv.ID)

	first := f.mustUploadDM(t, conv.ID, a.tok, "1.png", "ONE")
	if rec := f.uploadChannel(t, a.tok, "2.png", "TWO"); rec.Code != http.StatusCreated {
		t.Fatalf("channel upload: %d %s", rec.Code, rec.Body)
	}
	f.mustUploadDM(t, conv.ID, a.tok, "3.png", "THREE")
	blobs := blobCount(t, f.srv.cfg.DataDir)

	// At the cap, a DM upload and a channel upload are both refused, with
	// the one code, and place no bytes.
	f.wantError(t, f.uploadAs(t, dmPath, a.tok, "FOUR", nil), http.StatusTooManyRequests, quotaCode)
	f.wantError(t, f.uploadChannel(t, a.tok, "4.png", "FOUR"), http.StatusTooManyRequests, quotaCode)
	if got := blobCount(t, f.srv.cfg.DataDir); got != blobs {
		t.Errorf("blobs after refusals = %d, want %d", got, blobs)
	}

	// Sending a file in a message gives its allowance back, and the cap is
	// per principal: the peer, who sees the conversation now, has its own.
	f.sendWithFile(t, conv.ID, a.tok, "n1", first.ID)
	f.mustUploadDM(t, conv.ID, b.tok, "b.png", "BEE")
	if rec := f.uploadChannel(t, a.tok, "5.png", "FIVE"); rec.Code != http.StatusCreated {
		t.Fatalf("upload after attach: %d %s", rec.Code, rec.Body)
	}
	f.wantError(t, f.uploadChannel(t, a.tok, "6.png", "SIX"), http.StatusTooManyRequests, quotaCode)
}

func TestUploadQuotaBytes(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxPendingUploadBytes = 10
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	path := fmt.Sprintf("/v1/dms/%d/files?filename=x.png", conv.ID)

	for _, tc := range []struct {
		name, content string
		status        int
	}{
		{"fits", "123456", http.StatusCreated},
		{"would pass the cap", "123456", http.StatusTooManyRequests},
		{"fills it exactly", "1234", http.StatusCreated},
		{"cap reached", "1", http.StatusTooManyRequests},
	} {
		rec := f.uploadAs(t, path, a.tok, tc.content, nil)
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
		if tc.status != http.StatusCreated {
			f.wantError(t, rec, tc.status, quotaCode)
		}
	}
	if n := blobCount(t, f.srv.cfg.DataDir); n != 2 {
		t.Errorf("blobs = %d, want 2: a refused upload places none", n)
	}
}

func TestUploadTotalQuotaReachedByAttachedFiles(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxTotalUploadBytes = 6
	a := f.join(t)

	rec := f.uploadChannel(t, a.tok, "attached.png", "123456")
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var file schema.FileV1
	dmDecode(t, rec, &file)
	if rec := f.do(t, http.MethodPost, "/v2/channels/general/messages", a.tok, attachBody("pic", "", file.ID)); rec.Code != http.StatusCreated {
		t.Fatalf("attach: %d %s", rec.Code, rec.Body)
	}

	// Attaching the file does not release its bytes from the total allowance.
	f.wantError(t, f.uploadChannel(t, a.tok, "next.png", "7"), http.StatusTooManyRequests, quotaCode)
}

func TestUploadTotalQuotaSharedByDMAndChannel(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxTotalUploadBytes = 10
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)

	if rec := f.uploadChannel(t, a.tok, "channel.png", "1234"); rec.Code != http.StatusCreated {
		t.Fatalf("channel upload: %d %s", rec.Code, rec.Body)
	}
	f.mustUploadDM(t, conv.ID, a.tok, "dm.png", "567")
	// Seven bytes are already held. Four more fit under neither route, and the
	// store's transactional check catches the first preflight cannot reject.
	f.wantError(t, f.uploadChannel(t, a.tok, "channel-too-big.png", "8901"), http.StatusTooManyRequests, quotaCode)
	f.wantError(t, f.uploadDM(t, conv.ID, a.tok, "dm-too-big.png", "8901"), http.StatusTooManyRequests, quotaCode)
	if rec := f.uploadChannel(t, a.tok, "fills.png", "890"); rec.Code != http.StatusCreated {
		t.Fatalf("upload filling the cap: %d %s", rec.Code, rec.Body)
	}
	f.wantError(t, f.uploadDM(t, conv.ID, a.tok, "past.png", "1"), http.StatusTooManyRequests, quotaCode)
}

func TestListPrincipalsUploadStorage(t *testing.T) {
	f := newDMFileFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	if rec := f.uploadChannel(t, a.tok, "channel.png", "1234"); rec.Code != http.StatusCreated {
		t.Fatalf("channel upload: %d %s", rec.Code, rec.Body)
	}
	file := f.mustUploadDM(t, conv.ID, a.tok, "private.png", "567")
	f.sendWithFile(t, conv.ID, a.tok, "n1", file.ID)

	for _, tc := range []struct {
		name string
		path string
		id   int64
		want schema.UploadStorageV1
	}{
		{"custom cap", "?name_prefix=" + a.p.Name, a.p.ID, schema.UploadStorageV1{UsedBytes: 7, CapBytes: 10}},
		{"unused account", "?name_prefix=" + b.p.Name, b.p.ID, schema.UploadStorageV1{CapBytes: DefaultMaxTotalUploadBytes}},
		{"unlimited", "?name_prefix=" + a.p.Name, a.p.ID, schema.UploadStorageV1{UsedBytes: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.srv.cfg.MaxTotalUploadBytes = tc.want.CapBytes
			rec := f.do(t, http.MethodGet, "/v1/principals"+tc.path, f.rootTok, "")
			page := decodeBody[schema.ListPrincipalsResponseV1](t, rec)
			if rec.Code != http.StatusOK || len(page.Principals) != 1 || page.Principals[0].ID != tc.id {
				t.Fatalf("principal list: %d %s", rec.Code, rec.Body)
			}
			if got := page.Principals[0].UploadStorage; got == nil || *got != tc.want {
				t.Errorf("upload storage = %+v; want %+v", got, tc.want)
			}
		})
	}
	guest := newGuest(t, f.srv, "", time.Hour, 2*time.Hour)
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"member", b.tok},
		{"guest", guest.Token},
		{"agent", f.botTok},
	} {
		t.Run(tc.name+" denied", func(t *testing.T) {
			f.wantError(t, f.do(t, http.MethodGet, "/v1/principals?name_prefix="+a.p.Name, tc.token, ""), http.StatusForbidden, "forbidden")
		})
	}
}

func TestSweepUploadsExpiresPendingAndFreesBytes(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxPendingUploads = 2
	f.srv.cfg.PendingUploadTTL = time.Hour
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	dir := f.srv.cfg.DataDir

	sent := f.mustUploadDM(t, conv.ID, a.tok, "kept.png", "SHARED")
	f.sendWithFile(t, conv.ID, a.tok, "n1", sent.ID)
	f.mustUploadDM(t, conv.ID, a.tok, "same.png", "SHARED") // same bytes as the sent file
	if rec := f.uploadChannel(t, a.tok, "gone.png", "ALONE"); rec.Code != http.StatusCreated {
		t.Fatalf("channel upload: %d %s", rec.Code, rec.Body)
	}
	f.wantError(t, f.uploadChannel(t, a.tok, "x.png", "MORE"), http.StatusTooManyRequests, quotaCode)
	if n := blobCount(t, dir); n != 2 {
		t.Fatalf("blobs = %d, want 2", n)
	}

	// Within the TTL nothing goes.
	f.srv.sweepUploads(t.Context())
	f.wantError(t, f.uploadChannel(t, a.tok, "x.png", "MORE"), http.StatusTooManyRequests, quotaCode)
	if n := blobCount(t, dir); n != 2 {
		t.Fatalf("blobs after an early sweep = %d, want 2", n)
	}

	// Past it, the pending uploads and the bytes only they named are gone;
	// the bytes a sent file names stay, and the sent file is still served.
	f.srv.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	f.srv.sweepUploads(t.Context())
	if n := blobCount(t, dir); n != 1 {
		t.Errorf("blobs after the sweep = %d, want 1", n)
	}
	if rec := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/files/%d/content", conv.ID, sent.ID), a.tok, ""); rec.Code != http.StatusOK || rec.Body.String() != "SHARED" {
		t.Errorf("sent file after the sweep: %d %q", rec.Code, rec.Body)
	}
	for i := 0; i < 2; i++ {
		if rec := f.uploadChannel(t, a.tok, fmt.Sprintf("again%d.png", i), fmt.Sprintf("AGAIN%d", i)); rec.Code != http.StatusCreated {
			t.Fatalf("upload after expiry: %d %s", rec.Code, rec.Body)
		}
	}

	// No TTL, no expiry.
	f.srv.cfg.PendingUploadTTL = 0
	f.srv.now = func() time.Time { return time.Now().Add(1000 * time.Hour) }
	f.srv.sweepUploads(t.Context())
	if n := blobCount(t, dir); n != 3 {
		t.Errorf("blobs with no TTL = %d, want 3", n)
	}
}

func TestUploadFilenameTransport(t *testing.T) {
	f := newDMFileFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	routes := []struct {
		name, path string
		filename   func(t *testing.T, rec *httptest.ResponseRecorder) string
	}{
		{"dm", fmt.Sprintf("/v1/dms/%d/files", conv.ID), func(t *testing.T, rec *httptest.ResponseRecorder) string {
			var out schema.DMFileV1
			dmDecode(t, rec, &out)
			return out.Filename
		}},
		{"channel", "/v2/channels/general/files", func(t *testing.T, rec *httptest.ResponseRecorder) string {
			var out schema.FileV1
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out.Filename
		}},
	}
	hdr := func(v ...string) http.Header { return http.Header{"X-Conch-Filename": v} }
	tests := []struct {
		name   string
		query  string
		header http.Header
		status int
		want   string
	}{
		{"header", "", hdr("shot.png"), http.StatusCreated, "shot.png"},
		{"header is percent-decoded", "", hdr("my%20caf%C3%A9%2B1.png"), http.StatusCreated, "my café+1.png"},
		{"legacy query", "?filename=old%20name.png", nil, http.StatusCreated, "old name.png"},
		{"header wins over query", "?filename=query.png", hdr("header.png"), http.StatusCreated, "header.png"},
		{"no name", "", nil, http.StatusBadRequest, ""},
		{"two headers", "", hdr("a.png", "b.png"), http.StatusBadRequest, ""},
		{"bad escape", "", hdr("a%zz.png"), http.StatusBadRequest, ""},
		{"empty header", "?filename=query.png", hdr(""), http.StatusBadRequest, ""},
		{"path in header", "", hdr("..%2Fx.png"), http.StatusBadRequest, ""},
	}
	for _, rt := range routes {
		for _, tc := range tests {
			t.Run(rt.name+"/"+tc.name, func(t *testing.T) {
				rec := f.uploadAs(t, rt.path+tc.query, a.tok, "DATA-"+tc.name, tc.header)
				if rec.Code != tc.status {
					t.Fatalf("status %d %s, want %d", rec.Code, rec.Body, tc.status)
				}
				if tc.status != http.StatusCreated {
					if got := answerCode(t, rec); got != "invalid_filename" {
						t.Fatalf("code %q, want invalid_filename", got)
					}
					return
				}
				if got := rt.filename(t, rec); got != tc.want {
					t.Errorf("filename = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// A refused channel upload places no bytes, whether the cap was reached before
// the body was read or only by this upload at the insert, and a sweep leaves
// no orphan.
func TestChannelUploadRefusedByQuotaPlacesNoBytes(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.MaxPendingUploadBytes = 10
	f.srv.cfg.PendingUploadTTL = time.Hour
	a := f.join(t)
	dir := f.srv.cfg.DataDir

	for _, tc := range []struct {
		name, content string
		status        int
		blobs         int
	}{
		{"fits", "123456", http.StatusCreated, 1},
		{"refused by the store at the insert", "ABCDEF", http.StatusTooManyRequests, 1},
		{"fills it", "WXYZ", http.StatusCreated, 2},
		{"refused before the body is read", "Q", http.StatusTooManyRequests, 2},
	} {
		rec := f.uploadChannel(t, a.tok, "x.png", tc.content)
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.status)
		}
		if got := blobCount(t, dir); got != tc.blobs {
			t.Errorf("%s: %d blobs, want %d", tc.name, got, tc.blobs)
		}
		if n := countTemps(t, filepath.Join(dir, filesDirName)); n != 0 {
			t.Errorf("%s: %d temporary files left", tc.name, n)
		}
	}
	f.srv.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	f.srv.sweepUploads(t.Context())
	if got := blobCount(t, dir); got != 0 {
		t.Errorf("%d blobs after the sweep, want none: a refusal left an orphan", got)
	}
}

// An upload whose body never ends holds no lock: another person's upload, a DM
// upload, the sweep and a plain message post all finish while it stalls.
func TestStalledUploadBodyBlocksNothing(t *testing.T) {
	f := newDMFileFixture(t)
	f.srv.cfg.PendingUploadTTL = time.Hour
	a, b, c := f.join(t), f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v2/channels/general/files?filename=stall.png", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.tok)
	req.Header.Set("Content-Type", "image/png")
	stalled := make(chan struct{})
	go func() {
		defer close(stalled)
		if resp, err := http.DefaultClient.Do(req); err == nil { // #nosec G107 -- a test-local listener
			_ = resp.Body.Close()
		}
	}()
	go func() { _, _ = pw.Write([]byte("PARTIAL")) }()
	time.Sleep(300 * time.Millisecond) // let the handler start reading

	done := make(chan string, 1)
	go func() {
		if rec := f.uploadChannel(t, a.tok, "ok.png", "OTHER"); rec.Code != http.StatusCreated {
			done <- fmt.Sprintf("channel upload by another person: %d %s", rec.Code, rec.Body)
			return
		}
		if rec := f.uploadDM(t, conv.ID, a.tok, "dm.png", "DMDATA"); rec.Code != http.StatusCreated {
			done <- fmt.Sprintf("DM upload: %d %s", rec.Code, rec.Body)
			return
		}
		f.srv.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
		f.srv.sweepUploads(t.Context())
		if rec := f.do(t, http.MethodPost, "/v2/channels/general/messages", a.tok, `{"body":"hello"}`); rec.Code != http.StatusCreated {
			done <- fmt.Sprintf("message post: %d %s", rec.Code, rec.Body)
			return
		}
		done <- ""
	}()
	select {
	case msg := <-done:
		if msg != "" {
			t.Error(msg)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a stalled upload body blocked another upload, the sweep or a message post")
	}
	_ = pw.CloseWithError(io.ErrUnexpectedEOF)
	<-stalled
}

// An agent at its pending-upload cap is refused before its body is read: a
// body that never arrives does not hold the answer back.
func TestAgentAtQuotaIsRefusedBeforeTheBody(t *testing.T) {
	f := newAgentUploadFixture(t)
	f.srv.cfg.MaxPendingUploads = 1
	f.grant(t, "aria")
	if res := f.upload(t, "aria", "one.png", schema.MediaTypePNG, pngOfSize(64, 'a')); res.status != http.StatusCreated {
		t.Fatalf("first upload = %s", res)
	}
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	done := make(chan fileResp, 1)
	go func() {
		done <- f.do(t, "POST", uploadPath("ops", "two.png"), "aria", schema.MediaTypePNG, pr)
	}()
	select {
	case res := <-done:
		var e schema.Error
		if res.status != http.StatusTooManyRequests || json.Unmarshal(res.body, &e) != nil || e.Code != quotaCode {
			t.Errorf("second upload = %s, want 429 %s", res, quotaCode)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the refusal waited for the body")
	}
}

func TestMCPPostMessageAttachmentsTotalQuota(t *testing.T) {
	f := newAgentUploadFixture(t)
	const size = 64
	f.srv.cfg.MaxTotalUploadBytes = size
	f.grant(t, "aria")
	first := pngOfSize(size, 'a')
	posted(t, f.mcpCall(t, f.p("aria").token, "post_message", postWith(
		attachment("first.png", schema.MediaTypePNG, first))))
	messages := f.messageCount(t)

	out := f.mcpCall(t, f.p("aria").token, "post_message", postWith(
		attachment("second.png", schema.MediaTypePNG, pngOfSize(size, 'b'))))
	if out.status != http.StatusOK || !out.isError || out.code != quotaCode {
		t.Fatalf("post_message over the total cap = %s, want the tool error %s (%s)", out.result(), quotaCode, out.body)
	}

	res := f.upload(t, "aria", "rest.png", schema.MediaTypePNG, pngOfSize(size, 'c'))
	var restErr schema.Error
	if res.status != http.StatusTooManyRequests || json.Unmarshal(res.body, &restErr) != nil ||
		restErr.Code != out.code || restErr.Message != errUploadQuota.Message {
		t.Errorf("REST upload over the same cap = %s, want 429 and the MCP tool error %s", res, out.code)
	}
	if got := f.messageCount(t); got != messages {
		t.Errorf("the refused post stored %d message(s)", got-messages)
	}
	if got := f.countFiles(t); got != 1 {
		t.Errorf("files after the refused post = %d, want only the first upload", got)
	}
	f.assertDisk(t, first)
}
