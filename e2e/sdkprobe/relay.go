package main

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// relay carries every datagram between the clients and a LiveKit in a
// container, and is meant to be the only way between them. server.go says how,
// and why some media goes around it since LiveKit 1.14 (issue #3503). It can
// lose and delay what goes to the clients, and it writes down every RTP packet
// that LiveKit sends to them, whether or not the client is still there to read
// it, and when each client sent one itself. How many packets went to which
// connection does not depend on what a client says. What a packet is does: the
// relay sees the number of its stream (SSRC), and only the client says which
// track that is. The audio is encrypted.
type relay struct {
	conn *net.UDPConn // where the clients send to
	seed uint64

	mu     sync.Mutex
	server netip.AddrPort
	flows  map[netip.AddrPort]*flow // by the client's address
	// accounts is what went to the clients, never thrown away: at least one for
	// each flow, and one for each name that a flow had.
	accounts []*account
	loss     float64                  // towards the clients
	delays   map[string]time.Duration // towards one connection, by its ICE name
	closed   bool
	failed   error // the first error that is not the end of the relay
}

// flow is what goes between one address of a client and LiveKit. A client
// tries many of its addresses for each connection, and settles for one.
type flow struct {
	up   *net.UDPConn
	line line
	*account
}

// account is what went to one connection over one address.
type account struct {
	name    string // the client's ICE user name on this connection, "" until it said it
	packets []packet
	dropped int         // RTP packets that the relay lost on purpose
	own     []time.Time // when the client sent an RTP packet
}

// packet is one RTP packet that went to a client.
type packet struct {
	at   time.Time
	ssrc uint32
	size int // of the datagram, in bytes: the sound is encrypted, its length is not hidden
}

// line decides what becomes of each datagram on its way. The same seed gives
// the same decisions.
type line struct {
	rng  *rand.Rand
	last time.Time // when the one before is delivered: nothing overtakes
}

func newLine(seed, index uint64) line {
	return line{rng: rand.New(rand.NewPCG(seed, index))} // #nosec G404 -- repeatable on purpose
}

// next is when a datagram that comes now is delivered, or that it is lost.
func (l *line) next(now time.Time, loss float64, delay time.Duration) (at time.Time, lost bool) {
	// One number for each datagram, also when nothing can be lost, so that what
	// is lost does not depend on when the loss was switched on.
	if l.rng.Float64() < loss {
		return time.Time{}, true
	}
	at = now.Add(delay)
	if at.Before(l.last) {
		at = l.last
	}
	l.last = at
	return at, false
}

const datagram = 1 << 16

func newRelay(seed uint64) (*relay, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	// A burst of packets must not be lost here: that would be loss nobody asked for.
	_ = conn.SetReadBuffer(1 << 20)
	return &relay{conn: conn, seed: seed, flows: map[netip.AddrPort]*flow{}, delays: map[string]time.Duration{}}, nil
}

func (r *relay) port() int { return r.conn.LocalAddr().(*net.UDPAddr).Port }

// start begins to carry datagrams to LiveKit at this address.
func (r *relay) start(server netip.AddrPort) {
	r.mu.Lock()
	r.server = server
	r.mu.Unlock()
	go r.fromClients()
}

func (r *relay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	_ = r.conn.Close()
	for _, f := range r.flows {
		_ = f.up.Close()
	}
}

// lose sets the share of the datagrams towards the clients that are lost.
func (r *relay) lose(share float64) {
	r.mu.Lock()
	r.loss = share
	r.mu.Unlock()
}

// delay holds up what goes to the connection with one of these ICE names.
func (r *relay) delay(names []string, by time.Duration) {
	r.mu.Lock()
	for _, name := range names {
		r.delays[name] = by
	}
	r.mu.Unlock()
}

// sent is the RTP packets that LiveKit sent to the connection with one of
// these ICE names, in order, how many more the relay lost on purpose, and
// whether the relay has seen the connection at all.
func (r *relay) sent(names []string) (packets []packet, dropped int, seen bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.accounts {
		if a.name != "" && slices.Contains(names, a.name) {
			seen = true
			packets = append(packets, a.packets...)
			dropped += a.dropped
		}
	}
	slices.SortStableFunc(packets, func(a, b packet) int { return a.at.Compare(b.at) })
	return packets, dropped, seen
}

// spoke is when the connection with one of these ICE names sent an RTP packet
// to LiveKit, in order.
func (r *relay) spoke(names []string) []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	var own []time.Time
	for _, a := range r.accounts {
		if a.name != "" && slices.Contains(names, a.name) {
			own = append(own, a.own...)
		}
	}
	slices.SortFunc(own, time.Time.Compare)
	return own
}

// unnamed is how many RTP packets went to an address that never said a name:
// they are on no connection's account.
func (r *relay) unnamed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, a := range r.accounts {
		if a.name == "" {
			n += len(a.packets) + a.dropped
		}
	}
	return n
}

