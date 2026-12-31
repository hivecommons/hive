package dashboard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The contributor round-robin's wiring into the two hand-out paths
// (hivecommons/hive#26265). contributor_rotation.go keeps the turns; this file
// is where the websocket relay selection and the REST role-work lane ask it.
//
// Relay path: selectTask marks the asking connection as waiting once the
// worker-level gates passed, asks about each candidate in the selection's own
// order, books the hand-out at the commit, and settles when the `ready` is
// answered (a hand-out that did not ship is undone; an ask that took nothing
// is a decline).
//
// REST lane: a worker that lists the lane with its instance is waiting; the
// claim endpoint asks about the claimed item and answers `withheld` when it is
// another contributor's turn; a granted claim books the hand-out.

const (
	// rotationSourceRework is the rotation's one name for PR work, whichever
	// lane source listed it (fix_ci, fix_review, rework_author_owned).
	rotationSourceRework = "rework"
	// rotationSourceReview is the rotation's name for a head on the reviewer
	// lane (hivecommons/hive#26271). It is not rework: no contributor is
	// preferred for it.
	rotationSourceReview = "review"
	// rotationAsksPerTurn is how many times an idle worker should ask within
	// one turn bound, so a turn kept for it is taken well inside the bound:
	// the retry hint is the bound divided by this.
	rotationAsksPerTurn = 3
	// rotationMinRetryAfter is the least retry hint.
	rotationMinRetryAfter = 5 * time.Second
	// laneClaimStatusWithheld is the claim endpoint's answer for an item kept
	// for another contributor.
	laneClaimStatusWithheld = "withheld"
)

// rotationStatePathOverride replaces the state file's path in tests. It is an
// atomic because the write and the read live on different goroutines: a test
// helper sets it from the test goroutine, while a cleanupLoop leaked by an
// earlier test's hub (NewContributeWSHub starts one that ticks for 30s and
// forgets stale connections) can lazily build the store from its own — the
// dashboard shuffle lane caught the unsynchronized pair as a data race
// (rotationTwoContributors writing vs rotationStatePath reading). Production
// never stores anything; the nil default is the unset state.
var rotationStatePathOverride atomic.Pointer[string]

// rotationStatePath resolves the durable state file: beside the lane claim
// ledger in the contributors data directory when that exists, else "" (the
// rotation then lives in memory and starts over with the process).
func rotationStatePath() string {
	if v := rotationStatePathOverride.Load(); v != nil && *v != "" {
		return *v
	}
	dir := getContributorsDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return filepath.Join(dir, rotationStateFileName)
}

// contributorRotationStore returns the server's turn-keeper, built on first
// use from the durable state.
func (s *Server) contributorRotationStore() *contributorRotation {
	if s == nil {
		return nil
	}
	s.rotationOnce.Do(func() {
		s.rotation = newContributorRotation(rotationStatePath())
	})
	return s.rotation
}

// rotationConfig reads the live settings and whether the turn-keeper is in use:
// the round-robin is on, or a model preference is set. The simple workflow
// switches the round-robin off and keeps the preference.
func (s *Server) rotationConfig() (rotationSettings, bool) {
	cfg := s.laneConfig()
	if cfg == nil {
		return rotationSettings{}, false
	}
	shared := cfg.Contribute.ContributorRoundRobinEnabled()
	return rotationSettings{
		TurnPassAfter:    cfg.Contribute.EffectiveRoundRobinTurnPassAfter(),
		ContinuityWindow: cfg.Contribute.EffectiveRoundRobinContinuityWindow(),
		ModelPreference:  cfg.HubView().ContributeModelPreference,
		PreferenceOnly:   !shared,
	}, shared || len(cfg.HubView().ContributeModelPreference) > 0
}

// rotationRetryAfter is how soon an idle worker should ask again while other
// contributors are waiting on its lane.
func rotationRetryAfter(bound time.Duration) time.Duration {
	return max(bound/rotationAsksPerTurn, rotationMinRetryAfter)
}

// rotationWithheldSentence is the plain-language reason a withheld worker is
// told.
func rotationWithheldSentence(v rotationVerdict) string {
	until := ""
	if !v.Until.IsZero() {
		until = " until " + v.Until.UTC().Format(time.RFC3339) + " at the latest"
	}
	if v.Reason == rotationWithheldContinuity {
		return "kept for contributor " + v.For + ", who opened this pull request or last worked it and has a worker waiting" + until
	}
	if v.Reason == rotationWithheldModel {
		return "kept for a worker on a model this hive prefers: " + v.For + " has one waiting" + until
	}
	return "another contributor's turn: new work is shared in turn across contributors, and this item is reserved for " + v.For + ", who has a worker waiting" + until
}

// rotationIssueItem is an actionable issue as the rotation reads it. urgent is
// rotationPriorityItem's answer: a priority item is never kept for a turn.
func rotationIssueItem(repo, key string, urgent bool) rotationItem {
	return rotationItem{Key: key, Repo: repo, Source: clankerLaneSourceIssue, Urgent: urgent}
}

