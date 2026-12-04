package main

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ownedTCPListeners reads the bind addresses at port held by this process.
// Linux's /proc/<pid>/net lists the whole network namespace, so a row only
// belongs to the process if its inode is also in /proc/<pid>/fd.
func ownedTCPListeners(procDir string, port uint16) ([]netip.Addr, error) {
	fds := filepath.Join(procDir, "fd")
	entries, err := os.ReadDir(fds)
	if err != nil {
		return nil, err
	}
	sockets := make(map[string]bool)
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(fds, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // a transient connection can close while walking the fd table
		}
		if err != nil {
			return nil, err
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok {
			sockets[strings.TrimSuffix(inode, "]")] = true
		}
	}

	var addrs []netip.Addr
	wantPort := fmt.Sprintf("%04X", port)
	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(filepath.Join(procDir, "net", table)) // #nosec G304 -- /proc/<pid>/net or a test fixture
		if table == "tcp6" && errors.Is(err, os.ErrNotExist) {
			continue // IPv6 may be disabled in the kernel
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" || !sockets[fields[9]] { // 0A is TCP_LISTEN
				continue
			}
			addr, localPort, _ := strings.Cut(fields[1], ":")
			if localPort != wantPort {
				continue
			}
			raw, err := hex.DecodeString(addr)
			if err != nil || (len(raw) != 4 && len(raw) != 16) {
				return nil, fmt.Errorf("invalid local address in %s: %q", table, fields[1])
			}
			// The kernel prints each 32-bit address word in native byte order.
			for i := 0; i < len(raw); i += 4 {
				word := raw[i : i+4]
				binary.NativeEndian.PutUint32(word, binary.BigEndian.Uint32(word))
			}
			ip, _ := netip.AddrFromSlice(raw)
			addrs = append(addrs, ip.Unmap())
		}
	}
	return addrs, nil
}

func TestOwnedTCPListeners(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "fd"), 0o700))
	must(t, os.Mkdir(filepath.Join(dir, "net"), 0o700))
	for _, inode := range []string{"100", "300", "400", "500"} {
		must(t, os.Symlink("socket:["+inode+"]", filepath.Join(dir, "fd", inode)))
	}
	row := func(ip [4]byte, port, state, inode string) string {
		return fmt.Sprintf("0: %08X:%s 00000000:0000 %s 0:0 0:0 0 1000 0 %s\n",
			binary.NativeEndian.Uint32(ip[:]), port, state, inode)
	}
	lan, loopback := [4]byte{192, 0, 2, 1}, [4]byte{127, 0, 0, 1}
	tcp := row(lan, "B5EF", "0A", "100") + row(loopback, "B5EF", "0A", "200") +
		row(loopback, "B5EF", "01", "300") + row(loopback, "B5EE", "0A", "400")
	must(t, os.WriteFile(filepath.Join(dir, "net", "tcp"), []byte(tcp), 0o600))
	want := []netip.Addr{netip.AddrFrom4(lan)}
	got, err := ownedTCPListeners(dir, 46575)
	must(t, err)
	if !slices.Equal(got, want) {
		t.Fatalf("owned listeners = %v, want %v", got, want)
	}

	// A second listener owned by this PID, on IPv6 loopback, must be visible
	// to the bind assertion. /proc prints each 32-bit word of the address in
	// host order, so ::1 is ...01000000 on little-endian Linux: a decoder that
	// skips the swap reads another address.
	tcp6 := "0: 00000000000000000000000001000000:B5EF 00000000000000000000000000000000:0000 0A 0:0 0:0 0 1000 0 500\n"
	must(t, os.WriteFile(filepath.Join(dir, "net", "tcp6"), []byte(tcp6), 0o600))
	want = append(want, netip.IPv6Loopback())
	got, err = ownedTCPListeners(dir, 46575)
	must(t, err)
	if !slices.Equal(got, want) {
		t.Errorf("owned listeners = %v, want %v", got, want)
	}
}
