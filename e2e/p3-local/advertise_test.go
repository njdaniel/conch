package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// lanIP is an IPv4 address of this machine that is not loopback, or "".
func lanIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			return n.IP.String()
		}
	}
	return ""
}

// freePort is a port nothing listens on at ip right now. --advertise needs
// an explicit port, which conchd takes over when it binds. The number may
// already be in use on a different address, including loopback.
func freePort(t *testing.T, ip string) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", ip, err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func TestParseAdvertise(t *testing.T) {
	local := func(ip net.IP) bool { return ip.String() == "192.168.1.20" || ip.String() == "fd00::20" }
	tests := []struct {
		name        string
		raw         string
		keep, reset bool
		wantURL     string
		wantBind    string
		wantErr     string // a part of the message; empty means success
	}{
		{name: "unset", raw: "", keep: true},
		{name: "http on a host address", raw: "http://192.168.1.20:8080", keep: true, wantURL: "http://192.168.1.20:8080", wantBind: "192.168.1.20:8080"},
		{name: "a trailing slash is dropped", raw: "http://192.168.1.20:8080/", keep: true, wantURL: "http://192.168.1.20:8080", wantBind: "192.168.1.20:8080"},
		{name: "https is refused", raw: "https://192.168.1.20:8443", keep: true, wantErr: "TLS front end"},
		{name: "loopback", raw: "http://127.0.0.1:8080", keep: true, wantErr: "loopback"},
		{name: "ipv6 loopback", raw: "http://[::1]:8080", keep: true, wantErr: "loopback"},
		{name: "link-local", raw: "http://[fe80::1]:8080", keep: true, wantErr: "link-local"},
		{name: "ipv6", raw: "http://[fd00::20]:9000", keep: true, wantURL: "http://[fd00::20]:9000", wantBind: "[fd00::20]:9000"},
		{name: "missing --keep", raw: "http://192.168.1.20:8080", wantErr: "needs --keep"},
		{name: "with --reset", raw: "http://192.168.1.20:8080", keep: true, reset: true, wantErr: "--reset"},
		{name: "not this host", raw: "http://192.168.1.99:8080", keep: true, wantErr: "not an address of this machine"},
		{name: "wildcard", raw: "http://0.0.0.0:8080", keep: true, wantErr: "not an address of this machine"},
		{name: "a name", raw: "http://example.test:8080", keep: true, wantErr: "IP address"},
		{name: "ftp", raw: "ftp://192.168.1.20:8080", keep: true, wantErr: "must be http"},
		{name: "no scheme", raw: "192.168.1.20:8080", keep: true, wantErr: "--advertise"},
		{name: "no port", raw: "http://192.168.1.20", keep: true, wantErr: "explicit port"},
		{name: "port zero", raw: "http://192.168.1.20:0", keep: true, wantErr: "explicit port"},
		{name: "port too large", raw: "http://192.168.1.20:70000", keep: true, wantErr: "explicit port"},
		{name: "a path", raw: "http://192.168.1.20:8080/app", keep: true, wantErr: "only scheme"},
		{name: "userinfo", raw: "http://u@192.168.1.20:8080", keep: true, wantErr: "only scheme"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAdvertise(tt.raw, tt.keep, tt.reset, local)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.raw == "" {
				if got != nil {
					t.Fatalf("got %+v, want nil", got)
				}
				return
			}
			if got.url != tt.wantURL || got.bind != tt.wantBind {
				t.Errorf("got %+v, want url %s bind %s", got, tt.wantURL, tt.wantBind)
			}
		})
	}
}

// TestAdvertiseWarning: the warning says the credentials travel in clear text
// and names the bind.
func TestAdvertiseWarning(t *testing.T) {
	adv := advertise{bind: "10.0.0.5:80"}
	if got := adv.warning(); !strings.Contains(got, "clear text") || !strings.Contains(got, adv.bind) {
		t.Errorf("warning = %q, want it to hold \"clear text\" and the bind", got)
	}
}

