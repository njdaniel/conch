package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

var dmInvalidCredential = answer{http.StatusUnauthorized, "unauthenticated"}

// Local direct messages (ADR-017, issues #2019, #2021, #2022 and #2235). Bea
// uses her own credential to open, list and recover her conversations and set
// her contact preference. Ola uses one issued by the operator and gets 403
// own_sign_in_required on the member routes.
// Both are refused the operator's server-wide switch. The steward of that
// switch has no access to Ann and Abe's conversation, even with manage_channels.
//
// Bea names Ann and Abe's conversation and gets the same 404 dm_not_found
// as for a conversation that never existed. Their local message ID is also
// absent from her empty conversation with Bob. Once she sends her first
// message, it has ID 1 even though A has already sent a message.

// bobOf is the B member the prober opens a conversation with: the first of
// B's people who is not the prober. The route check's stand-in world has one
// person, who is then the stand-in's peer too (no request is sent).
func bobOf(w *world) int64 {
	for _, p := range w.b.people {
		if p.id != w.prober.id {
			return p.id
		}
	}
	return w.prober.id
}

// dmPersonRESTRows lists each DM route that requires a person's own credential.
// The member, operator, agent and revocation checks reuse these requests.
func dmPersonRESTRows() []row {
	rows := []row{
		{route: "POST /v1/dms", what: "opens a conversation with a member of her own group", own: true, withoutPassword: personNotOwn, inspect: checkDMOpen,
			probe: func(w *world, _ subject) probe { return post("/v1/dms", schema.OpenDMRequestV1{PeerID: bobOf(w)}) }},
		{route: "GET /v1/dms", what: "lists her own inbox", own: true, withoutPassword: personNotOwn, inspect: checkDMInbox,
			probe: func(*world, subject) probe { return get("/v1/dms") }},
		{route: "GET /v1/dms/preferences", what: "reads her own contact preference", own: true, withoutPassword: personNotOwn, inspect: checkDMPreferences,
			probe: func(*world, subject) probe { return get("/v1/dms/preferences") }},
		{route: "PUT /v1/dms/preferences", what: "sets her own contact preference", own: true, withoutPassword: personNotOwn, inspect: checkDMPreferences,
			probe: func(*world, subject) probe { return put("/v1/dms/preferences", schema.DefaultDMPreferences()) }},
		{route: "GET /v1/dms/snapshot", what: "recovers her own inbox and unread counts", own: true, withoutPassword: personNotOwn, inspect: checkDMSnapshot,
			probe: func(*world, subject) probe { return get("/v1/dms/snapshot") }},
		{route: "GET /v1/dms/{conversation}", what: "reads A's conversation by id", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(_ *world, s subject) probe { return get("/v1/dms/" + id(s.id)) }},
		{route: "GET /v1/dms/{conversation}/changes", what: "reads message changes in A's conversation", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(_ *world, s subject) probe { return get("/v1/dms/" + id(s.id) + "/changes") }},
		{route: "PUT /v1/dms/{conversation}/read-state", what: "marks A's conversation as read", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(w *world, s subject) probe {
				return put("/v1/dms/"+id(s.id)+"/read-state", schema.MarkReadRequestV1{LastReadID: w.a.dmMessageID})
			}},
		{route: "PUT /v1/dms/{conversation}/state", what: "hides A's conversation by id", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(_ *world, s subject) probe {
				return put("/v1/dms/"+id(s.id)+"/state", schema.SetDMStateRequestV1{State: schema.DMStateHidden})
			}},
		// Search (#2024) refuses as history does, and B's own conversation
		// never matches A's text.
		{route: "GET /v1/dms/{conversation}/search", what: "searches A's conversation for A's message text", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(w *world, s subject) probe { return get(dmSearchPath(s.id, w.aName("word-dm"))) }},
		{route: "GET /v1/dms/{conversation}/search", what: "searches her own conversation for A's message text", own: true, withoutPassword: personNotOwn, inspect: checkDMSearchEmpty,
			probe: func(w *world, _ subject) probe { return get(dmSearchPath(w.b.dmID, w.aName("word-dm"))) }},
		// Translation (#2838): the conversation before the provider, so the
		// answer is the same with none configured, as here (translationrows.go).
		{route: "POST /v1/dms/{conversation}/translations", what: "asks for a translation of A's direct message", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(w *world, s subject) probe {
				return post("/v1/dms/"+id(s.id)+"/translations", schema.TranslateMessagesRequestV1{
					RequestID: "iso", Target: "en", MessageIDs: []int64{w.a.dmMessageID}, Mode: schema.TranslationModeExplicit})
			}},
	}

	for _, r := range dmMessageRoutes {
		rows = append(rows, row{route: r.route, what: r.what, pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(w *world, s subject) probe { return r.probe(dmMessagesPath(s.id), w.a.dmMessageID) }})
	}
	return append(rows, dmFileRows()...)
}

