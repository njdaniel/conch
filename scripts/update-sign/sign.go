package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// errDeclined is returned when Nick does not type the confirmation:
// nothing was signed and nothing was written.
var errDeclined = errors.New("cancelled: nothing was signed")

// keyFile is one encrypted key file named with --key, read but not opened.
type keyFile struct {
	path   string
	data   []byte
	header keyFileHeader
}

// readKeyFiles reads each --key file (a regular file, never a symlink) and
// checks its header: each must hold a different key, and every key must be
// one of the committed trusted keys, so what is signed is what clients
// verify. No passphrase is asked here.
func readKeyFiles(paths []string, trusted map[string]ed25519.PublicKey) ([]keyFile, error) {
	if len(paths) == 0 {
		return nil, errors.New("at least one --key is required")
	}
	if len(paths) > updateschema.UpdateFeedMaxSignatures {
		return nil, fmt.Errorf("at most %d --key files", updateschema.UpdateFeedMaxSignatures)
	}
	seen := map[string]bool{}
	var files []keyFile
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		data, err := readRegular(filepath.Dir(abs), []string{filepath.Base(abs)}, keyFileLen)
		if err != nil {
			return nil, fmt.Errorf("--key: %w", err)
		}
		h, err := parseKeyFileHeader(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		id := h.keyID()
		pub, ok := trusted[id]
		if !ok || !pub.Equal(h.public) {
			return nil, fmt.Errorf("%s holds key %s, which is not in internal/updatekeys/keys.json: commit its public half and rebuild first", p, id)
		}
		if seen[id] {
			return nil, fmt.Errorf("%s: key %s is named twice", p, id)
		}
		seen[id] = true
		files = append(files, keyFile{path: p, data: data, header: h})
	}
	return files, nil
}

// unlock asks for each key file's passphrase and decrypts it. The caller
// wipes the returned keys with wipeKeys. On any failure nothing is returned
// and every key opened so far is wiped.
func unlock(con console, files []keyFile) ([]ed25519.PrivateKey, error) {
	var keys []ed25519.PrivateKey
	for _, f := range files {
		pass, err := con.secret(fmt.Sprintf("Passphrase for update key %s (%s): ", f.header.keyID(), f.path))
		if err != nil {
			wipeKeys(keys)
			return nil, err
		}
		priv, err := openKeyFile(f.data, pass)
		clear(pass)
		if err != nil {
			wipeKeys(keys)
			return nil, fmt.Errorf("%s: %w; nothing was signed", f.path, err)
		}
		keys = append(keys, priv)
	}
	return keys, nil
}

func wipeKeys(keys []ed25519.PrivateKey) {
	for _, k := range keys {
		clear(k)
	}
}

