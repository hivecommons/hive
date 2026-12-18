package dashboard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A hive-authored PR at 070 whose only red checks are not required, on a
// hive whose review dispatch is off, can have nothing in the hive moving it:
// the reaper acts on a failing required check only, the review planner plans
// only heads a maintainer answered, and the author agent shown it in
// ci-failing.json (auto_merge.required_checks not declared) may decline an
// advisory check. It sat at stage/070-fixing with stage/stalled for seven
// hours under "Agents are working it" and never reached the owner's turn.

const (
	fixStalledTestCode   = "hive_pr_fix_stalled"
	fixStalledTestSource = "hive-fix-stalled"
	fixStalledTestHead   = "5c7caad13a94971bbf3370374e6c5f4860377fcc"
	fixStalledTestNumber = 387
)

// fixStalledTestPR is the hive's own PR at head fixStalledTestHead with
// every required check green and two non-required checks red.
func fixStalledTestPR(labels ...string) github.PullRequest {
	pr := cardPR(fixStalledTestNumber, "hive-app[bot]", labels...)
	pr.AppAuthored = true
	pr.HeadSHA = fixStalledTestHead
	pr.URL = "https://github.com/" + cardTestRepo + "/pull/387"
	pr.CIStatus = "failure"
	pr.FailingChecks = []string{"Mutation check (advisory)", "Build PR Image (No Push)"}
	pr.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true}
	pr.Mergeable = github.MergeableYes
	pr.MergeableState = "unstable"
	return pr
}

// fixStalledTestVerdict is the merge classifier's verdict for the PR in a
// repo with no auto_merge.required_checks (classifyMergeEligibility): it
// cannot tell the advisory checks from required ones, so the PR is failing.
func fixStalledTestVerdict() *github.MergeVerdict {
	return &github.MergeVerdict{State: github.MergeVerdictOutstanding,
		Reason: "CI failing: Mutation check (advisory), Build PR Image (No Push) (GitHub reports it mergeable; declare auto_merge.required_checks for the sweep to treat non-required checks as optional)"}
}

// fixStalledTestDeclaredVerdict is its verdict with the set declared: only
// non-required checks are red, so the sweep would merge it.
func fixStalledTestDeclaredVerdict() *github.MergeVerdict {
	return &github.MergeVerdict{State: github.MergeVerdictEligible,
		Reason: "the sweep would merge this now \u2014 only non-required checks are red (Mutation check (advisory), Build PR Image (No Push))"}
}

var fixStalledTestLabels = []string{stagelabels.Fixing.Label(), stagelabels.StalledLabel, "needs-owner-merge", "author/hive"}

// fixStalledTestEnv is the level-5 test environment with the dispatch state
// read and auto_merge.required_checks declared as given.
func fixStalledTestEnv(declared bool) ownershipEnv {
	env := ownershipEnv11565(5)
	env.reviewSwarm.dispatchLoaded = true
	env.requiredChecksDeclared = func(string) bool { return declared }
	return env
}

// fixStalledTestRepos is one repository whose only PR is pr with verdict,
// with the your-turn decision made by the real ownership pass over env.
func fixStalledTestRepos(pr github.PullRequest, verdict *github.MergeVerdict, env ownershipEnv) []FrontendRepo {
	repos := []FrontendRepo{{Full: cardTestRepo, Name: "demo", OpenPrs: []any{FrontendPR{PullRequest: pr, MergeVerdict: verdict}}}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, env)
	return repos
}

