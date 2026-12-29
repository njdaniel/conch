// Command sdkprobe measures what LiveKit's Rust SDK does in the situations the
// voice client's design relies on (issue #178; docs/design/conch-voice.md §13,
// rows 1 to 4, 10 and 12), against a real LiveKit server; and, asked for by
// name, whether one process can be and publish in several rooms (issue #3392),
// whether sound ever crosses from one room to another (issue #3400), and how
// fast somebody is cut off from a room and whether they can come back (issue
// #3402). The cutoff results are in e2e/sdkprobe/README.md.
//
// It starts the pinned livekit/livekit-server image in Docker (the image and
// settings e2e/voice uses: localhost only, automatic room creation off; and no
// public STUN servers for the clients), with
// an API secret made up for this run; builds the Rust probe
// (voice/conch-voice/examples/sdk_probe.rs, and room_probe.rs beside it for
// the measurements that only run when they are named); creates rooms and mints 15-second
// join tokens with internal/server/livekit, as conchd does; runs probe
// processes, doing to the server what each measurement needs (deleting a room,
// removing a participant, freezing and stopping the container); and prints
// what the probes reported.
//
//	go run ./e2e/sdkprobe                  everything (about 30 minutes)
//	go run ./e2e/sdkprobe -only mute,logs  some of it: mute, sent, reasons, resume, cost, logs
//	go run ./e2e/sdkprobe -only rooms      two clients in 1, 3, 5 and 7 rooms at once (about 3 minutes
//	                                       a repetition); not part of "everything"
//	go run ./e2e/sdkprobe -only marker     whether the coded signal arrives whole, on a clean line and with
//	                                       loss, and what it costs (about 11 minutes); not part of "everything"
//	go run ./e2e/sdkprobe -only isolation  whether sound crosses between rooms (about 22 minutes); not
//	                                       part of "everything"
//	go run ./e2e/sdkprobe -only autocreate whether a token for a room that does not exist is any good (10
//	                                       seconds)
//	go run ./e2e/sdkprobe -only cutoff     when the last packet comes after leaving a room and after its
//	                                       deletion (about 20 minutes)
//	go run ./e2e/sdkprobe -only return     whether old tokens and requests to reconnect bring somebody back
//	                                       into a deleted room (about 40 minutes)
//	go run ./e2e/sdkprobe -only race       joining a room at the moment when it is deleted, and up to 100 ms
//	                                       after the answer to that (about 45 minutes)
//	go run ./e2e/sdkprobe -only whip       whether a token for a deleted room makes it again over WHIP, LiveKit's
//	                                       way to publish with one HTTP request (10 seconds)
//	                                       None of these five is part of "everything" either.
//	go run ./e2e/sdkprobe -trials 6        fewer utterances for each row of marker and isolation, or fewer
//	                                       trials for each row of cutoff (default 60)
//	go run ./e2e/sdkprobe -return-for 1m   a shorter time of trying in return (default 30m)
//	go run ./e2e/sdkprobe -attempts 20     fewer attempts in each row of race (default 300)
//	go run ./e2e/sdkprobe -reps 2          fewer repetitions (default 5)
//	go run ./e2e/sdkprobe -raw DIR         also keep every probe's lines in DIR, and what this program itself saw
//	                                       in each trial of cutoff, return and race
//
// It is a measurement, not a check: it is not part of `make check` or CI, and
// it exits 0 when it ran, also when a number missed its target. It exits 1
// when isolation saw anything cross from one room to another, when somebody
// came back into a deleted room or was sent anything of it in return, when
// somebody stayed in a deleted room or got into it with an old token in race
// or whip, or when somebody stayed in a deleted room or was sent a packet more than 2
// s after the request to delete it in cutoff, even if a signal ended the run
// later; when a row that has to find something on purpose did not; when it
// could not run; when a measurement that -only names could not be made; when
// a container of its own is left behind; or when a token, the API secret or a
// room name turned up in anything a probe wrote. It exits 130 when a signal
// ended it and none of that had happened.
//
// marker and isolation use a coded signal, which says who spoke, what and when
// (voice/conch-voice/examples/support/marker.rs). Coded tracks are sent at 64
// kbit/s; the SDK's default is 48, at which Opus distorts the signal now and
// then (CODED_BITRATE in room_probe.rs). The two also use a LiveKit of their own
// that is meant to be reached only through a relay in this program; since
// LiveKit 1.14 some media goes around it (README.md). The relay loses
// packets when it is asked to, and counts what LiveKit sends to each client.
// That count does not depend on the client. Which track a stream is, and so
// which room it belongs to, only the clients say (relay.go, server.go). This
// program plays the authority: what they test is LiveKit and the SDK, not
// conchd's rules about who may have a token.
//
// The relay makes LiveKit's settings differ from production: media goes over
// UDP to one port. So these two say nothing about TCP, TURN or a range of
// ports; nor about browsers and phones, as every client is the Rust SDK on
// this machine. What isolation can show is that no crossing was seen in a
// steady state, with a few rooms and clients and nobody joining or leaving
// while sound flows (isolation.go).
//
// autocreate, cutoff, return, race and whip use the relay's settings too. This program deletes the
// rooms and says when it asked and when LiveKit answered, and the relay says when
// the last packet came. They begin with what production has: no automatic creation
// of rooms, and LiveKit's own times for clearing away empty ones (server.go); where
// the other setting is measured as well, the output says so. return plays somebody
// who does not go when told to: the probe keeps the tokens that it was given and
// those that LiveKit sent it, and tries them again; they never leave it. On one
// machine, with one LiveKit without Redis, these say nothing about the time that a
// network adds, about a LiveKit of several nodes or one under load, or about other
// clients than the Rust SDK.
//
// What was not measured is said, and is never a pass. A row in which nothing may
// be heard has a control in every trial that must be: without it the trial is
// void.
//
// Tokens reach a probe in its environment or on its standard input, never on a
// command line, and rooms are called by an index in what is printed. Nothing
// here prints a token, the secret or a room name: every line passes through
// redact, and every line a probe writes is searched for them first. A SIGINT
// or SIGTERM stops the run and removes the container.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/internal/server/livekit"
)