// rotationOtherRoles lists the other roles with a worker on a more preferred
// model than rank that could take this issue: every relay with no role, and a
// role whose lane is the issue lane and holds the issue. It runs outside the
// turn-keeper's lock, because the role match reads the stage store.
func (s *Server) rotationOtherRoles(role string, rank int, repo string, issue map[string]any) []string {
	if s == nil || issue == nil {
		return nil
	}
	matcher := &ContributeWSHub{server: s}
	var out []string
	for _, other := range s.contributorRotationStore().rolesAhead(role, rank) {
		if other == "" || (resolveClankerLane(s.laneConfig(), other).Kind == clankerLaneIssues &&
			matcher.issueMatchesAgentRole(other, repo, issue)) {
			out = append(out, other)
		}
	}
	return out
}

// rotationPriorityItem asks the hive's ONE priority-items classifier
// (priorityClassifier, hivecommons/hive#26224) whether an item is a priority
// item: starred by a counted role, an end-user customer's issue, or wearing a
// high-priority label. The rotation holds no definition of its own; with
// hub.priority_items off nothing is a priority item here either. prio is the
// classifier of the current ask, built once (priorityClassifier is built per
// use, not per item).
func (s *Server) rotationPriorityItem(prio *ghpkg.PriorityItemClassifier, repo string, number int, labels []string, endUser bool) bool {
	if !prio.Active() {
		return false
	}
	return len(prio.Reasons(number, labels, endUser, repo, s.canonicalLaneRepo(repo))) > 0
}

// rotationReworkItem is a pull request's rework as the rotation reads it:
// continuity favours its author and whoever worked it last on this lane,
// from the moment it came back.
// urgent is the priority-items verdict for the pull request.
func (s *Server) rotationReworkItem(role, repo string, number int, author string, since time.Time, urgent bool) rotationItem {
	item := rotationItem{Key: fixqueue.Key(repo, number), Repo: repo, Source: rotationSourceRework, Since: since, Urgent: urgent}
	if author = strings.TrimSpace(author); author != "" {
		item.Preferred = append(item.Preferred, author)
	}
	if last, ok := s.contributorRotationStore().LastWorker(role, item.Key); ok && !strings.EqualFold(last, author) {
		item.Preferred = append(item.Preferred, last)
	}
	return item
}

// rotationFixItem builds the rotation's view of a fix-queue item from the
// stage record that describes its pull request.
func (h *ContributeWSHub) rotationFixItem(role string, it fixqueue.Item, prio *ghpkg.PriorityItemClassifier) rotationItem {
	repo := h.canonicalRepoKey(it.Repo)
	author, since := strings.TrimSpace(it.Author), it.OpenedAt
	if rec, ok := h.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number)); ok {
		author = nonEmpty(author, rec.Author)
		if !rec.EnteredAt.IsZero() {
			since = rec.EnteredAt
		}
	}
	// A fix-queue item carries no labels: a star is what can mark it.
	item := h.server.rotationReworkItem(role, repo, it.Number, author, since,
		h.server.rotationPriorityItem(prio, repo, it.Number, nil, false))
	// The contributor a fix is queued for is one of the PR's own.
	if owner := strings.TrimSpace(it.Owner); owner != "" && !strings.EqualFold(owner, author) {
		item.Preferred = append(item.Preferred, owner)
	}
	return item
}

// rotationReworkAcrossRoles adds to a pull request's rework the other roles
// with a more preferred model than rank, and which of their idle relays could
// push the fix. A lane whose items are issues lists every returned pull
// request; a relay with no role is served from the fix queue, or handed a
// stale draft as its issue, so it counts when queued says one of the two
// holds. It may read GitHub (takeableFixes): call it
// outside the turn-keeper's lock. ctx bounds every read the probe makes, so
// one deadline covers a whole pass of them; a relay not read in time counts
// as unable to push, exactly as a PR not read in time counts as untakeable.
func (h *ContributeWSHub) rotationReworkAcrossRoles(ctx context.Context, item *rotationItem, role string, rank int, it fixqueue.Item, queued bool) {
	cfg := h.server.laneConfig()
	for _, other := range h.server.contributorRotationStore().rolesAhead(role, rank) {
		if (other == "" && queued) || (other != "" && resolveClankerLane(cfg, other).Kind == clankerLaneIssues) {
			item.OtherRoles = append(item.OtherRoles, other)
		}
	}
	if cfg == nil || len(item.OtherRoles) == 0 {
		return
	}
	var ahead []*ContributorConnection
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		model, other := c.model, normalizeAgentRole(c.role)
		c.mu.Unlock()
		if slices.Contains(item.OtherRoles, other) && config.ModelPreferenceRank(model, cfg.HubView().ContributeModelPreference) < rank {
			ahead = append(ahead, c)
		}
	}
	h.mu.RUnlock()
	item.OtherWorkers = map[string]bool{}
	for _, c := range ahead {
		if relaySupportsFixPR(c) && fixTargetIdle(c) && len(h.takeableFixesCtx(ctx, c, []fixqueue.Item{it})) > 0 {
			item.OtherWorkers[relayRotationWorker(c)] = true
		}
	}
}

// ── Relay path ──────────────────────────────────────────────────────────────