func TestHivePRFixStalledIsYourTurn(t *testing.T) {
	pr := fixStalledTestPR(fixStalledTestLabels...)
	repos := fixStalledTestRepos(pr, fixStalledTestVerdict(), fixStalledTestEnv(false))
	o := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if o == nil {
		t.Fatal("no decision stored")
	}
	checkOwnership11565(t, *o, want11565{OwnershipVerbDecide, fixStalledTestCode})
	if o.InboxRank != 1 {
		t.Fatalf("inbox rank = %d, want 1: a your-turn PR is in the inbox", o.InboxRank)
	}
	// No required set is declared, so the reason names that remedy first.
	for _, part := range []string{"070", "nothing in the hive is moving it", "auto_merge.required_checks is not declared", "/hive decision", "request changes"} {
		if !strings.Contains(o.Reason, part) {
			t.Errorf("reason %q lacks %q", o.Reason, part)
		}
	}
	if strings.ContainsAny(o.Reason, "@\u2013\u2014") {
		t.Errorf("reason %q has an @ or a dash", o.Reason)
	}

	// The card and the MCP read the stored decision: Decide, in the Your
	// turn group, with the same reason, not "The hive's fixer is on it".
	band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: fixStalledTestVerdict(), ownership: o}, cardTestInputs(nil))
	if band.Key != cardBandDecide || band.Group != cardGroupYourTurn || band.ReasonCode != "ownership:"+fixStalledTestCode || band.Reason != o.Reason {
		t.Fatalf("card = %+v, want decide in your turn with the decision's reason", band)
	}
	res := overviewCardClassify(&StatusPayload{Repos: repos}, cardTestInputs(nil))
	if got, ok := res.band(ownershipKindPR, cardTestRepo, pr.Number); !ok || got.Key != cardBandDecide {
		t.Fatalf("classified band = %+v %v, want decide", got, ok)
	}
	if res.card.YourTurnNotInInbox.PRs != 0 {
		t.Fatalf("not-in-inbox = %d: the card and the inbox disagree", res.card.YourTurnNotInInbox.PRs)
	}
}

// With the required set declared the classifier calls the same head
// eligible (only non-required checks are red), the stage still says 070,
// and nothing moves it either: the same decision, without the config hint.
func TestHivePRFixStalledWithTheRequiredSetDeclared(t *testing.T) {
	pr := fixStalledTestPR(stagelabels.Fixing.Label(), stagelabels.StalledLabel, "author/hive")
	got := decidePROwnershipGated(pr, fixStalledTestDeclaredVerdict(), false, config.DashboardIssueBandsConfig{}, fixStalledTestEnv(true))
	checkOwnership11565(t, got, want11565{OwnershipVerbDecide, fixStalledTestCode})
	if strings.Contains(got.Reason, "auto_merge.required_checks") {
		t.Fatalf("reason %q names the required-check setting although it is declared", got.Reason)
	}
	// A green head stalled at 070 (for example one the reviewer left
	// findings on) never gets the config hint, declared or not.
	green := fixStalledTestPR(stagelabels.Fixing.Label(), stagelabels.StalledLabel, "author/hive")
	green.CIStatus, green.FailingChecks = "success", nil
	got = decidePROwnershipGated(green, &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "awaiting review approval"}, false, config.DashboardIssueBandsConfig{}, fixStalledTestEnv(false))
	checkOwnership11565(t, got, want11565{OwnershipVerbDecide, fixStalledTestCode})
	if strings.Contains(got.Reason, "auto_merge.required_checks") {
		t.Fatalf("green head's reason %q names the required-check setting", got.Reason)
	}
}

// The rule replaces the stale safety net on an old PR: it says what to do.
func TestHivePRFixStalledBeatsTheSafetyNet(t *testing.T) {
	pr := fixStalledTestPR(fixStalledTestLabels...)
	env := fixStalledTestEnv(false)
	pr.CreatedAt = env.now.Add(-30 * 24 * time.Hour)
	pr.UpdatedAt = env.now.Add(-20 * 24 * time.Hour)
	checkOwnership11565(t, decidePROwnershipGated(pr, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env),
		want11565{OwnershipVerbDecide, fixStalledTestCode})
}

