// Package relaystats counts what the sandbox read relay refuses, so a
// self-report about a failing sandbox can carry the relay's own view
// (407/403/503 counts and the last reason) instead of only the Job's output.
// It is a leaf package: the relay records, the agent manager reads.
package relaystats

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// logGap is the minimum time between two WARN lines for one status, so a
	// retrying Job cannot flood the log but a sustained fault still logs often
	// enough to cross the slog feed's repeat threshold.
	logGap = 10 * time.Second
	// maxReasonLen bounds the stored reason text.
	maxReasonLen = 120
	// maxMintFailureLen bounds the stored credential-mint failure text. Mint
	// errors wrap a GitHub API answer whose interesting part (the status and
	// body) sits at the end, so the bound is larger than maxReasonLen.
	maxMintFailureLen = 240
)

type bucket struct {
	count      int64
	suppressed int64
	lastLog    time.Time
	lastReason string
}

var (
	mu      sync.Mutex
	buckets = map[int]*bucket{}
	// mintFailure is the last credential-mint failure the relay recorded;
	// empty once a mint succeeds again. Guarded by mu.
	mintFailure string
	now         = time.Now
)

// Record counts one refusal. It reports whether the caller should log it now
// and how many refusals of the same status were suppressed since the last log.
func Record(status int, reason string) (logNow bool, suppressed int64) {
	mu.Lock()
	defer mu.Unlock()
	b := buckets[status]
	if b == nil {
		b = &bucket{}
		buckets[status] = b
	}
	b.count++
	if len(reason) > maxReasonLen {
		reason = reason[:maxReasonLen]
	}
	b.lastReason = reason
	t := now()
	if !b.lastLog.IsZero() && t.Sub(b.lastLog) < logGap {
		b.suppressed++
		return false, 0
	}
	b.lastLog = t
	suppressed, b.suppressed = b.suppressed, 0
	return true, suppressed
}

// Counts returns the refusals recorded since boot for the three statuses the
// relay answers with: 407 (bad or missing per-kick key), 403 (policy
// refusal) and 503 (credential or upstream unavailable).
func Counts() (n407, n403, n503 int64) {
	mu.Lock()
	defer mu.Unlock()
	return count(http.StatusProxyAuthRequired), count(http.StatusForbidden), count(http.StatusServiceUnavailable)
}

func count(status int) int64 {
	if b := buckets[status]; b != nil {
		return b.count
	}
	return 0
}

// RecordMintFailure stores why the relay's read-credential mint failed, so
// the next 503 refusal WARN — the log line the sandbox_relay_refused
// self-report keys on — can carry the cause instead of only "unavailable"
// (hivecommons/hive#25778: the report named neither cause nor remedy because
// the mint error was logged at Info, below the slog feed's WARN floor).
func RecordMintFailure(reason string) {
	mu.Lock()
	defer mu.Unlock()
	if len(reason) > maxMintFailureLen {
		reason = reason[:maxMintFailureLen]
	}
	mintFailure = reason
}

// ClearMintFailure drops the recorded mint failure after a successful mint,
// so a later refusal does not carry a stale cause.
func ClearMintFailure() {
	mu.Lock()
	defer mu.Unlock()
	mintFailure = ""
}

// LastMintFailure returns the recorded credential-mint failure reason, or ""
// when the last mint succeeded (or none was attempted).
func LastMintFailure() string {
	mu.Lock()
	defer mu.Unlock()
	return mintFailure
}

// Summary renders the counts and the last reason per status on one line for a
// report's diagnostics. It is empty when the relay has refused nothing.
func Summary() string {
	mu.Lock()
	defer mu.Unlock()
	var parts []string
	for _, status := range []int{http.StatusProxyAuthRequired, http.StatusForbidden, http.StatusServiceUnavailable} {
		if b := buckets[status]; b != nil {
			parts = append(parts, fmt.Sprintf("%d=%d (last: %s)", status, b.count, b.lastReason))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if mintFailure != "" {
		parts = append(parts, "credential mint: "+mintFailure)
	}
	return "sandbox read relay refusals since boot: " + strings.Join(parts, "; ")
}

// Reset clears all counters; tests only.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	buckets = map[int]*bucket{}
	mintFailure = ""
}
