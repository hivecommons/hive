package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// The pull-request open permission (hivecommons/hive#26375).
//
// A relay worker opens its pull request itself, with the credential the hive
// lent it, so nothing at that moment asked the HIVE: the cover check in
// bin/gh-wrapper.sh and bin/hive-pr-cover-gh.sh read GitHub only, and GitHub
// cannot see a lapsed claim, a second worker whose check raced the first
// create, or cover without a closing keyword it honours. The ask closes that
// gap: immediately before a contributor's `gh pr create` into its task's
// repository, the relay (bin/contributor-relay.js, over its authenticated
// WebSocket) asks this hub for permission for the task's issue, and the hub
// answers from the claim it holds:
//
//   - yes only while THIS worker's claim is live — the asking connection
//     still works the issue and, when the ranked claim ledger is on, the
//     ledger holds the issue claimed by this worker (a claim that lapsed
//     under a task it still holds is recorded again first);
//   - once per issue — the first granted ask spends the issue's permission;
//     a second worker asking for the same issue is refused, however live its
//     own claim looks, so two workers whose checks raced cannot both create
//     (hivecommons/pluk 713 and 714 opened 26 seconds apart). A grant does
//     not outlive its holder's claim: when the ranked ledger names THIS
//     session the live claimant, a grant left by an earlier holder whose
//     task was released, failed or revoked is superseded, not honoured
//     (review on hivecommons/hive#26388: a worker that asked and died before
//     opening its pull request must not refuse every later worker until the
//     TTL expires);
//   - the grant is recorded per SESSION (the contributor identity
//     identityOf() keys, login plus session label), so the worker it was
//     given may re-ask — a create that failed transiently and was retried —
//     while a second session under the same login is refused exactly as any
//     other worker is.
//
// The recorded grant is also what PreemptIssueCoveredByPR reads to tell the
// covering pull request's own session from a second session under the same
// login: preemption compares sessions, not logins.
//
// An unreachable hive is handled on the relay side (the ask never arrives):
// the relay refuses its own worker once the hub has been unreachable long
// enough that the hub-side lease must have expired. The hub here is
// server-authoritative whenever it is reached at all.

// prOpenGrant is the one permission the hive gave a worker to open its pull
// request for an issue. HolderID is the session-scoped identity the grant was
// given to; Login is the same worker's claim identity (its GitHub login when
// known) for the preemption path's author comparison.
type prOpenGrant struct {
	HolderID  string
	Login     string
	TaskID    string
	GrantedAt time.Time
	ExpiresAt time.Time
}

// prOpenGrantTTL bounds how long a grant stands: the claim's own TTL, so a
// grant never outlives the claim that earned it, and a task that failed
// without opening its pull request does not hold the issue's permission
// forever (the next claim on the issue earns a fresh ask).
func (h *ContributeWSHub) prOpenGrantTTL() time.Duration {
	return h.claimTTL()
}

