package dashboard

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	withheldTestHead = "cafe743"
	// withheldTestStep is the person's step on a dependency bot's PR in a
	// repo whose opt-in label is the default.
	withheldTestStep = "The hive may not write to this PR at this autonomy level: add the opt-in label hive-review, or merge, update or tick the bot's rebase box by hand"
)

// useDashboardWithheldLedger swaps in a fresh withheld ledger for one test.
func useDashboardWithheldLedger(t *testing.T) *writeback.WithheldLedger {
	t.Helper()
	ledger := writeback.NewWithheldLedger(nil)
	prev := dashboardWithheldLedger
	dashboardWithheldLedger = func() *writeback.WithheldLedger { return ledger }
	t.Cleanup(func() { dashboardWithheldLedger = prev })
	return ledger
}

func withheldTestEnv() ownershipEnv {
	env := ownershipEnv11565(6)
	env.writebackWithheld = writebackWithheldFor("octo")
	return env
}

// withheldBotPR is a Renovate PR in the card's test repo.
func withheldBotPR(n int, labels ...string) github.PullRequest {
	pr := cardPR(n, "renovate[bot]", labels...)
	pr.HeadRef = "renovate/digest"
	pr.HeadSHA = withheldTestHead
	pr.URL = "https://github.com/" + cardTestRepo + "/pull/" + strconv.Itoa(n)
	return pr
}

func noteWithheld(ledger *writeback.WithheldLedger, n int, step writeback.WithheldStep, head string) {
	ledger.Note(writeback.Withheld{Repo: cardTestRepo, Number: n, Step: step, Head: head, Kind: writeback.KindNeedsDecisionComment,
		Reason: writeback.ReasonNeedsLabel, OptInLabels: []string{writeback.DefaultOptInLabel}, OptInLifts: true})
}

func withheldTestRepos(env ownershipEnv, prs ...FrontendPR) []FrontendRepo {
	open := make([]any, 0, len(prs))
	for _, pr := range prs {
		open = append(open, pr)
	}
	repos := []FrontendRepo{{Full: cardTestRepo, Name: "demo", OpenPrs: open}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, env)
	return repos
}

// withheldMergeVerdict is the classifier's verdict for a PR whose sweep
// merge path the lane refused: an outstanding hand merge with the refusal
// attached.
func withheldMergeVerdict(n int) *github.MergeVerdict {
	return &github.MergeVerdict{
		State: github.MergeVerdictOutstanding, HandMerge: true,
		Reason:            writeback.WithheldStepText(writeback.ReasonNeedsLabel, []string{writeback.DefaultOptInLabel}, true),
		WritebackWithheld: &writeback.Withheld{Repo: cardTestRepo, Number: n, Step: writeback.WithheldStepMerge, Reason: writeback.ReasonNeedsLabel, OptInLabels: []string{writeback.DefaultOptInLabel}, OptInLifts: true},
	}
}

// Case 1, the live shape: a green Renovate digest PR the hive's reviewer
// approved, no opt-in label at L6, so the serialized lane refuses the sweep
// merge path every pass. On origin/v6 its verdict read eligible, the stage
// 080, the Overview card said it merges on its own, and no one's inbox held
// it. With the classifier's verdict (the refusal attached) it is the
// owner's turn on the Other row, with the step a person can take, and the
// card and the inbox agree. The stage label stays 080: no stage changes.
func TestWritebackWithheldMergeIsYourTurn(t *testing.T) {
	useDashboardWithheldLedger(t)
	pr := withheldBotPR(743, "stage/080-awaiting-merge-admission")
	verdict := withheldMergeVerdict(743)
	repos := withheldTestRepos(withheldTestEnv(), FrontendPR{PullRequest: pr, MergeVerdict: verdict})
	o := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if o == nil {
		t.Fatal("no decision stored")
	}
	checkOwnership11565(t, *o, want11565{OwnershipVerbReview, OwnershipReasonWritebackWithheld})
	if o.Reason != withheldTestStep || o.InboxRank != 1 {
		t.Fatalf("decision = %+v, want reason %q in the inbox", o, withheldTestStep)
	}
	band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: o}, cardTestInputs(nil))
	if band.Key != cardBandTurnOther || band.ReasonCode != "ownership:"+OwnershipReasonWritebackWithheld || band.Reason != o.Reason {
		t.Fatalf("card = %+v, want your-turn-other with the decision's reason, not merges on its own", band)
	}
	if strings.Contains(band.Reason, "merges on its own") {
		t.Fatalf("card reason %q still says it merges on its own", band.Reason)
	}
	if cardPRStageNumber(pr.Labels) != trackerNumberAwaitingMerge {
		t.Fatalf("stage label changed: %v", pr.Labels)
	}
	res := overviewCardClassify(&StatusPayload{Repos: repos}, cardTestInputs(nil))
	if res.card.YourTurnNotInInbox.PRs != 0 {
		t.Fatalf("not-in-inbox = %d: the card and the inbox disagree", res.card.YourTurnNotInInbox.PRs)
	}
}