// relayRotationPass is what one `ready` carries through selection.
type relayRotationPass struct {
	// role is the lane the connection asked on.
	role string
	// model is what the connection runs, and rank its place in the hive's
	// model preference.
	model string
	rank  int
	// asked: the worker-level gates passed and the connection is waiting.
	asked bool
	// withheld counts candidates kept from this ready for another
	// contributor; first is the first such verdict.
	withheld int
	first    rotationVerdict
	// grant is the hand-out booked on this ready, if any.
	grant   rotationGrant
	granted bool
}

// relayRotationWorker names one connection among the rotation's workers.
func relayRotationWorker(c *ContributorConnection) string {
	if c.connID != "" {
		return "relay:" + c.connID
	}
	return fmt.Sprintf("relay:%s:%p", identityOf(c), c)
}

func relayRotationLogin(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	return c.profile.GitHubUsername
}

// rotationOn returns the turn-keeper and its settings when the round-robin
// applies to c, else nil.
func (h *ContributeWSHub) rotationOn(c *ContributorConnection) (*contributorRotation, rotationSettings) {
	if h == nil || h.server == nil || relayRotationLogin(c) == "" {
		return nil, rotationSettings{}
	}
	cfg, on := h.server.rotationConfig()
	if !on {
		return nil, rotationSettings{}
	}
	return h.server.contributorRotationStore(), cfg
}

func (c *ContributorConnection) rotationPassRef() *relayRotationPass {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rotationPass
}

// rotationRelayBegin opens the rotation's record of one `ready` and returns
// it for rotationRelaySettle.
func (h *ContributeWSHub) rotationRelayBegin(c *ContributorConnection) *relayRotationPass {
	if c == nil {
		return nil
	}
	pass := &relayRotationPass{role: normalizeAgentRole(c.role)}
	_, cfg := h.rotationOn(c)
	c.mu.Lock()
	pass.model = c.model
	pass.rank = config.ModelPreferenceRank(c.model, cfg.ModelPreference)
	c.rotationPass = pass
	c.mu.Unlock()
	return pass
}

// rotationRelayForget drops a connection from the waiting workers: it closed,
// or it was handed work outside a `ready`.
func (h *ContributeWSHub) rotationRelayForget(c *ContributorConnection) {
	if h == nil || h.server == nil || c == nil {
		return
	}
	if _, on := h.server.rotationConfig(); !on {
		return
	}
	h.server.contributorRotationStore().Forget(normalizeAgentRole(c.role), relayRotationWorker(c))
}

// rotationRelayAsk marks c as an idle, eligible worker asking for work. It
// is called from the selection pass after every worker-level gate (role
// grant, tier limits, quota hold, failure streak) let the connection through.
func (h *ContributeWSHub) rotationRelayAsk(c *ContributorConnection, now time.Time) {
	h.rotationRelayAskFor(c, nil, now)
}

// rotationRelayAskFixOnly marks c as an idle, eligible worker asking for
// rework only: a `ready` with fix_only (hivecommons/hive#22785) takes no
// issue, so its contributor waits on rework alone and only a rework item can
// be reserved for it off the back of that ask. A relay that cannot run
// fix-pr tasks takes nothing at all on that ready and is not waiting for
// anything.
func (h *ContributeWSHub) rotationRelayAskFixOnly(c *ContributorConnection, now time.Time) {
	if !relaySupportsFixPR(c) {
		return
	}
	h.rotationRelayAskFor(c, []string{rotationSourceRework}, now)
}

// rotationRelayAskFor is the shared body of the two asks. sources nil means
// the worker takes every lane source; a relay that cannot run fix-pr tasks
// never takes rework however it asked.
func (h *ContributeWSHub) rotationRelayAskFor(c *ContributorConnection, sources []string, now time.Time) {
	rot, _ := h.rotationOn(c)
	pass := c.rotationPassRef()
	if rot == nil || pass == nil {
		return
	}
	ask := rotationAsk{Role: pass.role, Worker: relayRotationWorker(c), Login: relayRotationLogin(c), Sources: sources, Rank: pass.rank, Model: pass.model}
	if sources == nil && !relaySupportsFixPR(c) {
		ask.Sources = []string{clankerLaneSourceIssue}
	}
	if scope := acknowledgedRepoScope(c); scope.restricts() {
		cfg := h.server.laneConfig()
		ask.Repo = func(repo string) bool { return laneReworkRepoInScope(cfg, scope, repo) }
	}
	rot.Ask(ask, now)
	pass.asked = true
}

// rotationRelayAskReview marks a reviewer relay as an idle, eligible worker
// on the reviewer lane (hivecommons/hive#26271). Like the REST reviewer
// listing it takes every source, and repo says which repositories' heads it
// may be handed: its repository scope and its review.external_verdicts grant.
func (h *ContributeWSHub) rotationRelayAskReview(c *ContributorConnection, repo func(string) bool, now time.Time) {
	rot, _ := h.rotationOn(c)
	pass := c.rotationPassRef()
	if rot == nil || pass == nil {
		return
	}
	rot.Ask(rotationAsk{Role: pass.role, Worker: relayRotationWorker(c), Login: relayRotationLogin(c), Repo: repo}, now)
	pass.asked = true
}