// total is every RTP packet that LiveKit sent to anybody, with those that the
// relay lost. What it is more than the connections that the clients told of is
// packets that nobody accounts for.
func (r *relay) total() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, a := range r.accounts {
		n += len(a.packets) + a.dropped
	}
	return n
}

// unclaimed is how many RTP packets, with those that the relay lost, went to
// connections that have none of these ICE names.
func (r *relay) unclaimed(names map[string]bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, a := range r.accounts {
		if a.name == "" || !names[a.name] {
			n += len(a.packets) + a.dropped
		}
	}
	return n
}

// err is why the relay could not carry everything, if so.
func (r *relay) err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *relay) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.failed == nil {
		r.failed = err
	}
}

func (r *relay) fromClients() {
	buf := make([]byte, datagram)
	for {
		n, client, err := r.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				r.fail(err)
			}
			return
		}
		f, err := r.flow(client)
		if err != nil {
			r.fail(err)
			continue
		}
		if name := iceName(buf[:n]); name != "" {
			r.mu.Lock()
			r.named(f, name)
			r.mu.Unlock()
		} else if _, isRTP := rtpStream(buf[:n]); isRTP {
			r.mu.Lock()
			f.own = append(f.own, time.Now())
			r.mu.Unlock()
		}
		// LiveKit may be going away: what does not reach it is its loss.
		_, _ = f.up.Write(buf[:n])
	}
}

// named puts what goes to a flow from now on to the account of this name. A
// flow with another name is a new client on the port of an old one: what the
// old one was sent stays the old one's.
func (r *relay) named(f *flow, name string) {
	switch f.name {
	case name:
	case "":
		f.name = name
	default:
		f.account = &account{name: name}
		r.accounts = append(r.accounts, f.account)
	}
}

// flow is the one of a client's address, made when the address is new.
func (r *relay) flow(client netip.AddrPort) (*flow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.flows[client]; ok {
		return f, nil
	}
	if r.closed {
		return nil, net.ErrClosed
	}
	up, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(r.server))
	if err != nil {
		return nil, err
	}
	_ = up.SetReadBuffer(1 << 20)
	f := &flow{up: up, line: newLine(r.seed, uint64(len(r.flows))), account: &account{}}
	r.flows[client] = f
	r.accounts = append(r.accounts, f.account)
	go r.toClient(f, client)
	return f, nil
}

func (r *relay) toClient(f *flow, client netip.AddrPort) {
	type held struct {
		data []byte
		at   time.Time
	}
	// Delivered by one goroutine, so that nothing overtakes.
	queue := make(chan held, 4096)
	defer close(queue)
	go func() {
		for h := range queue {
			time.Sleep(time.Until(h.at))
			r.deliver(f, client, h.data)
		}
	}()
	buf := make([]byte, datagram)
	for {
		n, err := f.up.Read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// "Connection refused" while LiveKit's port is shut. It may open again.
			time.Sleep(10 * time.Millisecond)
			continue
		}
		r.mu.Lock()
		by := r.delays[f.name]
		at, lost := f.line.next(time.Now(), r.loss, by)
		if _, isRTP := rtpStream(buf[:n]); lost && isRTP {
			f.dropped++
		}
		r.mu.Unlock()
		if lost {
			continue
		}
		queue <- held{data: slices.Clone(buf[:n]), at: at}
	}
}

func (r *relay) deliver(f *flow, client netip.AddrPort, data []byte) {
	if ssrc, ok := rtpStream(data); ok {
		r.mu.Lock()
		f.packets = append(f.packets, packet{at: time.Now(), ssrc: ssrc, size: len(data)})
		r.mu.Unlock()
	}
	// A client that has closed its socket is no error: that it is still sent to
	// is what is counted here.
	_, _ = r.conn.WriteToUDPAddrPort(data, client)
}

// rtpStream is the stream number (SSRC) of an RTP packet, and whether the
// datagram is one: not RTCP, which shares the port (RFC 5761, section 4), nor
// STUN or DTLS (RFC 7983).
func rtpStream(data []byte) (uint32, bool) {
	if len(data) < 12 || data[0]>>6 != 2 || (data[1] >= 192 && data[1] <= 223) {
		return 0, false
	}
	return binary.BigEndian.Uint32(data[8:]), true
}

// iceName is the sender's own ICE user name in a STUN binding request: the
// part of USERNAME after the colon (RFC 8445, section 7.2.2). "" for anything
// else.
func iceName(data []byte) string {
	const bindingRequest, magic, username = 0x0001, 0x2112A442, 0x0006
	if len(data) < 20 || binary.BigEndian.Uint16(data) != bindingRequest || binary.BigEndian.Uint32(data[4:]) != magic {
		return ""
	}
	for rest := data[20:]; len(rest) >= 4; {
		kind, size := binary.BigEndian.Uint16(rest), int(binary.BigEndian.Uint16(rest[2:]))
		if len(rest) < 4+size {
			return ""
		}
		if kind == username {
			_, own, _ := strings.Cut(string(rest[4:4+size]), ":")
			return own
		}
		rest = rest[min(len(rest), 4+(size+3)/4*4):]
	}
	return ""
}
