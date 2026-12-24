package github

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ReachabilityStateUnreachable is the status state while GitHub cannot be reached.
const ReachabilityStateUnreachable = "github_unreachable"

// A hive whose egress to GitHub (or GitHub Enterprise) is blocked fails every
// governor tick at the App-token step and never completes its first scan; the
// pod stays healthy, so nothing but the logs says why. ReachabilityTracker
// turns N consecutive reachability failures into one operator-visible state
// that clears on the next success.

// ReachabilityClass names why GitHub could not be reached.
type ReachabilityClass string

const (
	ReachClassDNS               ReachabilityClass = "dns"
	ReachClassConnectionRefused ReachabilityClass = "connection_refused"
	ReachClassNoRoute           ReachabilityClass = "no_route"
	ReachClassTimeout           ReachabilityClass = "timeout"
	ReachClassTLS               ReachabilityClass = "tls"
	ReachClassAuth              ReachabilityClass = "auth"
	ReachClassOther             ReachabilityClass = "other"
)

const (
	// DefaultReachabilityThreshold is the number of consecutive failed governor ticks
	// before the hive reports GitHub as unreachable.
	DefaultReachabilityThreshold = 3
	// MaxReachabilityErrorLen bounds the sanitized last error published in the status.
	MaxReachabilityErrorLen = 300

	reachTokenStepInstallation = "installation token"
	reachTokenStepApp          = "app token"
	reachRedactedValue         = "[redacted]"
)

// ReachabilityStatus is the operator-visible state. It is only published while the hive is
// in ReachabilityStateUnreachable; a reachable hive has no status.
type ReachabilityStatus struct {
	State               string `json:"state"`
	Host                string `json:"host"`
	LastError           string `json:"lastError"`
	Classification      string `json:"classification"`
	FirstFailedAt       string `json:"firstFailedAt"`
	LastSuccessAt       string `json:"lastSuccessAt,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
}

// ReachabilityTracker is the consecutive-failure state machine. Build one with
// NewReachabilityTracker. All methods are safe for concurrent use and nil-safe.
type ReachabilityTracker struct {
	mu        sync.Mutex
	threshold int
	logger    *slog.Logger
	now       func() time.Time

	failures      int
	firstFailedAt time.Time
	lastSuccessAt time.Time
	lastError     string
	class         ReachabilityClass
	unreachable   bool
	host          string
}

// NewReachabilityTracker builds a ReachabilityTracker that declares GitHub unreachable after threshold
// consecutive failures. A threshold below one uses DefaultReachabilityThreshold.
func NewReachabilityTracker(threshold int, logger *slog.Logger) *ReachabilityTracker {
	if threshold < 1 {
		threshold = DefaultReachabilityThreshold
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ReachabilityTracker{threshold: threshold, logger: logger, now: time.Now}
}

// ReachabilityHostOf returns the host of a GitHub API or base URL, or "" if it has none.
func ReachabilityHostOf(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Observe records the outcome of one governor GitHub enumeration. A nil error
// is a success. An error that is not a reachability failure (a rate limit, a
// permission refusal on a repo) proves GitHub answered, so it ends any
// failure streak without counting as a success. host labels the log lines and
// the published status.
func (t *ReachabilityTracker) Observe(host string, err error) {
	if t == nil || errors.Is(err, context.Canceled) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.host = host
	now := t.now()
	if err == nil {
		t.lastSuccessAt = now
		t.clearLocked(host)
		return
	}
	class, counts := classifyReachabilityFailure(err)
	if !counts {
		t.clearLocked(host)
		return
	}
	if t.failures == 0 {
		t.firstFailedAt = now
	}
	t.failures++
	t.class = class
	t.lastError = SanitizeReachabilityError(err)
	if t.unreachable || t.failures < t.threshold {
		return
	}
	t.unreachable = true
	t.logger.Warn("GitHub is unreachable from this hive; scans are paused until it recovers",
		"host", host, "classification", string(class), "consecutive_failures", t.failures,
		"first_failed_at", t.firstFailedAt.UTC().Format(time.RFC3339), "error", t.lastError)
}

// clearLocked ends the failure streak, logging once if it was reported.
func (t *ReachabilityTracker) clearLocked(host string) {
	if t.unreachable {
		t.logger.Info("GitHub is reachable again; scans resumed",
			"host", host, "failed_since", t.firstFailedAt.UTC().Format(time.RFC3339),
			"consecutive_failures", t.failures)
	}
	t.failures = 0
	t.unreachable = false
	t.firstFailedAt = time.Time{}
	t.lastError = ""
	t.class = ""
}

// Status returns the unreachable status, or nil while GitHub is reachable (or
// the failure streak is still below the threshold). A non-empty host
// overrides the host recorded at the last observation, so a config reload
// that moved the hive to another GitHub host is shown correctly.
func (t *ReachabilityTracker) Status(host string) *ReachabilityStatus {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.unreachable {
		return nil
	}
	if host == "" {
		host = t.host
	}
	st := &ReachabilityStatus{
		State:               ReachabilityStateUnreachable,
		Host:                host,
		LastError:           t.lastError,
		Classification:      string(t.class),
		FirstFailedAt:       t.firstFailedAt.UTC().Format(time.RFC3339),
		ConsecutiveFailures: t.failures,
	}
	if !t.lastSuccessAt.IsZero() {
		st.LastSuccessAt = t.lastSuccessAt.UTC().Format(time.RFC3339)
	}
	return st
}
