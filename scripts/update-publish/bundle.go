package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	pagesFileLimit  = 25 << 20
	signatureSuffix = ".sigs"
)

// Feed freshness limits from docs/design/desktop-updates.md §3.4 step 4 and §3.5.
const (
	maxFeedFutureSkew = 5 * time.Minute
	maxFeedLifetime   = 45 * 24 * time.Hour
)

type signedFeed struct {
	data, sigs []byte
	issuedAt   string
	expiresAt  time.Time
}

func readBundle(dir string, keys map[string]ed25519.PublicKey, now time.Time) (map[string]signedFeed, error) {
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("signed bundle must be a directory, with no symlink at its root")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("could not open signed bundle")
	}
	defer func() { _ = root.Close() }()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("signed bundle root changed while opening")
	}

	files := make(map[string][]byte)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk signed bundle: %w", walkErr)
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink in signed bundle: %q", name)
		}
		if entry.IsDir() {
			if !bundleDirectory(name) {
				return fmt.Errorf("directory outside the signed feed layout: %q", name)
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file in signed bundle: %q", name)
		}
		if strings.EqualFold(path.Ext(name), ".html") {
			return fmt.Errorf("HTML is forbidden in the signed bundle: %q", name)
		}
		if info.Size() > pagesFileLimit {
			return fmt.Errorf("%q exceeds the 25 MiB Pages file limit", name)
		}
		_, _, err = feedLocation(strings.TrimSuffix(name, signatureSuffix))
		if err != nil {
			return err
		}
		limit := updateschema.UpdateFeedMaxBytes
		if strings.HasSuffix(name, signatureSuffix) {
			limit = updateschema.UpdateFeedSignaturesMaxBytes
		}
		data, err := readBundleFile(root, name, info, limit)
		if err != nil {
			return fmt.Errorf("read %q: %w", name, err)
		}
		files[name] = data
		return nil
	})
	if err != nil {
		return nil, err
	}

	feeds := make(map[string]signedFeed)
	for _, name := range feedPaths() {
		data, hasFeed := files[name]
		sigs, hasSigs := files[name+signatureSuffix]
		switch {
		case !hasFeed && !hasSigs:
			continue
		case !hasFeed:
			return nil, fmt.Errorf("%s: signature list has no feed", name)
		case !hasSigs:
			return nil, fmt.Errorf("%s: missing signature list", name)
		}
		channel, platform, err := feedLocation(name)
		if err != nil {
			return nil, err
		}
		feed, err := updateschema.VerifyAndParseUpdateFeedV1(data, sigs, keys, channel, platform)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		// The schema has already checked the exact timestamp format.
		issued, err := time.Parse(time.RFC3339, feed.IssuedAt)
		if err != nil {
			return nil, err
		}
		expires, err := time.Parse(time.RFC3339, feed.ExpiresAt)
		if err != nil {
			return nil, err
		}
		if !now.Before(expires) {
			return nil, fmt.Errorf("%s: feed is expired", name)
		}
		if issued.After(now.Add(maxFeedFutureSkew)) {
			return nil, fmt.Errorf("%s: feed issued_at is more than %d minutes ahead of the current time", name, maxFeedFutureSkew/time.Minute)
		}
		if expires.Sub(issued) > maxFeedLifetime {
			return nil, fmt.Errorf("%s: feed lifetime exceeds %d days", name, maxFeedLifetime/(24*time.Hour))
		}
		feeds[name] = signedFeed{data: data, sigs: sigs, issuedAt: feed.IssuedAt, expiresAt: expires}
	}
	if len(feeds) == 0 {
		return nil, errors.New("signed bundle has no feed")
	}
	return feeds, nil
}

func bundleDirectory(name string) bool {
	switch name {
	case ".", "v1", "v1/desktop":
		return true
	}
	channel, ok := strings.CutPrefix(name, "v1/desktop/")
	return ok && updateschema.UpdateChannel(channel).Valid()
}

func feedLocation(name string) (updateschema.UpdateChannel, updateschema.UpdatePlatform, error) {
	channelPath, file := path.Split(name)
	channel := updateschema.UpdateChannel(path.Base(channelPath))
	platform := updateschema.UpdatePlatform(strings.TrimSuffix(file, ".json"))
	want, err := updateschema.UpdateFeedPath(channel, platform)
	if err != nil || want != name {
		return "", "", fmt.Errorf("file outside the signed feed layout: %q", name)
	}
	return channel, platform, nil
}

func feedPaths() []string {
	channels := []updateschema.UpdateChannel{updateschema.UpdateChannelAlpha, updateschema.UpdateChannelBeta, updateschema.UpdateChannelStable}
	platforms := []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformMacOSArm64, updateschema.UpdatePlatformWindowsX64}
	paths := make([]string, 0, len(channels)*len(platforms))
	for _, channel := range channels {
		for _, platform := range platforms {
			name, _ := updateschema.UpdateFeedPath(channel, platform)
			paths = append(paths, name)
		}
	}
	return paths
}

func readBundleFile(root *os.Root, name string, info fs.FileInfo, limit int) ([]byte, error) {
	if info.Size() > int64(limit) {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("file changed while opening")
	}
	return readBounded(f, limit)
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("body exceeds %d bytes", limit)
	}
	return data, nil
}