// Case 2, the live shape: a Renovate PR red on a required check past the
// red-CI hand-off grace, no opt-in label at L6. The gate withholds the
// hand-off, so needs-human never lands and person_pr_needs_human (which
// reads only that label) never fires; on origin/v6 the PR was in no inbox
// while the card filed it under Other ("will not ask the bot to rebase").
// With the withheld hand-off noted it is the owner's turn on the same row,
// in the inbox, with the person's step.
func TestWritebackWithheldHandoffIsYourTurn(t *testing.T) {
	ledger := useDashboardWithheldLedger(t)
	noteWithheld(ledger, 611, writeback.WithheldStepHandoff, withheldTestHead)
	pr := withheldBotPR(611)
	pr.CIStatus, pr.FailingChecks, pr.MergeableState = "failure", []string{"build"}, "blocked"
	verdict := &github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "required-check-failing:build"}
	repos := withheldTestRepos(withheldTestEnv(), FrontendPR{PullRequest: pr, MergeVerdict: verdict})
	o := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if o == nil {
		t.Fatal("no decision stored")
	}
	checkOwnership11565(t, *o, want11565{OwnershipVerbReview, OwnershipReasonWritebackWithheld})
	if o.Reason != withheldTestStep || o.InboxRank != 1 {
		t.Fatalf("decision = %+v, want reason %q in the inbox", o, withheldTestStep)
	}
	if strings.ContainsAny(o.Reason, "@–—") {
		t.Fatalf("reason %q has an @ or a dash", o.Reason)
	}
	band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: o}, cardTestInputs(nil))
	if band.Key != cardBandTurnOther || band.Group != cardGroupYourTurn || band.ReasonCode != "ownership:"+OwnershipReasonWritebackWithheld {
		t.Fatalf("card = %+v, want your-turn-other from the decision", band)
	}
	res := overviewCardClassify(&StatusPayload{Repos: repos}, cardTestInputs(nil))
	if res.card.YourTurnNotInInbox.PRs != 0 {
		t.Fatalf("not-in-inbox = %d: the card and the inbox disagree", res.card.YourTurnNotInInbox.PRs)
	}

	// A new head the bot pushed is not the withheld one.
	moved := pr
	moved.HeadSHA = "beef611"
	if got := decidePROwnershipGated(moved, verdict, false, config.DashboardIssueBandsConfig{}, withheldTestEnv()); got.ReasonCode == OwnershipReasonWritebackWithheld {
		t.Fatalf("a new head kept the old head's withheld hand-off: %+v", got)
	}
}

// Guards: the opt-in label present (the gate allows, the hive acts as
// before), the hive's own PR (the gate never withholds it), a draft and a
// PR nothing was withheld on keep the decision they had. A merge refusal in
// the ledger is never read on its own: only the classifier's verdict, which
// it attaches to an eligible verdict alone, carries one. A hand-off noted
// for an older head is not this head's.
func TestWritebackWithheldGuards(t *testing.T) {
	ledger := useDashboardWithheldLedger(t)
	eligible := &github.MergeVerdict{State: github.MergeVerdictEligible, Reason: "the sweep would merge this now"}
	optedIn := withheldBotPR(1, writeback.DefaultOptInLabel)
	app := withheldBotPR(2)
	app.Author, app.HeadRef, app.AppAuthored = "hive[bot]", "fix/thing", true
	draft := withheldBotPR(3)
	draft.Draft = true
	untouched := withheldBotPR(4)
	ledgerMergeOnly := withheldBotPR(5)
	noteWithheld(ledger, 5, writeback.WithheldStepMerge, "")
	optedInHandoff := withheldBotPR(6, writeback.DefaultOptInLabel)
	noteWithheld(ledger, 6, writeback.WithheldStepHandoff, withheldTestHead)
	oldHead := withheldBotPR(7)
	noteWithheld(ledger, 7, writeback.WithheldStepHandoff, "older")
	for _, tc := range []struct {
		name    string
		pr      github.PullRequest
		verdict *github.MergeVerdict
	}{
		{"opt-in label present on a verdict with the refusal", optedIn, withheldMergeVerdict(1)},
		{"hive-authored", app, withheldMergeVerdict(2)},
		{"draft", draft, withheldMergeVerdict(3)},
		{"nothing withheld", untouched, eligible},
		{"a merge refusal in the ledger alone", ledgerMergeOnly, eligible},
		{"opt-in label present on a withheld hand-off", optedInHandoff, nil},
		{"a hand-off withheld for another head", oldHead, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePROwnershipGated(tc.pr, tc.verdict, false, config.DashboardIssueBandsConfig{}, withheldTestEnv())
			if got.ReasonCode == OwnershipReasonWritebackWithheld {
				t.Fatalf("got %+v, want no withheld decision", got)
			}
		})
	}
	// The opted-in PR merges on its own, as before.
	if band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: optedIn, verdict: eligible}, cardTestInputs(nil)); band.Key != cardBandWillMerge {
		t.Fatalf("opted-in card = %+v, want will-merge", band)
	}
}

