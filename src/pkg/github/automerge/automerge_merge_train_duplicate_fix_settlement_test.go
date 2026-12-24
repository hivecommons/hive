package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// dupFixNotice is the duplicate-fix sweep's superseded notice naming
// keeper for issue, as one of the hive's own accounts posted it.
func dupFixNotice(keeper, issue int) map[string]any {
	return map[string]any{
		"body": hgithub.RenderDuplicateFixRelayComment(keeper, issue),
		"user": map[string]any{"login": testHiveAppBotLogin, "type": "Bot"},
	}
}

// hivecommons/hive#26367 root cause 4: the merge train parked what the
// duplicate-fix sweep had already settled — every lane held its candidate
// as claim-conflict until a person re-decided, so the settled survivor sat
// behind its own loser (#26145 behind #26161). Now the settlement binds:
// the rival carrying the sweep's superseded notice is a settled loser, so
// the candidate it would have held is admitted, and the candidate carrying
// the notice itself is held out as the sweep's duplicate behind the keeper
// the notice names — the same duplicate-of hold the one-PR-per-issue rule
// writes — instead of an undecided claim conflict at 085.
func TestPlanClaimConflictsSettledPairAdmitsKeeperHoldsLoser(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 13, 40, 0, 0, time.UTC)
	hive := claimPR(26161, testHiveAppBotLogin, "Closes #26064", t0)
	human := claimPR(26145, "clubanderson", "Fixes #26064", t0.Add(28*time.Minute))
	api := &mergeTrainAPI{issueComments: map[int][]map[string]any{
		26161: {dupFixNotice(26145, 26064)},
	}}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, logs := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	selfOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() == testHiveAppBotLogin {
			return ""
		}
		return "author:not-self"
	}
	humanOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() == "clubanderson" {
			return ""
		}
		return "author:not-trusted"
	}
	prs := []*gh.PullRequest{hive, human}

	// The loser's own lane (the hive's PR the sweep picked off): held as
	// the sweep's duplicate behind the notice's keeper — the same
	// duplicate-of hold the one-PR-per-issue rule writes, parking it with
	// its author — not as an undecided claim conflict at 085 a person has
	// to answer (#26161 was closed by hand).
	self := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget"}
	kept := c.planDuplicateHolds(context.Background(), self, stageLaneSelf, "acme", "widget", "acme/widget", prs, selfOnly)
	if _, held := self.claimConflictOf(26161); held {
		t.Fatal("the settled loser is parked as an undecided claim conflict")
	}
	h, dup := self.duplicateOf(26161)
	if !dup || h.Winner != 26145 || h.Issue != 26064 {
		t.Fatalf("settled loser hold = %+v dup=%v, want duplicate-of #26145 for #26064", h, dup)
	}
	if len(kept) != 1 || kept[0].GetNumber() != 26145 {
		t.Fatalf("kept %v, want the settled loser out of the trains", kept)
	}
	reason := c.mergeTrainDuplicateSkip(self, 26161)
	mt, ok := prstage.ParseMergeTrain(reason)
	if !ok || mt.State != prstage.MergeTrainStateDuplicateOf || mt.Front != 26145 || mt.Position != 26064 {
		t.Fatalf("reason %q parsed %+v ok=%v", reason, mt, ok)
	}
	if !strings.Contains(mt.Sentence(), "superseded by #26145") {
		t.Fatalf("sentence = %q", mt.Sentence())
	}
	if !strings.Contains(logs.String(), "claim conflict settled by the duplicate-fix sweep") {
		t.Fatalf("log missing the settlement:\n%s", logs.String())
	}

	// The keeper's lane (the person's PR the sweep kept): admitted, not
	// held behind its own loser.
	trusted := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget"}
	kept = c.planDuplicateHolds(context.Background(), trusted, stageLaneTrusted, "acme", "widget", "acme/widget", prs, humanOnly)
	if _, held := trusted.claimConflictOf(26145); held {
		t.Fatal("the settled keeper is held behind its own loser")
	}
	if _, dup := trusted.duplicateOf(26145); dup {
		t.Fatal("the settled keeper is not a duplicate")
	}
	if len(kept) != 2 {
		t.Fatalf("kept %v, want both PRs left to their lanes", kept)
	}
}

