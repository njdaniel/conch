package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation's flags (issue #2836, docs/design/chat-translation.md §2.3,
// §7). With no --translate-url every other translation flag is ignored and
// conchd behaves as it did before translation existed. The provider's API
// key is read from a file, never a flag or an environment value, and is never
// printed.

// translateFlags are the registered flags, resolved after Parse.
type translateFlags struct {
	url, keyFile, locality, retention           *string
	hostedPrivate                               *bool
	maxChars, maxBatch, concurrency, serverRate *int
	cacheTTL                                    *time.Duration
	cacheMaxBytes                               *int64
	envErr                                      error
}

func envInt(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("serve: %s: %q is not a whole number", key, raw)
	}
	return v, nil
}

// registerTranslateFlags adds the translation flags to fs, each defaulting to
// its CONCHD_TRANSLATE_* environment value.
func registerTranslateFlags(fs *flag.FlagSet) *translateFlags {
	f := &translateFlags{}
	keep := func(err error) {
		if f.envErr == nil {
			f.envErr = err
		}
	}
	intDefault := func(key string, fallback int) int {
		v, err := envInt(key, fallback)
		keep(err)
		return v
	}
	ttl, err := envDuration("CONCHD_TRANSLATE_CACHE_TTL", server.DefaultTranslateCacheTTL)
	keep(err)
	hosted, err := envBool("CONCHD_TRANSLATE_HOSTED_PRIVATE")
	keep(err)
	maxBytes := int64(server.DefaultTranslateCacheMaxBytes)
	if raw := os.Getenv("CONCHD_TRANSLATE_CACHE_MAX_BYTES"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			keep(fmt.Errorf("serve: CONCHD_TRANSLATE_CACHE_MAX_BYTES: %q is not a whole number", raw))
		}
		maxBytes = v
	}
	f.url = fs.String("translate-url", os.Getenv("CONCHD_TRANSLATE_URL"), "LibreTranslate endpoint for chat translation (default: translation off)")
	f.keyFile = fs.String("translate-api-key-file", os.Getenv("CONCHD_TRANSLATE_API_KEY_FILE"), "file holding the translation provider's API key, if it needs one")
	f.locality = fs.String("translate-locality", envOr("CONCHD_TRANSLATE_LOCALITY", string(schema.TranslationLocalitySelfHosted)), "self_hosted: a provider you run (hosted is not supported yet)")
	f.hostedPrivate = fs.Bool("translate-hosted-private", hosted, "starting value of the hosted_private switch (no effect until hosted providers ship)")
	f.retention = fs.String("translate-provider-retention", os.Getenv("CONCHD_TRANSLATE_PROVIDER_RETENTION"), "what the provider keeps, shown to members in the disclosure")
	f.maxChars = fs.Int("translate-max-chars", intDefault("CONCHD_TRANSLATE_MAX_CHARS", server.DefaultTranslateMaxChars), "the provider's per-request character limit")
	f.maxBatch = fs.Int("translate-max-batch", intDefault("CONCHD_TRANSLATE_MAX_BATCH", server.DefaultTranslateMaxBatch), "the provider's per-request batch limit")
	f.cacheTTL = fs.Duration("translate-cache-ttl", ttl, "delete cached translations unused for this long")
	f.cacheMaxBytes = fs.Int64("translate-cache-max-bytes", maxBytes, "evict the least recently used translations above this size")
	f.concurrency = fs.Int("translate-concurrency", intDefault("CONCHD_TRANSLATE_CONCURRENCY", server.DefaultTranslateConcurrency), "provider calls in flight at once")
	f.serverRate = fs.Int("translate-server-rate", intDefault("CONCHD_TRANSLATE_SERVER_RATE", server.DefaultTranslateServerRate), "server-wide translations per second")
	return f
}

// resolve checks the parsed flags and reads the key file. A hosted locality
// is refused at start until hosted providers ship (ADR-021, slice T5).
func (f *translateFlags) resolve() (server.TranslationConfig, error) {
	if f.envErr != nil {
		return server.TranslationConfig{}, f.envErr
	}
	if *f.url == "" {
		return server.TranslationConfig{}, nil
	}
	cfg := server.TranslationConfig{
		URL: *f.url, Locality: schema.TranslationLocality(*f.locality), HostedPrivate: *f.hostedPrivate,
		ProviderRetention: *f.retention, MaxChars: *f.maxChars, MaxBatch: *f.maxBatch,
		CacheTTL: *f.cacheTTL, CacheMaxBytes: *f.cacheMaxBytes, Concurrency: *f.concurrency, ServerRate: *f.serverRate,
	}
	if *f.maxChars <= 0 || *f.maxBatch <= 0 || *f.concurrency <= 0 || *f.serverRate <= 0 || *f.cacheTTL <= 0 || *f.cacheMaxBytes <= 0 {
		return server.TranslationConfig{}, errors.New("serve: the --translate-* limits must be positive")
	}
	if *f.keyFile != "" {
		// An operator-supplied path, read with the operator's privileges.
		raw, err := os.ReadFile(*f.keyFile) // #nosec G304 -- trusted operator path
		if err != nil {
			return server.TranslationConfig{}, fmt.Errorf("serve: --translate-api-key-file: %w", err)
		}
		cfg.APIKey = server.TranslationAPIKey(strings.TrimSpace(string(raw)))
	}
	if err := server.ValidateTranslationConfig(cfg); err != nil {
		return server.TranslationConfig{}, fmt.Errorf("serve: %w", err)
	}
	return cfg, nil
}