// rotationRelayVerdict asks whether c may take item on this `ready`, and
// counts a refusal on the pass.
func (h *ContributeWSHub) rotationRelayVerdict(c *ContributorConnection, item rotationItem, now time.Time) rotationVerdict {
	rot, cfg := h.rotationOn(c)
	pass := c.rotationPassRef()
	if rot == nil || pass == nil {
		return rotationVerdict{}
	}
	cfg.AskerRank = pass.rank
	v := rot.Decide(pass.role, relayRotationLogin(c), item, cfg, now)
	if v.Withheld {
		if pass.withheld == 0 {
			pass.first = v
		}
		pass.withheld++
	}
	return v
}

// rotationRelayGrant books the hand-out of item to c. A second hand-out
// booked on the same `ready` (a rescan after a claim refused at commit, or a
// fix served after an issue could not be) replaces the first, which did not
// ship.
func (h *ContributeWSHub) rotationRelayGrant(c *ContributorConnection, item rotationItem, continuity bool, now time.Time) {
	rot, _ := h.rotationOn(c)
	pass := c.rotationPassRef()
	if rot == nil || pass == nil {
		return
	}
	if pass.granted {
		rot.Undo(pass.grant)
	}
	pass.grant = rot.Grant(pass.role, relayRotationWorker(c), relayRotationLogin(c), item, continuity, now)
	pass.granted = true
}

// rotationRelayUngrant takes back the hand-out booked on this `ready` after
// its claim was refused at commit. The relay scans again, behind every relay
// that waits for the selection lock: until then it is idle, and what was kept
// for it stays kept. Call it with the selection lock held.
func (h *ContributeWSHub) rotationRelayUngrant(c *ContributorConnection) {
	rot, _ := h.rotationOn(c)
	pass := c.rotationPassRef()
	if rot == nil || pass == nil || !pass.granted {
		return
	}
	rot.Undo(pass.grant)
	pass.granted = false
}

// betterFixTarget reports whether a pushed fix goes to c rather than to cur,
// two relays that may both take it. Without a model preference the fresher one
// wins. With one, a relay with a free fix slot comes before a full one, which
// could not be handed anything, then an idle relay before a busy one, then the
// more preferred model, then the fresher.
func (h *ContributeWSHub) betterFixTarget(c, cur *ContributorConnection, fresher bool) bool {
	if h.server == nil {
		return fresher
	}
	cfg, on := h.server.rotationConfig()
	if !on || len(cfg.ModelPreference) == 0 {
		return fresher
	}
	if room := h.fixTargetHasRoom(c); room != h.fixTargetHasRoom(cur) {
		return room
	}
	if idle := fixTargetIdle(c); idle != fixTargetIdle(cur) {
		return idle
	}
	if rank, curRank := h.server.modelPreferenceRank(relayModel(c)), h.server.modelPreferenceRank(relayModel(cur)); rank != curRank {
		return rank < curRank
	}
	return fresher
}

// fixTargetHasRoom reports whether c has a free slot for a pushed fix, by the
// limits the scheduler applies to it: the whole capacity when it runs nothing,
// the slots beside its primary session otherwise.
func (h *ContributeWSHub) fixTargetHasRoom(c *ContributorConnection) bool {
	limit := h.fixCapacity(c)
	slots := limit.Slots()
	if fixTargetIdle(c) {
		slots = limit.BoundarySlots()
	}
	return h.connectionHeldFixes(c) < slots
}

// relayModel is the model a connection runs.
func relayModel(c *ContributorConnection) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.model
}

// logPushedFix records which model got a fix pushed outside a `ready`, as
// rotationRelaySettle does for the hand-outs that answer one.
func (h *ContributeWSHub) logPushedFix(c *ContributorConnection, msg WSMessage) {
	if h.server == nil {
		return
	}
	cfg, on := h.server.rotationConfig()
	if !on || len(cfg.ModelPreference) == 0 {
		return
	}
	model := relayModel(c)
	h.server.logPreferredHandOut(normalizeAgentRole(c.role), msg.Repo, msg.Number, relayRotationLogin(c), model, h.server.modelPreferenceRank(model))
}

// rotationUnkeep ends what is kept of an issue the live check refused.
func (h *ContributeWSHub) rotationUnkeep(key string) {
	if h == nil || h.server == nil {
		return
	}
	if _, on := h.server.rotationConfig(); on {
		h.server.contributorRotationStore().Unkeep(key)
	}
}

// rotationUnkeepFix ends what is kept of a queued fix the dispatch check
// dropped: it was not on offer to anybody, so no preferred model left it
// untaken.
func (h *ContributeWSHub) rotationUnkeepFix(it fixqueue.Item) {
	h.rotationUnkeep(fixqueue.Key(h.canonicalRepoKey(it.Repo), it.Number))
}