// Root cause 3: the settled loser leaves review and branch refresh at
// once. An undecided conflict holds only a head at the merge gate and
// defers the rest to its normal path (hivecommons/hive#17439); the sweep's
// settlement does not depend on the loser's gate readiness, so the loser
// is held out whatever its head is doing — a red-CI loser keeps riding its
// normal path to a "fix your CI" nudge and another pushed head (pluk 714).
func TestPlanClaimConflictsSettledLoserHeldShortOfTheGate(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 13, 40, 0, 0, time.UTC)
	hive := claimPR(713, testHiveAppBotLogin, "Closes #684", t0)
	relay := claimPR(714, "clubanderson", "Fixes #684", t0.Add(20*time.Minute))
	api := &mergeTrainAPI{issueComments: map[int][]map[string]any{
		714: {dupFixNotice(713, 684)},
	}}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	relayOnly := func(p *gh.PullRequest) string {
		if p.GetUser().GetLogin() == "clubanderson" {
			return ""
		}
		return "author:not-trusted"
	}
	// No claimAtGate: the loser's head has not reached the merge gate.
	plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget"}
	kept := c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "acme", "widget", "acme/widget", []*gh.PullRequest{hive, relay}, relayOnly)
	if _, held := plan.claimConflictOf(714); held {
		t.Fatal("held for a decision while short of the gate")
	}
	if h, dup := plan.duplicateOf(714); !dup || h.Winner != 713 || h.Issue != 684 {
		t.Fatalf("hold = %+v dup=%v, want the settled loser held as duplicate-of #713 whatever its readiness", h, dup)
	}
	if len(kept) != 1 || kept[0].GetNumber() != 713 {
		t.Fatalf("kept %v, want the settled loser out of the trains", kept)
	}
}

// The settlement only counts when it can be read and attributed: a comment
// read that fails keeps the claim-conflict hold (fail safe, like the fresh
// single-PR read of claimConflictOtherOpen), and so does a notice of the
// escalation flavour — it parks the pair for the owner and settles
// nothing — a marker anyone but the hive's own accounts typed, or a notice
// whose keeper closed without merging since the announcement (the loser
// may be the issue's only remaining fix, and must not sit parked behind a
// closed PR until a person records a decision on its head).
func TestPlanClaimConflictsUnreadableOrUnattributedSettlementKeepsHold(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 13, 40, 0, 0, time.UTC)
	hive := claimPR(15783, testHiveAppBotLogin, "Closes #15773", t0)
	human := claimPR(15793, "clubanderson", "Fixes #15773", t0.Add(time.Hour))
	setUp := func(comments map[int][]map[string]any, fail bool, closed map[int]bool) *mergeTrainPlan {
		api := &mergeTrainAPI{issueComments: comments, failComments: fail, closed: closed}
		srv := newMergeTrainServer(t, api)
		t.Cleanup(srv.Close)
		c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
		c.rememberClaimants("acme/widget", []*gh.PullRequest{hive, human})
		c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", human.GetNumber(), human.GetHead().GetSHA(), "")
		plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget"}
		c.planDuplicateHolds(context.Background(), plan, stageLaneTrusted, "acme", "widget", "acme/widget", []*gh.PullRequest{human}, func(*gh.PullRequest) string { return "" })
		return plan
	}
	// The read fails: the undecided hold stands.
	plan := setUp(map[int][]map[string]any{15793: {dupFixNotice(15783, 15773)}}, true, nil)
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 {
		t.Fatalf("a settlement the gate cannot read must keep the hold: %+v held=%v", h, held)
	}
	// The escalation flavour names no keeper: the owner is already picking.
	escalation := map[string]any{
		"body": "<!-- hive:duplicate-fix -->\nBoth this PR and #15783 fix #15773. The hive kept #15783 but its checks are red while this PR is green, " +
			"so the hive is asking the owner to pick rather than closing either.",
		"user": map[string]any{"login": testHiveAppBotLogin, "type": "Bot"},
	}
	plan = setUp(map[int][]map[string]any{15793: {escalation}}, false, nil)
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 {
		t.Fatalf("an escalation notice settles nothing: %+v held=%v", h, held)
	}
	// A marker a stranger typed is not the hive's word.
	forged := map[string]any{
		"body": hgithub.RenderDuplicateFixRelayComment(15783, 15773),
		"user": map[string]any{"login": "mallory", "type": "User"},
	}
	plan = setUp(map[int][]map[string]any{15793: {forged}}, false, nil)
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 {
		t.Fatalf("a forged marker must not settle the pair: %+v held=%v", h, held)
	}
	// The keeper the notice named (a third PR, not the rival) closed
	// without merging: the settlement is void, so the undecided hold
	// stands rather than parking the loser behind a closed PR. This is
	// also the one case whose refusal path logs on the Client itself, so
	// it doubles as the nil-logger guard: every automerge harness builds
	// the transport Client without a logger, and an unguarded Info there
	// took the shard down (SIGSEGV at pr_duplicate_fix_sweep.go:363).
	plan = setUp(map[int][]map[string]any{15793: {dupFixNotice(15790, 15773)}}, false, map[int]bool{15790: true})
	if h, held := plan.claimConflictOf(15793); !held || h.Other != 15783 {
		t.Fatalf("a settlement whose keeper closed without merging must keep the hold: %+v held=%v", h, held)
	}
}

