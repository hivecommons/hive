package dashboard

import (
	"net/http"
	"sort"
	"time"
)

// Per-viewer Ready-work marks (hivecommons/hive#23728).
//
// The Ready-work queue is the same for every viewer, so holds the assigner
// keeps for one contributor (a failure streak, a fork-push hold, a reclaim
// cooldown, a contributor cool-off, a yank self-exclusion) never showed on
// it. A signed-in contributor saw a row as ready, even as NEXT UP, while
// every ready they sent was answered no_matching_work. These helpers mark
// those rows for that viewer with the hold and when it ends, through the
// same predicates selectTask consults, so the two cannot disagree on the
// rule.

// Reason codes carried in ReadyQueueItem.NotOfferedReason.
const (
	notOfferedFailureStreak   = "failure_streak"
	notOfferedRepoPushHold    = "repo_push_hold"
	notOfferedForkArchived    = filterForkArchived
	notOfferedReclaimCooldown = filterReclaimCooldown
	notOfferedCoolOff         = "contributor_cool_off"
	notOfferedYankExclusion   = "yank_self_exclusion"
)

// contributorOfferHold is one per-contributor hold on one item: its code, the
// plain words the queue card shows, and when it ends (zero when unknown).
type contributorOfferHold struct {
	reason string
	detail string
	until  time.Time
}

// contributorOfferHoldFor reports the hold selectTask would refuse c the item
// for, checking the per-contributor holds in the order selectTask meets them.
// Holds that are the same for everyone (cooldowns, claims, admission) are
// already applied by the shared queue and are not repeated here.
func (h *ContributeWSHub) contributorOfferHoldFor(c *ContributorConnection, repoFull, itemKey string, now time.Time) (contributorOfferHold, bool) {
	if h == nil || c == nil || c.profile == nil || itemKey == "" {
		return contributorOfferHold{}, false
	}
	if paused, _, until := h.contributorFailureStreakActive(identityOf(c), now); paused {
		return contributorOfferHold{
			reason: notOfferedFailureStreak,
			detail: "your recent tasks failed one after another, so assignments to you are paused",
			until:  until,
		}, true
	}
	if hold, held := h.contributorRepoPushHoldActive(contributorFlapIdentity(c), repoFull, now); held {
		return contributorOfferHold{
			reason: notOfferedRepoPushHold,
			detail: "your agent could not push its branch to your fork of this repository",
			until:  hold.Until,
		}, true
	}
	// hivecommons/hive#28935: the selection scan skips a repository whose fork
	// of this account is archived (cache only, like the scan), so the row is
	// marked the same way and the hold lapses with the cache entry.
	if c.profile.GitHubUsername != "" {
		if e, hit := h.cachedForkPushTarget(repoFull, c.profile.GitHubUsername, now); hit && e.archived {
			return contributorOfferHold{
				reason: notOfferedForkArchived,
				detail: "your fork " + e.fork + " is archived, so every push to it is refused; " + forkArchivedFix(false),
				until:  e.at.Add(forkPushTargetCacheTTL),
			}, true
		}
	}
	if until, held := h.reclaimCooldownUntil(identityOf(c), itemKey, now); held {
		return contributorOfferHold{
			reason: notOfferedReclaimCooldown,
			detail: "you released this issue without a pull request recently",
			until:  until,
		}, true
	}
	if co, held := h.contributorCoolOffAt(contributorFlapKey(contributorFlapIdentity(c), itemKey), now); held {
		return contributorOfferHold{
			reason: notOfferedCoolOff,
			detail: "your agent dropped this issue several times",
			until:  co.Until,
		}, true
	}
	h.mu.Lock()
	yanked := h.isYankSelfExcludedKeyLocked(c.profile.ContributorID, itemKey)
	yankedUntil := h.yankExclusions[yankExcludeKeyFor(c.profile.ContributorID, itemKey)]
	h.mu.Unlock()
	if yanked {
		return contributorOfferHold{
			reason: notOfferedYankExclusion,
			detail: "this issue was just moved off your agent",
			until:  yankedUntil,
		}, true
	}
	return contributorOfferHold{}, false
}

// reclaimCooldownUntil is inReclaimCooldownAt with the moment the window ends.
func (h *ContributeWSHub) reclaimCooldownUntil(identity, itemKey string, now time.Time) (time.Time, bool) {
	if !h.inReclaimCooldownAt(identity, itemKey, now) {
		return time.Time{}, false
	}
	h.completedMu.Lock()
	at, ok := h.reclaimCooldowns[reclaimCooldownKey(identity, itemKey)]
	h.completedMu.Unlock()
	if !ok {
		return time.Time{}, true
	}
	return at.Add(h.configuredReclaimCooldown()), true
}

// viewerConnections returns the connections selectTask would judge this
// contributor by: the bare account, plus every connected session of it,
// since leases, reclaim cooldowns and failure streaks are session-scoped.
func (h *ContributeWSHub) viewerConnections(profile *ContributorProfile) []*ContributorConnection {
	base := &ContributorConnection{profile: profile}
	account := accountOf(base)
	if account == "" {
		return nil
	}
	out := []*ContributorConnection{base}
	var sessions []*ContributorConnection
	h.mu.RLock()
	for _, c := range h.connections {
		if c != nil && c.session != "" && accountOf(c) == account {
			sessions = append(sessions, c)
		}
	}
	h.mu.RUnlock()
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].session < sessions[j].session })
	return append(out, sessions...)
}

// markQueueNotOffered tags each row of the viewer's queue that selectTask
// would refuse them, and moves those rows behind the rows they can be given,
// so the top row (NEXT UP) is always one this viewer could be handed. Held
// rows stay last. It mutates items in place (a per-request copy the handler
// owns) and returns it. A nil profile leaves the shared queue unchanged.
func (h *ContributeWSHub) markQueueNotOffered(items []ReadyQueueItem, profile *ContributorProfile, now time.Time) []ReadyQueueItem {
	if h == nil || profile == nil || len(items) == 0 {
		return items
	}
	conns := h.viewerConnections(profile)
	if len(conns) == 0 {
		return items
	}
	marked := false
	for i := range items {
		if items[i].Held {
			continue
		}
		for _, c := range conns {
			hold, held := h.contributorOfferHoldFor(c, items[i].Repo, items[i].identityKey(), now)
			if !held {
				continue
			}
			items[i].NotOfferedReason = hold.reason
			items[i].NotOfferedDetail = hold.detail
			if !hold.until.IsZero() {
				items[i].NotOfferedUntil = hold.until.UTC().Format(time.RFC3339)
			}
			marked = true
			break
		}
	}
	if !marked {
		return items
	}
	rank := func(it ReadyQueueItem) int {
		switch {
		case it.Held:
			return 2
		case it.NotOfferedReason != "":
			return 1
		}
		return 0
	}
	sort.SliceStable(items, func(i, j int) bool { return rank(items[i]) < rank(items[j]) })
	return items
}

// markQueueForViewer applies markQueueNotOffered for the signed-in viewer of
// r, resolved server-side like the label interests, never from a parameter.
func (s *Server) markQueueForViewer(r *http.Request, items []ReadyQueueItem) []ReadyQueueItem {
	if s == nil || s.contributeHub == nil {
		return items
	}
	username := s.resolveViewerUsername(r)
	if username == "" {
		return items
	}
	return s.contributeHub.markQueueNotOffered(items, findContributor(username), time.Now())
}