// dmMatrixRows adds the administrative gates and member-only comparisons.
func dmMatrixRows() []row {
	rows := append(dmPersonRESTRows(),
		row{route: "GET /v1/dms/settings", what: "reads the operator's server-wide DM switch", want: operatorOnly,
			probe: func(*world, subject) probe { return get("/v1/dms/settings") }},
		row{route: "PUT /v1/dms/settings", what: "turns off DMs server-wide as a member", want: operatorOnly,
			probe: func(*world, subject) probe {
				return put("/v1/dms/settings", schema.DMServerSettingsV1{DMsEnabled: false})
			}},
		row{route: "PUT /v1/principals/{id}/dm-permission", what: "switches an A tester's DMs off", pick: aMember, want: operatorOnly,
			probe: func(_ *world, s subject) probe {
				return put("/v1/principals/"+id(s.id)+"/dm-permission", schema.DMPermissionRequestV1{DMAllowed: false})
			}},
		row{route: "POST /v1/dms", what: "tries to open a DM with a hidden principal", pick: aHidden,
			want: answer{http.StatusNotFound, "principal_not_found"}, withoutPassword: personNotOwn,
			probe: func(_ *world, s subject) probe { return post("/v1/dms", schema.OpenDMRequestV1{PeerID: s.id}) }},
	)
	for _, r := range dmMessageRoutes {
		if r.item {
			rows = append(rows, row{route: r.route, what: "targets an unissued message ID in B's empty conversation", pick: aDMMessage, want: messageNotFound, withoutPassword: personNotOwn,
				probe: func(w *world, s subject) probe { return r.probe(dmMessagesPath(w.b.dmID), s.id) }})
		}
	}
	for _, cursor := range []struct{ name, query string }{{"after", "after="}, {"before", "order=desc&before="}} {
		rows = append(rows, row{route: "GET /v1/dms/{conversation}/messages", what: "pages B's empty conversation using A's local message ID as " + cursor.name,
			pick: aDMMessage, want: answer{http.StatusBadRequest, "invalid_request"}, withoutPassword: personNotOwn,
			probe: func(w *world, s subject) probe { return get(dmMessagesPath(w.b.dmID) + "?" + cursor.query + id(s.id)) }})
	}
	rows = append(rows, row{route: "POST /v1/dms/{conversation}/files", what: "uploads a picture to B's own conversation",
		own: true, withoutPassword: personNotOwn, inspect: checkDMUpload,
		probe: func(w *world, _ subject) probe {
			return probe{method: http.MethodPost, path: dmFilesPath(w.b.dmID) + "?filename=b.png", raw: []byte("B's picture"), contentType: "image/png"}
		}})
	rows = append(rows, row{route: "POST /v1/dms/{conversation}/messages", what: "sends the first message in B's conversation",
		own: true, withoutPassword: personNotOwn, inspect: checkDMFirstSend,
		probe: func(w *world, _ subject) probe {
			return post(dmMessagesPath(w.b.dmID), schema.PostDMMessageRequestV1{Body: "B's first direct message", ClientNonce: "isolation-first"})
		}})
	return rows
}

