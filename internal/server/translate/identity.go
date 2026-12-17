package translate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// AdapterLibreTranslate names the LibreTranslate adapter in a provider id.
const AdapterLibreTranslate = "libretranslate"

// NormalizeEndpoint is the endpoint text is sent to, in the one form its
// identity is computed from (design §2.3): a lower-case http or https scheme
// and host, the port only when it is not the scheme's default, and the path,
// "/" when empty. User information, a query or a fragment is refused: none
// of them may hide in an endpoint shown to every member, and a key belongs in
// the key file. An IPv6 zone identifier, a malformed host and a port outside
// 1 to 65535 are refused too, so that every endpoint accepted normalizes to
// itself. Zone identifiers are refused deliberately, even double-escaped
// ones ("[::1%2525lo]") that were once accepted: a zone only names a
// link-local interface of one machine, which is no outbound service's
// address.
func NormalizeEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("translate: endpoint is not a URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("translate: endpoint must be http or https")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("translate: endpoint must be scheme, host, port and path only")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("translate: endpoint has no host")
	}
	// An IPv6 zone identifier ("[fe80::1%25eth0]") is refused: Hostname
	// unescapes it, so the authority rebuilt below would not parse again,
	// and a zone names an interface of one machine, not a destination
	// members can be shown.
	if strings.Contains(host, "%") {
		return "", errors.New("translate: endpoint must not carry an IPv6 zone identifier")
	}
	// A bracketed host must be one well-formed IPv6 literal, and no bracket
	// may survive into the host ("http://[[]/" has host "["): otherwise the
	// authority rebuilt below would not parse again.
	if strings.ContainsAny(host, "[]") {
		return "", errors.New("translate: endpoint host is malformed")
	}
	if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
		if a, err := netip.ParseAddr(host); err != nil || !a.Is6() {
			return "", errors.New("translate: endpoint has a malformed IPv6 literal")
		}
	}
	port := u.Port()
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", errors.New("translate: endpoint port must be 1 to 65535")
		}
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	if port != "" {
		hostport = net.JoinHostPort(host, port)
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	out := scheme + "://" + hostport + path
	if len(out) > schema.MaxTranslationEndpointBytes {
		return "", fmt.Errorf("translate: endpoint is longer than %d bytes", schema.MaxTranslationEndpointBytes)
	}
	return out, nil
}

// ProviderID is the provider's identity (design §2.3, ADR-021 Decision 3): a
// hash of the adapter, the declared locality and the normalized endpoint.
// The API key is not part of it, since a new key sends text to the same
// place. A change to any part is a new provider, and every consent and cache
// row of the old one is deleted.
func ProviderID(adapter string, locality schema.TranslationLocality, endpoint string) string {
	sum := sha256.Sum256([]byte(adapter + "\x00" + string(locality) + "\x00" + endpoint))
	return "tp-" + hex.EncodeToString(sum[:16])
}

// PublicAddress reports whether host resolves, through lookup, to an address
// outside loopback, private, link-local and unique-local space: a
// self_hosted declaration conchd warns about (design §2.3, Q5), never
// refuses. A lookup failure reports false: there is nothing to warn about yet.
func PublicAddress(host string, lookup func(string) ([]netip.Addr, error)) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return isPublic(a)
	}
	addrs, err := lookup(host)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if isPublic(a) {
			return true
		}
	}
	return false
}

func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && !a.IsLoopback() && !a.IsPrivate() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() && !a.IsLinkLocalMulticast()
}
