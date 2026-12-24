package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

func pragmaInt(t *testing.T, s *Store, name string) int {
	t.Helper()
	var v int
	if err := s.db.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestOpenOptionsReadBack(t *testing.T) {
	tests := []struct {
		name         string
		opts         OpenOptions
		wantConns    int
		wantCache    int
		wantCheckpnt int
	}{
		{"zero is today's behaviour", OpenOptions{}, 0, -2000, 1000},
		{"set", OpenOptions{MaxOpenConns: 4, CacheSizeKiB: 512, WALAutocheckpointPages: 250}, 4, -512, 250},
		{"cell defaults", DefaultCellOpenOptions, 32, -8192, 1000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := OpenWithOptions(context.Background(), filepath.Join(t.TempDir(), "c.db"), tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if got := s.db.Stats().MaxOpenConnections; got != tc.wantConns {
				t.Errorf("MaxOpenConnections = %d, want %d", got, tc.wantConns)
			}
			if got := pragmaInt(t, s, "cache_size"); got != tc.wantCache {
				t.Errorf("cache_size = %d, want %d", got, tc.wantCache)
			}
			if got := pragmaInt(t, s, "wal_autocheckpoint"); got != tc.wantCheckpnt {
				t.Errorf("wal_autocheckpoint = %d, want %d", got, tc.wantCheckpnt)
			}
			if got := pragmaInt(t, s, "secure_delete"); got != 1 {
				t.Errorf("secure_delete = %d, want 1", got)
			}
		})
	}
}

func TestOpenOptionsRejectsNegative(t *testing.T) {
	for _, o := range []OpenOptions{{MaxOpenConns: -1}, {CacheSizeKiB: -1}, {WALAutocheckpointPages: -1}} {
		if _, err := OpenWithOptions(context.Background(), filepath.Join(t.TempDir(), "c.db"), o); err == nil {
			t.Errorf("%+v: want error", o)
		}
	}
}

func TestOpenOptionsPoolCapUnderConcurrency(t *testing.T) {
	const cap = 3
	s, err := OpenWithOptions(context.Background(), filepath.Join(t.TempDir(), "c.db"), OpenOptions{MaxOpenConns: cap})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var wg sync.WaitGroup
	var mu sync.Mutex
	peak := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var n int
			if err := s.db.QueryRowContext(context.Background(), "SELECT count(*) FROM sqlite_master").Scan(&n); err != nil {
				t.Error(err)
			}
			mu.Lock()
			if o := s.db.Stats().OpenConnections; o > peak {
				peak = o
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if peak > cap {
		t.Errorf("peak open connections %d exceeds cap %d", peak, cap)
	}
}