// stopCtx is cancelled by the first SIGINT or SIGTERM. Every child runs under
// it and every wait watches it, so a signal makes the run unwind on its normal
// path and teardown runs once, after nothing is in flight.
var stopCtx, stopCancel = context.WithCancel(context.Background())

var errInterrupted = errors.New("interrupted by a signal")

// tokenLifetime is the lifetime conchd gives a join token (internal/server/voice.go).
const tokenLifetime = 15 * time.Second

// run is the state of one run.
type run struct {
	repo       string
	tmp        string // every file this run writes lives under it; removed at the end
	probeBin   string
	roomBin    string // the probe that holds several rooms; built only when it is needed
	rawDir     string // when set, each probe's lines are also written here
	reps       int
	trials     int               // utterances for each row of the measurements with the coded signal
	attempts   int               // to join in race
	returnFor  time.Duration     // how long somebody tries to come back in return
	nextCode   int               // which speaker of the coded signal the next client is
	nextNumber [codeSpeakers]int // the number of each one's next utterance
	label      string            // the value of labelKey on every container of this run
	crossed    []string          // what must never happen and did: a row of isolation, cutoff, return, race or whip
	clkTck     float64           // clock ticks per second, for /proc/self/stat

	srv *server
	api *livekit.Client

	mu         sync.Mutex
	secrets    map[string]string // value -> what it is
	probes     []*probe
	probeCount int
	lines      int            // lines read from probes
	leaks      []string       // what leaked and where, by name only
	stray      map[string]int // lines on a probe's standard output that the probe did not write
	maxDriftMS float64        // largest disagreement between a probe's monotonic and wall clocks
	serial     int
	failed     []string // the measurements that could not be made
}

func main() {
	os.Exit(realMain())
}

