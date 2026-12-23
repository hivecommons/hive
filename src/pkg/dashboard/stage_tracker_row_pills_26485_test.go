package dashboard

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26485: the row pills say what holds an item, and only while
// it is true.

func TestNeedsRebasePillFollowsMergeState(t *testing.T) {
	for _, tc := range []struct {
		state string
		stale bool
	}{
		{"dirty", false}, {"conflicting", false}, {"behind", false}, {"", false}, {"unknown", false},
		{"clean", true}, {"unstable", true}, {"blocked", true}, {"has_hooks", true},
	} {
		t.Run("state "+tc.state, func(t *testing.T) {
			pr := github.PullRequest{Labels: []string{"kind/bug", "Needs-Rebase"}, MergeableState: tc.state}
			labels, stale := stageTrackerLiveLabels(pr)
			if stale != tc.stale || labelSet(labels)[modNeedsRebase] == tc.stale || !labelSet(labels)["kind/bug"] {
				t.Fatalf("labels = %v, stale = %v, want stale %v", labels, stale, tc.stale)
			}
			if len(pr.Labels) != 2 {
				t.Fatalf("the pull request's own labels changed: %v", pr.Labels)
			}
		})
	}
	if _, stale := stageTrackerLiveLabels(github.PullRequest{MergeableState: "clean"}); stale {
		t.Fatal("a pull request without the label has nothing stale")
	}
}

// The built row: a label left over on a branch that merges draws no pill and
// folds no rebase into the merge offer; a real conflict keeps both.
func TestStageTrackerRowDropsStaleNeedsRebase(t *testing.T) {
	row := func(state string) StageTrackerItem {
		return realBlockerRow(t, authorOwnedLaneTestServer(t), github.PullRequest{Number: 322, Author: "clubanderson", HeadSHA: "aaa", BaseRef: "main",
			CIStatus: "success", MergeableState: state, Labels: []string{modNeedsRebase}}, stagelabels.Reviewed, "")
	}
	stale := row("clean")
	if slices.Contains(stale.Modifiers, modNeedsRebase) || !slices.Contains(stale.StaleLabels, modNeedsRebase) || stageTrackerNeedsRebase(stale) {
		t.Fatalf("stale label: modifiers %v, stale %v, needs rebase %v", stale.Modifiers, stale.StaleLabels, stageTrackerNeedsRebase(stale))
	}
	live := row("dirty")
	if !slices.Contains(live.Modifiers, modNeedsRebase) || !stageTrackerNeedsRebase(live) {
		t.Fatalf("a conflicting branch lost its pill: %v", live.Modifiers)
	}
}

