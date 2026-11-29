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
