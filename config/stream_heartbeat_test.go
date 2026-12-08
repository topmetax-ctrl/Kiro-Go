package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStreamHeartbeatInterval(t *testing.T) {
	if err := Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if got := GetStreamHeartbeatInterval(); got != 15*time.Second {
		t.Fatalf("unset: got %v, want the 15 s default", got)
	}
	for _, c := range []struct {
		set  int
		want time.Duration
	}{
		{0, 0},
		{-1, 0},
		{3, 5 * time.Second},
		{20, 20 * time.Second},
		{200, 100 * time.Second},
	} {
		if err := UpdateStreamHeartbeatSeconds(c.set); err != nil {
			t.Fatalf("Update(%d): %v", c.set, err)
		}
		if got := GetStreamHeartbeatInterval(); got != c.want {
			t.Errorf("set %d: got %v, want %v", c.set, got, c.want)
		}
		if got := GetStreamHeartbeatSeconds(); got != c.set {
			t.Errorf("set %d: operator view %d", c.set, got)
		}
	}
	// An explicit 0 (off) must survive a reload from disk.
	if err := UpdateStreamHeartbeatSeconds(0); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := GetStreamHeartbeatInterval(); got != 0 {
		t.Fatalf("explicit 0 lost on reload: got %v", got)
	}
}