// rotationRelaySettle closes the rotation's record of one `ready` once its
// answer is known, and returns the answer (with a retry hint and the turn's
// reason when the connection is waiting on other contributors).
func (h *ContributeWSHub) rotationRelaySettle(c *ContributorConnection, pass *relayRotationPass, result *WSMessage, now time.Time) *WSMessage {
	if c == nil || pass == nil {
		return result
	}
	c.mu.Lock()
	// A later selection on the same connection (a yank reassignment crossing
	// a `ready`) keeps its own record.
	if c.rotationPass == pass {
		c.rotationPass = nil
	}
	c.mu.Unlock()
	rot, cfg := h.rotationOn(c)
	if rot == nil {
		return result
	}
	worker := relayRotationWorker(c)
	// A reviewer relay's hand-out is its clanker_review_assign frame
	// (hivecommons/hive#26271).
	delivered := result != nil && (result.Type == "task_assign" || result.Type == clankerReviewAssignType)
	if pass.granted && !delivered {
		rot.Undo(pass.grant)
	}
	if delivered {
		// Whatever it was handed (new work in turn, or a fix its own queue
		// held), the connection is no longer idle.
		rot.Forget(pass.role, worker)
		if len(cfg.ModelPreference) > 0 && result.Type == "task_assign" {
			h.server.logPreferredHandOut(pass.role, result.Repo, result.Number, relayRotationLogin(c), pass.model, pass.rank)
		}
		return result
	}
	if !pass.asked {
		// A worker-level gate refused the ready: not an eligible worker.
		rot.Forget(pass.role, worker)
		return result
	}
	if result == nil || result.Type != "task_unavailable" ||
		(result.Reason != taskUnavailableNoMatchingWork && result.Reason != taskUnavailableQueueEmpty && result.Reason != taskUnavailableFixOnlyNoFix) {
		// A hand-out that failed on the way (a lease that did not persist, a
		// token that did not mint) says nothing about what the worker would
		// take: it keeps its call on what is reserved for its contributor.
		return result
	}
	// It looked at everything and took nothing: what was reserved for its
	// contributor passes on. fix_only_no_fix is the fix-only ready's version
	// of the same answer: the rework queue is that relay's whole world, and
	// it left it empty-handed too (hivecommons/hive#26265 review).
	rot.Declined(pass.role, worker)
	if pass.withheld > 0 || len(cfg.ModelPreference) > 0 || rot.ShouldAskSoon(pass.role, relayRotationLogin(c), cfg.TurnPassAfter, now) {
		// Ask again inside the turn bound instead of backing off: an item
		// reserved for this contributor is only worth something if one of
		// its workers comes back for it in time.
		result.RetryAfterS = int(rotationRetryAfter(cfg.TurnPassAfter) / time.Second)
	}
	if pass.withheld > 0 && result.Message == "" {
		result.Message = rotationWithheldSentence(pass.first)
	}
	return result
}

// issueHeldByAnyone reports whether an unexpired lease or a live ledger claim
// names the issue, whoever holds it. Selection asks it about a candidate that
// already passed the hold filter, which withholds every lease, live task and
// ledger claim, the contributor's own included (#29086, #29114), so a hold
// reaches here only when one was recorded between that filter and this
// question. Such work is already started: the round-robin does not deal it to
// somebody else and does not charge a turn for it.
func (h *ContributeWSHub) issueHeldByAnyone(key string, now time.Time) bool {
	if h == nil || key == "" {
		return false
	}
	if h.leasedIssueKeys(now)[key] {
		return true
	}
	if ledger := h.claimsLedger(); ledger != nil {
		if _, held := ledger.Holds("")[key]; held {
			return true
		}
	}
	return false
}

// rotationIssueVerdictFor is the selection pass's question for one issue
// candidate. issue is its record in the enumeration.
func (h *ContributeWSHub) rotationIssueVerdictFor(c *ContributorConnection, repo string, ref worksource.Ref, issue map[string]any, urgent bool, now time.Time) rotationVerdict {
	item := rotationIssueItem(repo, ref.Key(), urgent)
	if rot, _ := h.rotationOn(c); rot != nil {
		if pass := c.rotationPassRef(); pass != nil {
			item.OtherRoles = h.server.rotationOtherRoles(pass.role, pass.rank, repo, issue)
		}
	}
	return h.rotationRelayVerdict(c, item, now)
}

// withoutTurnWithheldFixes drops, from what a relay could take at a `ready`,
// the queued fixes that are another contributor's turn or still kept for the
// pull request's own contributor.
func (h *ContributeWSHub) withoutTurnWithheldFixes(target *ContributorConnection, takeable map[string]fixTake, queued []fixqueue.Item) map[string]fixTake {
	pass := target.rotationPassRef()
	if len(takeable) == 0 || pass == nil {
		return takeable
	}
	if rot, _ := h.rotationOn(target); rot == nil {
		return takeable
	}
	role := normalizeAgentRole(target.role)
	now := time.Now()
	prio := h.server.priorityClassifier()
	// One deadline bounds every across-roles probe this pass makes, as
	// takeableFixes bounds its own: the pass runs under fixDispatchMu, so a
	// fresh budget per item and relay would let a slow forge hold the hub's
	// fix dispatch for as many budgets as there are pairs.
	ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
	defer cancel()
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		if it.Cause.Signature == authorDirectionReason {
			// Only the author's relay is ever offered it (takeableFixes):
			// nobody else could take the turn.
			continue
		}
		item := h.rotationFixItem(role, it, prio)
		h.rotationReworkAcrossRoles(ctx, &item, role, pass.rank, it, true)
		if h.rotationRelayVerdict(target, item, now).Withheld {
			delete(takeable, it.Key())
		}
	}
	return takeable
}