func TestStageTrackerMergeBlocker(t *testing.T) {
	const head = "abc1234"
	approved := &StageTrackerActivity{Head: head, State: "approved", PerspectivesDone: 5, PerspectivesTotal: 5}
	asked := &StageTrackerActivity{Head: head, State: "human_decision", PerspectivesDone: 5, PerspectivesTotal: 5}
	since := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	pr := func(stage stagelabels.Stage, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: "acme/api", Number: 312, Kind: "pr", Stage: stage.Number(), Head: head, BaseRef: "main", ReviewActivity: approved, StageSince: &since}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	for _, tc := range []struct {
		name, kind, text string
		it               StageTrackerItem
	}{
		{"needs-human label on an approved head", mergeBlockerNeedsHuman, "held by the needs-human label · remove it to merge",
			pr(stagelabels.NeedsDecision, func(it *StageTrackerItem) {
				it.Labels, it.Reason = []string{"lgtm", "needs-human"}, "label:needs-human"
			})},
		{"needs-human label in the merge queue column", mergeBlockerNeedsHuman, "held by the needs-human label · remove it to merge",
			pr(stagelabels.AwaitingMergeAdmission, func(it *StageTrackerItem) { it.Labels = []string{"needs-human"} })},
		{"sentinel alert outranks the label", mergeBlockerSentinel, "held by the sentinel alert · a person must press Confirm safe",
			pr(stagelabels.NeedsDecision, func(it *StageTrackerItem) { it.SentinelAlert, it.Labels = true, []string{"needs-human"} })},
		{"hold", mergeBlockerHold, "held by the do-not-merge/hold label · release the hold to merge",
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) {
				it.Labels, it.Modifiers = []string{"do-not-merge/hold"}, []string{modHold}
			})},
		{"contributor's conflict", mergeBlockerConflict, "conflicts with main · rebase it to merge",
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) { it.baseConflict = true })},
		{"the hive's own conflict", mergeBlockerConflict, "conflicts with main · the hive rebases it",
			pr(stagelabels.Fixing, func(it *StageTrackerItem) { it.baseConflict, it.AuthorKind = true, authorKindHive })},
		{"behind its base", mergeBlockerConflict, "behind main · rebase it to merge",
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsRebase} })},
		{"standing change request", mergeBlockerChanges, "held by the change request from @mona · they re-review or it is dismissed",
			pr(stagelabels.AwaitingMergeAdmission, func(it *StageTrackerItem) { it.ChangesRequestedBy = []string{"mona"} })},
		{"review done, sign-off missing", mergeBlockerSignOff, "the review asks for a person's sign-off · approve it to merge",
			pr(stagelabels.NeedsDecision, func(it *StageTrackerItem) { it.ReviewActivity = asked })},
		{"required check failing", gateWaitChecksFailing, "waiting on required checks failing: lint",
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) {
				it.CIActivity = &StageTrackerActivity{Head: head, State: "failing", ChecksFailing: []string{"lint"}}
			})},
		{"CI still running, nobody asked", gateWaitCIRunning, "waiting on CI running (3/9)",
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) {
				it.CIActivity = &StageTrackerActivity{Head: head, State: "running", ChecksPassed: 3, ChecksTotal: 9}
			})},
		{"reason from an older commit is not repeated", mergeBlockerWaiting, mergeBlockerNextPass,
			pr(stagelabels.Reviewed, func(it *StageTrackerItem) { it.Reason, it.reasonOnOtherHead = "label:needs-rebase", true })},
		{"approved and queued", "", "", pr(stagelabels.AwaitingMergeAdmission, nil)},
		{"merging", "", "", pr(stagelabels.MergeQueue, func(it *StageTrackerItem) { it.Labels = []string{"needs-human"} })},
		{"review not finished", "", "", pr(stagelabels.ReviewPending, func(it *StageTrackerItem) {
			it.Labels = []string{"needs-human"}
			it.ReviewActivity = &StageTrackerActivity{Head: head, State: "reviewing", PerspectivesDone: 3, PerspectivesTotal: 5}
		})},
		{"approval of an older commit", "", "", pr(stagelabels.Reviewed, func(it *StageTrackerItem) {
			it.Labels = []string{"needs-human"}
			it.ReviewActivity = &StageTrackerActivity{Head: "old", State: "approved"}
		})},
		{"draft", "", "", pr(stagelabels.Reviewed, func(it *StageTrackerItem) { it.Modifiers = []string{modDraft} })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []StageTrackerItem{tc.it, {Repo: "acme/api", Number: 300, Kind: "issue", LinkedPRs: []StageTrackerLinkedPR{{Number: 312, Head: tc.it.Head, Stage: tc.it.Stage}}}}
			stageTrackerResolveHumanGates(items, since)
			stageTrackerResolveMergeBlockers(items)
			got := items[0].MergeBlocker
			if tc.kind == "" {
				if got != nil {
					t.Fatalf("blocker = %+v, want none", got)
				}
				return
			}
			if got == nil || got.Kind != tc.kind || got.Text != tc.text {
				t.Fatalf("blocker = %+v, want %s %q", got, tc.kind, tc.text)
			}
			if items[1].LinkedPRs[0].MergeBlocker != got {
				t.Errorf("the issue row does not carry its PR's blocker: %+v", items[1].LinkedPRs[0].MergeBlocker)
			}
		})
	}
}

