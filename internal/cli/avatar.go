package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// runAvatar dispatches the caller's own avatar commands.
func runAvatar(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: avatar requires a subcommand (set, remove, show)")
	}
	switch args[0] {
	case "set":
		return runAvatarSet(ctx, args[1:], stdout, stderr)
	case "remove":
		return runAvatarRemove(ctx, args[1:], stdout, stderr)
	case "show":
		return runAvatarShow(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("cli: unknown avatar subcommand %q", args[0])
	}
}

func runAvatarSet(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("avatar set", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: avatar set: %w", err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 1 {
		return errors.New("cli: avatar set: usage: conch avatar set [--server <url>] [--json] <file>")
	}
	body, err := readAvatarFile(positional[0])
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	avatar, err := client.PutAvatar(ctx, who.ID, body)
	if err != nil {
		return avatarFailure(err)
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(avatar)
	}
	_, err = fmt.Fprintf(stdout, "set avatar for principal %d: %s %dx%d %d bytes sha256 %s created %s\n",
		avatar.PrincipalID, safeLine(avatar.MediaType), avatar.Width, avatar.Height, avatar.Size, avatar.SHA256, formatTimestamp(avatar.CreatedAt))
	return err
}

func readAvatarFile(path string) ([]byte, error) {
	file, err := openAvatarFile(path)
	if err != nil {
		return nil, fmt.Errorf("cli: avatar set: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("cli: avatar set: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cli: avatar set: %q is not a regular file", path)
	}
	if info.Size() > schema.MaxAvatarUploadBytes {
		return nil, avatarFileTooLarge()
	}
	body, err := io.ReadAll(io.LimitReader(file, schema.MaxAvatarUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cli: avatar set: read %s: %w", path, err)
	}
	if len(body) > schema.MaxAvatarUploadBytes {
		return nil, avatarFileTooLarge()
	}
	return body, nil
}

func avatarFileTooLarge() error {
	return fmt.Errorf("cli: avatar set: file is larger than %d MiB (%d bytes), the avatar upload limit",
		schema.MaxAvatarUploadBytes/(1<<20), schema.MaxAvatarUploadBytes)
}

// avatarFailure keeps the server's code and message on one line and adds the
// wait when the server asks the caller to retry later.
func avatarFailure(err error) error {
	var serverErr *ServerError
	if !errors.As(err, &serverErr) || (serverErr.Code != schema.ErrorCodeRateLimited && serverErr.Code != schema.ErrorCodeAvatarBusy) {
		return err
	}
	line := err.Error()
	if serverErr.RetryAfterSeconds > 0 {
		line += fmt.Sprintf("; wait %s and try again", span(int64(serverErr.RetryAfterSeconds)))
	} else {
		line += "; try again shortly"
	}
	return &serverText{msg: safeLine(line), err: err}
}

func runAvatarRemove(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("avatar remove", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: avatar remove: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: avatar remove: takes no positional arguments")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	if err := client.DeleteAvatar(ctx, who.ID); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "removed (or none was set)")
	return err
}

var createAvatarOutput = func(output string) (io.WriteCloser, func(bool), error) {
	return createExclusiveOutput(output)
}

func avatarShowCreateError(err error, path string) error {
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("cli: avatar show: %q already exists; it is not overwritten (choose another path with --out)", path)
	}
	return fmt.Errorf("cli: avatar show: %w", err)
}

func runAvatarShow(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("avatar show", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	output := fs.String("out", "", "write the avatar bytes to this file")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: avatar show: %w", err)
	}
	if fs.NArg() != 0 || *output == "" {
		return errors.New("cli: avatar show: usage: conch avatar show [--server <url>] --out <file>")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	body, etag, err := client.GetAvatar(ctx, who.ID)
	if err != nil {
		return err
	}
	if err := verifyAvatarETag(body, etag); err != nil {
		return err
	}
	out, done, err := createAvatarOutput(*output)
	if err != nil {
		return avatarShowCreateError(err, *output)
	}
	// From here the file is ours: a failure removes what was written.
	ok := false
	defer func() {
		_ = out.Close()
		done(!ok)
	}()
	if _, err := out.Write(body); err != nil {
		return fmt.Errorf("cli: avatar show: write %s: %w", *output, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("cli: avatar show: write %s: %w", *output, err)
	}
	ok = true
	_, err = fmt.Fprintf(stdout, "wrote %s\n", safeLine(*output))
	return err
}

func verifyAvatarETag(body []byte, etag string) error {
	etag = strings.TrimSpace(etag)
	if len(etag) != 66 || etag[0] != '"' || etag[len(etag)-1] != '"' || !schema.ValidSHA256Hex(etag[1:len(etag)-1]) {
		return errors.New("cli: avatar show: the server sent an invalid ETag")
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != etag[1:len(etag)-1] {
		return errors.New("cli: avatar show: the downloaded bytes do not match the ETag")
	}
	return nil
}

func principalForAvatarPrompt(ctx context.Context, client *Client, id int64) (schema.PrincipalAdminV1, error) {
	filter := PrincipalListFilter{Limit: schema.MaxListPrincipalsLimit}
	for n := 0; ; n++ {
		if n == maxListPages {
			return schema.PrincipalAdminV1{}, errors.New("cli: admin principal avatar-remove: the server's pages do not end")
		}
		page, err := client.ListPrincipals(ctx, filter)
		if err != nil {
			return schema.PrincipalAdminV1{}, err
		}
		for _, principal := range page.Principals {
			if principal.ID == id {
				return principal, nil
			}
		}
		if page.NextBefore == 0 {
			break
		}
		if filter.Before != 0 && page.NextBefore >= filter.Before {
			return schema.PrincipalAdminV1{}, errors.New("cli: admin principal avatar-remove: the server's pages do not move forward")
		}
		filter.Before = page.NextBefore
	}
	return schema.PrincipalAdminV1{}, fmt.Errorf("cli: admin principal avatar-remove: principal %d was not found", id)
}

// adminPrincipalAvatarRemove removes another person's picture after the same
// confirmation as the other moderation commands. Only an interactive prompt
// needs the principal lookup that adds their name to the question.
func adminPrincipalAvatarRemove(ctx context.Context, r *adminRun) error {
	target := fmt.Sprintf("principal %d", r.id)
	if !r.opts.moderationYes && r.prompt.interactive() {
		principal, err := principalForAvatarPrompt(ctx, r.client, r.id)
		if err != nil {
			return err
		}
		target = fmt.Sprintf("%s (principal %d)", safeLine(principal.Name), r.id)
	}
	question := fmt.Sprintf("Remove %s's picture for everyone. Their account and access are unchanged; they can set another picture.", target)
	if err := confirmModeration(r.prompt, r.opts.moderationYes, question); err != nil {
		return err
	}
	if err := r.client.DeleteAvatar(ctx, r.id); err != nil {
		return err
	}
	return r.say("removed %s's avatar (or none was set)\n", target)
}