// askPROpenPermission answers a worker's ask to open its pull request for
// repo#number. allowed is true only while this worker's claim is live and the
// issue's permission has not been spent by another session.
func (h *ContributeWSHub) askPROpenPermission(c *ContributorConnection, repo string, number int, now time.Time) (bool, string) {
	if h == nil {
		return false, "the hive is not running"
	}
	if c == nil {
		return false, "the hive did not authenticate this connection"
	}
	repo = strings.TrimSpace(repo)
	if number <= 0 || !strings.Contains(repo, "/") {
		return false, "the ask names no issue"
	}
	// The asking connection must still work the issue. The hub clears
	// currentTask on every release path — revoke, yank, disconnect — so a
	// worker whose claim lapsed ("lease expired", hivecommons/hive#26258:
	// the claim ended at 21:02Z and the pull request opened at 21:19Z) holds
	// nothing here and is refused.
	c.mu.Lock()
	task := c.currentTask
	c.mu.Unlock()
	if task == nil {
		return false, "this worker holds no task for the issue: the claim has lapsed or was revoked"
	}
	if task.Number != number || !sameRepoSpelling(task.Repo, repo) {
		return false, fmt.Sprintf("this worker's task is %s#%d, not %s#%d", task.Repo, task.Number, repo, number)
	}
	identity := identityOf(c)
	login := claimIdentityFor(c)
	// claimHeldByThisSession is set when the ranked ledger holds the issue
	// claimed by THIS session's identity (not merely this login): the one
	// evidence that an earlier grant's holder no longer holds the claim, so
	// its stale grant may be superseded below.
	claimHeldByThisSession := false
	// The hive claim itself. With the ranked ledger on, the claim must be
	// live and held by this worker; a claim another worker holds is not
	// permission for this create. A claim that lapsed while this worker still
	// holds the task is recorded for it again: its work is finished, and
	// refusing would strand it (hivecommons/hive#27695). With claims off (or
	// no ledger) the assignment above is the hive's own record and stands
	// on its own — the ledger holds nothing then, so requiring it would
	// refuse every ask.
	if h.claimsEnabled() {
		if l := h.claimsLedger(); l != nil {
			claim, ok := l.Lookup(task.Repo, number)
			if !ok {
				var unknown bool
				claim, ok, unknown = h.regrantLapsedClaim(c, task)
				if unknown {
					// Could not record the claim: that is not a lapsed claim
					// (hivecommons/hive#28202). The reason must not tell the
					// worker to ask again: it reaches the agent only through
					// the wrapper's pr_open_claim_refused deny, which forbids
					// a retry and stops the task, and the hive opens the
					// pull request from a pushed branch anyway
					// (openPushedBranchPR).
					return false, fmt.Sprintf("the hive could not check the claim on %s#%d just now", task.Repo, number)
				}
			}
			if !ok {
				return false, fmt.Sprintf("no live hive claim on %s#%d: the claim has lapsed", task.Repo, number)
			}
			if claim.HolderID != identity && !strings.EqualFold(claim.Holder, login) {
				return false, fmt.Sprintf("the hive claim on %s#%d is held by %s", task.Repo, number, claim.Holder)
			}
			claimHeldByThisSession = claim.HolderID == identity
		}
	}
	// Once per issue: the first granted ask spends the permission. The
	// worker it was given may ask again (a retried create); every other
	// session is refused.
	key := claims.Key(h.canonicalRepoKey(task.Repo), number)
	h.prOpenGrantMu.Lock()
	defer h.prOpenGrantMu.Unlock()
	// The hub is normally built by NewContributeWSHub; a seam that constructs
	// one directly (api_contribute.go's preview hub) leaves the map nil, and
	// a grant write must not panic on it.
	if h.prOpenGrants == nil {
		h.prOpenGrants = make(map[string]prOpenGrant)
	}
	h.prunePROpenGrantsLocked(now)
	if grant, spent := h.prOpenGrants[key]; spent {
		if grant.HolderID == identity {
			grant.TaskID = task.TaskID
			grant.GrantedAt = now
			grant.ExpiresAt = now.Add(h.prOpenGrantTTL())
			h.prOpenGrants[key] = grant
			return true, ""
		}
		// A grant whose holder no longer holds the claim is stale, not
		// spent: the ledger above just named THIS session the live
		// claimant, so the earlier holder's task was released, failed or
		// revoked, and its grant must not refuse the new holder until the
		// TTL expires (review on hivecommons/hive#26388). Without the
		// ledger's say-so (claims off, or the claim held under the login
		// only, so a second session of that login cannot be told apart)
		// the grant stands.
		if !claimHeldByThisSession {
			return false, fmt.Sprintf("permission to open a pull request for %s#%d was already given to another session of this hive", task.Repo, number)
		}
		// Supersede: fall through and record the grant for the new holder.
	}
	h.prOpenGrants[key] = prOpenGrant{
		HolderID:  identity,
		Login:     login,
		TaskID:    task.TaskID,
		GrantedAt: now,
		ExpiresAt: now.Add(h.prOpenGrantTTL()),
	}
	if h.logger != nil {
		h.logger.Info("[contribute-ws] pull request open permission granted",
			"username", contributorUsername(c), "task", task.TaskID, "repo", task.Repo, "number", number,
			"expires_at", h.prOpenGrants[key].ExpiresAt.UTC().Format(time.RFC3339))
	}
	return true, ""
}

// prOpenGrantFor returns the live grant for repo#number, or nil when there is
// none. PreemptIssueCoveredByPR reads it to spare the covering pull request's
// own session.
func (h *ContributeWSHub) prOpenGrantFor(repo string, number int) *prOpenGrant {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	// The webhook's repo spelling need not match the assignment's; the
	// canonical key reconciles the two the way every other cross-spelling
	// reader on this hub does.
	key := claims.Key(h.canonicalRepoKey(repo), number)
	h.prOpenGrantMu.Lock()
	defer h.prOpenGrantMu.Unlock()
	h.prunePROpenGrantsLocked(time.Now())
	grant, ok := h.prOpenGrants[key]
	if !ok {
		return nil
	}
	g := grant
	return &g
}

// prunePROpenGrantsLocked drops expired grants. The caller holds
// prOpenGrantMu; the map is bounded by the claim TTL, so a lazy prune on
// every read and write is enough.
func (h *ContributeWSHub) prunePROpenGrantsLocked(now time.Time) {
	for key, grant := range h.prOpenGrants {
		if now.After(grant.ExpiresAt) {
			delete(h.prOpenGrants, key)
		}
	}
}

// handlePROpenAsk answers a relay's pr_open_ask: the permission decision for
// the issue its worker is about to open a pull request on, echoed on the
// same sequence so the relay can correlate ask and answer.
func (s *wsSession) handlePROpenAsk(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	allowed, reason := s.h.askPROpenPermission(s.contributor, msg.Repo, msg.Number, time.Now())
	if !allowed && s.h.logger != nil {
		s.h.logger.Info("[contribute-ws] pull request open permission refused",
			"username", contributorUsername(s.contributor), "repo", msg.Repo, "number", msg.Number, "reason", reason)
	}
	if !allowed {
		s.contributor.mu.Lock()
		released := s.contributor.currentTask == nil
		s.contributor.mu.Unlock()
		// The worker lost its task and stops here, so nobody else opens the
		// pull request for what it pushed (hivecommons/hive#27695).
		if released && s.contributor.profile != nil {
			go s.h.openPushedBranchPRAfterRefusal(s.contributor, strings.TrimSpace(msg.Repo), msg.Number)
		}
	}
	_ = s.contributor.send(WSMessage{
		Type: "pr_open_ask_result", Seq: msg.Seq, TaskID: msg.TaskID,
		Repo: msg.Repo, Number: msg.Number, Allowed: allowed, Reason: reason,
	})
}
