package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Personal voice preferences (issue #2630): the owner's document and nobody
// else's, replacement and normalisation, the limit, ids that are nobody, and
// that nothing is audited.

// voiceVolumeUpdatedAt is when owner's row for principal last changed, in
// Unix milliseconds, and whether there is a row.
func voiceVolumeUpdatedAt(t *testing.T, s *Store, owner, principal int64) (int64, bool) {
	t.Helper()
	rows, err := s.db.Query(`SELECT updated_at FROM voice_volumes WHERE owner_id = ? AND principal_id = ?`, owner, principal)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return 0, false
	}
	var at int64
	if err := rows.Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at, true
}

func voiceVolumeRows(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM voice_volumes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestVoicePreferencesSetAndRead(t *testing.T) {
	const nobody = 987654
	tests := []struct {
		name string
		// puts are applied in order; want is what the last one answers and
		// what a read then returns.
		puts [][]schema.VoiceVolumeV1
		want []schema.VoiceVolumeV1
	}{
		{
			name: "nothing set is the default",
			want: []schema.VoiceVolumeV1{},
		},
		{
			name: "a mute and a volume",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: 3, VolumePercent: 0}, {PrincipalID: 2, VolumePercent: 35}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 35}, {PrincipalID: 3, VolumePercent: 0}},
		},
		{
			name: "a mute remembers what to return to",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: 60}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: 60}},
		},
		{
			name: "returning to full volume is the default and is not kept",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: schema.MaxVoiceVolumePercent}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0}},
		},
		{
			name: "full volume is the default and is not kept",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: 2, VolumePercent: schema.MaxVoiceVolumePercent}, {PrincipalID: 3, VolumePercent: 1}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 1}},
		},
		{
			name: "the answer is in ascending id order whatever the request's",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: 40, VolumePercent: 10}, {PrincipalID: 3, VolumePercent: 20}, {PrincipalID: 12, VolumePercent: 0}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 20}, {PrincipalID: 12, VolumePercent: 0}, {PrincipalID: 40, VolumePercent: 10}},
		},
		{
			name: "a second document replaces the first whole",
			puts: [][]schema.VoiceVolumeV1{
				{{PrincipalID: 2, VolumePercent: 0}, {PrincipalID: 3, VolumePercent: 35}, {PrincipalID: 4, VolumePercent: 50}},
				{{PrincipalID: 3, VolumePercent: 0, UnmutePercent: 35}, {PrincipalID: 5, VolumePercent: 80}},
			},
			want: []schema.VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 0, UnmutePercent: 35}, {PrincipalID: 5, VolumePercent: 80}},
		},
		{
			name: "unmuting to full volume by naming it clears the entry",
			puts: [][]schema.VoiceVolumeV1{
				{{PrincipalID: 2, VolumePercent: 0}},
				{{PrincipalID: 2, VolumePercent: schema.MaxVoiceVolumePercent}},
			},
			want: []schema.VoiceVolumeV1{},
		},
		{
			name: "an empty document clears everything",
			puts: [][]schema.VoiceVolumeV1{
				{{PrincipalID: 2, VolumePercent: 0}, {PrincipalID: 3, VolumePercent: 35}},
				{},
			},
			want: []schema.VoiceVolumeV1{},
		},
		{
			// The id is stored as given and never looked up, so the answer
			// about nobody is the answer about anybody.
			name: "an id that is nobody is kept like any other",
			puts: [][]schema.VoiceVolumeV1{{{PrincipalID: nobody, VolumePercent: 0}, {PrincipalID: 2, VolumePercent: 0}}},
			want: []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0}, {PrincipalID: nobody, VolumePercent: 0}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			ctx := context.Background()
			owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
			if err != nil {
				t.Fatal(err)
			}
			// The table's ids are small numbers; the owner must be none of
			// them, so that no entry names the owner.
			for _, put := range tt.puts {
				for _, v := range put {
					if v.PrincipalID == owner.ID {
						t.Fatalf("the test names the owner's id %d", owner.ID)
					}
				}
			}
			at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
			for i, put := range tt.puts {
				sent := append([]schema.VoiceVolumeV1{}, put...)
				got, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: put}, at.Add(time.Duration(i)*time.Minute))
				if err != nil {
					t.Fatalf("SetVoicePreferences #%d: %v", i+1, err)
				}
				if err := got.Validate(); err != nil {
					t.Errorf("answer #%d does not validate: %v", i+1, err)
				}
				if !reflect.DeepEqual(put, sent) {
					t.Errorf("SetVoicePreferences #%d changed its argument: %+v, sent %+v", i+1, put, sent)
				}
				if i == len(tt.puts)-1 && !reflect.DeepEqual(got.Volumes, tt.want) {
					t.Errorf("answer = %+v, want %+v", got.Volumes, tt.want)
				}
			}
			got, err := s.VoicePreferences(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := got.Validate(); err != nil {
				t.Errorf("document does not validate: %v", err)
			}
			if !reflect.DeepEqual(got.Volumes, tt.want) {
				t.Errorf("VoicePreferences = %+v, want %+v", got.Volumes, tt.want)
			}
			if n := voiceVolumeRows(t, s); n != len(tt.want) {
				t.Errorf("%d rows stored, want %d: a default entry has no row", n, len(tt.want))
			}
		})
	}
}