// rotationRelayGrantFixes books a fix dispatch handed to target at a `ready`.
func (h *ContributeWSHub) rotationRelayGrantFixes(target *ContributorConnection, d *fixqueue.Dispatch) {
	rot, cfg := h.rotationOn(target)
	pass := target.rotationPassRef()
	if rot == nil || pass == nil || d == nil || len(d.Items) == 0 {
		return
	}
	now := time.Now()
	item := h.rotationFixItem(pass.role, d.Items[0], h.server.priorityClassifier())
	// An author's recorded direction is the author's own work, like rework
	// inside its continuity window: it spends no turn.
	continuity := d.Items[0].Cause.Signature == authorDirectionReason ||
		rot.Decide(pass.role, relayRotationLogin(target), item, cfg, now).Continuity
	h.rotationRelayGrant(target, item, continuity, now)
}

// ── REST lane ───────────────────────────────────────────────────────────────

// clankerRoleWorkRotation is what a lane page tells its caller about the
// round-robin.
type clankerRoleWorkRotation struct {
	// Enabled is contribute.contributor_round_robin, or a model preference.
	Enabled bool `json:"enabled"`
	// Turn is the contributor whose turn it is: the waiting contributor
	// served least recently. Empty when nobody is waiting.
	Turn string `json:"turn,omitempty"`
	// YourTurn says the caller is that contributor, or that nobody else is
	// waiting.
	YourTurn bool `json:"your_turn"`
	// Waiting is whether this call registered the caller's worker as idle
	// and waiting (it carried an instance and the worker holds no claim).
	Waiting bool `json:"waiting"`
	// TurnPassAfterS is contribute.round_robin_turn_pass_after in seconds;
	// RetryAfterS is how soon an idle worker should list again while other
	// contributors are waiting.
	TurnPassAfterS int `json:"turn_pass_after_s"`
	RetryAfterS    int `json:"retry_after_s"`
}

// laneRotationSources maps a worker's declared lane sources onto the
// rotation's two kinds. nil means every source.
func laneRotationSources(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "*" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		kind := ""
		switch s {
		case "*":
			return nil
		case clankerLaneSourceIssue:
			kind = clankerLaneSourceIssue
		case clankerLaneSourceFixCI, clankerLaneSourceFixReview, clankerLaneSourceRework:
			kind = rotationSourceRework
		}
		if kind != "" && !seen[kind] {
			seen[kind] = true
			out = append(out, kind)
		}
	}
	if out == nil {
		// Only names this hive does not know: the worker takes none of what
		// the rotation shares.
		return []string{}
	}
	return out
}

// laneRotationAsk registers a lane worker's listing as an ask and returns the
// rotation block of the page. A listing without an instance is not an ask:
// the hive cannot tell that worker's polls from its login's others.
// model is what the worker says it runs; empty when it sends none.
func (s *Server) laneRotationAsk(role, login, instance, sources, model string, now time.Time) *clankerRoleWorkRotation {
	return s.laneRotationAskFor(role, login, instance, laneRotationSources(sources), nil, model, s.modelPreferenceRank(model), now)
}

// laneReviewRotationAsk is laneRotationAsk for the reviewer lane
// (hivecommons/hive#26271). The worker waits only for heads in repositories
// the login's review.external_verdicts grant covers, so a login with no grant
// for a repository is never kept a turn on that repository's heads. A
// reviewer worker takes every source: the `sources` parameter is not read.
func (s *Server) laneReviewRotationAsk(role, login, instance string, now time.Time) *clankerRoleWorkRotation {
	cfg := s.laneConfig()
	granted := func(repo string) bool {
		if cfg == nil {
			return false
		}
		ok, _ := cfg.Review.ExternalVerdicts.Allowed(login, repo, cfg.ManagedRepos())
		return ok
	}
	return s.laneRotationAskFor(role, login, instance, nil, granted, "", 0, now)
}

// laneRotationAskFor is the shared body of the two asks. sources nil means
// every lane source; repo nil means every repository.
func (s *Server) laneRotationAskFor(role, login, instance string, sources []string, repo func(string) bool, model string, rank int, now time.Time) *clankerRoleWorkRotation {
	cfg, on := s.rotationConfig()
	if !on {
		return nil
	}
	rot := s.contributorRotationStore()
	out := &clankerRoleWorkRotation{
		Enabled:        true,
		TurnPassAfterS: int(cfg.TurnPassAfter / time.Second),
		RetryAfterS:    int(rotationRetryAfter(cfg.TurnPassAfter) / time.Second),
	}
	instance = strings.TrimSpace(instance)
	if instance != "" && clankerLaneInstanceRE.MatchString(instance) {
		holder := laneClaimHolder(login, instance)
		worker := "lane:" + holder
		if s.laneWorkerCannotClaim(role, login, holder) {
			// It is working an item, or its login's fleet is at the grant's
			// max_runners: not an idle worker that could take anything.
			rot.Forget(role, worker)
		} else {
			rot.Ask(rotationAsk{Role: role, Worker: worker, Login: login, Sources: sources, Repo: repo, Polls: true, Rank: rank, Model: model}, now)
			out.Waiting = true
		}
	}
	for _, lane := range rot.Snapshot(cfg.TurnPassAfter, now) {
		if lane.Role == role {
			out.Turn = lane.Turn
		}
	}
	out.YourTurn = out.Turn == "" || out.Turn == rotationLogin(login)
	return out
}

