package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Preparing a store for serving (issue #3420). What must happen to a data
// directory between "it exists" and server.New is one function, PrepareStore,
// with two callers: conchd serve and a cell host's open of one cell
// (internal/cellhost). A step added for one is then never missing in the
// other.

// RestorePendingFile is the name, in the data directory, of the file that
// says a restore into it has not been finished by conchd restore.
const RestorePendingFile = "restore-pending"

// RestorePending reports whether dataDir holds RestorePendingFile. Anything
// but a clear "not there" is an error, so serving fails closed on a directory
// it cannot read.
func RestorePending(dataDir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dataDir, RestorePendingFile)) // #nosec G703 -- trusted operator path
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("check for an unfinished restore: %w", err)
	}
}

// RefuseUnfinishedRestore is what anything that must not touch a restored
// database before conchd restore has finished says when dataDir holds one:
// serving it would serve the backup's sign-ins, and a setup token made now
// would be deleted by the restore. caller begins the message.
func RefuseUnfinishedRestore(caller, dataDir string) error {
	pending, err := RestorePending(dataDir)
	if err != nil {
		return fmt.Errorf("%s: %w", caller, err)
	}
	if pending {
		return fmt.Errorf("%s: %s was restored from a backup and the restore has not finished (%s is there); run: conchd restore --data %s",
			caller, dataDir, RestorePendingFile, dataDir)
	}
	return nil
}

// PrepareOptions are PrepareStore's beside the Server's own Config.
type PrepareOptions struct {
	// Caller begins the refusal of an unfinished restore.
	Caller string
	// Open is the store's resource caps; conchd's are the zero value.
	Open store.OpenOptions
	// VoiceRoomPrefix begins every room name the store makes. It must be
	// valid (store.ValidateVoiceRoomPrefix).
	VoiceRoomPrefix string
	// PasskeyWarnings are what ParsePasskeySettings warned of, to be logged.
	PasskeyWarnings []string
	// Opened, when not nil, runs as soon as the store is open, before
	// anything else of the start is written; its error is returned as it is.
	Opened func(context.Context, *store.Store) error
	// Log is where the start says what it did. Nil is slog's default.
	Log *slog.Logger
}

// PrepareStore opens the store in cfg.DataDir and does everything a start
// does to it before it is served, in this order:
//
//  1. refuses a directory whose restore has not finished (issue #716): it
//     holds every credential and visit the backup held. Nothing is opened;
//  2. opens the store, which migrates it and checks the approval gates;
//  3. runs o.Opened;
//  4. on the first start after conchd restore, refuses the TOTP steps an
//     operator may have used before and retires the voice rooms
//     (store.StartRestored). restored reports it: the caller then ends the
//     media sessions LiveKit still holds (Server.ClearRestoredVoice) before
//     it accepts traffic;
//  5. sets the voice room prefix;
//  6. records the mode, whether password-only operators are allowed and
//     whether an operator's sign-in may be kept, ending in the same
//     transaction what these no longer allow (ADR-011 item 5, ADR-012);
//  7. records the passkey relying party (ADR-025).
//
// Give New the same cfg, so what is recorded is what is served. When st is
// not nil the caller closes it, whether or not err is nil.
func PrepareStore(ctx context.Context, cfg Config, o PrepareOptions) (st *store.Store, restored bool, err error) {
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	if err := RefuseUnfinishedRestore(o.Caller, cfg.DataDir); err != nil {
		return nil, false, err
	}
	st, err = store.OpenWithOptions(ctx, filepath.Join(cfg.DataDir, "conch.db"), o.Open)
	if err != nil {
		return nil, false, err
	}
	if o.Opened != nil {
		if err := o.Opened(ctx, st); err != nil {
			return st, false, err
		}
	}
	floor, restored, err := st.StartRestored(ctx, time.Now())
	if err != nil {
		return st, false, err
	}
	if restored {
		log.Warn("restore: first start on restored data; authenticator codes are refused until this time step has passed",
			"totp_floor_step", floor, "until", time.Unix((floor+1)*schema.TOTPPeriodSeconds, 0).UTC().Format(time.RFC3339))
	}
	if err := st.SetVoiceRoomPrefix(o.VoiceRoomPrefix); err != nil {
		return st, restored, err
	}
	mode := cfg.Mode
	if mode == "" {
		mode = store.ModeNormal
	}
	started, err := st.StartModeWithKeepSignIn(ctx, mode, cfg.passwordOnlyAllowed(), !cfg.DisableOperatorKeepSignIn, time.Now())
	if err != nil {
		return st, restored, err
	}
	logServerMode(log, mode, cfg.OperatorTOTP, started)
	passkeys, err := st.StartPasskeys(ctx, cfg.Passkeys.RPID, cfg.Passkeys.Origin, time.Now())
	if err != nil {
		return st, restored, err
	}
	logPasskeys(log, cfg.Passkeys, o.PasskeyWarnings, passkeys)
	return st, restored, nil
}