// Root cause 3, the interrupt side: the lane reason can predate the
// settlement — pluk 714 was parked at 072 with check-failing before the
// duplicate-fix sweep resolved its pair, so the duplicate-of guard on the
// lane reason missed and the nudge handed the relay a fix-pr task
// ("parallel fix session") that kept pushing heads to a superseded PR.
// The sweep's notice on the PR is read once per head and treated exactly
// like the duplicate-of lane reason (hivecommons/hive#15469): no nudge, no
// adoption. A PR without the notice keeps the interrupt, and a settlement
// whose keeper closed without merging voids on an unchanged head — the
// cached answer yields to the keeper's live state, matching the fresh
// read the claim-conflict gate makes.
func TestDuplicateFixSupersededPRAt072WithoutNudgeDespiteOlderReason(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "spawn", Online: true}, adoptPolicy())
	defer done()
	h.sink.presence = &ContributorPresence{Registered: true, Online: true}
	// The adopt harness serves issue comments from its own handler, which
	// runs ahead of the stage API's. The settlement read also re-reads the
	// keeper the notice names before it may suppress the interrupt, so the
	// harness must know PR 15470 as an open PR.
	h.adopt.issueComments = map[int][]map[string]any{
		15473: {dupFixNotice(15470, 15469)},
	}
	h.adopt.setSuperseder(15470, "open", false)
	h.observe(adoptPR(15473, "aaa", "role/contributor", "author/clanker"), "check-failing:unit")
	if added := strings.Join(h.addedLabels(), " "); !strings.Contains(added, "stage/072-returned-to-contributor") {
		t.Fatalf("labels added = %v, want 072", h.api.added)
	}
	if len(h.sink.nudges) != 0 || len(nudgeComments(h.api)) != 0 {
		t.Fatalf("a superseded PR was interrupted: nudges=%d comments=%v", len(h.sink.nudges), h.api.comments)
	}
	// Past the adoption grace it is not adopted either: adopting it would
	// land the issue twice.
	h.api.reset()
	h.clock.advance(6 * time.Hour)
	h.observe(adoptPR(15473, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if len(h.adopt.pulls) != 0 || strings.Contains(strings.Join(h.addedLabels(), " "), "stage/074") {
		t.Fatalf("a superseded PR was adopted: added=%v pulls=%d", h.api.added, len(h.adopt.pulls))
	}
	// The contrast: the same shape without the sweep's notice keeps the
	// interrupt the 072 machinery exists for.
	h.api.reset()
	h.observe(adoptPR(15474, "bbb", "role/contributor", "author/clanker"), "check-failing:unit")
	if len(h.sink.nudges) != 1 || len(nudgeComments(h.api)) != 1 {
		t.Fatalf("an ordinary red-CI PR must be nudged: nudges=%d comments=%v", len(h.sink.nudges), h.api.comments)
	}
	// A cached keeper is only an answer while the keeper is still open:
	// the settlement voids when its keeper closes without merging, and
	// that void does not move the loser's head — the suppression itself
	// keeps the relay from pushing, so a cached answer that ignored it
	// would park the interrupt forever (the review's medium finding on
	// hivecommons/hive#26367: the guard must yield to the gate's fresh
	// void). The keeper closing lifts the suppression on the unchanged
	// head, and the nudge the 072 machinery exists for returns.
	h.api.reset()
	h.adopt.setSuperseder(15470, "closed", false)
	h.observe(adoptPR(15473, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:unit")
	if len(h.sink.nudges) != 2 || len(nudgeComments(h.api)) != 1 {
		t.Fatalf("a voided settlement must not keep the interrupt suppressed on an unchanged head: nudges=%d comments=%v", len(h.sink.nudges), h.api.comments)
	}
	// And it re-suppresses when the void goes away: the cache entry keeps
	// its keeper, so a keeper that reopens binds again without another
	// comment walk. The failing set changes for this observe (a changed
	// set on the same head re-arms the nudge, ciNudgeDue), so a guard
	// that had recorded the void would let it through.
	h.api.reset()
	h.adopt.setSuperseder(15470, "open", false)
	h.observe(adoptPR(15473, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), "check-failing:e2e")
	if len(h.sink.nudges) != 2 || len(nudgeComments(h.api)) != 0 {
		t.Fatalf("a settlement whose keeper reopened must suppress again: nudges=%d comments=%v", len(h.sink.nudges), h.api.comments)
	}
}
