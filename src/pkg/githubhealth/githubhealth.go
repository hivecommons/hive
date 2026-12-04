// Package githubhealth tracks whether the hive can reach its GitHub (or GitHub
// Enterprise) host. A hive whose egress to GitHub is blocked fails every
// governor tick at the App-token step and never completes its first scan; the
// pod stays healthy, so nothing but the logs says why. The Tracker turns N
// consecutive reachability failures into a single, operator-visible state that
// clears on the next success.
package githubhealth

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

// StateUnreachable is the status state while GitHub cannot be reached.
const StateUnreachable = "github_unreachable"

// Classification names why GitHub could not be reached.
type Classification string

const (
	ClassDNS               Classification = "dns"
	ClassConnectionRefused Classification = "connection_refused"
	ClassTimeout           Classification = "timeout"
	ClassTLS               Classification = "tls"
	ClassAuth              Classification = "auth"
	ClassOther             Classification = "other"
)

const (
	// DefaultThreshold is the number of consecutive failed governor ticks
	// before the hive reports GitHub as unreachable.
	DefaultThreshold = 3
	// MaxErrorLen bounds the sanitized last error published in the status.
	MaxErrorLen = 300

	tokenStepInstallation = "installation token"
	tokenStepApp          = "app token"
	redactedValue         = "[redacted]"
)

// Status is the operator-visible state. It is only published while the hive is
// in StateUnreachable; a reachable hive has no status.
type Status struct {
	State               string `json:"state"`
	Host                string `json:"host"`
	LastError           string `json:"lastError"`
	Classification      string `json:"classification"`
	FirstFailedAt       string `json:"firstFailedAt"`
	LastSuccessAt       string `json:"lastSuccessAt,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
}

// Tracker is the consecutive-failure state machine. Build one with
// NewTracker. All methods are safe for concurrent use and nil-safe.
type Tracker struct {
	mu        sync.Mutex
	threshold int
	logger    *slog.Logger
	now       func() time.Time

	failures      int
	firstFailedAt time.Time
	lastSuccessAt time.Time
	lastError     string
	class         Classification
	unreachable   bool
	host          string
}

// NewTracker builds a Tracker that declares GitHub unreachable after threshold
// consecutive failures. A threshold below one uses DefaultThreshold.
func NewTracker(threshold int, logger *slog.Logger) *Tracker {
	if threshold < 1 {
		threshold = DefaultThreshold
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Tracker{threshold: threshold, logger: logger, now: time.Now}
}

// HostOf returns the host of a GitHub API or base URL, or "" if it has none.
func HostOf(rawURL string) string {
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
func (t *Tracker) Observe(host string, err error) {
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
	class, counts := classifyFailure(err)
	if !counts {
		t.clearLocked(host)
		return
	}
	if t.failures == 0 {
		t.firstFailedAt = now
	}
	t.failures++
	t.class = class
	t.lastError = Sanitize(err)
	if t.unreachable || t.failures < t.threshold {
		return
	}
	t.unreachable = true
	t.logger.Warn("GitHub is unreachable from this hive; scans are paused until it recovers",
		"host", host, "classification", string(class), "consecutive_failures", t.failures,
		"first_failed_at", t.firstFailedAt.UTC().Format(time.RFC3339), "error", t.lastError)
}

// clearLocked ends the failure streak, logging once if it was reported.
func (t *Tracker) clearLocked(host string) {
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
func (t *Tracker) Status(host string) *Status {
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
	st := &Status{
		State:               StateUnreachable,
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