func realMain() int {
	only := flag.String("only", "", "comma-separated measurements to run: mute, sent, reasons, resume, cost, logs (default: all of these), or rooms, marker, isolation, autocreate, cutoff, return, race, whip")
	reps := flag.Int("reps", 5, "repetitions of each measurement")
	trials := flag.Int("trials", defaultTrials, "utterances for each row of marker and isolation, and trials for each row of cutoff")
	returnFor := flag.Duration("return-for", 30*time.Minute, "how long somebody tries to come back into deleted rooms, in return")
	attempts := flag.Int("attempts", 300, "attempts to join in each row of race")
	raw := flag.String("raw", "", "directory to also write each probe's lines to (they hold no token, secret or room name)")
	flag.Parse()
	if *reps < 1 || *trials < 1 || *attempts < 1 || *returnFor < time.Second {
		fmt.Fprintln(os.Stderr, "sdkprobe: -reps, -trials and -attempts must be at least 1, and -return-for 1s")
		return 2
	}
	want, err := selection(*only)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sdkprobe:", err)
		return 2
	}

	r, err := newRun(*reps, *raw)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sdkprobe: FAIL:", err)
		return 1
	}
	r.trials, r.attempts, r.returnFor = *trials, *attempts, *returnFor
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		for n := 1; ; n++ {
			<-sigs
			switch n {
			case 1:
				fmt.Fprintln(os.Stderr, "sdkprobe: interrupted; cleaning up")
				stopCancel()
			case 2:
				fmt.Fprintln(os.Stderr, "sdkprobe: still cleaning up; signal again to give up (a container may be left behind)")
			default:
				fmt.Fprintln(os.Stderr, "sdkprobe: giving up on clean-up")
				os.Exit(130)
			}
		}
	}()

	start := time.Now()
	err = errors.Join(r.guarded(want), notMade(*only, r.failed))
	r.teardown()
	left := r.leftover()

	r.say("")
	r.say("== housekeeping ==")
	r.say("probe processes run: %d; lines read from them: %d", r.probeCount, r.lines)
	r.say("largest disagreement between a probe's monotonic clock and the wall clock over its life: %.3f ms", r.maxDriftMS)
	if len(r.stray) == 0 {
		r.say("lines on a probe's standard output that the probe did not write: none")
	}
	for line, n := range r.stray {
		r.say("lines on a probe's standard output that the probe did not write (native code, going round the log facade): %d times %q", n, line)
	}
	if len(r.leaks) == 0 {
		r.say("tokens, the API secret and room names found in anything a probe wrote: none")
	} else {
		r.say("LEAK: found in probe output: %s", strings.Join(r.leaks, "; "))
	}
	if left == "" {
		r.say("containers left with this run's label: none")
	} else {
		r.say("LEFT BEHIND: a container with this run's label is still there: %s", left)
	}
	for _, what := range r.crossed {
		r.say("%s", what)
	}
	interrupted := stopCtx.Err() != nil
	switch {
	case interrupted:
		fmt.Fprintln(os.Stderr, "sdkprobe: interrupted")
	case err != nil:
		fmt.Fprintln(os.Stderr, "sdkprobe: FAIL:", r.redact(err.Error()))
	}
	code := exitCode(interrupted, err, len(r.crossed) > 0, len(r.leaks) > 0 || left != "")
	if code == 0 {
		r.say("sdkprobe: done in %s", time.Since(start).Round(time.Second))
	}
	return code
}

// exitCode is what the run ends with. A crossing between rooms comes before the
// signal that ended the run: it was found, whatever came after it.
func exitCode(interrupted bool, err error, crossed, unclean bool) int {
	switch {
	case crossed:
		return 1
	case interrupted:
		return 130
	case err != nil || unclean:
		return 1
	}
	return 0
}

// measurements are the default selection.
var measurements = []string{"mute", "sent", "reasons", "resume", "cost", "logs"}

// byNameOnly are the measurements that run only when -only names them.
var byNameOnly = []string{"rooms", "marker", "isolation", "autocreate", "cutoff", "return", "race", "whip"}

func selection(only string) (map[string]bool, error) {
	want := map[string]bool{}
	if only == "" {
		for _, m := range measurements {
			want[m] = true
		}
		return want, nil
	}
	all := slices.Concat(measurements, byNameOnly)
	for _, name := range strings.Split(only, ",") {
		name = strings.TrimSpace(name)
		if !slices.Contains(all, name) {
			return nil, fmt.Errorf("unknown measurement %q; the measurements are %s", name, strings.Join(all, ", "))
		}
		want[name] = true
	}
	return want, nil
}

// notMade is an error when a measurement that was asked for by name could not
// be made. In the default selection such a one is only reported.
func notMade(only string, failed []string) error {
	if only == "" || len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("asked for and could not be measured: %s", strings.Join(failed, ", "))
}

func newRun(reps int, rawDir string) (*run, error) {
	repo, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
		return nil, errors.New("run this from the module root: go run ./e2e/sdkprobe")
	}
	tmp, err := os.MkdirTemp("", "sdk-probe-")
	if err != nil {
		return nil, err
	}
	if rawDir != "" {
		if err := os.MkdirAll(rawDir, 0o750); err != nil {
			return nil, err
		}
	}
	r := &run{repo: repo, tmp: tmp, rawDir: rawDir, reps: reps, trials: defaultTrials, label: randHex(6), clkTck: 100, secrets: map[string]string{}, stray: map[string]int{}}
	if out, err := exec.Command("getconf", "CLK_TCK").Output(); err == nil {
		if n, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64); err == nil && n > 0 {
			r.clkTck = n
		}
	}
	return r, nil
}