// cmdSign is "sign BUNDLE" and "sign --refresh CHANNEL".
func cmdSign(args []string, e env) error {
	flags := flag.NewFlagSet("sign", flag.ContinueOnError)
	flags.SetOutput(e.con.out)
	ledgerDir := flags.String("ledger", "", "the ledger directory (required)")
	outDir := flags.String("out", "", "the signed bundle directory to create; must not exist (required)")
	refresh := flags.String("refresh", "", "re-sign every ledger feed of this channel with fresh times; no bundle")
	newFeed := flags.Bool("new-feed", false, "allow starting a feed the ledger has no release for (the first signing into a channel)")
	var keyPaths stringList
	flags.Var(&keyPaths, "key", "an encrypted update key file; repeat to sign with several (rotation)")
	pos, err := parseInterleaved(flags, args)
	if err != nil {
		return err
	}
	if *ledgerDir == "" || *outDir == "" || (*refresh == "") == (len(pos) == 0) || len(pos) > 1 {
		return errors.New("usage: update-sign sign --ledger DIR --key FILE [--key FILE] --out DIR [--new-feed] (BUNDLE | --refresh CHANNEL)")
	}

	trusted, err := e.trusted()
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return errors.New("internal/updatekeys/keys.json lists no keys: nothing can be signed that a client would accept")
	}
	if err := lstatDir(*ledgerDir); err != nil {
		return fmt.Errorf("--ledger: %w", err)
	}
	if _, err := os.Lstat(*outDir); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("--out %s already exists; give a new directory", *outDir)
	}
	files, err := readKeyFiles(keyPaths, trusted)
	if err != nil {
		return err
	}
	led := ledger{root: *ledgerDir, trusted: trusted}
	now := e.now()

	var (
		channel updateschema.UpdateChannel
		plans   []plan
		screen  []string
		want    string
	)
	if *refresh != "" {
		channel = updateschema.UpdateChannel(*refresh)
		if !channel.Valid() {
			return fmt.Errorf("unknown channel %q", *refresh)
		}
		for _, p := range platforms() {
			prior, err := led.read(channel, p)
			if err != nil {
				return err
			}
			if prior.feed == nil {
				continue
			}
			pl, err := deriveRefreshFeed(channel, p, prior, now)
			if err != nil {
				return err
			}
			plans = append(plans, pl)
		}
		if len(plans) == 0 {
			return fmt.Errorf("the ledger has no %s feed to refresh", channel)
		}
		screen = refreshScreen(channel, plans, now)
		want = "refresh " + string(channel)
	} else {
		priv, err := newPrivateDir(e.tempDir)
		if err != nil {
			return err
		}
		defer priv.remove()
		bundle, err := filepath.Abs(pos[0])
		if err != nil {
			return err
		}
		rel, err := loadBundle(bundle, priv)
		if err != nil {
			return err
		}
		channel = rel.channel
		for _, p := range rel.manifest.Platforms {
			prior, err := led.read(channel, p.Platform)
			if err != nil {
				return err
			}
			pl, err := deriveReleaseFeed(rel, p, prior, *newFeed, now)
			if err != nil {
				return err
			}
			plans = append(plans, pl)
		}
		preview, err := previewReport(bundle, priv, channel, plans)
		if err != nil {
			return err
		}
		screen = releaseScreen(rel, plans, preview, now)
		want = rel.tag
	}
	screen = append(screen, keysScreen(files)...)
	if _, err := fmt.Fprintln(e.con.out, strings.Join(screen, "\n")); err != nil {
		return err
	}

	ok, err := e.con.confirm(fmt.Sprintf("\nType %q to sign, or anything else to cancel: ", want), want)
	if err != nil {
		return err
	}
	if !ok {
		_, _ = fmt.Fprintln(e.con.out, errDeclined.Error()+".")
		return errDeclined
	}

	keys, err := unlock(e.con, files)
	if err != nil {
		return err
	}
	sigs := make([][]byte, len(plans))
	for i, pl := range plans {
		if sigs[i], err = signFeed(pl, keys, trusted); err != nil {
			wipeKeys(keys)
			return err
		}
	}
	wipeKeys(keys)

	if err := writeSigned(*outDir, channel, plans, sigs); err != nil {
		return err
	}
	for i, pl := range plans {
		if err := led.write(channel, pl.platform, pl.bytes, sigs[i], pl.highWater); err != nil {
			return fmt.Errorf("signed into %s, but the ledger update failed (copy %s's v1/ tree into the ledger before the next run): %w", *outDir, *outDir, err)
		}
	}
	_, err = fmt.Fprintf(e.con.out, "Signed %d feed(s) into %s; the ledger is updated.\n", len(plans), *outDir)
	return err
}

// writeSigned creates the signed bundle: only the publishable tree,
// v1/desktop/<channel>/<platform>.json and .json.sigs.
func writeSigned(out string, channel updateschema.UpdateChannel, plans []plan, sigs [][]byte) error {
	if err := os.Mkdir(out, 0o755); err != nil { // #nosec G301 -- the signed bundle is public.
		return err
	}
	for i, pl := range plans {
		parts, err := feedParts(channel, pl.platform)
		if err != nil {
			return err
		}
		dir, err := makeDirs(out, parts[:len(parts)-1], 0o755)
		if err != nil {
			return err
		}
		name := filepath.Join(dir, parts[len(parts)-1])
		if err := writeNew(name, pl.bytes, 0o644); err != nil {
			return err
		}
		if err := writeNew(name+".sigs", sigs[i], 0o644); err != nil {
			return err
		}
	}
	return nil
}

