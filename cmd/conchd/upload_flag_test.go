package main

import (
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
)

func TestParseServeArgsMaxUploadBytes(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     string
		want    int64
		wantErr bool
	}{
		{"default", nil, "", server.DefaultMaxUploadBytes, false},
		{"flag", []string{"--max-upload-bytes", "1000"}, "", 1000, false},
		{"env", nil, "2048", 2048, false},
		{"flag beats env", []string{"--max-upload-bytes=5"}, "2048", 5, false},
		{"zero disables", []string{"--max-upload-bytes", "0"}, "", 0, false},
		{"env zero disables", nil, "0", 0, false},
		{"negative flag", []string{"--max-upload-bytes", "-1"}, "", 0, true},
		{"negative env", nil, "-1", 0, true},
		{"garbage env", nil, "ten", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CONCHD_MAX_UPLOAD_BYTES", tt.env)
			opts, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && opts.maxUploadBytes != tt.want {
				t.Errorf("maxUploadBytes = %d, want %d", opts.maxUploadBytes, tt.want)
			}
		})
	}
}

func TestParseServeArgsAgentUploadsPerHour(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     string
		want    int
		wantErr bool
	}{
		{"default", nil, "", server.DefaultAgentUploadsPerHour, false},
		{"flag", []string{"--agent-uploads-per-hour", "5"}, "", 5, false},
		{"env", nil, "60", 60, false},
		{"flag beats env", []string{"--agent-uploads-per-hour=3"}, "60", 3, false},
		{"zero lets no agent upload", []string{"--agent-uploads-per-hour", "0"}, "", 0, false},
		{"env zero", nil, "0", 0, false},
		{"negative flag", []string{"--agent-uploads-per-hour", "-1"}, "", 0, true},
		{"negative env", nil, "-1", 0, true},
		{"garbage env", nil, "twenty", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CONCHD_AGENT_UPLOADS_PER_HOUR", tt.env)
			opts, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && opts.agentUploads != tt.want {
				t.Errorf("agentUploads = %d, want %d", opts.agentUploads, tt.want)
			}
		})
	}
}

func TestParseServeArgsPendingUploads(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		count   int64
		bytes   int64
		ttl     time.Duration
		wantErr bool
	}{
		{"defaults", nil, nil, server.DefaultMaxPendingUploads, server.DefaultMaxPendingUploadBytes, server.DefaultPendingUploadTTL, false},
		{"flags", []string{"--max-pending-uploads", "3", "--max-pending-upload-bytes=9", "--pending-upload-ttl", "1h"}, nil, 3, 9, time.Hour, false},
		{"env", nil, map[string]string{"CONCHD_MAX_PENDING_UPLOADS": "4", "CONCHD_MAX_PENDING_UPLOAD_BYTES": "10", "CONCHD_PENDING_UPLOAD_TTL": "30m"}, 4, 10, 30 * time.Minute, false},
		{"flag beats env", []string{"--max-pending-uploads", "1"}, map[string]string{"CONCHD_MAX_PENDING_UPLOADS": "4"}, 1, server.DefaultMaxPendingUploadBytes, server.DefaultPendingUploadTTL, false},
		{"zero is no cap, no expiry", []string{"--max-pending-uploads=0", "--max-pending-upload-bytes=0", "--pending-upload-ttl=0"}, nil, 0, 0, 0, false},
		{"negative count", []string{"--max-pending-uploads=-1"}, nil, 0, 0, 0, true},
		{"negative ttl", []string{"--pending-upload-ttl=-1s"}, nil, 0, 0, 0, true},
		{"garbage env count", nil, map[string]string{"CONCHD_MAX_PENDING_UPLOADS": "many"}, 0, 0, 0, true},
		{"garbage env ttl", nil, map[string]string{"CONCHD_PENDING_UPLOAD_TTL": "soon"}, 0, 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"CONCHD_MAX_PENDING_UPLOADS", "CONCHD_MAX_PENDING_UPLOAD_BYTES", "CONCHD_PENDING_UPLOAD_TTL"} {
				t.Setenv(k, tt.env[k])
			}
			opts, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && (opts.maxPendingUploads != tt.count || opts.maxPendingUploadBytes != tt.bytes || opts.pendingUploadTTL != tt.ttl) {
				t.Errorf("got %d, %d, %v; want %d, %d, %v", opts.maxPendingUploads, opts.maxPendingUploadBytes, opts.pendingUploadTTL, tt.count, tt.bytes, tt.ttl)
			}
		})
	}
}

func TestParseServeArgsMaxTotalUploadBytes(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     string
		want    int64
		wantErr bool
	}{
		{"default", nil, "", server.DefaultMaxTotalUploadBytes, false},
		{"flag", []string{"--max-total-upload-bytes", "1000"}, "", 1000, false},
		{"env", nil, "2048", 2048, false},
		{"flag beats env", []string{"--max-total-upload-bytes=5"}, "2048", 5, false},
		{"zero is no cap", []string{"--max-total-upload-bytes=0"}, "", 0, false},
		{"negative flag", []string{"--max-total-upload-bytes=-1"}, "", 0, true},
		{"negative env", nil, "-1", 0, true},
		{"garbage env", nil, "lots", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CONCHD_MAX_TOTAL_UPLOAD_BYTES", tt.env)
			opts, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && opts.maxTotalUploadBytes != tt.want {
				t.Errorf("maxTotalUploadBytes = %d, want %d", opts.maxTotalUploadBytes, tt.want)
			}
		})
	}
}