// Only a stalled 070 hive PR that nothing in the hive is moving counts.
// Every other shape keeps the decision it had.
func TestHivePRFixStalledOnlyWhenNothingMovesIt(t *testing.T) {
	pending := fixStalledTestEnv(false)
	pending.reviewSwarm.dispatch = review.DispatchState{Fixes: []review.PendingFix{{Repo: cardTestRepo, Number: fixStalledTestNumber, HeadSHA: fixStalledTestHead, Agent: "fixer"}}}
	leased := fixStalledTestEnv(false)
	leased.leased = func(repo string, number int) bool { return number == fixStalledTestNumber }
	busy := fixStalledTestEnv(false)
	busy.workers = map[string]stageTrackerWorker{cardTestRepo + "#387": {Agent: "scanner", Action: "agent_comment_created"}}
	busyBare := fixStalledTestEnv(false)
	busyBare.workers = map[string]stageTrackerWorker{"demo#387": {Agent: "scanner"}}
	unread := fixStalledTestEnv(false)
	unread.reviewSwarm.dispatchLoaded = false

	redRequired := fixStalledTestPR(fixStalledTestLabels...)
	redRequired.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true, FailingRequiredChecks: []string{"Python Unit Tests"}}
	unknownRequired := fixStalledTestPR(fixStalledTestLabels...)
	unknownRequired.Protection = nil
	running := fixStalledTestPR(fixStalledTestLabels...)
	running.CIChecksRunning = true
	conflicting := fixStalledTestPR(fixStalledTestLabels...)
	conflicting.Mergeable, conflicting.MergeableState = github.MergeableNo, "dirty"
	draft := fixStalledTestPR(fixStalledTestLabels...)
	draft.Draft = true
	person := fixStalledTestPR(fixStalledTestLabels...)
	person.AppAuthored, person.Author, person.Labels = false, "alice", []string{stagelabels.Fixing.Label(), stagelabels.StalledLabel}

	cases := []struct {
		name string
		pr   github.PullRequest
		env  ownershipEnv
	}{
		{"070 without stage/stalled: the stage dwell has not run out", fixStalledTestPR(stagelabels.Fixing.Label(), "author/hive"), fixStalledTestEnv(false)},
		{"stalled at another stage", fixStalledTestPR(stagelabels.ReviewPending.Label(), stagelabels.StalledLabel, "author/hive"), fixStalledTestEnv(false)},
		{"a required check is red: the reaper owns it", redRequired, fixStalledTestEnv(false)},
		{"the required set is unknown: the reaper reads any red as required", unknownRequired, fixStalledTestEnv(false)},
		{"checks still running", running, fixStalledTestEnv(false)},
		{"conflicting: the fix lane rebases it", conflicting, fixStalledTestEnv(false)},
		{"needs-rebase: the fix lane rebases it", fixStalledTestPR(append([]string{"needs-rebase"}, fixStalledTestLabels...)...), fixStalledTestEnv(false)},
		{"a fix is pending for the head", fixStalledTestPR(fixStalledTestLabels...), pending},
		{"a lane holds a task lease", fixStalledTestPR(fixStalledTestLabels...), leased},
		{"an agent is busy on the PR", fixStalledTestPR(fixStalledTestLabels...), busy},
		{"an agent is busy on the PR, recorded under the bare repo name", fixStalledTestPR(fixStalledTestLabels...), busyBare},
		{"the dispatch state was unreadable: a pending fix may be hidden", fixStalledTestPR(fixStalledTestLabels...), unread},
		{"a draft", draft, fixStalledTestEnv(false)},
		{"a person's PR", person, fixStalledTestEnv(false)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := decidePROwnershipGated(c.pr, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, c.env)
			if got.ReasonCode == fixStalledTestCode {
				t.Fatalf("got %+v, want any decision but %s", got, fixStalledTestCode)
			}
		})
	}

	// A fix pending for an older head, or an agent busy on another PR, does
	// not cover this one.
	stale := fixStalledTestEnv(false)
	stale.reviewSwarm.dispatch = review.DispatchState{Fixes: []review.PendingFix{{Repo: cardTestRepo, Number: fixStalledTestNumber, HeadSHA: "0ld0ld", Agent: "fixer"}}}
	elsewhere := fixStalledTestEnv(false)
	elsewhere.workers = map[string]stageTrackerWorker{cardTestRepo + "#388": {Agent: "scanner"}}
	for name, env := range map[string]ownershipEnv{"fix for an older head": stale, "agent on another PR": elsewhere} {
		got := decidePROwnershipGated(fixStalledTestPR(fixStalledTestLabels...), fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env)
		if got.ReasonCode != fixStalledTestCode || !got.YourTurn {
			t.Errorf("%s: got %+v, want your turn %s", name, got, fixStalledTestCode)
		}
	}

	// A held PR keeps its hold-source decision.
	held := fixStalledTestPR(append([]string{"hold"}, fixStalledTestLabels...)...)
	held.HoldSources = []string{"label"}
	if got := decidePROwnershipGated(held, fixStalledTestVerdict(), true, config.DashboardIssueBandsConfig{}, fixStalledTestEnv(false)); got.ReasonCode == fixStalledTestCode {
		t.Fatalf("held PR got %+v", got)
	}
}