func checkDMUpload(w *world, _ api, body []byte) error {
	var file schema.DMFileV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return err
	}
	if err := file.Validate(); err != nil {
		return err
	}
	if file.ConversationID != w.b.dmID || file.UploaderID != w.prober.id || file.ID <= 0 {
		return fmt.Errorf("the upload to B's conversation returned %+v", file)
	}
	return nil
}

func checkDMFirstSend(w *world, _ api, body []byte) error {
	var sent schema.PostDMMessageResponseV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sent); err != nil {
		return err
	}
	if err := sent.Validate(); err != nil {
		return err
	}
	if sent.Replayed || sent.Message.ConversationID != w.b.dmID || sent.Message.ID != 1 || sent.Message.AuthorID != w.prober.id {
		return fmt.Errorf("first send in B's conversation returned %+v, want a new message at local ID 1", sent)
	}
	return nil
}

func checkDMPreferences(_ *world, _ api, body []byte) error {
	var prefs schema.DMPreferencesV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&prefs); err != nil {
		return fmt.Errorf("invalid DM preference response: %w", err)
	}
	if want := schema.DefaultDMPreferences(); prefs != want {
		return fmt.Errorf("DM preference = %+v, want %+v", prefs, want)
	}
	return nil
}

var dmMessageRoutes = []struct {
	route string
	what  string
	item  bool // the path also addresses a message
	probe func(path string, message int64) probe
}{
	{route: "GET /v1/dms/{conversation}/messages", what: "reads A's conversation history",
		probe: func(path string, _ int64) probe { return get(path) }},
	{route: "POST /v1/dms/{conversation}/messages", what: "sends a message to A's conversation",
		probe: func(path string, _ int64) probe {
			return post(path, schema.PostDMMessageRequestV1{Body: "a message from another session", ClientNonce: "isolation-probe"})
		}},
	{route: "PATCH /v1/dms/{conversation}/messages/{message}", what: "edits a message in A's conversation", item: true,
		probe: func(path string, message int64) probe {
			return probe{method: http.MethodPatch, path: path + "/" + id(message), body: schema.EditDMMessageRequestV1{Body: "an edit from another session"}}
		}},
	{route: "DELETE /v1/dms/{conversation}/messages/{message}", what: "removes a message in A's conversation", item: true,
		probe: func(path string, message int64) probe { return del(path + "/" + id(message)) }},
}

func dmMessagesPath(conversation int64) string {
	return "/v1/dms/" + id(conversation) + "/messages"
}

func dmSearchPath(conversation int64, q string) string {
	return "/v1/dms/" + id(conversation) + "/search?q=" + url.QueryEscape(q)
}

// checkDMSearchEmpty: B's own conversation holds none of A's text.
func checkDMSearchEmpty(_ *world, _ api, body []byte) error {
	var page schema.SearchDMMessagesResponseV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&page); err != nil {
		return fmt.Errorf("the search is not a DM search page: %w", err)
	}
	if err := page.Validate(); err != nil {
		return err
	}
	if len(page.Messages) != 0 || page.NextBefore != 0 {
		return fmt.Errorf("searching B's conversation for A's text returned %+v", page)
	}
	return nil
}

func aDMMessage(w *world) subject {
	return subject{kind: dmMessageKind(w.a.dmID), id: w.a.dmMessageID}
}

