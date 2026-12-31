package automerge

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prgate"
)

// While a train pull request is open (hivecommons/hive#26761): its members
// are parked before any lane gate, no lane refreshes them, and every lane
// pass checks on the train itself. The train used to be read only when a
// member reached the merge point, so a member the lanes skipped earlier left
// it unread, and a member that got evaluated could be refreshed.

// trainHoldTransport is where the rest of the hive asks about an open train
// pull request (hgithub.Client.TrainHold).
type trainHoldTransport interface {
	SetOpenTrain(repo, base string, number int, members map[int]string)
}

// publishOpenTrain tells the client which train pull request is open on the
// session key's base; a nil session clears it. The caller holds the train
// state's lock; the client's own lock is taken inside it, never the reverse.
func (c *Engine) publishOpenTrain(key string, s *trainPRSession) {
	t, ok := c.transport.(trainHoldTransport)
	if !ok {
		return
	}
	repo, base, ok := strings.Cut(key, "#")
	if !ok {
		return
	}
	if s == nil {
		t.SetOpenTrain(repo, base, 0, nil)
		return
	}
	heads := make(map[int]string, len(s.Members))
	for _, m := range s.Members {
		heads[m.PR] = m.Head
	}
	t.SetOpenTrain(repo, base, s.Number, heads)
}

// trainServingTransport is where the dashboard reads what the engine does
// on a base (hgithub.Client.TrainLive).
type trainServingTransport interface {
	SetTrainServing(repo, base string, served bool, why string, batch int)
	SetTrainChoice(repo, base, sentence string)
}

// publishTrainServing tells the client, on every lane pass, whether this
// engine serves the base with train pull requests, why not, and the batch
// size it uses. The Activity Monitor and Settings show that answer, so a
// saved setting the engine has not picked up cannot read as on
// (hivecommons/hive#27656).
func (c *Engine) publishTrainServing(owner, repo, base string) {
	t, ok := c.transport.(trainServingTransport)
	if !ok {
		return
	}
	why := c.trainPRNotServedWhy(owner, repo, base)
	t.SetTrainServing(owner+"/"+repo, base, why == "", why, c.trainPRPolicy().batchSize())
	choice := ""
	if c.trainPRNotCoveredWhy(owner, repo, base) == "" {
		_, choice = c.trainChoice(owner, repo, base)
	}
	t.SetTrainChoice(owner+"/"+repo, base, choice)
}

// trainPRHoldReason is the park reason of a member of an open train pull
// request, "" for any other pull request. With a head, only the head the
// train carries counts: one its author moved is evaluated as usual while the
// train is voided.
func (c *Engine) trainPRHoldReason(owner, repo string, number int, head string) string {
	if c == nil || number <= 0 {
		return ""
	}
	prefix := strings.ToLower(owner+"/"+repo) + "#"
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	for key, s := range st.sessions {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		for i, m := range s.Members {
			if m.PR == number && (head == "" || strings.EqualFold(head, m.Head)) {
				return trainPROpenReason(s.Number, i+1, len(s.Members))
			}
		}
	}
	return ""
}

// driveTrainPRs checks on the open train pull request of every base in prs,
// at most once per check_every, before the lane plans its trains: it lands a
// green one, bisects a red one and closes one whose members or base moved.
// It also reads back a train pull request an earlier process left open, and
// forgets one whose base the setting no longer covers, so its members are
// not held for good.
func (c *Engine) driveTrainPRs(ctx context.Context, plan *mergeTrainPlan, prs []*gh.PullRequest) {
	if c == nil || c.observeOnly || c.gh == nil {
		return
	}
	full := plan.owner + "/" + plan.repo
	policy := c.trainPRPolicy()
	seen := map[string]bool{}
	for _, pr := range prs {
		if base := pr.GetBase().GetRef(); base != "" {
			seen[base] = true
		}
	}
	bases := make([]string, 0, len(seen))
	for base := range seen {
		bases = append(bases, base)
	}
	sort.Strings(bases)
	for _, base := range bases {
		key := trainPRSessionKey(plan.owner, plan.repo, base)
		c.publishTrainServing(plan.owner, plan.repo, base)
		c.recordTrainLength(plan.owner, plan.repo, base)
		if !policy.baseAllowed(full, base) {
			if open := c.trainPRSessionFor(key); open != nil {
				// The setting was switched off for this base. The open train
				// is closed with a word why, so it does not sit there for
				// another merger to land it as one squashed commit, and its
				// members go back to the ordinary path at once.
				c.info("train pull request: the setting no longer covers the base; closing the open one and releasing its members", "repo", plan.displayRepo, "base", base, "pr", open.Number)
				c.trainPRVoid(ctx, plan, open, fmt.Sprintf("merge trains were switched off for `%s`, so its pull requests go back to merging one at a time", base))
			}
			continue
		}
		if c.trainPRNotCoveredWhy(plan.owner, plan.repo, base) != "" {
			continue
		}
		s := c.trainPRSessionFor(key)
		if s == nil && !c.trainPRAdoptionAsked(key) {
			s = c.trainPRAdopt(ctx, plan.owner, plan.repo, base)
		}
		if s == nil || c.clock().Sub(s.LastRead) < c.trainPRPolicy().checkEvery() {
			continue
		}
		c.driveTrainPR(ctx, plan, key, full, base)
	}
	c.reconcileTrainHoldLabels(ctx, plan, prs)
}