// The Activity monitor's row keeps 070 and is in Waiting on you, its next
// move a person's with the decision's reason, not "the hive re-kicks it".
func TestHivePRFixStalledWaitsOnYouInTheTracker(t *testing.T) {
	now := cardTestNow
	pr := fixStalledTestPR(fixStalledTestLabels...)
	repos := fixStalledTestRepos(pr, fixStalledTestVerdict(), fixStalledTestEnv(false))
	decision := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if decision == nil || !decision.YourTurn {
		t.Fatalf("decision = %+v, want your turn", decision)
	}

	s := newTestServer()
	clock := now.Add(-3 * time.Hour)
	store := stagelabels.NewStore("", func() time.Time { return clock })
	s.stageStore = store
	store.Observe(stagelabels.Key(cardTestRepo, pr.Number), stagelabels.Fixing, "optional-check-failing:Mutation check (advisory)")
	clock = now
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = repos
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	resp := s.buildStageTracker(status, store, now)

	it := trackerItem(t, resp, "pr", pr.Number)
	if it.Stage != trackerNumberFixing {
		t.Fatalf("row stage = %d, want 070", it.Stage)
	}
	if it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != fixStalledTestSource || it.NeedsHumanWhy.Reason != decision.Reason || !it.NeedsHuman {
		t.Fatalf("needs human = %v %+v, want the decision's reason", it.NeedsHuman, it.NeedsHumanWhy)
	}
	if a := it.StageActor; a == nil || a.Kind != StageActorHuman || a.Why != decision.Reason || a.HumanReason == "" || strings.Contains(a.Why, "re-kicks") {
		t.Fatalf("stage actor = %+v, want a person with the decision's reason", it.StageActor)
	}
	if a := stageTrackerHumanAttention(it); a == nil || a.Reason != decision.Reason {
		t.Fatalf("human attention = %+v, want the decision's reason", a)
	}
	found := false
	for _, w := range resp.WaitingOnHuman.Items {
		if w.Number == pr.Number && w.Type == "pr" {
			found = true
		}
	}
	if !found {
		t.Fatalf("waiting on human = %+v, want #%d", resp.WaitingOnHuman, pr.Number)
	}
}

// prs_by_band serves the same row: your_turn, the Decide card band and the
// reason as card_reason.
func TestHivePRFixStalledPRsByBandRow(t *testing.T) {
	s := NewServerWithAuth(0, "secret", nil)
	s.deps = &Dependencies{Config: &config.Config{HiveID: "h1", Dashboard: config.DashboardConfig{AuthToken: "secret"}}}
	pr := fixStalledTestPR(fixStalledTestLabels...)
	s.statusMu.Lock()
	s.status = &StatusPayload{HiveID: "h1", GitHubBaseURL: "https://github.com", Repos: fixStalledTestRepos(pr, fixStalledTestVerdict(), fixStalledTestEnv(false))}
	s.statusMu.Unlock()

	got, err := dashboardAdminMCPProvider{server: s, authorization: "Bearer secret"}.Read(context.Background(), adminmcp.ToolPrsByBand, map[string]any{"card_band": cardBandDecide})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := got.(map[string]any)
	rows, _ := body["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("rows = %#v, want the stalled PR", body["rows"])
	}
	row, _ := rows[0].(map[string]any)
	reason, _ := row["card_reason"].(string)
	if row["your_turn"] != true || row["card_group"] != cardGroupYourTurn || row["reason_code"] != fixStalledTestCode || !strings.Contains(reason, "/hive decision") {
		t.Fatalf("row = %#v, want your turn on the Decide row with the reason", row)
	}
}

// loadReviewSwarm records whether the dispatch state was read: a missing
// file is read (nothing was ever dispatched), an unreadable one is not, and
// the rule then decides nothing.
func TestOwnershipDispatchLoadedOnlyWhenRead(t *testing.T) {
	dir := t.TempDir()
	path, legacy := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	t.Cleanup(func() { review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = path, legacy })
	review.ReviewDispatchStatePath = filepath.Join(dir, "missing.json")
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "legacy-missing.json")
	var missing ownershipEnv
	missing.loadReviewSwarm()
	if !missing.reviewSwarm.dispatchLoaded {
		t.Fatal("a missing dispatch state should read as loaded and empty")
	}

	// A directory where the file should be cannot be read as one.
	unreadable := filepath.Join(dir, "unreadable.json")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	review.ReviewDispatchStatePath = unreadable
	env := ownershipEnv11565(5)
	env.requiredChecksDeclared = func(string) bool { return false }
	env.loadReviewSwarm()
	if env.reviewSwarm.dispatchLoaded {
		t.Fatal("an unreadable dispatch state read as loaded")
	}
	if got := decidePROwnershipGated(fixStalledTestPR(fixStalledTestLabels...), fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env); got.ReasonCode == fixStalledTestCode {
		t.Fatalf("got %+v with the dispatch state unread, want any decision but %s", got, fixStalledTestCode)
	}
}