func (w *world) seedDMMessage(ann *member) error {
	// Ann attaches one picture to the fixture message and leaves a second
	// upload pending: the two states a DM file has.
	attached, err := w.uploadDMFile(ann, w.a.dmID, w.aName("word-dm-file"))
	if err != nil {
		return err
	}
	pending, err := w.uploadDMFile(ann, w.a.dmID, w.aName("word-dm-pending"))
	if err != nil {
		return err
	}
	w.a.dmFileID, w.a.dmPendingFileID = attached.ID, pending.ID
	w.marks.id(dmFileKind(w.a.dmID), "A's direct message file", attached.ID)
	w.marks.id(dmFileKind(w.a.dmID), "A's pending direct message file", pending.ID)
	body := w.aName("word-dm")
	var sent schema.PostDMMessageResponseV1
	if err := ann.api.call(http.MethodPost, dmMessagesPath(w.a.dmID), schema.PostDMMessageRequestV1{Body: body, ClientNonce: "isolation-fixture", FileIDs: []int64{attached.ID}}, &sent); err != nil {
		return fmt.Errorf("ann sends a direct message to abe: %w", err)
	}
	if err := sent.Validate(); err != nil {
		return fmt.Errorf("ann's direct message: %w", err)
	}
	w.a.dmMessageID = sent.Message.ID
	w.marks.id(dmMessageKind(w.a.dmID), "A's direct message", w.a.dmMessageID)
	w.marks.str("A's direct message", body)
	return nil
}

// uploadDMFile has m upload content as a picture to a conversation. The text
// is one of A's, so a response that carries the file's bytes is a leak.
func (w *world) uploadDMFile(m *member, conversation int64, content string) (schema.DMFileV1, error) {
	var file schema.DMFileV1
	status, data, err := m.api.send(http.MethodPost, dmFilesPath(conversation)+"?filename="+content+".png", "image/png", []byte(content))
	if err != nil {
		return file, err
	}
	if status != http.StatusCreated {
		return file, fmt.Errorf("%s uploads to conversation %d: %d %s", m.name, conversation, status, data)
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return file, err
	}
	if err := file.Validate(); err != nil {
		return file, err
	}
	w.marks.str("A's direct message file name", content)
	return file, nil
}

func dmFilesPath(conversation int64) string { return "/v1/dms/" + id(conversation) + "/files" }

// dmFileRoutes are the DM file routes (#2023), each tried against A's
// conversation and files: the upload, the metadata and the bytes. A file's id
// is a number within its conversation, so a row also tries A's file numbers
// in B's own conversation, where they name nothing.
func dmFileRows() []row {
	var rows []row
	upload := func(conversation int64) probe {
		return probe{method: http.MethodPost, path: dmFilesPath(conversation) + "?filename=x.png", raw: []byte("x"), contentType: "image/png"}
	}
	rows = append(rows, row{route: "POST /v1/dms/{conversation}/files", what: "uploads to A's conversation", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
		probe: func(_ *world, s subject) probe { return upload(s.id) }})
	for _, r := range []struct{ suffix, what string }{{"", "reads the metadata of"}, {"/content", "downloads"}} {
		route := "GET /v1/dms/{conversation}/files/{file}" + r.suffix
		for _, f := range []struct {
			name string
			file func(w *world) int64
		}{
			{"A's attached file", func(w *world) int64 { return w.a.dmFileID }},
			{"A's pending file", func(w *world) int64 { return w.a.dmPendingFileID }},
		} {
			rows = append(rows,
				row{route: route, what: r.what + " " + f.name + " in A's conversation", pick: aConversation, want: dmNotFound, withoutPassword: personNotOwn,
					probe: func(w *world, s subject) probe { return get(dmFilesPath(s.id) + "/" + id(f.file(w)) + r.suffix) }},
				row{route: route, what: r.what + " " + f.name + "'s number in B's own conversation", pick: aDMFile, want: dmNotFound, withoutPassword: personNotOwn,
					probe: func(w *world, s subject) probe { return get(dmFilesPath(w.b.dmID) + "/" + id(s.id) + r.suffix) }})
		}
	}
	return rows
}

func dmFileKind(conversationID int64) string {
	return fmt.Sprintf("dm_file in conversation %d", conversationID)
}

// aDMFile is A's attached file; the subject is the number alone, which names
// nothing in any other conversation.
func aDMFile(w *world) subject { return subject{kind: dmFileKind(w.a.dmID), id: w.a.dmFileID} }