func platforms() []updateschema.UpdatePlatform {
	return []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformMacOSArm64, updateschema.UpdatePlatformWindowsX64}
}

// releaseScreen is what Nick reads before he types the confirmation and the
// passphrase: the tag, channel, every version, asset, SHA-256 and size, the
// times update-sign chose, and the SHA-256 of checksums.txt.
func releaseScreen(rel release, plans []plan, preview []string, now time.Time) []string {
	s := []string{
		"update-sign: sign a release into a channel (this is the promotion)",
		"",
		clockLine(now),
		"",
		"  Tag:      " + rel.tag,
		"  Channel:  " + string(rel.channel),
		"",
		"  SHA-256 of checksums.txt:",
		"    " + rel.checksumsSHA256,
		"    Compare it, on your phone, with candidate_sha256 on the release page.",
		"  SHA-256 of release-evidence.json:",
		"    " + rel.evidenceSHA256,
		"    Compare it too, with release-evidence.json's digest on the release page.",
	}
	for _, pl := range plans {
		r := pl.feed.Releases[0]
		s = append(s, "",
			"  Feed "+feedName(pl),
			"    New release:      "+r.Tag,
			"      app_version:    "+r.AppVersion,
			"      helper_version: "+r.HelperVersion)
		if r.DebianVersion != "" {
			s = append(s, "      debian_version: "+r.DebianVersion)
		}
		s = append(s,
			"      asset:          "+r.Asset,
			"      sha256:         "+r.SHA256,
			fmt.Sprintf("      size:           %d bytes", r.Size),
			"      servers:        "+strings.Join(r.Servers, ", "))
		s = append(s, olderLines(pl.feed.Releases[1:], pl.dropped)...)
		s = append(s, timeLines(pl)...)
	}
	s = append(s, "")
	for _, p := range preview {
		s = append(s, "  "+p)
	}
	return s
}

func refreshScreen(channel updateschema.UpdateChannel, plans []plan, now time.Time) []string {
	s := []string{
		"update-sign: re-sign the " + string(channel) + " feeds unchanged, with fresh times (--refresh)",
		"",
		clockLine(now),
	}
	for _, pl := range plans {
		s = append(s, "", "  Feed "+feedName(pl))
		s = append(s, olderLines(pl.feed.Releases, nil)...)
		s = append(s, timeLines(pl)...)
	}
	return s
}

// clockLine shows the clock every time field comes from. update-sign cannot
// tell a clock that runs ahead when the ledger gives no floor, so Nick checks
// it against his phone.
func clockLine(now time.Time) string {
	return "  This computer's clock: " + now.UTC().Truncate(time.Second).Format(timeLayout) + "   (check it against your phone)"
}

func feedName(pl plan) string {
	p, _ := updateschema.UpdateFeedPath(pl.feed.Channel, pl.platform)
	return p
}

func olderLines(releases []updateschema.UpdateFeedReleaseV1, dropped []string) []string {
	var s []string
	if len(releases) == 0 {
		s = append(s, "    Releases from the ledger: none")
	}
	for _, r := range releases {
		s = append(s, fmt.Sprintf("    From the ledger:  %s  %s  sha256 %s  %d bytes", r.Tag, r.Asset, r.SHA256, r.Size))
	}
	if len(dropped) > 0 {
		s = append(s, fmt.Sprintf("    Dropped (only %d are kept): %s", updateschema.UpdateFeedMaxReleases, strings.Join(dropped, ", ")))
	}
	return s
}

func timeLines(pl plan) []string {
	prior := "none"
	if pl.prior != nil {
		prior = pl.prior.IssuedAt
	}
	s := []string{
		"    issued_at:        " + pl.feed.IssuedAt + "   (ledger: " + prior + ")",
		"    expires_at:       " + pl.feed.ExpiresAt + fmt.Sprintf("   (%d days)", int(feedLifetime.Hours()/24)),
	}
	for _, w := range pl.warnings {
		s = append(s, "    "+w)
	}
	return s
}

func keysScreen(files []keyFile) []string {
	s := []string{"", "  Signing with:"}
	for _, f := range files {
		s = append(s, fmt.Sprintf("    key %s  (%s)", f.header.keyID(), f.path))
	}
	return s
}