// A stalled 070 hive PR whose red is deferred to an open [shared-ci]
// incident or to external CI is not the owner's: the kick builders keep it
// out of their repair lists until the deferral lifts, and the shared-CI
// rerun sweep re-runs it once the incident closes. It sat on the Decide row
// telling the owner to declare auto_merge.required_checks while the
// ci-maintainer had already deferred its only red check to an open
// incident. It waits on the incident instead, named in the reason, on the
// card's Waiting on another item row.
func TestHivePRFixStalledWaitsOnDeferredCI(t *testing.T) {
	for _, tc := range []struct {
		name, code, part string
		deferTo          func(*github.PullRequest)
	}{
		{"shared-CI incident", "wait:shared_ci", "#412", func(pr *github.PullRequest) { pr.SharedCIIncident = 412 }},
		{"external CI", "wait:external_ci", "upstream repository", func(pr *github.PullRequest) { pr.ExternalCIDeferred = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := fixStalledTestPR(fixStalledTestLabels...)
			tc.deferTo(&pr)
			repos := fixStalledTestRepos(pr, fixStalledTestVerdict(), fixStalledTestEnv(false))
			o := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
			if o == nil {
				t.Fatal("no decision stored")
			}
			if o.YourTurn || !o.WaitingElsewhere || o.ReasonCode == fixStalledTestCode || o.InboxRank != 0 {
				t.Fatalf("decision = %+v, want waiting elsewhere, not %s", *o, fixStalledTestCode)
			}
			if !strings.Contains(o.Reason, tc.part) || strings.Contains(o.Reason, "auto_merge.required_checks") {
				t.Errorf("reason %q should name %q and not the required-check setting", o.Reason, tc.part)
			}
			if strings.ContainsAny(o.Reason, "@\u2013\u2014") {
				t.Errorf("reason %q has an @ or a dash", o.Reason)
			}

			band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: fixStalledTestVerdict(), ownership: o}, cardTestInputs(nil))
			if band.Key != cardBandWaitingOnItem || band.Group != cardGroupWaiting || band.ReasonCode != tc.code || !strings.Contains(band.Reason, tc.part) {
				t.Fatalf("card = %+v, want %s in waiting on another item naming %q", band, tc.code, tc.part)
			}
			res := overviewCardClassify(&StatusPayload{Repos: repos}, cardTestInputs(nil))
			if got, ok := res.band(ownershipKindPR, cardTestRepo, pr.Number); !ok || got.Key != cardBandWaitingOnItem {
				t.Fatalf("classified band = %+v %v, want waiting on another item", got, ok)
			}
		})
	}

	// It replaces the stale safety net too: the PR waits on the incident,
	// it is not an old PR nobody looked at.
	old := fixStalledTestPR(fixStalledTestLabels...)
	old.SharedCIIncident = 412
	env := fixStalledTestEnv(false)
	old.CreatedAt = env.now.Add(-30 * 24 * time.Hour)
	old.UpdatedAt = env.now.Add(-20 * 24 * time.Hour)
	if got := decidePROwnershipGated(old, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env); got.YourTurn || !got.WaitingElsewhere {
		t.Fatalf("old deferred PR got %+v, want waiting elsewhere", got)
	}
}

