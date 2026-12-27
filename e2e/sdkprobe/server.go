package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// livekitImage is the image e2e/voice pins, by version and by the digest
	// of the multi-architecture index for it.
	livekitImage   = "livekit/livekit-server:v1.13.7@sha256:6fd3b7088874c4d119160dd688798dfec852bc014786d392caad15f6f63912a3"
	livekitVersion = "1.13.7"
	// labelKey is this program's own label, so nothing here can remove a
	// container e2e/voice (label conch-voice-check) or anyone else started.
	// Its value is made up per run, so two runs cannot remove each other's.
	labelKey = "conch-sdk-probe"
	// relaySeed is where the relay's random numbers start. The draws are the same
	// in every run; which packets they fall on is not, as packets come in another order.
	relaySeed = 3400
)

func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...) // #nosec G204 -- constant command; args are this program's own
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// settings is how LiveKit runs for a measurement.
type settings struct {
	relayed bool // media goes through the relay
	// autoCreate lets anybody with a token for a room that does not exist make it
	// by joining. It must be off in production (docs/manual.md, "Voice"), and
	// ops/deploy/livekit.yaml has it off.
	autoCreate bool
	// ownTimes leaves LiveKit its own times for a room that nobody is in, as
	// ops/deploy/livekit.yaml does: it lives for 5 minutes if nobody came yet and for
	// 20 s after the last one went. Without it both are 5 s.
	ownTimes bool
}

// production is what decides about deleted rooms as production has it.
var production = settings{relayed: true, ownTimes: true}

func (s settings) onOff() string {
	if s.autoCreate {
		return "automatic room creation ON (production forbids this)"
	}
	return "automatic room creation off (as in production)"
}

// server is the LiveKit container this run started.
type server struct {
	settings
	r      *run
	name   string
	label  string // labelKey=<this run>
	id     string // container id, once docker run has printed it
	apiURL string // http://127.0.0.1:port
	wsURL  string // ws://127.0.0.1:port, or the container's address with a relay
	key    string
	secret string
	relay  *relay // nil when the clients reach LiveKit directly
	frozen bool
	down   bool
}