func TestStageTrackerWithheldPill(t *testing.T) {
	covered := AdmissionWithheldItem{Reason: contributorAdmissionReasonOpenPRClaim, ClaimURL: "https://github.com/acme/api/pull/312"}
	for _, tc := range []struct {
		name, want string
		it         StageTrackerItem
		w          AdmissionWithheldItem
	}{
		{"covering PR on the row", "", StageTrackerItem{LinkedPRs: []StageTrackerLinkedPR{{Number: 312}}}, covered},
		{"in flight with its PR on the row", "", StageTrackerItem{LinkedPR: 312}, AdmissionWithheldItem{Reason: withheldReasonInFlight}},
		{"tracker badge on the row", "", StageTrackerItem{IsTracker: true}, AdmissionWithheldItem{Reason: withheldReasonTracker}},
		{"covering PR not on the row", "waiting for PR #312 to merge or close", StageTrackerItem{}, covered},
		{"in flight, no PR", "an agent is working on it · free again when that session ends", StageTrackerItem{}, AdmissionWithheldItem{Reason: withheldReasonInFlight}},
		{"operator hold", "held by an operator · release the hold to hand it out", StageTrackerItem{}, AdmissionWithheldItem{Reason: filterOperatorHold}},
		{"any other reason", "not handed out to agents: repository archived", StageTrackerItem{}, AdmissionWithheldItem{Reason: filterArchivedRepo}},
	} {
		if got := stageTrackerWithheldPill(tc.it, tc.w); got != tc.want {
			t.Errorf("%s: pill = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestStageTrackerRowPillsJS runs the chip renderer: one pill names the
// blocker, and the modifier or Sentinel pill that says the same steps aside or
// stands for it.
func TestStageTrackerRowPillsJS(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowsPreludeJS(t, html)+"\n"+strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_BLOCKER_MODS"),
		jsConstLine(t, html, "STAGE_TRACKER_BLOCKER_OWN_PILL"),
		jsFunc(t, html, "stageTrackerMergeBlockerShown"),
		jsFunc(t, html, "stageTrackerMergeBlockerHtml"),
		jsFunc(t, html, "stageTrackerWithheldChipHtml"),
	}, "\n")+stageTrackerRowsFixtureJS+`
const pr = (over) => Object.assign({ repo: 'acme/api', number: 312, kind: 'pr', stage: 80, head: 'abc', modifiers: [] }, over);
const blockers = h => (h.match(/data-ham-merge-blocker="([^"]*)"/g) || []);
let h = stageTrackerChipsHtml(pr({ merge_blocker: { kind: 'needs-human', text: 'held by the needs-human label · remove it to merge' } }), { gate: true });
assert.strictEqual(blockers(h).length, 1, h);
assert.ok(h.includes('>held by the needs-human label · remove it to merge<'), h);
// The conflict is said once.
const conflict = { kind: 'conflict', text: 'conflicts with main · rebase it to merge' };
h = stageTrackerChipsHtml(pr({ modifiers: ['needs-rebase'], merge_blocker: conflict }), {});
assert.ok(blockers(h).length === 1 && !h.includes('ham-mod-needs-rebase'), h);
h = stageTrackerChipsHtml(pr({ modifiers: ['needs-rebase'] }), {});
assert.ok(!blockers(h).length && h.includes('ham-mod-needs-rebase'), 'without a finished review the pill stays: ' + h);
// The Sentinel pill is itself the reason; while it is deferred the blocker speaks.
const alert = { sentinel_alert: true, merge_blocker: { kind: 'sentinel', text: 'held by the sentinel alert · a person must press Confirm safe' } };
h = stageTrackerChipsHtml(pr(alert), { gate: true });
assert.ok(!blockers(h).length && h.includes('ham-badge-sentinel'), h);
h = stageTrackerChipsHtml(pr(Object.assign({ stage: 60, deferred_modifiers: ['sentinel'] }, alert)), { gate: true });
assert.ok(blockers(h).length === 1 && !h.includes('ham-badge-sentinel'), h);
// An issue that draws its covering PR wears no withheld pill, whatever the payload says.
const withheld = { reason: 'in_flight', short: 'already in flight', pill: 'an agent is working on it · free again when that session ends' };
const issue = { repo: 'acme/api', number: 300, kind: 'issue', stage: 10, modifiers: [], withheld };
assert.ok(stageTrackerWithheldChipHtml(issue).includes('>an agent is working on it · free again when that session ends<'));
assert.strictEqual(stageTrackerWithheldChipHtml(Object.assign({}, issue, { linked_prs: [{ number: 312 }] })), '');
assert.strictEqual(stageTrackerWithheldChipHtml(Object.assign({}, issue, { withheld: Object.assign({}, withheld, { pill: '' }) })), '');
assert.ok(!stageTrackerWithheldChipHtml(issue).includes('held back'));
`)
}

// TestOneTermMergeTrain keeps the retired name of the merge train out of every
// text a person reads (the owner's ruling, hivecommons/hive#26259): dashboard
// sources, Go captions and docs.
func TestOneTermMergeTrain(t *testing.T) {
	banned := regexp.MustCompile(`(?i)preparation[\s-]+trains?\b`)
	for _, root := range []string{"static-src", ".", filepath.Join("..", "..", "docs")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			switch ext := filepath.Ext(path); {
			case ext == ".js" && !strings.HasSuffix(path, ".test.js"), ext == ".html", ext == ".md", ext == ".css",
				ext == ".go" && !strings.HasSuffix(path, "_test.go"):
			default:
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if m := banned.Find(raw); m != nil {
				t.Errorf("%s says %q: the one term is merge train", path, m)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
