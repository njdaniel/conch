package main

import (
	"encoding/binary"
	"math"
	"net"
	"slices"
	"testing"
	"time"
)

// The same seed loses the same datagrams, about as many as asked for, and what
// is lost does not depend on when the loss began.
func TestLineLoss(t *testing.T) {
	const n = 20000
	now := time.Unix(1000, 0)
	lostOf := func(seed, index uint64, loss func(i int) float64) []int {
		l := newLine(seed, index)
		var lost []int
		for i := range n {
			if _, gone := l.next(now, loss(i), 0); gone {
				lost = append(lost, i)
			}
		}
		return lost
	}
	always := func(share float64) func(int) float64 { return func(int) float64 { return share } }

	first := lostOf(3400, 0, always(0.03))
	if share := float64(len(first)) / n; math.Abs(share-0.03) > 0.005 {
		t.Errorf("lost %.4f of the datagrams, want about 0.03", share)
	}
	if again := lostOf(3400, 0, always(0.03)); !slices.Equal(first, again) {
		t.Error("the same seed did not lose the same datagrams")
	}
	if other := lostOf(3400, 1, always(0.03)); slices.Equal(first, other) {
		t.Error("two flows lost the same datagrams")
	}
	if other := lostOf(1, 0, always(0.03)); slices.Equal(first, other) {
		t.Error("two seeds lost the same datagrams")
	}
	if none := lostOf(3400, 0, always(0)); len(none) != 0 {
		t.Errorf("lost %d datagrams without any loss", len(none))
	}
	late := lostOf(3400, 0, func(i int) float64 {
		if i < n/2 {
			return 0
		}
		return 0.03
	})
	if want := slices.DeleteFunc(slices.Clone(first), func(i int) bool { return i < n/2 }); !slices.Equal(late, want) {
		t.Error("switching the loss on later changed which datagrams are lost")
	}
}

// A delayed datagram comes that much later, and never before an earlier one.
func TestLineDelay(t *testing.T) {
	l := newLine(3400, 0)
	start := time.Unix(1000, 0)
	for _, step := range []struct{ at, delay, want time.Duration }{
		{0, 0, 0},
		{10 * time.Millisecond, 50 * time.Millisecond, 60 * time.Millisecond},
		{20 * time.Millisecond, 50 * time.Millisecond, 70 * time.Millisecond},
		// The delay is taken away: the next one waits for those before it.
		{30 * time.Millisecond, 0, 70 * time.Millisecond},
		{80 * time.Millisecond, 0, 80 * time.Millisecond},
	} {
		at, lost := l.next(start.Add(step.at), 0, step.delay)
		if lost || at.Sub(start) != step.want {
			t.Errorf("a datagram at %s, held up by %s, comes at %s (lost: %v), want %s", step.at, step.delay, at.Sub(start), lost, step.want)
		}
	}
}

func rtp(ssrc uint32) []byte {
	b := make([]byte, 40)
	b[0], b[1] = 0x80, 111
	binary.BigEndian.PutUint32(b[8:], ssrc)
	return b
}

func binding(username string) []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b, 1)
	binary.BigEndian.PutUint32(b[4:], 0x2112A442)
	attribute := func(kind uint16, value string) {
		b = binary.BigEndian.AppendUint16(b, kind)
		b = binary.BigEndian.AppendUint16(b, uint16(len(value))) // #nosec G115 -- a few letters
		b = append(b, value...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	attribute(0x0024, "prio")
	attribute(0x8022, "abcde") // an odd length is padded
	attribute(0x0006, username)
	return b
}

func TestDatagrams(t *testing.T) {
	rtcp := rtp(7)
	rtcp[1] = 200
	answer := binding("theirs:mine")
	answer[0] = 1 // a binding success response
	short := binding("theirs:mine")
	for _, tc := range []struct {
		what   string
		data   []byte
		stream uint32
		isRTP  bool
		name   string
	}{
		{"RTP", rtp(0xdeadbeef), 0xdeadbeef, true, ""},
		{"RTP with the marker bit", func() []byte { b := rtp(9); b[1] |= 0x80; return b }(), 9, true, ""},
		{"RTCP", rtcp, 0, false, ""},
		{"DTLS", append([]byte{22, 254, 253}, make([]byte, 20)...), 0, false, ""},
		{"a binding request", binding("theirs:mine"), 0, false, "mine"},
		{"its answer", answer, 0, false, ""},
		{"a request that ends too early", short[:len(short)-6], 0, false, ""},
		{"half a header", rtp(7)[:11], 0, false, ""},
		{"nothing", nil, 0, false, ""},
	} {
		if stream, ok := rtpStream(tc.data); ok != tc.isRTP || stream != tc.stream {
			t.Errorf("%s: stream %x, %v", tc.what, stream, ok)
		}
		if name := iceName(tc.data); name != tc.name {
			t.Errorf("%s: name %q, want %q", tc.what, name, tc.name)
		}
	}
}

// A client and a stand-in for LiveKit, with the relay between them: datagrams
// go both ways, RTP to the client is counted under the client's name, and so
// is what the client is no longer there to read.
func TestRelay(t *testing.T) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	r, err := newRelay(3400)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.start(server.LocalAddr().(*net.UDPAddr).AddrPort())
	client, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.port()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	buf := make([]byte, 1500)
	if _, err := client.Write(binding("server:client-1")); err != nil {
		t.Fatal(err)
	}
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, from, err := server.ReadFromUDPAddrPort(buf)
	if err != nil || iceName(buf[:n]) != "client-1" {
		t.Fatalf("LiveKit got %d bytes, %v", n, err)
	}

	count := func(want, wantLost int) []packet {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			packets, lost, seen := r.sent([]string{"client-1"})
			if len(packets) == want && lost == wantLost {
				return packets
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d packets and %d lost (seen: %v), want %d and %d", len(packets), lost, seen, want, wantLost)
			}
			time.Sleep(time.Millisecond)
		}
	}
	send := func(data []byte) {
		t.Helper()
		if _, err := server.WriteToUDPAddrPort(data, from); err != nil {
			t.Fatal(err)
		}
	}
	send(rtp(5))
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := client.Read(buf); err != nil || !slices.Equal(buf[:n], rtp(5)) {
		t.Fatalf("the client got %d bytes, %v", n, err)
	}
	count(1, 0)

	r.lose(1)
	send(rtp(5))
	count(1, 1)
	r.lose(0)

	r.delay([]string{"client-1"}, 80*time.Millisecond)
	began := time.Now()
	send(rtp(6))
	if packets := count(2, 1); packets[1].ssrc != 6 || packets[1].size != len(rtp(6)) || packets[1].at.Sub(began) < 80*time.Millisecond {
		t.Errorf("held up by 80 ms: stream %d after %s", packets[1].ssrc, packets[1].at.Sub(began))
	}

	_ = client.Close()
	send(rtp(6))
	count(3, 1)
	if _, _, seen := r.sent([]string{"somebody else"}); seen {
		t.Error("a connection that never was has been seen")
	}
	if n := r.unnamed(); n != 0 {
		t.Errorf("%d packets to nobody", n)
	}
	if err := r.err(); err != nil {
		t.Error(err)
	}
}