// driveTrainPR advances one open train pull request under the base's merge
// lease, so nothing the hive merges lands between its check and its merge.
func (c *Engine) driveTrainPR(ctx context.Context, plan *mergeTrainPlan, key, full, base string) {
	guarded, release, err := hgithub.AcquireDestinationMerge(ctx, destinationDirectory(c), full, base)
	if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		// Every pull request in the train, and most of the base, waits for
		// this check.
		guarded, release, err = c.waitDestinationMergeForTrain(ctx, plan.owner, plan.repo, base, 0)
	}
	if err != nil {
		c.debug("train pull request: check deferred", "repo", plan.displayRepo, "base", base, "error", err)
		return
	}
	defer release()
	s := c.trainPRSessionFor(key)
	if s == nil || c.clock().Sub(s.LastRead) < c.trainPRPolicy().checkEvery() {
		return // another lane advanced it while this one waited
	}
	reason, err := c.trainPRReconcile(guarded, plan, trainPRSessionGroup(s), s)
	if err != nil {
		c.warn("train pull request: check failed; asked again on a later pass", "repo", plan.displayRepo, "base", base, "pr", s.Number, "error", err)
		return
	}
	if reason != "" {
		plan.noteTrainPRDecision(base, reason)
	}
}

// trainPRFrontBuilds reports whether number's evaluation in this pass is the
// one that builds a train pull request: it fronts a batch of two or more on a
// served base with no train open.
func (c *Engine) trainPRFrontBuilds(ctx context.Context, owner, repo, base string, number int) bool {
	g, ok := trainPRPlanFromContext(ctx).group(number)
	return ok && g.Front() == number && c.trainPRServesBase(owner, repo, base) &&
		c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)) == nil &&
		len(c.trainPRBatch(g, c.trainPRPolicy().batchSize(), nil)) > 1
}

// waitDestinationMergeForTrain waits for a busy destination guard as long as
// the holder of a refresh slot does (waitDestinationMergeForOwner). number is
// the front about to build, 0 for the check on an open train.
func (c *Engine) waitDestinationMergeForTrain(ctx context.Context, owner, repo, base string, number int) (context.Context, func(), error) {
	wait, poll := c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll
	if wait <= 0 {
		wait = preparationOwnerLeaseWaitDefault
	}
	if poll <= 0 {
		poll = preparationOwnerLeasePollDefault
	}
	guarded, unlock, err := c.pollDestinationMerge(ctx, owner, repo, base, wait, poll)
	if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		c.info("train pull request: the merge guard stayed busy; tried again on a later pass", "repo", owner+"/"+repo, "base", base, "front", number, "waited", wait)
	}
	return guarded, unlock, err
}

// trainPRSessionGroup is the session's members as a train, for a rebuild
// with no planned one at hand. Every member's head is verified again before
// it is built.
func trainPRSessionGroup(s *trainPRSession) *mergeTrainGroup {
	g := &mergeTrainGroup{Base: s.Base, members: make(map[int]mergeTrainMember, len(s.Members))}
	for _, m := range s.Members {
		g.Order = append(g.Order, m.PR)
		g.members[m.PR] = mergeTrainMember{Number: m.PR, Base: s.Base, HeadSHA: m.Head, Readiness: mergeTrainReadinessReady, TrainPR: true}
	}
	return g
}

// trainPRAdoptionAsked reports whether this process already listed the
// base's open train pull requests.
func (c *Engine) trainPRAdoptionAsked(key string) bool {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.adoptionAsked[key]
}

func (c *Engine) noteTrainPRAdoptionAsked(key string) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.adoptionAsked == nil {
		st.adoptionAsked = map[string]bool{}
	}
	st.adoptionAsked[key] = true
}

// trainPRKindOrder is the pull request types a train may take, the one that
// says most about the change first.
var trainPRKindOrder = []struct{ kind, glyph string }{
	{"breaking", "⚠️"}, {"feature", "✨"}, {"bugfix", "🐛"}, {"docs", "📖"}, {"infra", "🌱"},
}