// laneWorkerCannotClaim reports whether a lane worker's next claim would be
// refused at_cap whatever the item: the instance already holds a claim, or the
// login's whole fleet holds the grant's max_runners. Such a worker is not
// eligible, so it must not hold a turn.
func (s *Server) laneWorkerCannotClaim(role, login, holder string) bool {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return false
	}
	if claims.CountByHolder(role, holder) >= s.clankerLaneCapacity(login, role) {
		return true
	}
	fleet := s.clankerGrantMaxRunners(login, role)
	return fleet > 0 && claims.CountByLogin(role, login) >= fleet
}

// laneRotationItem is a lane item as the rotation reads it for a worker on
// model: an actionable issue, or else a pull request described by its stage
// record. A rework's across-roles probe may read GitHub: call it outside the
// fixer exclusion lock (see the role-work claim).
func (s *Server) laneRotationItem(ctx context.Context, role, model, repo string, number int) rotationItem {
	key := fixqueue.Key(repo, number)
	isIssue, urgent := false, false
	issueRepo, issueRecord := "", map[string]any(nil)
	prio := s.priorityClassifier()
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status != nil {
		want := normalizeClankerLaneRepo(repo)
		for _, r := range status.Repos {
			if normalizeClankerLaneRepo(r.Full) != want {
				continue
			}
			forEachActionableIssue(nil, "", r.Full, r.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
				if ref.Number == number {
					isIssue = true
					issueRepo, issueRecord = r.Full, issue
					key = ref.Key()
					urgent = s.rotationPriorityItem(prio, r.Full, number, stringSliceFromAny(issue["labels"]), actionableIssueRankFromMap(issue).EndUser)
				}
			})
		}
	}
	if isIssue {
		item := rotationIssueItem(repo, key, urgent)
		item.OtherRoles = s.rotationOtherRoles(role, s.modelPreferenceRank(model), issueRepo, issueRecord)
		return item
	}
	author, since := "", time.Time{}
	if s.contributeHub != nil {
		if rec, ok := s.contributeHub.stageStoreOrShared().Get(stagelabels.Key(repo, number)); ok {
			author, since = rec.Author, rec.EnteredAt
		}
	}
	// A claim names only the pull request: a star is what can mark it here.
	item := s.rotationReworkItem(role, repo, number, author, since, s.rotationPriorityItem(prio, repo, number, nil, false))
	if hub := s.contributeHub; hub != nil {
		// The head the lanes list, so the probe's nothing-to-push check can
		// lift a record the pull request has moved off (takeableFixes reads
		// it per relay; a claim that names no head keeps every record).
		it := fixqueue.Item{Repo: repo, Number: number, Author: author, HeadSHA: s.lanePRHead(ctx, repo, number)}
		probeCtx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
		defer cancel()
		queued := hub.fixQueueHolds(it.Key())
		if !queued && hub.draftOfferedAsIssue(repo, number) {
			// A relay with no role can take the draft as its issue. A lent key
			// does not count: it cannot finish a draft (takeableFixes).
			queued, it.Cause.Signature = true, finishDraftReason
		}
		hub.rotationReworkAcrossRoles(probeCtx, &item, role, s.modelPreferenceRank(model), it, queued)
	}
	return item
}

// laneReviewRotationItem is a reviewer-lane head as the rotation reads it
// (hivecommons/hive#26271). It names NO preferred contributor: continuity
// keeps rework for a pull request's author, and a review must never be kept
// for the author. A claim names only the pull request, so a star is what can
// mark it urgent here, as in laneRotationItem.
func (s *Server) laneReviewRotationItem(repo string, number int) rotationItem {
	return s.reviewRotationItem(s.priorityClassifier(), repo, number)
}

// reviewRotationItem is laneReviewRotationItem with the ask's priority
// classifier, built once for a walk over the review queue. A nil classifier
// marks nothing urgent.
func (s *Server) reviewRotationItem(prio *ghpkg.PriorityItemClassifier, repo string, number int) rotationItem {
	return rotationItem{
		Key:    fixqueue.Key(repo, number),
		Repo:   repo,
		Source: rotationSourceReview,
		Urgent: s.rotationPriorityItem(prio, repo, number, nil, false),
	}
}

// laneRotationVerdict asks whether a worker of login on model may claim an
// issue-lane item now.
func (s *Server) laneRotationVerdict(role, login, model string, item rotationItem, now time.Time) rotationVerdict {
	cfg, on := s.rotationConfig()
	if !on {
		return rotationVerdict{}
	}
	cfg.AskerRank = config.ModelPreferenceRank(model, cfg.ModelPreference)
	return s.contributorRotationStore().Decide(role, login, item, cfg, now)
}

// laneRotationGranted books a claim the lane granted.
func (s *Server) laneRotationGranted(role, login, holder, model string, number int, item rotationItem, continuity bool, now time.Time) {
	cfg, on := s.rotationConfig()
	if !on {
		return
	}
	s.contributorRotationStore().Grant(role, "lane:"+holder, login, item, continuity, now)
	if len(cfg.ModelPreference) > 0 && item.Source != rotationSourceReview {
		s.logPreferredHandOut(role, item.Repo, number, login, model, config.ModelPreferenceRank(model, cfg.ModelPreference))
	}
}

