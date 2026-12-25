package main

import (
	"reflect"
	"testing"
)

// The hand-written protobuf of agentmarks.go, against bytes built field by
// field from livekit_rtc.proto and livekit_models.proto.

func TestMetadataUpdateSignal(t *testing.T) {
	tests := []struct {
		name string
		u    metadataUpdate
		want []byte
	}{
		{"name only", metadataUpdate{name: "ab", requestID: 7},
			// SignalRequest.update_metadata (15, bytes) { name (2) "ab", request_id (4) 7 }
			[]byte{15<<3 | 2, 6, 2<<3 | 2, 2, 'a', 'b', 4 << 3, 7}},
		{"metadata only", metadataUpdate{metadata: "m", requestID: 1},
			[]byte{15<<3 | 2, 5, 1<<3 | 2, 1, 'm', 4 << 3, 1}},
		{"one attribute", metadataUpdate{attributes: map[string]string{"k": "v"}, requestID: 300},
			// attributes (3) entry { key (1) "k", value (2) "v" }; 300 is the varint ac 02
			[]byte{15<<3 | 2, 11, 3<<3 | 2, 6, 1<<3 | 2, 1, 'k', 2<<3 | 2, 1, 'v', 4 << 3, 0xac, 0x02}},
		{"an attribute removed is an empty value", metadataUpdate{attributes: map[string]string{"k": ""}, requestID: 2},
			[]byte{15<<3 | 2, 9, 3<<3 | 2, 5, 1<<3 | 2, 1, 'k', 2<<3 | 2, 0, 4 << 3, 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.u.signal(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("signal() = % x, want % x", got, tt.want)
			}
		})
	}
}

func TestDecodeParticipant(t *testing.T) {
	entry := append(pbBytes(1, []byte("conch.kind")), pbBytes(2, []byte("agent"))...)
	var b []byte
	b = append(b, pbBytes(1, []byte("PA_x"))...)
	b = append(b, pbBytes(2, []byte("p9"))...)
	b = append(b, pbVarint(3, 1)...)
	b = append(b, pbBytes(5, []byte("meta"))...)
	b = append(b, pbVarint(6, 12345)...) // joined_at: skipped
	b = append(b, pbBytes(9, []byte("[agent] x"))...)
	b = append(b, pbVarint(10, 4)...)
	b = append(b, pbBytes(15, entry)...)
	want := participantInfo{SID: "PA_x", Identity: "p9", Name: "[agent] x", Metadata: "meta", Attributes: map[string]string{"conch.kind": "agent"}, State: 1, Version: 4}
	if got := decodeParticipant(b); !reflect.DeepEqual(got, want) {
		t.Errorf("decodeParticipant = %+v, want %+v", got, want)
	}
}

func TestPBFields(t *testing.T) {
	tests := []struct {
		name    string
		in      []byte
		want    int
		wantErr bool
	}{
		{"empty", nil, 0, false},
		{"varint and bytes", append(pbVarint(1, 5), pbBytes(2, []byte("xy"))...), 2, false},
		{"fixed64 and fixed32 skipped", []byte{1<<3 | 1, 0, 0, 0, 0, 0, 0, 0, 0, 2<<3 | 5, 0, 0, 0, 0}, 2, false},
		{"length past the end", []byte{1<<3 | 2, 5, 'a'}, 0, true},
		{"truncated varint", []byte{1 << 3, 0x80}, 0, true},
		{"group wire type", []byte{1<<3 | 3}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pbFields(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if !tt.wantErr && len(got) != tt.want {
				t.Errorf("%d fields, want %d", len(got), tt.want)
			}
		})
	}
}