// The document is the owner's alone: nobody else's read shows it, not the
// muted person's, not an agent's, not an id that is nobody; and another
// owner's write does not touch it.
func TestVoicePreferencesOwnOnly(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	mk := func(kind PrincipalKind, name string) Principal {
		p, err := s.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	owner, target, bot, other := mk(PrincipalHuman, "owner"), mk(PrincipalHuman, "target"), mk(PrincipalAgent, "bot"), mk(PrincipalHuman, "other")
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// A person and an agent are muted the same way.
	mine := []schema.VoiceVolumeV1{{PrincipalID: target.ID, VolumePercent: 0}, {PrincipalID: bot.ID, VolumePercent: 0, UnmutePercent: 40}}
	if _, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: mine}, at); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{target.ID, bot.ID, other.ID, 987654} {
		got, err := s.VoicePreferences(ctx, id)
		if err != nil || !reflect.DeepEqual(got, schema.DefaultVoicePreferences()) {
			t.Errorf("VoicePreferences(%d) = %+v, %v; want the default", id, got, err)
		}
	}

	// The muted person mutes the owner back, and a third person sets and
	// clears their own: the owner's document is as it was.
	if _, err := s.SetVoicePreferences(ctx, target.ID, schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{{PrincipalID: owner.ID, VolumePercent: 0}}}, at); err != nil {
		t.Fatal(err)
	}
	for _, put := range [][]schema.VoiceVolumeV1{{{PrincipalID: target.ID, VolumePercent: 70}}, {}} {
		if _, err := s.SetVoicePreferences(ctx, other.ID, schema.VoicePreferencesV1{Volumes: put}, at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.VoicePreferences(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := normalizeVoiceVolumes(mine)
	if !reflect.DeepEqual(got.Volumes, want) {
		t.Errorf("the owner's document = %+v, want %+v", got.Volumes, want)
	}
	theirs, err := s.VoicePreferences(ctx, target.ID)
	if err != nil || len(theirs.Volumes) != 1 || theirs.Volumes[0] != (schema.VoiceVolumeV1{PrincipalID: owner.ID, VolumePercent: 0}) {
		t.Errorf("the muted person's own document = %+v, %v", theirs, err)
	}
}

// What the schema refuses the store refuses, and so is an entry that names
// the owner; a refused document changes nothing.
func TestVoicePreferencesRefusals(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	kept := []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 1, VolumePercent: 35}}
	if _, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: kept}, at); err != nil {
		t.Fatal(err)
	}
	over := make([]schema.VoiceVolumeV1, schema.MaxVoiceVolumes+1)
	for i := range over {
		over[i] = schema.VoiceVolumeV1{PrincipalID: owner.ID + 1 + int64(i), VolumePercent: 0}
	}
	tests := []struct {
		name    string
		volumes []schema.VoiceVolumeV1
		// self is true when the refusal is ErrVoiceVolumeSelf; otherwise the
		// error is the schema's and contains wantErr.
		self    bool
		wantErr string
	}{
		{"null list", nil, false, "must be a list"},
		{"over the limit", over, false, "over the limit"},
		{"no id", []schema.VoiceVolumeV1{{VolumePercent: 0}}, false, "principal_id must be positive"},
		{"volume over full", []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 2, VolumePercent: 101}}, false, "volume_percent must be between"},
		{"negative volume", []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 2, VolumePercent: -1}}, false, "volume_percent must be between"},
		{"a volume to return to on an entry that is not muted", []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 2, VolumePercent: 20, UnmutePercent: 60}}, false, "belongs to a muted entry"},
		{"a participant twice", []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 2, VolumePercent: 20}, {PrincipalID: owner.ID + 2, VolumePercent: 0}}, false, "listed twice"},
		{"the owner", []schema.VoiceVolumeV1{{PrincipalID: owner.ID, VolumePercent: 0}}, true, ""},
		{"the owner among others", []schema.VoiceVolumeV1{{PrincipalID: owner.ID + 2, VolumePercent: 0}, {PrincipalID: owner.ID, VolumePercent: 50}}, true, ""},
		// Full volume would not be stored, but the owner is still not a
		// participant a document may name.
		{"the owner at full volume", []schema.VoiceVolumeV1{{PrincipalID: owner.ID, VolumePercent: schema.MaxVoiceVolumePercent}}, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: tt.volumes}, at.Add(time.Hour))
			switch {
			case tt.self:
				if !errors.Is(err, ErrVoiceVolumeSelf) {
					t.Fatalf("SetVoicePreferences = %v, want ErrVoiceVolumeSelf", err)
				}
			case err == nil || !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("SetVoicePreferences = %v, want it to contain %q", err, tt.wantErr)
			}
			got, err := s.VoicePreferences(ctx, owner.ID)
			if err != nil || !reflect.DeepEqual(got.Volumes, kept) {
				t.Errorf("after the refusal the document = %+v, %v; want it unchanged %+v", got.Volumes, err, kept)
			}
		})
	}
}

