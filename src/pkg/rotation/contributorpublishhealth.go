package rotation

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Contributor quota publisher self-health (hivecommons/hive#26033).
//
// A publish that fails must not disrupt the probe loop, but it must not be
// silent either: an unwritable pool directory used to stop quota protection
// with no log line and no state. Failures are now logged at WARN (throttled),
// and each pool gets a health file saying when a publish last landed.

const (
	// contributorPublisherHealthSuffix names the per-pool health file. Nothing
	// makes an admission decision from it; it is operator-facing only.
	contributorPublisherHealthSuffix = ".publisher-health.json"
	// contributorPublishLogGap is the minimum time between two WARN lines for
	// the same file of the same pool. It is shorter than pollInterval, so a
	// burst cannot flood the log but a sustained fault logs on every poll.
	contributorPublishLogGap = 10 * time.Second
	// maxContributorPublishErrLen bounds the error text logged and stored.
	maxContributorPublishErrLen = 240
)

// contributorPublisherHealth is the health file's body. A success is a cycle in
// which both the reading and the presence marker landed, whatever the reading
// says: a published "unknown" is a probe problem, not a publish problem. Counts
// and times cover the current process only.
//
// When the pool directory itself is unwritable this file cannot be updated
// either, so an updated_at older than a few interval_ms is itself the signal
// that writes stopped landing.
type contributorPublisherHealth struct {
	PID           int    `json:"pid"`
	Backend       string `json:"backend"`
	IntervalMS    int64  `json:"interval_ms"`
	UpdatedAt     string `json:"updated_at"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	LastErrorAt   string `json:"last_error_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	SuccessCount  int64  `json:"success_count"`
	ErrorCount    int64  `json:"error_count"`
}

type contributorPublishLogState struct {
	lastLog    time.Time
	suppressed int64
}

// contributorPublishTracker holds the publisher's health and log throttle. It
// has its own lock because SetHeadroom publishes while holding Manager.mu. The
// zero value is ready to use.
type contributorPublishTracker struct {
	mu    sync.Mutex
	pools map[string]*contributorPublisherHealth
	logs  map[string]*contributorPublishLogState
	// now and logger are test seams; nil means time.Now and slog.Default.
	now    func() time.Time
	logger *slog.Logger
}

// ContributorPublisherHealthPath is the absolute path of the publisher health
// file for a pool, inside dir.
func ContributorPublisherHealthPath(dir, backend, account string) string {
	return filepath.Join(dir, deriveContributorPoolKey(backend, account)+contributorPublisherHealthSuffix)
}

func (t *contributorPublishTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// warn logs a failed operation on one of a pool's files, at most once per
// contributorPublishLogGap for the same backend and operation. The caller holds
// t.mu.
func (t *contributorPublishTracker) warn(backend, op, path string, err error) {
	key := backend + "\x00" + op
	state := t.logs[key]
	if state == nil {
		state = &contributorPublishLogState{}
		if t.logs == nil {
			t.logs = make(map[string]*contributorPublishLogState)
		}
		t.logs[key] = state
	}
	now := t.clock()
	if !state.lastLog.IsZero() && now.Sub(state.lastLog) < contributorPublishLogGap {
		state.suppressed++
		return
	}
	logger := t.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("contributor quota publish failed",
		"backend", backend, "operation", op, "path", path,
		"error", boundContributorPublishErr(err), "suppressed", state.suppressed)
	state.lastLog = now
	state.suppressed = 0
}

// recordAnnounce logs and counts a failed startup presence marker. A landed one
// is not a publish success: no reading has been written yet.
func (t *contributorPublishTracker) recordAnnounce(dir, backend, account string, err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.warn(backend, "write_marker", ContributorPublisherMarkerPath(dir, backend, account), err)
	t.recordError(t.pool(backend), err)
}

// recordPublish logs, counts and persists the outcome of one publish cycle.
func (t *contributorPublishTracker) recordPublish(dir, backend, account string, readingErr, markerErr error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if readingErr != nil {
		t.warn(backend, "write_reading", ContributorReadingPath(dir, backend, account), readingErr)
	}
	if markerErr != nil {
		t.warn(backend, "write_marker", ContributorPublisherMarkerPath(dir, backend, account), markerErr)
	}
	health := t.pool(backend)
	if err := errors.Join(readingErr, markerErr); err != nil {
		t.recordError(health, err)
	} else {
		health.SuccessCount++
		health.LastSuccessAt = t.clock().UTC().Format(time.RFC3339)
	}
	health.UpdatedAt = t.clock().UTC().Format(time.RFC3339)
	path := ContributorPublisherHealthPath(dir, backend, account)
	data, err := json.Marshal(health)
	if err == nil {
		err = publishContributorFileAtomic(path, data)
	}
	if err != nil {
		t.warn(backend, "write_health", path, err)
	}
}

// withdraw removes the marker and health file of a pool whose CLI is not
// installed: nothing publishes there, so neither may claim otherwise.
func (t *contributorPublishTracker) withdraw(dir, backend, account string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, f := range []struct{ op, path string }{
		{"remove_marker", ContributorPublisherMarkerPath(dir, backend, account)},
		{"remove_health", ContributorPublisherHealthPath(dir, backend, account)},
	} {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.warn(backend, f.op, f.path, err)
		}
	}
}

// pool returns the health record for backend. The caller holds t.mu.
func (t *contributorPublishTracker) pool(backend string) *contributorPublisherHealth {
	health := t.pools[backend]
	if health == nil {
		health = &contributorPublisherHealth{
			PID:        os.Getpid(),
			Backend:    backend,
			IntervalMS: pollInterval.Milliseconds(),
		}
		if t.pools == nil {
			t.pools = make(map[string]*contributorPublisherHealth)
		}
		t.pools[backend] = health
	}
	return health
}

func (t *contributorPublishTracker) recordError(health *contributorPublisherHealth, err error) {
	health.ErrorCount++
	health.LastErrorAt = t.clock().UTC().Format(time.RFC3339)
	health.LastError = boundContributorPublishErr(err)
}

// boundContributorPublishErr keeps the END of an over-long error: file errors
// put the path first and the cause ("permission denied") last.
func boundContributorPublishErr(err error) string {
	msg := err.Error()
	if len(msg) <= maxContributorPublishErrLen {
		return msg
	}
	return "..." + strings.ToValidUTF8(msg[len(msg)-maxContributorPublishErrLen:], "")
}