// The Activity monitor's row is Needs human with the same step, in
// Waiting on you, for the head the decision was made on.
func TestWritebackWithheldWaitsOnYouInTheTracker(t *testing.T) {
	ledger := useDashboardWithheldLedger(t)
	noteWithheld(ledger, 611, writeback.WithheldStepHandoff, withheldTestHead)
	pr := withheldBotPR(611)
	pr.CIStatus, pr.FailingChecks = "failure", []string{"build"}
	repos := withheldTestRepos(withheldTestEnv(), FrontendPR{PullRequest: pr})
	decision := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if decision == nil || decision.ReasonCode != OwnershipReasonWritebackWithheld {
		t.Fatalf("decision = %+v", decision)
	}
	build := func(head string) []StageTrackerItem {
		it := StageTrackerItem{Repo: cardTestRepo, Number: pr.Number, Kind: "pr", Head: withheldTestHead, Stage: trackerNumberReviewed}
		stageTrackerSetFinisher(&it, repos[0].Ownership, false)
		stageTrackerSetWritebackWithheld(&it, repos[0].Ownership)
		it.Head = head
		return []StageTrackerItem{it}
	}
	items := build(withheldTestHead)
	needsHuman, _ := stageTrackerHumanCounts(items)
	waiting := stageTrackerWaitingOnHuman(items)
	it := items[0]
	if needsHuman != 1 || it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != needsHumanSourceWritebackWithheld || it.NeedsHumanWhy.Reason != decision.Reason {
		t.Fatalf("needs human = %d %+v, want the withheld step", needsHuman, it.NeedsHumanWhy)
	}
	if !it.WaitingOnYou || waiting.Count != 1 {
		t.Fatalf("waiting = %+v (row %v), want the row waiting on you", waiting, it.WaitingOnYou)
	}
	if a := stageTrackerHumanAttention(it); a == nil || a.Reason != decision.Reason {
		t.Fatalf("human attention = %+v, want the withheld step", a)
	}
	moved := build("beef611")
	stageTrackerHumanCounts(moved)
	if moved[0].NeedsHumanWhy != nil && moved[0].NeedsHumanWhy.Source == needsHumanSourceWritebackWithheld {
		t.Fatalf("a new head kept the old head's step: %+v", moved[0].NeedsHumanWhy)
	}
}

// prs_by_band serves the same row: your_turn, the Other card band and the
// step as card_reason.
func TestWritebackWithheldPRsByBandRow(t *testing.T) {
	ledger := useDashboardWithheldLedger(t)
	noteWithheld(ledger, 611, writeback.WithheldStepHandoff, withheldTestHead)
	s := NewServerWithAuth(0, "secret", nil)
	s.deps = &Dependencies{Config: &config.Config{HiveID: "h1", Dashboard: config.DashboardConfig{AuthToken: "secret"}}}
	pr := withheldBotPR(611)
	pr.CIStatus, pr.FailingChecks = "failure", []string{"build"}
	s.statusMu.Lock()
	s.status = &StatusPayload{HiveID: "h1", GitHubBaseURL: "https://github.com", Repos: withheldTestRepos(withheldTestEnv(), FrontendPR{PullRequest: pr})}
	s.statusMu.Unlock()

	got, err := dashboardAdminMCPProvider{server: s, authorization: "Bearer secret"}.Read(context.Background(), adminmcp.ToolPrsByBand, map[string]any{"card_band": cardBandTurnOther})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := got.(map[string]any)
	rows, _ := body["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("rows = %#v, want the withheld PR", body["rows"])
	}
	row, _ := rows[0].(map[string]any)
	reason, _ := row["card_reason"].(string)
	if row["your_turn"] != true || row["card_group"] != cardGroupYourTurn || row["reason_code"] != OwnershipReasonWritebackWithheld ||
		!strings.Contains(reason, "add the opt-in label hive-review") {
		t.Fatalf("row = %#v, want your turn on the Other row with the step", row)
	}
}
