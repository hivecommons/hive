// Package deliveryhealth records whether the hive's human-facing channels
// (the chat bots and the notification webhooks) are actually delivering, so a
// dead channel shows up in /metrics and the health checks instead of only in
// deduplicated log lines (hivecommons/hive#26056).
//
// It is a leaf package with a process-wide registry: the chat drain loop, the
// Discord poll loop and the webhook notifier record into it, and the
// dashboard reads a snapshot. Every key is a (path, backend) pair from a small
// fixed set — never a user, channel or message — so the metric label set
// stays bounded.
package deliveryhealth

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
)

// Paths name the delivery surface a backend belongs to.
const (
	// PathChat is a chat bot's outbound queue and inbound poll (Discord,
	// Slack, Telegram, ...).
	PathChat = "chat"
	// PathNotify is the fire-and-forget notifier (ntfy, Slack and Discord
	// webhooks).
	PathNotify = "notify"
)

// Outcomes are the counter values a backend accumulates.
const (
	OutcomeSent = "sent"
	// OutcomeDropped is a message the transport refused or that exhausted
	// its retries.
	OutcomeDropped = "dropped"
	// OutcomeQueueFull is a message dropped before it reached the transport
	// because the outbound queue was full.
	OutcomeQueueFull = "queue_full"
	// OutcomeRateLimited is a message held back by the channel's own
	// cooldown: neither delivered nor rejected.
	OutcomeRateLimited = "rate_limited"
	// OutcomePollFailed is an inbound poll that failed for a transient reason.
	OutcomePollFailed = "poll_failed"
	// OutcomePollAuthRejected is an inbound poll the transport answered with
	// 401/403: it will not clear until the token or permissions are fixed.
	OutcomePollAuthRejected = "poll_auth_rejected"
)

// Thresholds at which a streak of failures turns the health check to warn.
const (
	// SendFailureStreakWarn is the number of consecutive undelivered
	// messages (dropped or queue_full, with no success in between).
	SendFailureStreakWarn = 3
	// PollFailureStreakWarn is the number of consecutive transient inbound
	// poll failures.
	PollFailureStreakWarn = 5
)

// Backend is a point-in-time view of one (path, backend) pair.
type Backend struct {
	Path    string
	Backend string
	// Counts holds the cumulative count per outcome since process start.
	Counts map[string]uint64
	// LastSent is the last successful outbound delivery; zero when none.
	LastSent time.Time
	// LastPollOK is the last successful inbound poll; zero when the backend
	// does not poll or never succeeded.
	LastPollOK time.Time
	// SendFailureStreak counts undelivered messages since the last success.
	SendFailureStreak int
	// PollFailureStreak counts failed polls since the last successful one.
	PollFailureStreak int
	// AuthRejectedSince is when the current run of 401/403 poll answers
	// began; zero when the last poll was not auth-rejected.
	AuthRejectedSince time.Time
	// LastError is the most recent failure, already free of secrets (callers
	// pass a short reason, never a URL or token).
	LastError string
}

type key struct{ path, backend string }

type entry struct {
	counts            map[string]uint64
	lastSent          time.Time
	lastPollOK        time.Time
	sendFailureStreak int
	pollFailureStreak int
	authRejectedSince time.Time
	lastError         string
}

var (
	mu       sync.Mutex
	backends = map[key]*entry{}
	now      = time.Now
)

func lockedEntry(path, backend string) *entry {
	k := key{path, backend}
	e, ok := backends[k]
	if !ok {
		e = &entry{counts: map[string]uint64{}}
		backends[k] = e
	}
	return e
}

// RecordSend records the outcome of one outbound delivery attempt that has
// reached its final state. reason is a short, secret-free description used
// only for a failure.
func RecordSend(path, backend, outcome, reason string) {
	if backend == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	e := lockedEntry(path, backend)
	e.counts[outcome]++
	switch outcome {
	case OutcomeSent:
		e.lastSent = now()
		e.sendFailureStreak = 0
	case OutcomeDropped, OutcomeQueueFull:
		e.sendFailureStreak++
		if reason != "" {
			e.lastError = logscrub.ScrubString(reason)
		}
	}
}

// RecordPoll records one inbound poll. err nil is a success; authRejected
// marks a failure the transport will keep returning until reconfigured.
func RecordPoll(path, backend string, err error, authRejected bool) {
	if backend == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	e := lockedEntry(path, backend)
	if err == nil {
		e.lastPollOK = now()
		e.pollFailureStreak = 0
		e.authRejectedSince = time.Time{}
		return
	}
	e.pollFailureStreak++
	if authRejected {
		e.counts[OutcomePollAuthRejected]++
		if e.authRejectedSince.IsZero() {
			e.authRejectedSince = now()
		}
		e.lastError = "authorization rejected"
		return
	}
	e.counts[OutcomePollFailed]++
	e.authRejectedSince = time.Time{}
	e.lastError = logscrub.ScrubString(err.Error())
}

// Snapshot returns every recorded backend, sorted by path then backend.
func Snapshot() []Backend {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Backend, 0, len(backends))
	for k, e := range backends {
		counts := make(map[string]uint64, len(e.counts))
		for o, n := range e.counts {
			counts[o] = n
		}
		out = append(out, Backend{
			Path:              k.path,
			Backend:           k.backend,
			Counts:            counts,
			LastSent:          e.lastSent,
			LastPollOK:        e.lastPollOK,
			SendFailureStreak: e.sendFailureStreak,
			PollFailureStreak: e.pollFailureStreak,
			AuthRejectedSince: e.authRejectedSince,
			LastError:         e.lastError,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Backend < out[j].Backend
	})
	return out
}

// Reset clears the registry. Tests only.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	backends = map[key]*entry{}
}

// Grade classifies one backend into the health-check vocabulary
// (pass/warn/fail). A sustained auth rejection fails: no notification or
// chat command gets through until an operator acts. A streak of dropped
// sends or failed polls warns.
func Grade(b Backend) (status, detail string) {
	name := b.Path + "/" + b.Backend
	switch {
	case !b.AuthRejectedSince.IsZero():
		return "fail", fmt.Sprintf("%s: authorization rejected since %s — check the bot token and channel permissions", name, b.AuthRejectedSince.UTC().Format(time.RFC3339))
	case b.SendFailureStreak >= SendFailureStreakWarn:
		return "warn", fmt.Sprintf("%s: last %d messages not delivered (%s)", name, b.SendFailureStreak, orUnknown(b.LastError))
	case b.PollFailureStreak >= PollFailureStreakWarn:
		return "warn", fmt.Sprintf("%s: last %d inbound polls failed (%s)", name, b.PollFailureStreak, orUnknown(b.LastError))
	}
	return "pass", ""
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown error"
	}
	return s
}

// Check aggregates every backend into one health check: the worst status,
// with a detail naming each backend that is not passing. ok=false when no
// backend has recorded anything (no channel configured, or none used yet).
func Check(snap []Backend) (status, detail string, ok bool) {
	if len(snap) == 0 {
		return "", "", false
	}
	status = "pass"
	var problems []string
	for _, b := range snap {
		st, d := Grade(b)
		switch st {
		case "fail":
			status = "fail"
			problems = append(problems, d)
		case "warn":
			if status == "pass" {
				status = "warn"
			}
			problems = append(problems, d)
		}
	}
	if len(problems) == 0 {
		return status, fmt.Sprintf("%d channel(s) delivering", len(snap)), true
	}
	return status, strings.Join(problems, "; "), true
}
