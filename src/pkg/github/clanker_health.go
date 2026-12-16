package github

import (
	"strconv"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Cannot-act health for the clanker-requested policy (hivecommons/hive#23935).
// The executor records the streaks a close repository's operator must hear
// about: writes GitHub refused, approval checks that could not complete, PRs
// the backstop closed without their opening ever arriving as a webhook event,
// and (read from the safety limit) the hourly close limit. The dashboard turns
// a repository's health into warnings naming the cause; each clears under its
// own rule.

// ClankerRequestedCannotActStreak is how many consecutive refused writes, or
// consecutive incomplete approval checks, raise a warning.
const ClankerRequestedCannotActStreak = 3

// ClankerRequestedMissedEventsStreak is how many consecutive backstop closes
// of PRs never delivered as an event raise the missing-events warning.
const ClankerRequestedMissedEventsStreak = 2

// ClankerRequestedCause names why the policy cannot act on a repository.
type ClankerRequestedCause string

const (
	// ClankerCauseRefusedWrites: GitHub refused consecutive closes or
	// notices. Cleared by the next successful close.
	ClankerCauseRefusedWrites ClankerRequestedCause = "refused_writes"
	// ClankerCauseFailedChecks: consecutive approval checks could not be
	// completed. Cleared by the next completed check.
	ClankerCauseFailedChecks ClankerRequestedCause = "failed_checks"
	// ClankerCauseSafetyLimit: the hourly automatic-close limit is reached.
	// Cleared when the hour's oldest close ages out of the window.
	ClankerCauseSafetyLimit ClankerRequestedCause = "safety_limit"
	// ClankerCauseMissingEvents: the backstop closed PRs whose opening never
	// arrived as an event. Cleared once a PR arrives through event delivery
	// and is handled. Only meaningful on a hive that receives events.
	ClankerCauseMissingEvents ClankerRequestedCause = "missing_events"
)

// clankerSkipNoteInterval bounds how often one PR's failed check writes a
// skipped audit row; the activity counts de-duplicate per PR anyway.
const clankerSkipNoteInterval = time.Hour

// clankerWebhookSeenTTL is how long a PR delivered as an event is
// remembered; the backstop reaches every open PR well within it.
const clankerWebhookSeenTTL = 7 * 24 * time.Hour

// ClankerRepoHealth is one repository's cannot-act state.
type ClankerRepoHealth struct {
	// RefusedWrites counts consecutive closes or notices GitHub refused.
	RefusedWrites int
	// FailedChecks counts consecutive approval checks that did not complete.
	FailedChecks int
	// MissedEvents counts consecutive backstop closes of PRs whose opening
	// never arrived as a webhook event.
	MissedEvents int
	// SafetyLimitUntil is when the hourly limit stops being reached; zero
	// while the limit is not reached.
	SafetyLimitUntil time.Time
}

// Causes lists the warnings this health raises, in a fixed order.
// eventDelivery is whether the hive receives GitHub event delivery at all;
// without it the missing-events warning never shows.
func (h ClankerRepoHealth) Causes(now time.Time, eventDelivery bool) []ClankerRequestedCause {
	var out []ClankerRequestedCause
	if h.RefusedWrites >= ClankerRequestedCannotActStreak {
		out = append(out, ClankerCauseRefusedWrites)
	}
	if h.FailedChecks >= ClankerRequestedCannotActStreak {
		out = append(out, ClankerCauseFailedChecks)
	}
	if !h.SafetyLimitUntil.IsZero() && now.Before(h.SafetyLimitUntil) {
		out = append(out, ClankerCauseSafetyLimit)
	}
	if eventDelivery && h.MissedEvents >= ClankerRequestedMissedEventsStreak {
		out = append(out, ClankerCauseMissingEvents)
	}
	return out
}

// clankerHealthTracker holds the per-repository streaks, the PRs delivered as
// events and the last skipped-row time per PR. The zero value is ready.
type clankerHealthTracker struct {
	mu          sync.Mutex
	repos       map[string]*ClankerRepoHealth
	webhookSeen map[string]time.Time
	skipNoted   map[string]time.Time
}

func (t *clankerHealthTracker) update(repo string, fn func(h *ClankerRepoHealth)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.repos == nil {
		t.repos = map[string]*ClankerRepoHealth{}
	}
	h := t.repos[repo]
	if h == nil {
		h = &ClankerRepoHealth{}
		t.repos[repo] = h
	}
	fn(h)
}

func (t *clankerHealthTracker) markSeen(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.webhookSeen == nil {
		t.webhookSeen = map[string]time.Time{}
	}
	for k, at := range t.webhookSeen {
		if now.Sub(at) > clankerWebhookSeenTTL {
			delete(t.webhookSeen, k)
		}
	}
	t.webhookSeen[key] = now
}

func (t *clankerHealthTracker) seen(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.webhookSeen[key]
	return ok
}

// shouldNoteSkip reports whether a skipped row is due for this PR, and if so
// records that it was written.
func (t *clankerHealthTracker) shouldNoteSkip(key string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.skipNoted == nil {
		t.skipNoted = map[string]time.Time{}
	}
	if at, ok := t.skipNoted[key]; ok && now.Sub(at) < clankerSkipNoteInterval {
		return false
	}
	for k, at := range t.skipNoted {
		if now.Sub(at) >= clankerSkipNoteInterval {
			delete(t.skipNoted, k)
		}
	}
	t.skipNoted[key] = now
	return true
}

func (t *clankerHealthTracker) snapshot() map[string]ClankerRepoHealth {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]ClankerRepoHealth, len(t.repos))
	for k, h := range t.repos {
		out[k] = *h
	}
	return out
}

