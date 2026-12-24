package server

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PasskeySettings is the relying party passkeys run as (ADR-025 decision 4,
// docs/design/passkeys.md §6): the RP ID, the instance's exact host, and the
// one origin clientDataJSON must carry, both in the browser's serialisation.
// The zero value is passkeys off. conchd reads both at start only, never
// from a request's Host header, and makes them with ParsePasskeySettings.
type PasskeySettings struct {
	RPID   string
	Origin string
}

// On reports whether passkeys are on: an RP ID is configured.
func (p PasskeySettings) On() bool { return p.RPID != "" }

// ParsePasskeySettings checks and normalises the passkey settings at start
// (design §6.1, §6.2): CONCHD_PASSKEY_RP_ID (rpID), CONCHD_PASSKEY_ORIGIN
// (origin, default https://<rp-id>) and the related-origins setting, which
// v1 does not support. An empty rpID is passkeys off, and then an origin or
// a related-origins setting given alone is a mistake and refused, as a
// relaxing flag given alone is elsewhere.
//
// The RP ID is lower-cased and must be a host name of LDH labels (letters,
// digits and hyphens, 1 to 63 characters, no hyphen at either end) of at
// most 253 characters, with at least two labels unless it is "localhost".
// It is refused when it is an IP literal, or a name a URL parser reads as
// IPv4 (its last label a number: 127.1, 0x7f.0.0.1), or carries a scheme,
// a port, a path, a trailing dot or anything else. A name with letters
// outside ASCII is refused too, with a message naming its xn-- form: the
// browser's UTS #46 mapping needs a library conchd does not carry, and a
// home-made one that differed from the browser's would break every
// ceremony.
//
// The origin's scheme is https, or http only when the RP ID is localhost;
// its host must be exactly the RP ID (a parent domain is never the RP ID);
// it may carry a port, which is dropped when it is the scheme's default,
// and nothing else: no user, path, query or fragment.
//
// The warnings are for the log: a .local name is accepted, but browsers are
// reported to refuse it.
func ParsePasskeySettings(rpID, origin, relatedOrigins string) (PasskeySettings, []string, error) {
	if strings.TrimSpace(relatedOrigins) != "" {
		return PasskeySettings{}, nil, errors.New("CONCHD_PASSKEY_RELATED_ORIGINS: related origins are not supported; give one origin in CONCHD_PASSKEY_ORIGIN")
	}
	if rpID == "" {
		if origin != "" {
			return PasskeySettings{}, nil, errors.New("CONCHD_PASSKEY_ORIGIN needs CONCHD_PASSKEY_RP_ID (--passkey-rp-id)")
		}
		return PasskeySettings{}, nil, nil
	}
	id, err := normalisePasskeyRPID(rpID)
	if err != nil {
		return PasskeySettings{}, nil, fmt.Errorf("--passkey-rp-id: %w", err)
	}
	if origin == "" {
		origin = "https://" + id
	}
	o, err := normalisePasskeyOrigin(origin, id)
	if err != nil {
		return PasskeySettings{}, nil, fmt.Errorf("CONCHD_PASSKEY_ORIGIN: %w", err)
	}
	var warnings []string
	if strings.HasSuffix(id, ".local") {
		warnings = append(warnings, "passkeys: a .local RP ID is not supported: browsers are reported to refuse it; use a real domain with a certificate the devices trust (docs/deploy.md)")
	}
	return PasskeySettings{RPID: id, Origin: o}, warnings, nil
}

func normalisePasskeyRPID(raw string) (string, error) {
	if strings.Contains(raw, "://") {
		return "", errors.New("give the host name alone, with no scheme")
	}
	for _, r := range raw {
		if r > 0x7f {
			return "", errors.New("give the host name in its ASCII (xn--) form")
		}
	}
	id := strings.ToLower(raw)
	switch {
	case strings.HasSuffix(id, "."):
		return "", errors.New("the host name must not end with a dot")
	case strings.ContainsAny(id, ":/?#@[]\\%"):
		return "", errors.New("give the host name alone, with no port, path or address")
	case len(id) > 253:
		return "", errors.New("the host name is longer than 253 characters")
	}
	if _, err := netip.ParseAddr(id); err == nil {
		return "", errors.New("an IP address cannot be an RP ID: passkeys need a domain name")
	}
	labels := strings.Split(id, ".")
	for _, l := range labels {
		if !ldhLabel(l) {
			return "", fmt.Errorf("%q is not a host name: each label is letters, digits and hyphens, 1 to 63 long, with no hyphen at either end", raw)
		}
	}
	if numericLabel(labels[len(labels)-1]) {
		return "", errors.New("a URL parser reads this name as an IPv4 address: passkeys need a domain name")
	}
	if len(labels) == 1 && id != "localhost" {
		return "", errors.New("a single-label name other than localhost cannot be an RP ID: give the instance's full host name")
	}
	return id, nil
}

func ldhLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// numericLabel is the WHATWG URL host parser's "ends in a number" test for
// one label: all decimal digits, or 0x followed by hex digits (none at all
// included). A host whose last label is one is parsed as IPv4.
func numericLabel(l string) bool {
	if l == "" {
		return false
	}
	if strings.HasPrefix(l, "0x") {
		for i := 2; i < len(l); i++ {
			if !strings.ContainsRune("0123456789abcdef", rune(l[i])) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(l); i++ {
		if l[i] < '0' || l[i] > '9' {
			return false
		}
	}
	return true
}

func normalisePasskeyOrigin(raw, rpID string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("not an origin: give scheme://host[:port]")
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme != "https" && scheme != "http":
		return "", errors.New("the origin's scheme must be https")
	case u.User != nil, u.Opaque != "", u.RawQuery != "", u.ForceQuery, u.Fragment != "", u.RawFragment != "":
		return "", errors.New("an origin is scheme://host[:port] and nothing else")
	case u.Path != "" && u.Path != "/":
		return "", errors.New("an origin has no path")
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasSuffix(host, ".") {
		return "", errors.New("the origin's host must not end with a dot")
	}
	if host != rpID {
		return "", fmt.Errorf("the origin's host must be exactly the RP ID %q: a parent domain is never the RP ID", rpID)
	}
	if scheme == "http" && rpID != "localhost" {
		return "", errors.New("plain http is accepted only for the RP ID localhost: passkeys need https")
	}
	out := scheme + "://" + host
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return "", errors.New("the origin's port must be a number from 1 to 65535")
		}
		defaultPort := (scheme == "https" && n == 443) || (scheme == "http" && n == 80)
		if !defaultPort {
			out += ":" + p
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("the origin's port is empty")
	}
	return out, nil
}

// Ceremony caps (design §9.3): a ceremony lives in memory only, for the
// verifier's lifetime, and at most maxPasskeyCeremoniesPerPrincipal may be
// pending for one principal and maxPasskeyCeremoniesPerAddress for one
// client address (its limit key), beside internal/webauthn's own cap of
// 10,000 in all.
const (
	maxPasskeyCeremoniesPerPrincipal = 4
	maxPasskeyCeremoniesPerAddress   = 8
)

// passkeyCeremonyCaps counts the pending ceremonies of each principal and
// client address. A ceremony is counted from its begin until its finish
// (whatever the outcome) or its expiry.
type passkeyCeremonyCaps struct {
	mu        sync.Mutex
	byID      map[string]passkeyCeremonyEntry
	principal map[int64]int
	address   map[string]int
}

type passkeyCeremonyEntry struct {
	principal int64
	address   string
	expires   time.Time
}

func newPasskeyCeremonyCaps() *passkeyCeremonyCaps {
	return &passkeyCeremonyCaps{
		byID:      map[string]passkeyCeremonyEntry{},
		principal: map[int64]int{},
		address:   map[string]int{},
	}
}

// begin runs start, which begins one ceremony and returns its id and
// expiry, only when principal and address are under their caps, and counts
// it. Expired ceremonies are dropped first. It reports false, running
// nothing, when a cap is reached.
func (c *passkeyCeremonyCaps) begin(principal int64, address string, now time.Time, start func() (string, time.Time, error)) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, e := range c.byID {
		if !now.Before(e.expires) {
			c.dropLocked(id, e)
		}
	}
	if c.principal[principal] >= maxPasskeyCeremoniesPerPrincipal || c.address[address] >= maxPasskeyCeremoniesPerAddress {
		return false, nil
	}
	id, expires, err := start()
	if err != nil {
		return true, err
	}
	c.byID[id] = passkeyCeremonyEntry{principal: principal, address: address, expires: expires}
	c.principal[principal]++
	c.address[address]++
	return true, nil
}

// finish stops counting ceremony id, whatever its outcome.
func (c *passkeyCeremonyCaps) finish(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byID[id]; ok {
		c.dropLocked(id, e)
	}
}

func (c *passkeyCeremonyCaps) dropLocked(id string, e passkeyCeremonyEntry) {
	delete(c.byID, id)
	if c.principal[e.principal]--; c.principal[e.principal] <= 0 {
		delete(c.principal, e.principal)
	}
	if c.address[e.address]--; c.address[e.address] <= 0 {
		delete(c.address, e.address)
	}
}