// trainPRTitle is the train pull request's title. The repository's pull
// request checks want a type first and no pull request number in it, so the
// type is the weightiest of the members' own and the members are named in
// the body. Members with no readable type leave the 🌱 other type.
func trainPRTitle(base string, members []*gh.PullRequest) string {
	has := map[string]bool{}
	for _, pr := range members {
		has[prgate.TitleKind(pr.GetTitle())] = true
	}
	glyph := trainPRKindOrder[len(trainPRKindOrder)-1].glyph
	for _, k := range trainPRKindOrder {
		if has[k.kind] {
			glyph = k.glyph
			break
		}
	}
	noun := " pull requests"
	if len(members) == 1 {
		noun = " pull request"
	}
	return glyph + " hive train onto " + base + ": " + strconv.Itoa(len(members)) + noun
}

// trainPRLinkedIssues words the issues a member's own description closes.
// It uses no closing or reference keyword: the member closes them, and the
// train must not read as a second claim on the same issue.
func trainPRLinkedIssues(pr *gh.PullRequest, displayRepo string) string {
	issues := mergeTrainClosedIssues(pr, displayRepo)
	if len(issues) == 0 {
		return ""
	}
	parts := make([]string, len(issues))
	for i, n := range issues {
		parts[i] = "#" + strconv.Itoa(n)
	}
	return "Issues in its own description: " + strings.Join(parts, ", ") + "."
}

// noteTrainPRMember keeps a member's pull request as the build read it, for
// the title and the body.
func (p *mergeTrainPlan) noteTrainPRMember(pr *gh.PullRequest) {
	if p.trainPRMembers == nil {
		p.trainPRMembers = map[int]*gh.PullRequest{}
	}
	p.trainPRMembers[pr.GetNumber()] = pr
}

// trainPRBaseMoveHarmless reports whether everything the base gained since
// the train was built leaves its checks valid, by the rules the lanes'
// current-base gate applies to one pull request (currentBaseGate): the move
// is release notes only, or auto_merge.merge_train.skip_disjoint_refresh is
// on and the move touches no file the train changes and no build or
// dependency file. Without the second rule every unrelated merge threw the
// train away, and on a base other writers also merge into none ever landed
// (hivecommons/hive#28243). A failed read is "no".
func (c *Engine) trainPRBaseMoveHarmless(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession, pr *gh.PullRequest) bool {
	cmp, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:train_pull_request_base"), plan.owner, plan.repo, s.Base, s.HeadSHA, nil)
	if err != nil {
		c.debug("train pull request: could not compare the moved base", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "error", err)
		return false
	}
	reason := ""
	switch {
	case c.behindOnlyByChangelog(ctx, plan.owner, plan.repo, s.Base, cmp):
		reason = currentBaseChangelogOnlyReason
	case c.behindOnlyByDisjointBaseDelta(ctx, plan.owner, plan.repo, s.Base, cmp, pr):
		reason = currentBaseDisjointOnlyReason
	default:
		return false
	}
	c.info("train pull request: the base moved and the train stays open", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "behind_by", cmp.GetBehindBy(), "reason", reason)
	return true
}

// trainPRLandsBeside reports whether pr, which is not in the open train s,
// may merge on its own while s is under test: its merge would be a base move
// trainPRBaseMoveHarmless accepts. It needs the same switch and shares no
// file with any member. A head that skipped its refresh for a train pull
// request was not tested on this base and waits. Anything unread is "no".
func (c *Engine) trainPRLandsBeside(ctx context.Context, plan *mergeTrainPlan, owner, repo string, s *trainPRSession, pr *gh.PullRequest) bool {
	number := pr.GetNumber()
	if number == s.Number || (plan != nil && plan.trainPRBypassed[number]) || !c.disjointBaseMoveAllowed(owner, repo, pr) {
		return false
	}
	theirs := map[string]bool{}
	for _, m := range s.Members {
		if m.PR == number {
			return false
		}
		entry, err := c.mergeTrainHeadFiles(ctx, owner, repo, m.PR, m.Head)
		if err != nil || entry.truncated || len(entry.files) == 0 {
			return false
		}
		for _, name := range entry.files {
			theirs[name] = true
		}
	}
	own, err := c.mergeTrainHeadFiles(ctx, owner, repo, number, pr.GetHead().GetSHA())
	if err != nil || own.truncated || len(own.files) == 0 {
		return false
	}
	for _, name := range own.files {
		if theirs[name] || isBuildOrDependencyPath(name) {
			return false
		}
	}
	c.info("train pull request: a pull request that shares no file with the open train merges beside it", "repo", owner+"/"+repo, "base", s.Base, "pr", number, "train_pr", s.Number)
	return true
}
