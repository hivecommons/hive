package dashboard

import (
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// heldPR is a pull request whose two runs GitHub holds, none of its five
// required checks reported, as the row of hivecommons.github.io#602 was.
func heldPR(change func(*github.PRWorkflowApproval)) github.PullRequest {
	wa := &github.PRWorkflowApproval{Pending: 2, RunIDs: []int64{1, 2}}
	if change != nil {
		change(wa)
	}
	return github.PullRequest{Repo: "acme/site", Number: 602, Author: "github-actions[bot]", HeadSHA: "abc", State: "open", CIStatus: "pending",
		CIActivity: &github.PRCIActivity{Head: "abc", WorkflowApproval: wa}}
}

func heldRow(pr github.PullRequest, trusted, allowed bool) StageTrackerItem {
	it := StageTrackerItem{Kind: "pr", Repo: pr.Repo, Number: pr.Number, Author: pr.Author, Head: pr.HeadSHA, Stage: trackerNumberNeedsDecision,
		Reason: "workflow-approval-required:held-runs:1,2", authorTrusted: trusted,
		CIActivity:     &StageTrackerActivity{Head: pr.HeadSHA, State: "missing", ChecksTotal: 5, ChecksPending: []string{"a", "b", "c", "d", "e"}},
		ReviewActivity: &StageTrackerActivity{Head: pr.HeadSHA, State: "unassigned", PerspectivesTotal: 5}}
	it.CIActivity.HeldRuns = stageTrackerHeldRunsOf(pr, trusted, allowed)
	it.MidFlight = stageTrackerMidFlightFor(it)
	return it
}

func TestHeldCIRow(t *testing.T) {
	diff := &github.WorkflowApprovalDiff{Files: []string{"a.go", "b.go", "c.go", "d.go"}, Total: 6}
	for _, tc := range []struct {
		name             string
		trusted, allowed bool
		change           func(*github.PRWorkflowApproval)
		asks             bool
		facts            []string
	}{
		{name: "an outside contributor is asked about at once", asks: true,
			change: func(wa *github.PRWorkflowApproval) {
				wa.Denied, wa.Why, wa.Diff = true, github.WorkflowApprovalWhyAuthor, diff
			},
			facts: []string{"not a trusted author", "6 files changed: a.go, b.go, c.go and 3 more", "no workflow file changed"}},
		{name: "a trusted bot that changes a workflow file", trusted: true, asks: true,
			change: func(wa *github.PRWorkflowApproval) {
				wa.Denied, wa.Why = true, github.WorkflowApprovalWhyWorkflowFiles
				wa.Diff = &github.WorkflowApprovalDiff{Files: []string{".github/workflows/x.yml"}, Total: 1, WorkflowFiles: []string{".github/workflows/x.yml"}, SensitiveFiles: []string{".github/workflows/x.yml"}}
			}, facts: []string{"workflow files changed: .github/workflows/x.yml"}},
		{name: "GitHub refused the hive", trusted: true, asks: true,
			change: func(wa *github.PRWorkflowApproval) {
				wa.PermissionDenied, wa.Why = true, github.WorkflowApprovalWhyRefused
			}, facts: []string{"Actions write permission", "could not read which files"}},
		{name: "a trusted bot the hive has not decided about", trusted: true},
		{name: "allowed a moment ago", allowed: true, change: func(wa *github.PRWorkflowApproval) { wa.Denied = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := heldRow(heldPR(tc.change), tc.trusted, tc.allowed)
			row, _ := stageTrackerResolveRow(it)
			if row.Stage != simpleStageCI || row.Fact != "held" {
				t.Fatalf("row reads %q %q, want CI · held", row.Stage, row.Fact)
			}
			it.Simple = &row
			items := []StageTrackerItem{it}
			stageTrackerShortWhys(items)
			row = *items[0].Simple
			o := askpolicy.Resolve(stageTrackerAskFacts(items[0]), nil)
			if row.NeedsDecision != tc.asks || o.Asks() != tc.asks {
				t.Fatalf("row asks %v, the rule asks %v, want %v (line %q)", row.NeedsDecision, o.Asks(), tc.asks, o.Line())
			}
			if !tc.asks {
				return
			}
			if row.Approve != decisionActionAllowCI || row.Why != "Allow CI to run on this pull request?" || !row.NoDelegate {
				t.Fatalf("ask = %+v, want the question and its one button", row)
			}
			for _, want := range tc.facts {
				if !strings.Contains(row.Facts, want) {
					t.Errorf("facts %q do not say %q", row.Facts, want)
				}
			}
			if tc.trusted && (strings.Contains(row.Facts, "not a trusted author") || o.Ask.Kind == askpolicy.AskPRUntrustedAuthor) {
				t.Errorf("a trusted bot is called an outside contributor: %q %q", row.Facts, o.Ask.Kind)
			}
			if rules := stageTrackerAskOffGrammar(items[0]); len(rules) != 0 {
				t.Errorf("the ask breaks %v", rules)
			}
		})
	}
}

// A hold, a red check and a security flag come first.
func TestHeldCINeverOutranksAPersonsHoldOrARedHead(t *testing.T) {
	denied := func(wa *github.PRWorkflowApproval) { wa.Denied = true }
	for name, change := range map[string]func(*StageTrackerItem){
		"hold":     func(it *StageTrackerItem) { it.Hold = &StageTrackerHold{} },
		"red":      func(it *StageTrackerItem) { it.CIActivity.ChecksFailing, it.CIActivity.State = []string{"a"}, "failing" },
		"draft":    func(it *StageTrackerItem) { it.Modifiers = []string{modDraft} },
		"sentinel": func(it *StageTrackerItem) { it.SentinelAlert = true },
	} {
		it := heldRow(heldPR(denied), false, false)
		change(&it)
		if row, _ := stageTrackerResolveRow(it); row.Fact == simpleFactHeld {
			t.Errorf("%s: row reads %q %q", name, row.Stage, row.Fact)
		}
	}
}

func TestHeldCIPopoverLeadsWithAllow(t *testing.T) {
	d := decisionForPR(heldRow(heldPR(func(wa *github.PRWorkflowApproval) { wa.Denied = true }), false, false), nil, "", false)
	if len(d.Options) < 2 || d.Options[0].Action != decisionActionAllowCI || !d.Options[0].Enabled ||
		slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionApprove }) {
		t.Fatalf("options = %+v, want Allow CI to run first and no merge approval", d.Options)
	}
}

// auto_merge.trusted_bot_authors decides who is trusted, on a branch of the
// repository itself.
func TestTrustedBotOnOwnBranchIsNotAnOutsideContributor(t *testing.T) {
	cfg := &config.Config{}
	cfg.AutoMerge.TrustedBotAuthors = []string{"github-actions[bot]"}
	for _, tc := range []struct {
		author   string
		fromFork bool
		want     bool
	}{{"github-actions[bot]", false, true}, {"GitHub-Actions[bot]", false, true}, {"github-actions[bot]", true, false}, {"octocat", false, false}} {
		if got := stageTrackerTrustedBotPR(cfg, github.PullRequest{Author: tc.author, FromFork: tc.fromFork}); got != tc.want {
			t.Errorf("%s fork=%v: trusted = %v, want %v", tc.author, tc.fromFork, got, tc.want)
		}
	}
}