// The DM routes (issue #2019) refuse an agent first, with the same audited
// reason as the person stream (#2098). No id it names is looked up.
// The administrative switches are covered by the AI admin matrix.
func dmAgentRows() []row {
	rows := dmPersonRESTRows()
	for i := range rows {
		r := &rows[i]
		r.own, r.withoutPassword, r.want = false, answer{}, operatorOnly
	}
	return rows
}

// checkDMOperator uses the bootstrapped owner's own credential and verifies
// that channel management grants no access to the pair's DM or inbox entries.
func (w *world) checkDMOperator() error {
	prober := w.prober
	defer func() { w.prober = prober }()
	var who schema.WhoAmIResponseV1
	if err := w.op.call(http.MethodGet, "/v1/whoami", nil, &who); err != nil {
		return err
	}
	if !slices.Contains(who.Permissions, schema.PermManageChannels) {
		return fmt.Errorf("the operator lacks manage_channels")
	}
	operator := &member{name: who.Name, id: who.ID, api: w.op, password: true}
	rows := personMatrixRows()
	for _, r := range dmPersonRESTRows() {
		if r.pick != nil || r.route == "GET /v1/dms" || r.route == "GET /v1/dms/snapshot" {
			rows = append(rows, r)
		}
	}
	_, err := w.runMatrix(operator, rows)
	return err
}

// checkDMParticipantRefused tries Ann's own conversation. For act-as, the
// caller-only routes and both socket handshakes already run as Ola.
func (w *world) checkDMParticipantRefused(m *member, want answer) error {
	prober := w.prober
	defer func() { w.prober = prober }()
	var rows []row
	for _, r := range dmPersonRESTRows() {
		if want == personNotOwn && r.pick == nil {
			continue
		}
		if r.route == "POST /v1/dms" {
			r.probe = func(w *world, _ subject) probe {
				return post("/v1/dms", schema.OpenDMRequestV1{PeerID: w.a.people[1].id})
			}
		}
		r.own, r.withoutPassword, r.want = false, answer{}, want
		rows = append(rows, r)
	}
	if want != personNotOwn {
		rows = append(rows, row{route: "GET /v1/events/person/ws", what: "reopens the person stream with the invalid bearer", want: want,
			probe: func(*world, subject) probe { return personSock(false) }})
	}
	_, err := w.runMatrix(m, rows)
	return err
}

// liveDMSignIn checks a self-issued sign-in can read Ann's fixture. The act-as
// credential cannot read even on that same account. The self-made credential
// keeps the fixture and Ann's call history after renewal. A separate,
// undoctored sign-in is returned to carry the revocation proof.
func (w *world) liveDMSignIn(ann *member) (*member, error) {
	session, err := w.signIn(w.newcomer("Ann's DM sign-in"), ann.name, ann.id, joinPassword)
	if err != nil {
		return nil, err
	}
	w.registerMember(session)
	if err := w.checkDMFixture(session); err != nil {
		return nil, err
	}
	callsBefore, err := w.ownCallHistory(session)
	if err != nil {
		return nil, fmt.Errorf("the self-made sign-in before renewal: %w", err)
	}
	// Password sign-ins are renewable, and public issuance cannot make a
	// self-made fixed-expiry credential. Clear only renew_ms on this real
	// sign-in, leaving its bearer, id, expiry and self-made provenance intact.
	if err := w.underDB("UPDATE credentials SET renew_ms = NULL WHERE id = ?", session.credID); err != nil {
		return nil, fmt.Errorf("make Ann's self-made sign-in fixed-expiry: %w", err)
	}
	if err := w.renewCredential(session, session.expiresAt.Time().Add(time.Hour)); err != nil {
		return nil, fmt.Errorf("renew Ann's self-made sign-in: %w", err)
	}
	if err := w.checkDMFixture(session); err != nil {
		return nil, fmt.Errorf("the renewed self-made sign-in: %w", err)
	}
	callsAfter, err := w.ownCallHistory(session)
	if err != nil {
		return nil, fmt.Errorf("the renewed self-made sign-in: %w", err)
	}
	if !bytes.Equal(callsAfter, callsBefore) {
		return nil, fmt.Errorf("the call history changed when Ann's self-made credential was renewed")
	}
	proof, err := w.signIn(w.newcomer("Ann's DM revocation sign-in"), ann.name, ann.id, joinPassword)
	if err != nil {
		return nil, err
	}
	w.registerMember(proof)
	if err := w.checkDMFixture(proof); err != nil {
		return nil, fmt.Errorf("the separate DM revocation sign-in: %w", err)
	}
	return proof, nil
}