// RecordPushKey records the VAPID key a start sends Web Push with (issue
// #1714). A key that is not the one the registrations were made under (lost
// and made again, or replaced) ends every active webpush registration with
// reason stale, audited, in the store's one transaction, and says so in one
// WARN line, which names a count and never a key.
func RecordPushKey(ctx context.Context, st *store.Store, key *push.VAPIDKey, now time.Time, log *slog.Logger) error {
	replaced, ended, err := st.ReconcilePushVAPIDKey(ctx, key.Fingerprint(), now)
	if err != nil {
		return err
	}
	if replaced || ended > 0 {
		log.Warn("push: the VAPID key is not the one the registrations were made under (it was lost or replaced); every Web Push registration was ended as stale, and each app must register again",
			"registrations_ended", ended, "key_file", push.KeyFileName)
	}
	return nil
}

// logPasskeys says, on a line of its own, whether passkeys are on and for
// which RP ID (design §6.1); when the RP ID changed, how many passkeys are
// unusable until it is moved back; and names each operator left enrolled
// with nothing usable, whom the host re-enrols with conchd operator setup.
// It does not refuse the start.
func logPasskeys(log *slog.Logger, p PasskeySettings, warnings []string, started store.PasskeyStart) {
	if p.On() {
		log.Info("passkeys: on", "rp_id", p.RPID, "origin", p.Origin)
	} else {
		log.Info("passkeys: off: no passkey RP ID is set (CONCHD_PASSKEY_RP_ID or --passkey-rp-id)")
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	if started.Changed {
		log.Warn("passkeys: the RP ID changed: passkeys registered under the old one cannot be used until it is set back; nothing was removed",
			"previous_rp_id", started.PreviousRPID, "rp_id", p.RPID, "unusable", started.Unusable)
	}
	for _, name := range started.SetupUnfinished {
		log.Warn("passkeys: an operator has no usable second factor and cannot sign in: set them up again with conchd operator setup", "operator", name)
	}
}

// logServerMode says which mode the server starts in (ADR-011 item 1) and,
// in a line of its own, whether operators need an authenticator (ADR-012
// item 1); and when password-only sign-in stopped being allowed, what that
// ended and how many operators are left with no authenticator. It does not
// refuse the start: the host re-enrols them with conchd operator setup.
func logServerMode(log *slog.Logger, mode store.Mode, operatorTOTP store.OperatorTOTP, started store.ModeStart) {
	if mode == store.ModeTemporary {
		log.Warn("mode: temporary: the server says so to everyone; keep nothing here you need", "mode", mode)
	} else {
		log.Info("mode: normal", "mode", mode)
	}
	if store.PasswordOnlyAllowed(mode, operatorTOTP) {
		log.Warn("operator totp: optional: operators sign in and stay signed in as members do; one with no authenticator signs in with a password alone, and a password alone controls the server (set CONCHD_OPERATOR_TOTP=required to require an authenticator)", "operator_totp", operatorTOTP)
	} else {
		log.Info("operator totp: required", "operator_totp", operatorTOTP)
	}
	if started.Ended {
		log.Warn("operator totp: password-only sign-in is no longer allowed; operators' browser sessions, recent re-authentication, pending sign-ins and unfinished setups were ended",
			"sessions_revoked", started.SessionsRevoked, "proofs_cleared", started.ProofsCleared,
			"pending_logins_spent", started.PendingLoginsSpent, "setup_credentials_revoked", started.SetupCredentialsRevoked)
	}
	if started.Opened {
		log.Warn("operator totp: this start moved the server from required to optional; operators with a password and no authenticator now sign in with the password alone; kept sign-ins were left as they are",
			"operators_password_only", started.OperatorsPasswordOnly)
	}
	if started.OperatorsWithoutAuthenticator > 0 {
		log.Warn("operator totp: operators with a password and no authenticator cannot sign in to the browser until each is set up again with conchd operator setup",
			"operators_without_authenticator", started.OperatorsWithoutAuthenticator)
	}
}

// ClearRestoredVoice ends, before the first start on restored data accepts
// traffic, every media session LiveKit holds for this instance: they were
// joined under sign-ins the restore ended (issue #716). LiveKit is optional,
// so a LiveKit that does not answer does not stop the start; it is logged
// with what to do instead.
func (s *Server) ClearRestoredVoice(ctx context.Context, log *slog.Logger) {
	if !s.VoiceConfigured() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := s.ClearVoiceRooms(ctx)
	if err != nil {
		log.Error("restore: could not end the media sessions LiveKit holds for this instance; restart LiveKit (systemctl restart livekit), which ends them all",
			"rooms_deleted", n, "error", err)
		return
	}
	log.Info("restore: ended every media session LiveKit held for this instance", "rooms_deleted", n)
}
