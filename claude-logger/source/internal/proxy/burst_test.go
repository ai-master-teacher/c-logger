package proxy

import (
	"strings"
	"testing"
	"time"
)

func reqInfo(method, path string) requestInfo {
	return requestInfo{method: method, path: path}
}

func TestBurstGuard_AllowsUpToThreshold(t *testing.T) {
	g := newBurstGuard()
	for i := 0; i < burstThreshold; i++ {
		if g.shouldSuppress(reqInfo("POST", "/v1/messages"), 500) {
			t.Fatalf("occurrence %d suppressed, want allowed (threshold is %d)", i+1, burstThreshold)
		}
	}
}

func TestBurstGuard_SuppressesBeyondThreshold(t *testing.T) {
	g := newBurstGuard()
	for i := 0; i < burstThreshold; i++ {
		g.shouldSuppress(reqInfo("POST", "/v1/messages"), 500)
	}
	if !g.shouldSuppress(reqInfo("POST", "/v1/messages"), 500) {
		t.Errorf("occurrence %d not suppressed, want suppressed", burstThreshold+1)
	}
}

func TestBurstGuard_TracksKeysIndependently(t *testing.T) {
	g := newBurstGuard()
	for i := 0; i < burstThreshold; i++ {
		g.shouldSuppress(reqInfo("POST", "/v1/messages"), 500)
	}
	if g.shouldSuppress(reqInfo("POST", "/v1/messages"), 429) {
		t.Errorf("different status code was suppressed by another key's burst")
	}
	if g.shouldSuppress(reqInfo("GET", "/v1/messages"), 500) {
		t.Errorf("different method was suppressed by another key's burst")
	}
	if g.shouldSuppress(reqInfo("POST", "/v1/other"), 500) {
		t.Errorf("different path was suppressed by another key's burst")
	}
}

func TestBurstGuard_EmitsSummaryEveryNSuppressedRepeats(t *testing.T) {
	g := newBurstGuard()
	stderr := captureStderr(t, func() {
		for i := 0; i < burstThreshold+burstSummaryEvery; i++ {
			g.shouldSuppress(reqInfo("POST", "/v1/messages"), 500)
		}
	})

	warnCount := strings.Count(stderr, "burst detected")
	if warnCount != 1 {
		t.Errorf("got %d burst-detected warnings, want exactly 1:\n%s", warnCount, stderr)
	}
	summaryCount := strings.Count(stderr, "captures suppressed so far")
	if summaryCount != 1 {
		t.Errorf("got %d summary lines after exactly %d suppressed repeats, want exactly 1:\n%s", summaryCount, burstSummaryEvery, stderr)
	}
}

// TestBurstGuard_ResetsAfterInactivityGap checks that a burst which quiets
// down for longer than burstWindow is treated as over: the key's count
// starts fresh, and a later burst on the same key re-triggers the one-time
// warning rather than staying silent forever.
func TestBurstGuard_ResetsAfterInactivityGap(t *testing.T) {
	g := newBurstGuard()
	req := reqInfo("POST", "/v1/messages")

	for i := 0; i < burstThreshold+1; i++ {
		g.shouldSuppress(req, 500)
	}

	time.Sleep(burstWindow + 100*time.Millisecond)

	if g.shouldSuppress(req, 500) {
		t.Errorf("first occurrence after the inactivity gap was suppressed, want the burst to have reset")
	}

	stderr := captureStderr(t, func() {
		for i := 0; i < burstThreshold; i++ {
			g.shouldSuppress(req, 500)
		}
		if !g.shouldSuppress(req, 500) {
			t.Errorf("new burst after reset did not suppress past the threshold")
		}
	})

	if warnCount := strings.Count(stderr, "burst detected"); warnCount != 1 {
		t.Errorf("got %d burst-detected warnings for the new burst after reset, want exactly 1:\n%s", warnCount, stderr)
	}
}
