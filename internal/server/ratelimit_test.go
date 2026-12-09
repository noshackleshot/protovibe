package server

import (
	"testing"
	"time"
)

func TestClientIPUsesLastForwardedForEntry(t *testing.T) {
	cases := []struct {
		remoteAddr, xff, want string
	}{
		{"10.0.0.1:1234", "1.2.3.4, 5.6.7.8, 9.10.11.12", "9.10.11.12"},
		{"10.0.0.1:1234", "1.2.3.4", "1.2.3.4"},
		{"10.0.0.1:1234", "", "10.0.0.1"},
	}
	for _, c := range cases {
		if got := clientIP(c.remoteAddr, c.xff); got != c.want {
			t.Errorf("clientIP(%q, %q) = %q, want %q", c.remoteAddr, c.xff, got, c.want)
		}
	}
}

func TestRateLimiterSweepRemovesStaleKeys(t *testing.T) {
	l := newRateLimiter(2, 30*time.Millisecond)
	if !l.Allow("a") {
		t.Fatal("first hit should be allowed")
	}

	l.mu.Lock()
	_, exists := l.hits["a"]
	l.mu.Unlock()
	if !exists {
		t.Fatal("expected key to exist right after Allow")
	}

	time.Sleep(40 * time.Millisecond)
	l.sweep()

	l.mu.Lock()
	_, exists = l.hits["a"]
	l.mu.Unlock()
	if exists {
		t.Fatal("expected stale key to be swept from the map")
	}
}