// nonLocalTestIP chooses a documentation address absent from the host's interfaces.
func nonLocalTestIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		// The runner refuses an address if it cannot enumerate the interfaces.
		return "192.0.2.1"
	}
	local := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			local[n.IP.String()] = true
		}
	}
	for _, ip := range []string{"192.0.2.1", "198.51.100.1", "203.0.113.1"} {
		if !local[ip] {
			return ip
		}
	}
	t.Fatal("all candidate documentation addresses are assigned to this host")
	return ""
}

// TestAdvertiseRefusals runs the program with arguments that must be refused,
// and checks that it said so before creating anything: no root, no warning.
func TestAdvertiseRefusals(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"not this host", []string{"--keep", "--advertise", "http://" + nonLocalTestIP(t) + ":8080"}, "is not an address of this machine"},
		{"without --keep", []string{"--advertise", "http://127.0.0.1:8080"}, "needs --keep"},
		{"with --reset", []string{"--reset", "--advertise", "http://127.0.0.1:8080"}, "cannot be used with --reset"},
		{"not http", []string{"--keep", "--advertise", "ftp://127.0.0.1:8080"}, "the scheme must be http"},
		{"https", []string{"--keep", "--advertise", "https://192.0.2.1:8443"}, "https needs a TLS front end"},
		{"loopback", []string{"--keep", "--advertise", "http://127.0.0.1:8080"}, "is loopback"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newScratch(t)
			stdout, stderr, err := s.run(tt.args...)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || stdout != "" ||
				!strings.HasPrefix(stderr, "p3-local: FAIL: --advertise") || !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("p3-local %v: %v\n%s\nwant exit status 2, no stdout, and an --advertise refusal containing %q", tt.args, err, runOutput(stdout, stderr), tt.wantErr)
			}
			if _, err := os.Lstat(s.root); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("expected %s to be absent after refusal, stat returned %v", s.root, err)
			}
		})
	}
}