// startLiveKit runs the pinned image as e2e/voice does: on the host network,
// signalling bound to localhost, and unless the settings say otherwise with
// automatic room creation off and the same room timeouts. (The media TCP port
// listens on every interface whatever bind_addresses says; see docs/manual.md,
// "Voice (optional)".) The settings go in a file and the key pair in the environment of the docker command, passed on by name, so
// the secret is on no command line. The container is registered for removal
// before it is started.
//
// One setting is this program's own: stun_servers. Without it LiveKit hands
// every client the addresses of public STUN servers (Google's and Twilio's),
// and each probe would send them packets. Nothing listens on the one here.
//
// If relayed, media goes through a relay of this program's, so that it can be
// counted and lost on the way. That needs no right on this machine and changes
// nothing about its network: the container is on Docker's own bridge instead
// of the host's network, with no port published, and LiveKit is told to name
// the relay's address, on localhost, as its own. Signalling goes straight to the
// container's address. Three settings make the relay the only way for media:
// LiveKit has one UDP port for it and no TCP port, and is an ICE "lite" agent,
// which answers the clients' connectivity checks and makes none (its own would
// reach the clients directly from the bridge). These three differ from
// production: what is measured this way says nothing about LiveKit's TCP port,
// TURN or its range of UDP ports.
func (r *run) startLiveKit(set settings) (*server, error) {
	httpPort, err := freePort()
	if err != nil {
		return nil, err
	}
	tcpPort, err := freePort()
	if err != nil {
		return nil, err
	}
	// 100 UDP ports for media, above the range e2e/voice draws from.
	base := 56000 + int(randByte()%40)*100
	srv := &server{
		settings: set,
		r:        r,
		name:     "conch-sdk-probe-" + randHex(6),
		label:    labelKey + "=" + r.label,
		apiURL:   "http://127.0.0.1:" + httpPort,
		wsURL:    "ws://127.0.0.1:" + httpPort,
		key:      "sdkprobekey",
		secret:   "sdk-probe-NOT-FOR-PRODUCTION-" + randHex(24),
	}
	r.secret("the LiveKit API secret", srv.secret)
	media := fmt.Sprintf("  tcp_port: %s\n  port_range_start: %d\n  port_range_end: %d\n", tcpPort, base, base+99)
	listen, network := "bind_addresses: [\"127.0.0.1\"]\n", []string{"--network", "host"}
	if set.relayed {
		if srv.relay, err = newRelay(relaySeed); err != nil {
			return nil, err
		}
		media = fmt.Sprintf("  tcp_port: 0\n  udp_port: %d\n  use_ice_lite: true\n", srv.relay.port())
		listen, network = "", nil
	}
	times := "  empty_timeout: 5\n  departure_timeout: 5\n"
	if set.ownTimes {
		times = ""
	}
	cfg := fmt.Sprintf(`port: %s
%srtc:
%s  use_external_ip: false
  stun_servers: ["127.0.0.1:9"]
room:
  auto_create: %t
%s  enable_remote_unmute: true
`, httpPort, listen, media, set.autoCreate, times)
	dir, err := os.MkdirTemp(r.tmp, "livekit-")
	if err != nil {
		return nil, err
	}
	// Readable beyond this user because the process in the container may not
	// run as it; the file holds settings and no secret.
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- holds only the settings file below
		return nil, err
	}
	cfgPath := filepath.Join(dir, "livekit.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil { // #nosec G306 -- settings only; the key pair is passed in the environment
		return nil, err
	}
	r.srv = srv
	args := slices.Concat([]string{"run", "-d", "--name", srv.name, "--label", srv.label}, network,
		[]string{"-e", "LIVEKIT_KEYS", "-v", cfgPath + ":/etc/livekit.yaml:ro",
			livekitImage, "--config", "/etc/livekit.yaml", "--node-ip", "127.0.0.1"})
	cmd := exec.CommandContext(stopCtx, "docker", args...) // #nosec G204 -- constant command; args are this program's own
	cmd.Env = append(os.Environ(), "LIVEKIT_KEYS="+srv.key+": "+srv.secret)
	raw, err := cmd.CombinedOutput()
	out := strings.TrimSpace(string(raw))
	// docker prints the new container's id. A signal that arrives while docker
	// run is working can leave a container with no id known here: remove()
	// then finds it by the name and label this run gave it.
	if f := strings.Fields(out); len(f) > 0 && len(f[len(f)-1]) == 64 {
		srv.id = f[len(f)-1]
	}
	if stopCtx.Err() != nil {
		return nil, errInterrupted
	}
	if err != nil {
		return nil, fmt.Errorf("docker run: %s", r.redact(out))
	}
	if set.relayed {
		at, err := srv.address()
		if err != nil {
			return nil, err
		}
		host := net.JoinHostPort(at.String(), httpPort)
		srv.apiURL, srv.wsURL = "http://"+host, "ws://"+host
		srv.relay.start(netip.AddrPortFrom(at, uint16(srv.relay.port()))) // #nosec G115 -- a port
	}
	if err := srv.waitUp(60 * time.Second); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		logs, _ := docker(ctx, "logs", "--tail", "20", srv.name)
		return nil, fmt.Errorf("%w\ncontainer log:\n%s", err, r.redact(logs))
	}
	return srv, nil
}

// address is where the container is on Docker's bridge.
func (s *server) address() (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(stopCtx, 30*time.Second)
	defer cancel()
	out, err := docker(ctx, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.name)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("docker inspect: %s", s.r.redact(out))
	}
	at, err := netip.ParseAddr(out)
	if err != nil {
		return netip.Addr{}, errors.New("docker did not say what address the container has")
	}
	return at, nil
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

func randByte() byte {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return b[0]
}

// waitUp waits until LiveKit answers its health request.
func (s *server) waitUp(within time.Duration) error {
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(within)
	var last string
	for {
		resp, err := client.Get(s.apiURL) // #nosec G107 -- the container this run started
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = resp.Status
		} else {
			last = "no answer"
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("LiveKit did not answer within %s (last: %s)", within, last)
		}
		if err := pause(100 * time.Millisecond); err != nil {
			return err
		}
	}
}