// The deferral is what leaves the PR out: the same PR with no incident and
// no external-CI deferral is still the owner's under hive_pr_fix_stalled,
// with the required-check hint.
func TestHivePRFixStalledWithoutADeferralIsStillYourTurn(t *testing.T) {
	pr := fixStalledTestPR(fixStalledTestLabels...)
	pr.SharedCIIncident, pr.ExternalCIDeferred = 0, false
	got := decidePROwnershipGated(pr, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, fixStalledTestEnv(false))
	checkOwnership11565(t, got, want11565{OwnershipVerbDecide, fixStalledTestCode})
	if got.WaitingElsewhere || !strings.Contains(got.Reason, "auto_merge.required_checks is not declared") {
		t.Fatalf("got %+v, want your turn with the required-check hint", got)
	}
	if band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: fixStalledTestVerdict(), ownership: &got}, cardTestInputs(nil)); band.Key != cardBandDecide {
		t.Fatalf("card = %+v, want decide", band)
	}
}

// The Activity monitor's row keeps 070 but is not in Waiting on you: its
// finisher is elsewhere with the decision's reason, and its next move is
// nobody's until the incident closes, not a person's and not "the hive
// re-kicks it".
func TestHivePRFixStalledDeferredWaitsInTheTracker(t *testing.T) {
	now := cardTestNow
	pr := fixStalledTestPR(fixStalledTestLabels...)
	pr.SharedCIIncident = 412
	repos := fixStalledTestRepos(pr, fixStalledTestVerdict(), fixStalledTestEnv(false))
	decision := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if decision == nil || decision.YourTurn || !decision.WaitingElsewhere {
		t.Fatalf("decision = %+v, want waiting elsewhere", decision)
	}

	s := newTestServer()
	clock := now.Add(-3 * time.Hour)
	store := stagelabels.NewStore("", func() time.Time { return clock })
	s.stageStore = store
	store.Observe(stagelabels.Key(cardTestRepo, pr.Number), stagelabels.Fixing, "optional-check-failing:Mutation check (advisory)")
	clock = now
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = repos
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	resp := s.buildStageTracker(status, store, now)

	it := trackerItem(t, resp, "pr", pr.Number)
	if it.Stage != trackerNumberFixing {
		t.Fatalf("row stage = %d, want 070", it.Stage)
	}
	if it.Finisher != finisherElsewhere || it.FinisherReason != decision.Reason {
		t.Fatalf("finisher = %q %q, want elsewhere with the decision's reason", it.Finisher, it.FinisherReason)
	}
	if it.NeedsHuman || (it.NeedsHumanWhy != nil && it.NeedsHumanWhy.Source == fixStalledTestSource) {
		t.Fatalf("needs human = %v %+v, want none", it.NeedsHuman, it.NeedsHumanWhy)
	}
	if a := it.StageActor; a == nil || a.Kind != StageActorNone || a.Why != decision.Reason || !strings.Contains(a.Why, "#412") {
		t.Fatalf("stage actor = %+v, want nobody, waiting on #412", it.StageActor)
	}
	for _, w := range resp.WaitingOnHuman.Items {
		if w.Number == pr.Number && w.Type == "pr" {
			t.Fatalf("waiting on human lists #%d: it waits on the incident", pr.Number)
		}
	}
}

// An external-CI deferral lifts only on a push, a newly failing check or a
// re-run, and nothing in the hive re-runs the check: once the upstream fix
// lands nobody may touch the PR again. A PR past the stale period keeps
// the stale safety net, so it never waits with no end; a young one waits.
func TestHivePRFixStalledExternalCIKeepsTheSafetyNet(t *testing.T) {
	env := fixStalledTestEnv(false)
	old := fixStalledTestPR(fixStalledTestLabels...)
	old.ExternalCIDeferred = true
	old.CreatedAt = env.now.Add(-30 * 24 * time.Hour)
	old.UpdatedAt = env.now.Add(-20 * 24 * time.Hour)
	got := decidePROwnershipGated(old, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env)
	if !got.YourTurn || got.WaitingElsewhere || got.ReasonCode != OwnershipReasonStaleSafetyNet {
		t.Fatalf("old external-CI PR got %+v, want the stale safety net", got)
	}

	young := fixStalledTestPR(fixStalledTestLabels...)
	young.ExternalCIDeferred = true
	young.CreatedAt = env.now.Add(-48 * time.Hour)
	young.UpdatedAt = env.now.Add(-2 * time.Hour)
	got = decidePROwnershipGated(young, fixStalledTestVerdict(), false, config.DashboardIssueBandsConfig{}, env)
	if got.YourTurn || !got.WaitingElsewhere || got.Reason != hivePRFixExternalCIReason {
		t.Fatalf("young external-CI PR got %+v, want waiting on external CI", got)
	}
}
