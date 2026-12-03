package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/njdaniel/conch/pkg/schema"
)

func runRecoveryCodes(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "status" && args[0] != "generate") {
		return errors.New("cli: password recovery-codes requires status or generate")
	}
	command := "password recovery-codes " + args[0]
	client, _, _, err := passwordClient(command, args[1:])
	if err != nil {
		return err
	}
	if args[0] == "status" {
		status, err := client.RecoveryCodeStatus(ctx)
		if err != nil {
			return olderServer(err, "recovery codes")
		}
		_, err = fmt.Fprintf(stdout, "%d recovery codes remaining\n", status.Remaining)
		return err
	}
	askToReauth(client, newPrompter(ctx, stdin, stderr), stderr)
	set, err := client.GenerateRecoveryCodes(ctx)
	if err != nil {
		return olderServer(err, "recovery codes")
	}
	if len(set.Codes) != schema.RecoveryCodeCount {
		return errors.New("cli: the server returned an invalid recovery code set")
	}
	for _, code := range set.Codes {
		if !schema.ValidRecoveryCode(code) {
			return errors.New("cli: the server returned an invalid recovery code set")
		}
	}
	_, _ = fmt.Fprintln(stderr, "Save these recovery codes somewhere safe. Each set is only displayed once and replaces any previous set.")
	for _, code := range set.Codes {
		if _, err := fmt.Fprintln(stdout, code); err != nil {
			return err
		}
	}
	return nil
}

func runRecoveryCodeReset(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	const command = "password reset-code"
	if err := refuseSecretArgs(command, args, "totp"); err != nil {
		return err
	}
	fs := quietFlags(command)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	totp := fs.Bool("totp", false, "ask for an operator's authenticator code")
	pos, err := parseQuiet(fs, command, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("cli: password reset-code takes no arguments; the name and secrets are asked for")
	}
	if err := requireSecureServer(command, *server); err != nil {
		return err
	}
	client, err := NewClient(*server, nil)
	if err != nil {
		return err
	}
	p := newPrompter(ctx, stdin, stderr)
	name, err := p.line("Name: ", "name")
	if err != nil {
		return err
	}
	code, err := p.code("Recovery code: ", "recovery code")
	if err != nil {
		return err
	}
	password, err := p.newPassword("New password: ")
	if err != nil {
		return err
	}
	req := schema.RedeemRecoveryCodeRequestV1{Name: name, Code: code, Password: password}
	if *totp {
		req.TOTP, err = p.totpCode("Authenticator code: ")
		if err != nil {
			return err
		}
	}
	if err := client.RedeemRecoveryCode(ctx, req); err != nil {
		return olderServer(err, "recovery codes")
	}
	_, err = fmt.Fprintln(stdout, "Password reset. Sign in with your new password using conch login --password.")
	return err
}
