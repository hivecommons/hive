package automerge

import (
	"context"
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
	TrainServingBases(repo string) []string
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
	// Reported here and not in trainPRNotServedWhy: with merge trains off no
	// new train pull request is built, but an open one is still driven.
	if why == "" && !c.mergeTrainPolicyNow().Enabled {
		why = "auto_merge.merge_train is off"
	}
	t.SetTrainServing(owner+"/"+repo, base, why == "", why, c.trainPRPolicy().batchSize())
}

// trainServingBases lists the bases of owner/repo the client holds an answer
// for. A pass answers for them again even when no pull request is open on
// them, so an answer does not outlive the setting it came from.
func (c *Engine) trainServingBases(owner, repo string) []string {
	t, ok := c.transport.(trainServingTransport)
	if !ok {
		return nil
	}
	return t.TrainServingBases(owner + "/" + repo)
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
// not held for good. A base reported on before that has no pull request in
// prs only gets its report refreshed and such a train forgotten.
func (c *Engine) driveTrainPRs(ctx context.Context, plan *mergeTrainPlan, prs []*gh.PullRequest) {
	if c == nil || c.observeOnly || c.gh == nil {
		return
	}
	full := plan.owner + "/" + plan.repo
	policy := c.trainPRPolicy()
	listed := map[string]bool{} // false for a base only reported on before
	for _, base := range c.trainServingBases(plan.owner, plan.repo) {
		listed[base] = false
	}
	for _, pr := range prs {
		if base := pr.GetBase().GetRef(); base != "" {
			listed[base] = true
		}
	}
	bases := make([]string, 0, len(listed))
	for base := range listed {
		bases = append(bases, base)
	}
	sort.Strings(bases)
	for _, base := range bases {
		key := trainPRSessionKey(plan.owner, plan.repo, base)
		c.publishTrainServing(plan.owner, plan.repo, base)
		if !policy.baseAllowed(full, base) {
			if c.trainPRSessionFor(key) != nil {
				c.info("train pull request: the setting no longer covers the base; releasing the members of the open one", "repo", plan.displayRepo, "base", base)
				c.trainPRClearSession(key)
			}
			continue
		}
		if !listed[base] || !c.trainPRServesBase(plan.owner, plan.repo, base) {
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
}

// driveTrainPR advances one open train pull request under the base's merge
// lease, so nothing the hive merges lands between its check and its merge.
func (c *Engine) driveTrainPR(ctx context.Context, plan *mergeTrainPlan, key, full, base string) {
	guarded, release, err := hgithub.AcquireDestinationMerge(ctx, destinationDirectory(c), full, base)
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

// trainPRBaseMovedByChangelog reports whether the base moved since the train
// was built only by release-note commits, which change nothing its checks
// tested: the rule the lanes' current-base gate applies to one pull request
// (behindOnlyByChangelog). A failed read answers false, and the train is
// rebuilt.
func (c *Engine) trainPRBaseMovedByChangelog(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession) bool {
	cmp, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:train_pull_request_base"), plan.owner, plan.repo, s.Base, s.HeadSHA, nil)
	if err != nil {
		c.debug("train pull request: could not compare the moved base", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "error", err)
		return false
	}
	return c.behindOnlyByChangelog(ctx, plan.owner, plan.repo, s.Base, cmp)
}