func (w *world) checkDMFixture(session *member) error {
	var history schema.ListDMMessagesResponseV1
	if err := session.api.call(http.MethodGet, dmMessagesPath(w.a.dmID)+"?order=asc&limit=1", nil, &history); err != nil {
		return err
	}
	if len(history.Messages) != 1 || history.Messages[0].ID != w.a.dmMessageID || history.Messages[0].Body != w.aName("word-dm") {
		return fmt.Errorf("the live sign-in of Ann did not read the fixture message in her conversation")
	}
	return nil
}

// checkDMOpen is the open row's own check: the answer is a valid response, the
// conversation is the prober's with bob, and it says nothing of when or by
// whom it was opened (no created_at, no message).
func checkDMOpen(w *world, _ api, body []byte) error {
	var resp schema.OpenDMResponseV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return fmt.Errorf("the open's answer is not a conversation: %w", err)
	}
	if err := resp.Validate(); err != nil {
		return err
	}
	c := resp.Conversation
	if c.PeerID != bobOf(w) || !slices.Contains(c.ParticipantIDs, w.prober.id) || c.ID == w.a.dmID {
		return fmt.Errorf("the open answered conversation %d of %v, want the prober's with %d", c.ID, c.ParticipantIDs, bobOf(w))
	}
	if c.CreatedAt != nil || c.LastMessageID != 0 || c.State != schema.DMStateOpen {
		return fmt.Errorf("an empty open carries a trace: %+v", c)
	}
	return nil
}

// checkDMInbox is the inbox row's own check: a valid page, every conversation
// the prober's own, and none of A's.
func checkDMInbox(w *world, _ api, body []byte) error {
	var page schema.ListDMConversationsResponseV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&page); err != nil {
		return fmt.Errorf("the inbox is not a list of conversations: %w", err)
	}
	if err := page.Validate(); err != nil {
		return err
	}
	return checkDMConversations(w, page.Conversations, page.NextCursor != "")
}

func checkDMSnapshot(w *world, _ api, body []byte) error {
	var snapshot schema.DMSnapshotV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snapshot); err != nil {
		return fmt.Errorf("the snapshot is not a DM snapshot: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	return checkDMConversations(w, snapshot.Conversations, snapshot.More)
}

func checkDMConversations(w *world, rows []schema.DMConversationV1, more bool) error {
	// ADR-017 allows the operator's own pairs. At this point in the fixture
	// only Ann and Abe, and Bea and Bob, have opened conversations.
	if w.prober.api == w.op && (len(rows) != 0 || more) {
		return fmt.Errorf("the operator has no DM pairs, but the inbox lists %d conversations (more: %t)", len(rows), more)
	}
	for _, c := range rows {
		if c.ID == w.a.dmID || !slices.Contains(c.ParticipantIDs, w.prober.id) {
			return fmt.Errorf("the inbox holds conversation %d of %v", c.ID, c.ParticipantIDs)
		}
		for _, p := range w.a.people {
			if slices.Contains(c.ParticipantIDs, p.id) {
				return fmt.Errorf("the inbox holds a conversation with A's %s", p.name)
			}
		}
	}
	return nil
}