// act runs one docker command on the container and reports when it was
// started and when it returned: the change it makes happened in between.
func (s *server) act(verb string) (called, returned time.Time, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	called = time.Now()
	out, err := docker(ctx, verb, s.name)
	returned = time.Now()
	if err != nil {
		return called, returned, fmt.Errorf("docker %s: %s", verb, s.r.redact(out))
	}
	return called, returned, nil
}

// freeze suspends every process in the container (docker pause): the server
// stops answering, but its sockets stay open and nothing is closed.
func (s *server) freeze() (called, returned time.Time, err error) {
	called, returned, err = s.act("pause")
	s.frozen = err == nil
	return called, returned, err
}

func (s *server) thaw() (called, returned time.Time, err error) {
	called, returned, err = s.act("unpause")
	if err == nil {
		s.frozen = false
	}
	return called, returned, err
}

// stop is `docker stop`: SIGTERM, then SIGKILL after Docker's default grace
// period of ten seconds.
func (s *server) stop() (called, returned time.Time, err error) {
	called, returned, err = s.act("stop")
	s.down = err == nil
	return called, returned, err
}

// kill is `docker kill`: SIGKILL at once, so the server says nothing first.
func (s *server) kill() (called, returned time.Time, err error) {
	called, returned, err = s.act("kill")
	s.down = err == nil
	return called, returned, err
}

// shutDown sends LiveKit SIGTERM twice. The first asks it to stop once its
// participants have left, which it waits for; the second makes it stop now,
// and tell them so. It returns when the first signal was sent, and how long
// the process took to exit after it.
func (s *server) shutDown() (called time.Time, took time.Duration, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	called = time.Now()
	for i := 0; i < 2; i++ {
		if out, err := docker(ctx, "kill", "--signal", "TERM", s.name); err != nil {
			return called, 0, fmt.Errorf("docker kill --signal TERM: %s", s.r.redact(out))
		}
		if err := pause(200 * time.Millisecond); err != nil {
			return called, 0, err
		}
	}
	for time.Since(called) < 30*time.Second {
		out, err := docker(ctx, "inspect", "--format", "{{.State.Running}}", s.name)
		if err != nil {
			return called, 0, fmt.Errorf("docker inspect: %s", s.r.redact(out))
		}
		if out == "false" {
			s.down = true
			return called, time.Since(called), nil
		}
		if err := pause(100 * time.Millisecond); err != nil {
			return called, 0, err
		}
	}
	// It did not go: make sure it is down, so the measurement is of an outage.
	_, _, err = s.kill()
	return called, time.Since(called), err
}

// restart starts the stopped container again: same address, same key pair,
// no rooms.
func (s *server) restart() error {
	if _, _, err := s.act("start"); err != nil {
		return err
	}
	s.down = false
	return s.waitUp(60 * time.Second)
}

// heal puts the server back in service after a measurement that froze or
// stopped it ended early.
func (s *server) heal() error {
	if s.frozen {
		if _, _, err := s.thaw(); err != nil {
			return err
		}
	}
	if s.down {
		return s.restart()
	}
	return s.waitUp(30 * time.Second)
}

// remove removes the container, running, frozen or stopped. It is safe to
// call twice. When docker run never reported an id, the container is looked
// up by the name and label this run gave it. Docker needs minutes for this when
// the disk is busy, and goes on with it even if nobody waits: so this waits.
func (s *server) remove() {
	if s.relay != nil {
		s.relay.close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	id := s.id
	if id == "" {
		out, _ := docker(ctx, "ps", "-aq", "--no-trunc", "--filter", "name=^/"+s.name+"$", "--filter", "label="+s.label)
		if f := strings.Fields(out); len(f) > 0 {
			id = f[len(f)-1]
		}
	}
	if id != "" {
		_, _ = docker(ctx, "rm", "-f", id)
	}
}