// guarded runs the measurements, turning a panic into an error so that
// realMain still tears everything down.
func (r *run) guarded(want map[string]bool) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return r.all(want)
}

func (r *run) all(want map[string]bool) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("docker is not installed: this program needs it to run LiveKit")
	}
	r.say("== setup ==")
	if slices.ContainsFunc(measurements, func(m string) bool { return want[m] }) {
		if err := r.buildProbe(); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(byNameOnly, func(m string) bool { return want[m] }) {
		if err := r.buildRoomProbe(); err != nil {
			return err
		}
	}

	direct, relayed := settings{}, settings{relayed: true}
	steps := []struct {
		name string
		set  settings // of the LiveKit it begins with
		fn   func() error
	}{
		{"mute", direct, r.measureMute},
		{"sent", direct, r.measureSent},
		{"reasons", direct, r.measureReasons},
		{"resume", direct, r.measureResume},
		{"cost", direct, r.measureCost},
		{"logs", direct, r.measureLogs},
		{"rooms", direct, r.measureRooms},
		{"marker", relayed, r.measureMarker},
		{"isolation", relayed, r.measureIsolation},
		{"autocreate", production, r.measureAutocreate},
		{"cutoff", production, r.measureCutoff},
		{"return", production, r.measureReturn},
		{"race", production, r.measureRace},
		{"whip", production, r.measureWhip},
	}
	for _, step := range steps {
		if !want[step.name] {
			continue
		}
		if err := r.serve(step.set); err != nil {
			return err
		}
		began := time.Now()
		err := step.fn()
		r.stopProbes()
		if stopCtx.Err() != nil {
			return errInterrupted
		}
		if err != nil {
			// One measurement that could not be made does not stop the others.
			r.say("COULD NOT MEASURE %s: %s", step.name, err)
			r.failed = append(r.failed, step.name)
			if herr := r.srv.heal(); herr != nil {
				return fmt.Errorf("LiveKit did not come back after %s: %w", step.name, herr)
			}
			continue
		}
		r.say("(%s took %s)", step.name, time.Since(began).Round(time.Second))
	}
	return nil
}

// serve makes sure that LiveKit runs with these settings.
func (r *run) serve(set settings) error {
	if r.srv != nil {
		if r.srv.settings == set {
			return nil
		}
		r.srv.remove()
	}
	srv, err := r.startLiveKit(set)
	if err != nil {
		return err
	}
	cfg, err := livekit.ParseConfig(srv.wsURL, srv.apiURL, srv.key, srv.secret)
	if err != nil {
		return err
	}
	if r.api, err = livekit.New(cfg); err != nil {
		return err
	}
	how := fmt.Sprintf("signalling on 127.0.0.1 only; %d repetitions", r.reps)
	if set.relayed {
		how = "on Docker's bridge with no port published; media through this program's relay"
	}
	how += "; " + set.onOff()
	r.say("LiveKit %s is up, %s; join tokens live %s", lkit.ImageVersion(), how, tokenLifetime)
	return nil
}

func (r *run) buildProbe() (err error) {
	r.probeBin, err = r.buildExample("sdk_probe")
	if err == nil {
		r.say("built the probe (release profile)")
	}
	return err
}

func (r *run) buildRoomProbe() (err error) {
	r.roomBin, err = r.buildExample("room_probe")
	if err == nil {
		r.say("built the probe for several rooms (release profile)")
	}
	return err
}

