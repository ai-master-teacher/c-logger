package proxy

import (
	"fmt"
	"os"
	"sync"
	"time"
)

const (
	// burstThreshold is how many repeats of the same method+path+status are
	// tolerated within burstWindow before further repeats stop getting
	// captured.
	burstThreshold = 20
	// burstWindow is both the repeat-rate threshold and the inactivity gap
	// that ends a burst: repeats arriving faster than this keep a burst
	// alive, and a gap longer than this resets it.
	burstWindow = 2 * time.Second
	// burstSummaryEvery is how often a summary line is logged while a burst
	// continues to be suppressed.
	burstSummaryEvery = 500
)

// burstGuard detects a runaway retry loop — the same method+path+status
// repeating rapidly — and reports when captures for it should be suppressed,
// so a stuck loop can't fill the logs directory. Every request is still
// forwarded regardless; this only decides whether a capture gets written.
type burstGuard struct {
	mu     sync.Mutex
	bursts map[string]*burstState
}

// burstState tracks one method+path+status key's ongoing burst. count keeps
// growing as long as repeats arrive within burstWindow of each other; a
// longer gap means the burst is over and the key starts fresh.
type burstState struct {
	lastSeen        time.Time
	count           int
	suppressed      bool
	suppressedCount int
}

func newBurstGuard() *burstGuard {
	return &burstGuard{bursts: make(map[string]*burstState)}
}

// shouldSuppress reports whether the capture for this occurrence of
// req.method+req.path+statusCode should be skipped because it's a repeat
// within an ongoing burst. As a side effect, it emits the one-time warning on
// first detection of a burst and a summary line every burstSummaryEvery
// suppressed repeats.
func (g *burstGuard) shouldSuppress(req requestInfo, statusCode int) bool {
	method, path := req.method, req.path
	key := fmt.Sprintf("%s %s %d", method, path, statusCode)
	now := time.Now()

	g.mu.Lock()
	defer g.mu.Unlock()

	st, ok := g.bursts[key]
	if !ok || now.Sub(st.lastSeen) > burstWindow {
		st = &burstState{}
		g.bursts[key] = st
	}
	st.lastSeen = now
	st.count++

	if st.count <= burstThreshold {
		return false
	}

	st.suppressedCount++
	if !st.suppressed {
		st.suppressed = true
		fmt.Fprintf(os.Stderr, "request-logger-go: burst detected for %s %s (status %d): suppressing capture writes for repeats until the burst quiets down\n", method, path, statusCode)
	}
	if st.suppressedCount%burstSummaryEvery == 0 {
		fmt.Fprintf(os.Stderr, "request-logger-go: burst for %s %s (status %d): %d captures suppressed so far\n", method, path, statusCode, st.suppressedCount)
	}
	return true
}