// A full document is stored, and replaced by another full one.
func TestVoicePreferencesAtTheLimit(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	full := func(firstID int64, percent int) []schema.VoiceVolumeV1 {
		out := make([]schema.VoiceVolumeV1, schema.MaxVoiceVolumes)
		for i := range out {
			out[i] = schema.VoiceVolumeV1{PrincipalID: firstID + int64(i), VolumePercent: percent}
		}
		return out
	}
	for i, doc := range [][]schema.VoiceVolumeV1{full(owner.ID+1, 0), full(owner.ID+300, 45)} {
		got, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: doc}, at)
		if err != nil {
			t.Fatalf("full document #%d: %v", i+1, err)
		}
		if !reflect.DeepEqual(got.Volumes, doc) {
			t.Errorf("full document #%d was not answered as sent", i+1)
		}
		read, err := s.VoicePreferences(ctx, owner.ID)
		if err != nil || !reflect.DeepEqual(read.Volumes, doc) {
			t.Errorf("full document #%d was not read back as sent (%v)", i+1, err)
		}
		if n := voiceVolumeRows(t, s); n != schema.MaxVoiceVolumes {
			t.Errorf("after full document #%d: %d rows, want %d", i+1, n, schema.MaxVoiceVolumes)
		}
	}
}

// Only what differs is written: an entry sent back unchanged keeps its time,
// a changed one gets the new time, and a dropped one loses its row.
func TestVoicePreferencesWritesOnlyChanges(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	same, changed, dropped, added := owner.ID+1, owner.ID+2, owner.ID+3, owner.ID+4
	if _, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{
		{PrincipalID: same, VolumePercent: 35}, {PrincipalID: changed, VolumePercent: 50}, {PrincipalID: dropped, VolumePercent: 0},
	}}, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{
		{PrincipalID: same, VolumePercent: 35}, {PrincipalID: changed, VolumePercent: 0, UnmutePercent: 50}, {PrincipalID: added, VolumePercent: 80},
	}}, second); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		principal int64
		wantRow   bool
		wantAt    time.Time
	}{
		{"unchanged keeps its time", same, true, first},
		{"changed gets the new time", changed, true, second},
		{"added gets the new time", added, true, second},
		{"dropped has no row", dropped, false, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at, ok := voiceVolumeUpdatedAt(t, s, owner.ID, tt.principal)
			if ok != tt.wantRow {
				t.Fatalf("row present = %t, want %t", ok, tt.wantRow)
			}
			if ok && at != tt.wantAt.UnixMilli() {
				t.Errorf("updated_at = %d, want %d", at, tt.wantAt.UnixMilli())
			}
		})
	}
}

// Two concurrent replacements leave exactly one of the two documents, never
// a mix of both.
func TestVoicePreferencesConcurrentReplace(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	docs := [2][]schema.VoiceVolumeV1{
		{{PrincipalID: owner.ID + 1, VolumePercent: 0}, {PrincipalID: owner.ID + 2, VolumePercent: 10}},
		{{PrincipalID: owner.ID + 2, VolumePercent: 90}, {PrincipalID: owner.ID + 3, VolumePercent: 0}},
	}
	for round := range 20 {
		var wg sync.WaitGroup
		errs := make([]error, len(docs))
		for i := range docs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: docs[i]}, at)
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, document %d: %v", round, i, err)
			}
		}
		got, err := s.VoicePreferences(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Volumes, docs[0]) && !reflect.DeepEqual(got.Volumes, docs[1]) {
			t.Fatalf("round %d: the document = %+v, want one of the two sent whole", round, got.Volumes)
		}
	}
}