// TestKeepAdvertise keeps a run on the runner's own non-loopback address and
// checks the warning comes first, the server is bound to that address and not
// to loopback, every written file names the address, the guest commands are
// printed apart, and --reset leaves nothing.
func TestKeepAdvertise(t *testing.T) {
	ip := lanIP()
	if ip == "" {
		t.Skip("this host has no non-loopback IPv4 address")
	}
	s := newScratch(t)
	bind := net.JoinHostPort(ip, fmt.Sprint(freePort(t, ip)))
	advertised := "http://" + bind

	out, stderr, err := s.run("--keep", "--advertise", advertised)
	if err != nil {
		t.Fatalf("p3-local --keep --advertise %s: %v\n%s", advertised, err, runOutput(out, stderr))
	}
	defer func() {
		if t.Failed() {
			t.Log(runOutput(out, stderr))
		}
	}()
	runID := runIDOf(t, s.root)

	if !strings.HasPrefix(out, "WARNING: --advertise over http://") || !strings.Contains(strings.SplitN(out, "== build ==", 2)[0], "clear text") {
		t.Error("the clear-text warning is not the first thing printed")
	}
	if got := printedValue(t, out, "address", ""); got != bind {
		t.Errorf("address = %s, want %s", runOutputTail(got), bind)
	}

	// The bind: reachable on the advertised address. An unrelated loopback
	// listener can use the same port, so inspect this conchd's own sockets.
	pid, err := strconv.Atoi(printedValue(t, out, "pid", "conchd"))
	if err != nil || pid <= 0 {
		t.Fatal("the runner did not print a valid conchd PID")
	}
	root, err := filepath.EvalSymlinks(s.root)
	must(t, err)
	if !ownsProcess(pid, root) {
		t.Fatalf("conchd PID %d does not belong to this run", pid)
	}
	want := netip.MustParseAddrPort(bind)
	listeners, err := ownedTCPListeners(filepath.Join("/proc", strconv.Itoa(pid)), want.Port())
	must(t, err)
	if len(listeners) != 1 || listeners[0] != want.Addr() {
		t.Errorf("conchd PID %d listens on %v at port %d, want only %s", pid, listeners, want.Port(), want.Addr())
	}
	resp, err := http.Get(advertised + "/healthz") // #nosec G107 -- this test's own server
	if err != nil {
		t.Fatalf("the server is not on %s: %v", advertised, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the server answered %d on %s/healthz", resp.StatusCode, advertised)
	}

	// Every written file names the advertised URL, and none the loopback one.
	for _, f := range []string{"tui-a.env", "tui-b.env", "tui-a2.env", "agent-a.env", "agent-b.env", "operator.env", "browser.txt", "commands.txt"} {
		data, err := os.ReadFile(filepath.Join(s.root, f)) // #nosec G304 -- a path in this test's scratch
		must(t, err)
		text := string(data)
		if !strings.Contains(text, advertised) {
			t.Errorf("%s does not name %s", f, advertised)
		}
		if regexp.MustCompile(`127\.0\.0\.1|localhost`).MatchString(text) {
			t.Errorf("%s names loopback", f)
		}
	}

	// The guest's commands are printed, and use the advertised URL for what
	// they say, never a credential.
	_, guest, found := strings.Cut(out, "# ---- on the guest ----")
	if !found {
		t.Fatal("the guest section is missing")
	}
	guest, _, found = strings.Cut(guest, "values the walkthrough names")
	if !found {
		t.Fatal("the walkthrough values are missing after the guest section")
	}
	for _, want := range []string{"/bin/conch\n", "/bin/conch-adapter\n", advertised + "/app/"} {
		if !strings.Contains(guest, want) {
			t.Errorf("the guest section lacks %q", want)
		}
	}
	opEnv, err := os.ReadFile(filepath.Join(s.root, "operator.env")) // #nosec G304 -- a path in this test's scratch
	must(t, err)
	if tok := regexp.MustCompile(`CONCH_TOKEN=(\S+)`).FindStringSubmatch(string(opEnv)); tok == nil || strings.Contains(out, strings.Trim(tok[1], "'")) {
		t.Error("the operator's credential is missing from operator.env or printed")
	}

	// A process that has exited can no longer own the listening socket.
	s.mustRun("--reset")
	assertGone(t, s.root, runID)
}

// TestHostIPv4: the suite's own address is the first non-loopback,
// non-link-local IPv4 there is, and with none the answer is an error, never
// loopback.
func TestHostIPv4(t *testing.T) {
	cidr := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	for _, tt := range []struct {
		name    string
		addrs   []net.Addr
		want    string
		wantErr bool
	}{
		{"private address", []net.Addr{cidr("127.0.0.1/8"), cidr("10.1.2.3/24")}, "10.1.2.3", false},
		{"skips loopback, link-local and IPv6", []net.Addr{cidr("127.0.0.1/8"), cidr("::1/128"), cidr("169.254.1.1/16"), cidr("fe80::1/64"), cidr("2001:db8::1/64"), cidr("192.168.0.9/24")}, "192.168.0.9", false},
		{"only loopback", []net.Addr{cidr("127.0.0.1/8"), cidr("::1/128")}, "", true},
		{"none", nil, "", true},
		{"not an IP network", []net.Addr{&net.UnixAddr{Name: "x", Net: "unix"}}, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := hostIPv4(tt.addrs)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("got %v, want an error", got)
				}
				return
			}
			if err != nil || got.String() != tt.want {
				t.Errorf("got %v, %v, want %s", got, err, tt.want)
			}
		})
	}
}

// TestNonLoopbackRefusals: --non-loopback is for the suite alone, and is
// refused before anything is created when given with a mode it contradicts.
func TestNonLoopbackRefusals(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"with --keep", []string{"--keep", "--non-loopback"}},
		{"with --reset", []string{"--reset", "--non-loopback"}},
		{"with --advertise", []string{"--non-loopback", "--advertise", "http://192.0.2.1:8080"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newScratch(t)
			stdout, stderr, err := s.run(tt.args...)
			if err == nil {
				t.Fatalf("p3-local %v succeeded\n%s", tt.args, runOutput(stdout, stderr))
			}
			if stdout != "" || !strings.Contains(stderr, "usage") {
				t.Errorf("want the usage on stderr and nothing on stdout\n%s", runOutput(stdout, stderr))
			}
			if _, err := os.Lstat(s.root); err == nil {
				t.Errorf("the refusal left %s behind", s.root)
			}
		})
	}
}