// modelPreferenceRank is model's place in the hive's model preference.
func (s *Server) modelPreferenceRank(model string) int {
	cfg, _ := s.rotationConfig()
	return config.ModelPreferenceRank(model, cfg.ModelPreference)
}

// logPreferredHandOut records which model got an item while a model preference
// is set, in the log and for GET /api/config/model-preference. rank counts from 0, the most preferred group.
func (s *Server) logPreferredHandOut(role, repo string, number int, login, model string, rank int) {
	s.logger.Info("[contribute] work handed out by model preference",
		"role", role, "repo", repo, "number", number, "login", login, "model", model, "rank", rank)
	cfg, _ := s.rotationConfig()
	s.contributorRotationStore().noteHandOut(modelPreferenceHandOut{
		At: time.Now().UTC().Format(time.RFC3339), Role: role, Repo: repo, Number: number, Login: login,
		Model: model, Group: modelPreferenceGroup(rank, len(cfg.ModelPreference)),
	})
}

// ── Status payload ──────────────────────────────────────────────────────────

// FrontendContributorRotation is the round-robin as the dashboard reads it on
// the status payload, beside clankerAgents (the "All agents" rows).
type FrontendContributorRotation struct {
	// Enabled is contribute.contributor_round_robin, or a model preference.
	Enabled bool `json:"enabled"`
	// TurnPassAfterS and ContinuityWindowS are the two bounds in seconds.
	TurnPassAfterS    int `json:"turnPassAfterS"`
	ContinuityWindowS int `json:"continuityWindowS"`
	// Lanes are the role lanes that have handed out work in turn or have a
	// worker waiting.
	Lanes []FrontendContributorRotationLane `json:"lanes"`
}

// FrontendContributorRotationLane is one role lane's rotation.
type FrontendContributorRotationLane struct {
	// Role is the agent role; empty for ordinary relays that hold no role.
	Role string `json:"role"`
	// Turn is the contributor whose turn it is; empty when no contributor
	// has an idle worker waiting.
	Turn         string                           `json:"turn,omitempty"`
	Contributors []FrontendContributorRotationRow `json:"contributors"`
}

// FrontendContributorRotationRow is one contributor's standing on a lane.
type FrontendContributorRotationRow struct {
	Login string `json:"login"`
	// Given counts new items handed to the contributor in turn.
	Given int `json:"given"`
	// Continued counts rework handed to it as the pull request's own
	// contributor, which spends no turn.
	Continued int `json:"continued"`
	// Passed counts turns it did not take: an item reserved for it that its
	// worker declined, or that lapsed at the turn bound.
	Passed int `json:"passed"`
	// InFlight counts the contributor's runners on this role that report an
	// item now (the same rows clankerAgents lists).
	InFlight int `json:"inFlight"`
	// IdleWorkers counts its workers that asked for work within the turn
	// bound and were given nothing.
	IdleWorkers int `json:"idleWorkers"`
	// Reserved counts the items kept for it right now, each until one of
	// its idle workers takes it or the turn bound passes.
	Reserved int `json:"reserved"`
	// Turn marks the contributor whose turn it is.
	Turn bool `json:"turn"`
	// LastGivenAt is when it was last handed a new item (RFC3339).
	LastGivenAt string `json:"lastGivenAt,omitempty"`
}

// contributorRotationStatus builds the payload block from the turn-keeper and
// the live runner rows. It takes only the rotation's own lock.
func (s *Server) contributorRotationStatus(now time.Time, agents []FrontendClankerAgent) *FrontendContributorRotation {
	if s == nil || s.laneConfig() == nil {
		return nil
	}
	cfg, on := s.rotationConfig()
	out := &FrontendContributorRotation{
		Enabled:           on,
		TurnPassAfterS:    int(cfg.TurnPassAfter / time.Second),
		ContinuityWindowS: int(cfg.ContinuityWindow / time.Second),
		Lanes:             []FrontendContributorRotationLane{},
	}
	if !on {
		return out
	}
	inFlight := map[string]int{}
	for _, a := range agents {
		if len(a.Items) > 0 {
			inFlight[normalizeAgentRole(a.Role)+"\x00"+rotationLogin(a.Login)]++
		}
	}
	for _, lane := range s.contributorRotationStore().Snapshot(cfg.TurnPassAfter, now) {
		row := FrontendContributorRotationLane{Role: lane.Role, Turn: lane.Turn, Contributors: []FrontendContributorRotationRow{}}
		for _, c := range lane.Contributors {
			r := FrontendContributorRotationRow{
				Login: c.Login, Given: c.Given, Continued: c.Continued, Passed: c.Passed,
				InFlight: inFlight[lane.Role+"\x00"+c.Login], IdleWorkers: c.IdleWorkers, Reserved: c.Reserved,
				Turn: lane.Turn != "" && lane.Turn == c.Login,
			}
			if !c.LastGivenAt.IsZero() {
				r.LastGivenAt = c.LastGivenAt.UTC().Format(time.RFC3339)
			}
			row.Contributors = append(row.Contributors, r)
		}
		out.Lanes = append(out.Lanes, row)
	}
	return out
}