func (c *Client) clankerPRKey(repo string, number int) string {
	return c.clankerRepoKey(repo) + "#" + strconv.Itoa(number)
}

// clankerNoteRefusedWrite counts one close, notice or label write GitHub
// refused.
func (c *Client) clankerNoteRefusedWrite(repo string) {
	c.clankerHealth.update(c.clankerRepoKey(repo), func(h *ClankerRepoHealth) { h.RefusedWrites++ })
}

// clankerNoteCheck records one approval check's completion: a completed
// check clears the failed-check streak, an incomplete one extends it.
func (c *Client) clankerNoteCheck(repo string, completed bool) {
	c.clankerHealth.update(c.clankerRepoKey(repo), func(h *ClankerRepoHealth) {
		if completed {
			h.FailedChecks = 0
			return
		}
		h.FailedChecks++
	})
}

// clankerNoteClosed records a successful close: it clears the refused-write
// streak, and a backstop close of a PR never delivered as an event extends
// the missing-events streak.
func (c *Client) clankerNoteClosed(repo string, number int, event ClankerEvent, automatic bool) {
	missed := automatic && event == ClankerEventPoll && !c.clankerHealth.seen(c.clankerPRKey(repo, number))
	c.clankerHealth.update(c.clankerRepoKey(repo), func(h *ClankerRepoHealth) {
		h.RefusedWrites = 0
		if missed {
			h.MissedEvents++
		}
	})
}

// clankerNoteEventHandled records that a PR delivered as an event was
// handled, which clears the missing-events streak.
func (c *Client) clankerNoteEventHandled(repo string) {
	c.clankerHealth.update(c.clankerRepoKey(repo), func(h *ClankerRepoHealth) { h.MissedEvents = 0 })
}

// clankerNoteSkipped writes a skipped audit row for a PR whose approval
// check could not complete, at most once an hour per PR.
func (c *Client) clankerNoteSkipped(repo string, pr *gh.PullRequest, reason string) {
	if !c.clankerHealth.shouldNoteSkip(c.clankerPRKey(repo, pr.GetNumber()), time.Now()) {
		return
	}
	facts := ClankerPRFacts{AuthorLogin: pr.GetUser().GetLogin(), AuthorID: pr.GetUser().GetID()}
	c.recordClankerAudit(AuditActionClankerRequestedSkipped, repo, pr.GetNumber(), facts, ClankerOutcome{Kind: ClankerOutcomeDefer}, "skip_reason", reason)
}

// ClankerRequestedHealth returns every repository's cannot-act state, keyed
// by the qualified repository name, for the dashboard's warnings.
func (c *Client) ClankerRequestedHealth(now time.Time) map[string]ClankerRepoHealth {
	if c == nil {
		return nil
	}
	out := c.clankerHealth.snapshot()
	c.reporterTrustMu.RLock()
	lim := c.clankerSafety
	c.reporterTrustMu.RUnlock()
	for repo, until := range lim.reachedUntil(now) {
		h := out[repo]
		h.SafetyLimitUntil = until
		out[repo] = h
	}
	return out
}