// Every packet is on somebody's account: those to an address that never said a
// name, those to a name that no client gives as its own, and those to an old
// client whose port a new one has taken.
func TestRelayAccounts(t *testing.T) {
	r, err := newRelay(3400)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	r.start(server.LocalAddr().(*net.UDPAddr).AddrPort())

	// client sends one datagram through the relay, and answer is what LiveKit
	// then sends to it, n RTP packets.
	client := func() *net.UDPConn {
		conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.port()})
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	total := 0
	answer := func(from *net.UDPConn, says []byte, n int) {
		t.Helper()
		if _, err := from.Write(says); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1500)
		_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, at, err := server.ReadFromUDPAddrPort(buf)
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			if _, err := server.WriteToUDPAddrPort(rtp(5), at); err != nil {
				t.Fatal(err)
			}
		}
		total += n
		for deadline := time.Now().Add(5 * time.Second); r.total() != total; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d packets in all, want %d", r.total(), total)
			}
		}
	}
	check := func(what, name string, want, unnamed int) {
		t.Helper()
		if packets, _, seen := r.sent([]string{name}); len(packets) != want || !seen {
			t.Errorf("%s: %d packets to %s (seen: %v), want %d", what, len(packets), name, seen, want)
		}
		if got := r.unnamed(); got != unnamed {
			t.Errorf("%s: %d packets to nobody, want %d", what, got, unnamed)
		}
	}
	known, other, silent := client(), client(), client()
	defer func() { _, _, _ = known.Close(), other.Close(), silent.Close() }()

	answer(known, binding("server:known"), 3)
	answer(silent, rtp(1), 4)
	check("without a name", "known", 3, 4)
	if n := r.unclaimed(map[string]bool{"known": true}); n != 4 {
		t.Errorf("%d packets that the known client does not account for, want the 4 without a name", n)
	}
	answer(silent, binding("server:late"), 0)
	check("the name came later", "late", 4, 0)
	if own := r.spoke([]string{"late"}); len(own) != 1 || time.Since(own[0]) > time.Minute {
		t.Errorf("the client itself sent one RTP packet, and the relay has %v", own)
	}
	if own := r.spoke([]string{"known"}); len(own) != 0 {
		t.Errorf("a client that sent none is said to have sent %v", own)
	}

	answer(other, binding("server:nobody says this"), 100)
	packets, dropped, _ := r.sent([]string{"known", "late"})
	if left := r.total() - len(packets) - dropped; left != 100 || r.unnamed() != 0 {
		t.Errorf("%d packets that no known client accounts for (%d without a name), want 100", left, r.unnamed())
	}

	for want, names := range map[int]map[string]bool{
		107: nil, 104: {"known": true}, 100: {"known": true, "late": true}, 0: {"known": true, "late": true, "nobody says this": true},
	} {
		if n := r.unclaimed(names); n != want {
			t.Errorf("%d packets that %v do not account for, want %d", n, names, want)
		}
	}

	answer(known, binding("server:new"), 2)
	check("a new client on the port", "new", 2, 0)
	check("the one that had it before", "known", 3, 0)

	// What the relay itself lost is on the account too.
	r.lose(1)
	answer(known, binding("server:new"), 6)
	if packets, dropped, _ := r.sent([]string{"new"}); len(packets) != 2 || dropped != 6 {
		t.Errorf("%d packets and %d lost, want 2 and 6", len(packets), dropped)
	}
}
