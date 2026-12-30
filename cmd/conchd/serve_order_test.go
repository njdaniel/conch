package main

import (
	"database/sql"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/push"
)

// startLog runs serve with args and returns its error and the messages it
// logged, in order.
func startLog(t *testing.T, args ...string) (string, []string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	stderr, logger := os.Stderr, slog.Default()
	os.Stderr = f
	defer func() {
		os.Stderr = stderr
		slog.SetDefault(logger)
		log.SetOutput(stderr)
		log.SetFlags(log.LstdFlags)
		_ = f.Close()
	}()
	serveErr := runServe(args)
	raw, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if serveErr == nil {
		t.Fatal("serve started; every case here stops it")
	}
	return serveErr.Error(), strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// auditActions is the actions of the start in dir's audit log, in order.
func auditActions(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT action FROM audit_events WHERE action IN ('restore_started', 'server_mode', 'passkey_settings') ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " ")
}

// TestServeStartOrder pins what serve does to a store before it serves it
// (issue #3420): the order of the steps, what each says in the log, and each
// refusal's exact text. The steps are in internal/server's PrepareStore, which
// a cell host shares; this was written against conchd before they moved.
func TestServeStartOrder(t *testing.T) {
	for _, env := range []string{"CONCHD_TOTP_KEY", "CONCHD_MODE", "CONCHD_PUSH_WEBPUSH_ALLOW_PRIVATE", "CONCHD_LIVEKIT_URL"} {
		t.Setenv(env, "")
	}
	t.Setenv("CONCHD_OPERATOR_TOTP", "required")
	const (
		logPush     = "push: Web Push is on"
		logRestored = "restore: first start on restored data"
		logMode     = "mode: normal"
		logTOTP     = "operator totp: required"
		logPasskeys = "passkeys: on"
	)
	abort := func(action string) string {
		return `CREATE TRIGGER fail_start BEFORE INSERT ON audit_events WHEN NEW.action = '` + action + `' BEGIN SELECT RAISE(ABORT, 'injected'); END`
	}
	const injected = "constraint failed: injected (1811)"
	tests := []struct {
		name string
		// unfinished leaves restore-pending in place; trigger breaks a step.
		unfinished bool
		trigger    string
		wantErr    string // DIR is the data directory
		wantLog    []string
		wantAudit  string
		wantKey    bool // whether the push key was made
	}{
		{name: "an unfinished restore", unfinished: true,
			wantErr: "serve: DIR was restored from a backup and the restore has not finished (restore-pending is there); run: conchd restore --data DIR"},
		{name: "the push key cannot be recorded", wantKey: true,
			trigger: `CREATE TRIGGER fail_start BEFORE INSERT ON server_settings BEGIN SELECT RAISE(ABORT, 'injected'); END`,
			wantErr: "serve: record the push key: store: record push key fingerprint: " + injected},
		{name: "the restore's first start", trigger: abort("restore_started"), wantKey: true,
			wantErr: `store: append audit event "restore_started": ` + injected, wantLog: []string{logPush}},
		{name: "the mode", trigger: abort("server_mode"), wantKey: true,
			wantErr: `store: append audit event "server_mode": ` + injected, wantLog: []string{logPush, logRestored}, wantAudit: "restore_started"},
		{name: "the passkey settings", trigger: abort("passkey_settings"), wantKey: true,
			wantErr: `store: append audit event "passkey_settings": ` + injected, wantLog: []string{logPush, logRestored, logMode, logTOTP}, wantAudit: "restore_started server_mode"},
		{name: "the listener, last", wantKey: true,
			wantErr: "server: listen 127.0.0.1:99999: listen tcp: address 99999: invalid port",
			wantLog: []string{logPush, logRestored, logMode, logTOTP, logPasskeys}, wantAudit: "restore_started server_mode passkey_settings"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, _, _ := restoredDir(t)
			if !tt.unfinished {
				if _, _, err := runRestoreCmd("--data", dir); err != nil {
					t.Fatal(err)
				}
			}
			db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db")+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if tt.trigger != "" {
				if _, err := db.Exec(tt.trigger); err != nil {
					t.Fatal(err)
				}
			}
			gotErr, logged := startLog(t, "--data", dir, "--listen", "127.0.0.1:99999", "--no-web",
				"--push-webpush", "--passkey-rp-id", "chat.example.org")
			if want := strings.ReplaceAll(tt.wantErr, "DIR", dir); gotErr != want {
				t.Errorf("serve = %q\nwant    %q", gotErr, want)
			}
			// The start's own lines, before server.New's.
			var got []string
			for _, l := range logged {
				for _, m := range []string{logPush, logRestored, logMode, logTOTP, logPasskeys} {
					if strings.Contains(l, m) {
						got = append(got, m)
					}
				}
			}
			if strings.Join(got, "\n") != strings.Join(tt.wantLog, "\n") {
				t.Errorf("logged %q, want %q", got, tt.wantLog)
			}
			if a := auditActions(t, db); a != tt.wantAudit {
				t.Errorf("audit rows %q, want %q", a, tt.wantAudit)
			}
			if _, err := os.Stat(filepath.Join(dir, push.KeyFileName)); (err == nil) != tt.wantKey {
				t.Errorf("the push key exists: %v, want %v", err == nil, tt.wantKey)
			}
		})
	}
}
