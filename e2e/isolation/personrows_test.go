package main

import (
	"strings"
	"testing"
)

func TestPersonHelloMarkerCollision(t *testing.T) {
	const instanceID = "0123456789abcdef012345678907aa51"
	const hello = `{"schema":"conch.person_stream_hello.v1","instance_id":"` + instanceID + `"}`
	if leaks := testMarkers().leaks([]byte(hello), asked{}); len(leaks) != 1 || !strings.Contains(leaks[0], "A's message") {
		t.Fatalf("the fixture must collide with A's message marker, got %q", leaks)
	}
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"valid instance id", hello, ""},
		{"extra field", strings.TrimSuffix(hello, "}") + `,"body":"alpha-3fa2c1-07aa51e0"}`, "must hold only schema and instance_id"},
		{"unexpected field", strings.Replace(hello, `"instance_id"`, `"body"`, 1), "unexpected person stream hello field"},
		{"invalid instance id", strings.Replace(hello, instanceID, "alpha-3fa2c1-07aa51e0", 1), "instance_id"},
		{"duplicate instance id", strings.Replace(hello, `"instance_id":`, `"instance_id":"alpha-3fa2c1-07aa51e0","instance_id":`, 1), "must hold only schema and instance_id"},
		{"trailing data", hello + `{"body":"alpha-3fa2c1-07aa51e0"}`, "trailing data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPersonHello([]byte(tc.body))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("checkPersonHello = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}