// A write on a condition is asked about what is stored when it writes: refused,
// it changes nothing, and of two writers that began from the same document
// exactly one replaces it (issue #3581).
func TestReplaceVoicePreferencesOnCondition(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	doc := func(ids ...int64) schema.VoicePreferencesV1 {
		out := schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{}}
		for _, id := range ids {
			out.Volumes = append(out.Volumes, schema.VoiceVolumeV1{PrincipalID: owner.ID + id})
		}
		return out
	}
	from := func(read schema.VoicePreferencesV1) func(schema.VoicePreferencesV1) bool {
		return func(stored schema.VoicePreferencesV1) bool { return reflect.DeepEqual(stored, read) }
	}
	steps := []struct {
		name    string
		current func(schema.VoicePreferencesV1) bool
		put     schema.VoicePreferencesV1
		wantErr error
		want    schema.VoicePreferencesV1
	}{
		{"nothing stored is the default document", from(doc()), doc(1), nil, doc(1)},
		{"from the stored document", from(doc(1)), doc(1, 2), nil, doc(1, 2)},
		{"from an older document", from(doc(1)), doc(3), ErrVoicePreferencesChanged, doc(1, 2)},
		{"no condition", nil, doc(4), nil, doc(4)},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			if _, err := s.ReplaceVoicePreferences(ctx, owner.ID, st.put, st.current, at); !errors.Is(err, st.wantErr) {
				t.Fatalf("error = %v, want %v", err, st.wantErr)
			}
			got, err := s.VoicePreferences(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, st.want) {
				t.Errorf("stored %+v, want %+v", got, st.want)
			}
		})
	}

	for round := range 20 {
		read, err := s.VoicePreferences(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		puts := [2]schema.VoicePreferencesV1{doc(int64(10 + 2*round)), doc(int64(11 + 2*round))}
		var wg sync.WaitGroup
		errs := make([]error, len(puts))
		for i := range puts {
			wg.Go(func() { _, errs[i] = s.ReplaceVoicePreferences(ctx, owner.ID, puts[i], from(read), at) })
		}
		wg.Wait()
		won := 0
		if errs[0] != nil {
			won = 1
		}
		if errs[won] != nil || !errors.Is(errs[1-won], ErrVoicePreferencesChanged) {
			t.Fatalf("round %d: errors = %v, want one write and one ErrVoicePreferencesChanged", round, errs)
		}
		got, err := s.VoicePreferences(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, puts[won]) {
			t.Fatalf("round %d: stored %+v, want the winner's %+v", round, got, puts[won])
		}
	}
}

// Whom a person mutes is not the operators' to see: nothing is audited.
func TestVoicePreferencesNotAudited(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	owner, err := s.CreatePrincipal(ctx, PrincipalHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.ListAuditEvents(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, put := range [][]schema.VoiceVolumeV1{{{PrincipalID: owner.ID + 1, VolumePercent: 0}}, {{PrincipalID: owner.ID + 1, VolumePercent: 40}}, {}} {
		if _, err := s.SetVoicePreferences(ctx, owner.ID, schema.VoicePreferencesV1{Volumes: put}, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.VoicePreferences(ctx, owner.ID); err != nil {
		t.Fatal(err)
	}
	after, err := s.ListAuditEvents(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("the audit log grew from %d to %d events: %+v", len(before), len(after), after[len(before):])
	}
}

func TestNormalizeVoiceVolumes(t *testing.T) {
	tests := []struct {
		name string
		in   []schema.VoiceVolumeV1
		want []schema.VoiceVolumeV1
	}{
		{"empty", []schema.VoiceVolumeV1{}, []schema.VoiceVolumeV1{}},
		{"nil is an empty list, not nil", nil, []schema.VoiceVolumeV1{}},
		{"sorted", []schema.VoiceVolumeV1{{PrincipalID: 9, VolumePercent: 1}, {PrincipalID: 2, VolumePercent: 0}}, []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0}, {PrincipalID: 9, VolumePercent: 1}}},
		{"full volume dropped", []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 100}, {PrincipalID: 3, VolumePercent: 99}}, []schema.VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 99}}},
		{"returning to full volume cleared", []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: 100}}, []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0}}},
		{"returning to less kept", []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: 99}}, []schema.VoiceVolumeV1{{PrincipalID: 2, VolumePercent: 0, UnmutePercent: 99}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeVoiceVolumes(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("normalizeVoiceVolumes = %+v, want %+v", got, tt.want)
			}
		})
	}
}