// buildExample builds one of the Rust probes with the pinned toolchain and
// copies it into this run's directory, so that another build cannot replace it
// under a running measurement; it returns the copy's path. Cargo's metadata
// names the target directory even when CARGO_TARGET_DIR is unset or a Cargo
// configuration file sets it.
func (r *run) buildExample(name string) (string, error) {
	script := `. scripts/voice-env.sh && cd voice && cargo build --locked --release -p conch-voice --example ` + name + ` 1>&2 && cargo metadata --locked --no-deps --format-version 1`
	cmd := exec.CommandContext(stopCtx, "bash", "-c", script) // #nosec G204 -- a constant script; name is one of this program's own two
	cmd.Dir = r.repo
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if stopCtx.Err() != nil {
		return "", errInterrupted
	}
	if err != nil {
		return "", fmt.Errorf("building the probe: %w\n%s", err, tail(stderr.String(), 2000))
	}
	var metadata struct {
		TargetDirectory string `json:"target_directory"`
	}
	if err := json.Unmarshal(out, &metadata); err != nil || !filepath.IsAbs(metadata.TargetDirectory) {
		return "", errors.New("cargo metadata did not name an absolute target directory")
	}
	built := filepath.Join(metadata.TargetDirectory, "release", "examples", name)
	data, err := os.ReadFile(built) // #nosec G304 -- the binary cargo just built
	if err != nil {
		return "", fmt.Errorf("the probe was built but is not where cargo puts examples: %w", err)
	}
	bin := filepath.Join(r.tmp, name)
	if err := os.WriteFile(bin, data, 0o700); err != nil { // #nosec G306 G703 -- an executable only this user runs, in this run's own directory
		return "", err
	}
	return bin, nil
}

// teardown stops every probe, removes the container and this run's files.
func (r *run) teardown() {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintln(os.Stderr, "sdkprobe: clean-up panicked:", r.redact(fmt.Sprint(p)))
		}
	}()
	r.stopProbes()
	if r.srv != nil {
		r.srv.remove()
	}
	_ = os.RemoveAll(r.tmp)
}

// leftover lists containers still carrying this run's label: empty when clean.
func (r *run) leftover() string {
	if r.srv == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := docker(ctx, "ps", "-aq", "--filter", "label="+labelKey+"="+r.label)
	if err != nil {
		return "docker ps failed: " + out
	}
	return strings.Join(strings.Fields(out), " ")
}

// ------------------------------------------------------- output and secrets

// say prints one line, with anything secret in it replaced.
func (r *run) say(format string, args ...any) {
	fmt.Println(r.redact(fmt.Sprintf(format, args...)))
}

// secret registers a value that must never be printed.
func (r *run) secret(what, value string) {
	if value == "" {
		return
	}
	r.mu.Lock()
	r.secrets[value] = what
	r.mu.Unlock()
}

// redact replaces every registered secret in s.
func (r *run) redact(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for v, what := range r.secrets {
		s = strings.ReplaceAll(s, v, "["+what+" redacted]")
	}
	return s
}

// tokenShape is what a JWT or its claims look like. The tokens that LiveKit
// sends a connected client are known only to the probe that has them, so they
// can be found by their shape alone.
var tokenShape = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{16,}`)

// leak reports the first registered secret found in text, or anything that
// looks like a token, by what it is.
func (r *run) leak(text string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for v, what := range r.secrets {
		if strings.Contains(text, v) {
			return what, true
		}
	}
	if tokenShape.MatchString(text) {
		return "something that looks like a token", true
	}
	return "", false
}

// noteLeak records that a probe wrote a secret, once per kind and place.
func (r *run) noteLeak(what, where string) {
	entry := what + " in " + where
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.leaks {
		if l == entry {
			return
		}
	}
	r.leaks = append(r.leaks, entry)
}

// token mints a join token as conchd does and registers it, and the two parts
// of it that are its own, as secrets. The first part of a JWT is the same for
// every token signed this way and is not registered.
func (r *run) token(identity, room string) (string, error) {
	return r.tokenFor(identity, room, tokenLifetime)
}

// tokenFor is token with another lifetime.
func (r *run) tokenFor(identity, room string, lifetime time.Duration) (string, error) {
	tok, err := r.api.JoinToken(livekit.JoinParams{Identity: identity, Room: room, CanPublish: true, Lifetime: lifetime})
	if err != nil {
		return "", err
	}
	r.secret("a join token", tok)
	if parts := strings.Split(tok, "."); len(parts) == 3 {
		r.secret("a join token's claims", parts[1])
		r.secret("a join token's signature", parts[2])
	}
	return tok, nil
}

// newRoom makes up a room name, registers it as not to be printed, and
// creates the room unless create is false.
func (r *run) newRoom(create bool) (string, error) {
	name := "sdkprobe-" + randHex(10)
	r.secret("a room name", name)
	if !create {
		return name, nil
	}
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	if err := r.api.CreateRoom(ctx, name); err != nil {
		return "", fmt.Errorf("CreateRoom: %w", err)
	}
	return name, nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// pause waits for d, or returns errInterrupted when a signal arrives first.
func pause(d time.Duration) error {
	select {
	case <-stopCtx.Done():
		return errInterrupted
	case <-time.After(d):
		return nil
	}
}
