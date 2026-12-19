package automerge

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Fixer exhausted on the hive's own PR (hivecommons/hive#15744): the fix
// dispatcher refused another fix every cycle (fix-attempts-exhausted, 6
// attempts) while #15308 sat at 070 reading "Fixing" for 13h. The stage
// pass now parks it at 085 with the attempt count in the reason and posts
// the decision comment once per head.

func fixerExhaustedHarness(t *testing.T) (*offlineAdoptHarness, func(), map[int]review.FixDispatchStatus) {
	t.Helper()
	o, done := newOfflineAdoptHarness(t, true)
	status := map[int]review.FixDispatchStatus{}
	changes := ContributorLaneVerdict{Configured: true, Verdict: "changes_requested", HumanSummaries: []string{"handler drops the error from Close()\nmore detail"}}
	o.e.contributorLaneVerdict = func(string, int, string) ContributorLaneVerdict { return changes }
	o.e.fixDispatch = func(_ string, number int, _ string) (review.FixDispatchStatus, bool) {
		st, ok := status[number]
		return st, ok
	}
	return o, done, status
}

func hiveFixingPR(number int, head string, labels ...string) *gh.PullRequest {
	pr := adoptPR(number, head, labels...)
	pr.User = &gh.User{Login: gh.Ptr(testHiveAppBotLogin), Type: gh.Ptr("Bot")}
	pr.Head.Ref = gh.Ptr("hive/fix-" + head)
	pr.Head.Repo = &gh.Repository{FullName: gh.Ptr("acme/widget")}
	return pr
}

// hiveFixingPRNoIssue is a hive PR that closes no issue: nothing to
// re-author for, so exhaustion parks it for a person.
func hiveFixingPRNoIssue(number int, head string, labels ...string) *gh.PullRequest {
	pr := hiveFixingPR(number, head, labels...)
	pr.Body = gh.Ptr("Tidy the widget.\n\n-- hive: backend=pi model=gpt-6\n")
	return pr
}

func decisionComments(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, stagelabels.DecisionCommentMarker) {
			out = append(out, c)
		}
	}
	return out
}

func TestFixerExhaustedParksHivePRAtNeedsDecisionOnce(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)

	// Attempts left: the PR stays on its fixing stage.
	status[90] = review.FixDispatchStatus{Attempts: 3}
	o.observeSelf(hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.Fixing {
		t.Fatalf("with attempts left = %s (%q)", rec.Stage, rec.Reason)
	}

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.api.reset()
	o.clock.advance(time.Minute)
	o.observeSelf(hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.FixerExhaustedReason(6) {
		t.Fatalf("after exhaustion = %s (%q)", rec.Stage, rec.Reason)
	}
	if n, ok := stagelabels.ParseFixerExhausted(rec.Reason); !ok || n != 6 {
		t.Fatalf("reason %q does not parse to 6 attempts", rec.Reason)
	}
	comments := decisionComments(o.api)
	if len(comments) != 1 {
		t.Fatalf("decision comments = %d, want 1: %q", len(comments), comments)
	}
	for _, want := range []string{"gave up after 6 attempts", "last reviewer finding: handler drops the error from Close()", "Give direction", "Hand it to a person", "Close as not planned"} {
		if !strings.Contains(comments[0], want) {
			t.Fatalf("decision comment lacks %q:\n%s", want, comments[0])
		}
	}
	if strings.Contains(comments[0], "more detail") {
		t.Fatalf("decision comment carries more than the finding's first line:\n%s", comments[0])
	}

	// Same head, next pass: no second comment.
	o.clock.advance(5 * time.Minute)
	o.observeSelf(hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if got := decisionComments(o.api); len(got) != 1 {
		t.Fatalf("decision comments after second pass = %d, want 1", len(got))
	}
	if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("second pass moved the PR to %s", rec.Stage)
	}

	// A fix in flight on a new head is a fixing stage again.
	status[90] = review.FixDispatchStatus{Active: true, Agent: "fixer", Attempts: 1}
	o.observeSelf(hiveFixingPRNoIssue(90, "ddd", "stage/085-needs-decision"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.Fixing {
		t.Fatalf("new head with an active fix = %s (%q)", rec.Stage, rec.Reason)
	}
}

// Both stage drivers (projectbluefin/utah-packages#1278): the engine loop
// runs the pass on its long-lived engine, the governor's automerge sweep on
// a one-shot engine built from its own Options (ApplyStageLabels). Built
// from options carrying the same FixDispatchStatus, both route the hive's
// PR whose fixer gave up to 085 fixer-exhausted:N, pass after pass, so the
// label does not flip 070/085 and the dampener never freezes it at 070.
func TestFixerExhaustedSameStageFromBothDrivers(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)
	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	pr := func() *gh.PullRequest { return hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing") }
	want := func(driver string, pass int) {
		t.Helper()
		rec, _ := o.e.stageStoreOrShared().Get(key)
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.FixerExhaustedReason(6) {
			t.Fatalf("pass %d (%s) = %s (%q), want %s (%q)", pass, driver, rec.Stage, rec.Reason, stagelabels.NeedsDecision, stagelabels.FixerExhaustedReason(6))
		}
	}
	// The governor's one-shot engine: the process-shared tracker and store,
	// and the same stage callbacks the engine loop's options carry.
	governorPass := func() {
		t.Helper()
		g := New(o.e.transport, Options{
			Now:                    o.e.now,
			StageLabelPolicy:       o.e.stageLabelPolicy,
			StageTracker:           o.e.stageTracker,
			StageStore:             o.e.stageStore,
			ContributorNudge:       o.e.contributorNudge,
			ContributorLaneVerdict: o.e.contributorLaneVerdict,
			RebaseResolver:         o.e.rebaseResolver,
			RebaseEpisode:          o.e.rebaseEpisode,
			FixDispatchStatus:      o.e.fixDispatch,
		})
		o.adopt.mu.Lock()
		o.adopt.heads[90] = "ccc"
		o.adopt.mu.Unlock()
		g.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr(), contributorLaneReasonChangesRequested, false, nil)
		g.noteStageRole("acme", "widget", 90, stagelabels.RoleTrusted)
		if _, err := g.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	o.observeSelf(pr(), contributorLaneReasonChangesRequested)
	want("engine loop", 1)
	for pass := 2; pass <= 7; pass++ {
		o.clock.advance(5 * time.Minute)
		if pass%2 == 0 {
			governorPass()
			want("governor sweep", pass)
			continue
		}
		o.observeSelf(pr(), contributorLaneReasonChangesRequested)
		want("engine loop", pass)
	}
}

func TestFixerExhaustedIgnoresContributorPR(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	status[7] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observe(adoptPR(7, "aaa", "stage/072-returned-to-contributor", "role/contributor", "author/clanker"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); rec.Stage == stagelabels.NeedsDecision {
		t.Fatalf("contributor PR parked at 085 on the hive's fixer status: %+v", rec)
	}
	if got := decisionComments(o.api); len(got) != 0 {
		t.Fatalf("decision comments on a contributor PR = %d", len(got))
	}
}

// Owner on #16456: "we should not need a re-author pill on a hive agent's
// PR." The first exhaustion of a hive PR re-authors it automatically —
// marker label on the issue, note, superseded label, close, store record,
// reason re-authoring:<issue> — and never parks at 085. The second
// exhaustion for the same issue parks with the remaining answers only.
func TestFixerExhaustedHivePRReauthorsItselfOnce(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)
	setStagePRTruth(12)

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.Fixing || rec.Reason != stagelabels.ReauthoringReason(12) {
		t.Fatalf("first exhaustion = %s (%q), want 070 re-authoring:12", rec.Stage, rec.Reason)
	}
	if !rec.Reauthored() || rec.ReauthorIssue != 12 || rec.ReauthorHead != "ccc" || rec.ReauthorAttempts != 6 || !rec.ReauthorNoted {
		t.Fatalf("store record = %+v", rec)
	}
	if got := decisionComments(o.api); len(got) != 0 {
		t.Fatalf("decision comment posted on an auto re-author: %q", got)
	}
	var notes []string
	for _, c := range o.api.comments {
		if strings.HasPrefix(c, reauthorMarker) {
			notes = append(notes, c)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "gave up on this PR after 6 attempts") || !strings.Contains(notes[0], "fresh PR for #12 from the current `v5`") {
		t.Fatalf("re-author notes = %q", notes)
	}
	added := o.addedLabels()
	for _, want := range []string{stagelabels.LabelReauthored, "hive/superseded"} {
		if !slices.Contains(added, want) {
			t.Fatalf("labels added %q lack %q", added, want)
		}
	}
	if !slices.Contains(o.adopt.prEdits, "90:closed") {
		t.Fatalf("PR edits = %q, want 90 closed", o.adopt.prEdits)
	}
	if got := o.e.stageStoreOrShared().ReauthoredFor("acme/widget", 12); got != 90 {
		t.Fatalf("ReauthoredFor(12) = %d, want 90", got)
	}

	// The fresh PR for the same issue exhausts its fixer too: parked at
	// 085 naming the earlier re-author; no second re-author, no re-author
	// option in the comment.
	setStagePRTruth(12, stagelabels.LabelReauthored)
	o.api.reset()
	o.adopt.prEdits = nil
	o.clock.advance(time.Hour)
	status[91] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(91, "ddd", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	rec91, _ := o.e.stageStoreOrShared().Get(stageKey("acme", "widget", 91))
	if rec91.Stage != stagelabels.NeedsDecision || rec91.Reason != stagelabels.FixerExhaustedReason(6) || rec91.Reauthored() {
		t.Fatalf("second exhaustion = %s (%q) reauthored=%v, want 085 fixer-exhausted:6", rec91.Stage, rec91.Reason, rec91.Reauthored())
	}
	if len(o.adopt.prEdits) != 0 {
		t.Fatalf("second exhaustion closed a PR: %q", o.adopt.prEdits)
	}
	comments := decisionComments(o.api)
	if len(comments) != 1 {
		t.Fatalf("decision comments = %d, want 1: %q", len(comments), comments)
	}
	for _, want := range []string{"re-author of #90", "Give direction", "Hand it to a person", "Close as not planned"} {
		if !strings.Contains(comments[0], want) {
			t.Fatalf("decision comment lacks %q:\n%s", want, comments[0])
		}
	}
	if strings.Contains(comments[0], "Re-author from scratch") || strings.Contains(comments[0], "adoption/supersede") {
		t.Fatalf("decision comment still offers re-authoring:\n%s", comments[0])
	}
}

// Only the issue's marker label (store lost): still no second re-author.
func TestFixerExhaustedMarkerLabelAloneBlocksReauthor(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	setStagePRTruth(12, stagelabels.LabelReauthored)
	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(stageKey("acme", "widget", 90))
	if rec.Stage != stagelabels.NeedsDecision || rec.Reauthored() || len(o.adopt.prEdits) != 0 {
		t.Fatalf("marker label ignored: %s (%q) edits=%q", rec.Stage, rec.Reason, o.adopt.prEdits)
	}
}

// The closing issue parked for a person's decision holds the exhausted
// hive PR open: the agent's question may name that PR
// (Danathar/aurora-zfs-simple#603, closed #604 two minutes after the park).
// Every park spelling the merge gate honours (linkedIssueParkLabels) holds
// it, not only stage/045.
func TestFixerExhaustedIssueParkedForDecisionBlocksReauthor(t *testing.T) {
	for _, label := range linkedIssueParkLabels {
		t.Run(label, func(t *testing.T) {
			o, done, status := fixerExhaustedHarness(t)
			defer done()
			setStagePRTruth(12, label)
			status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
			o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
			rec, _ := o.e.stageStoreOrShared().Get(stageKey("acme", "widget", 90))
			if rec.Stage != stagelabels.NeedsDecision || rec.Reauthored() || len(o.adopt.prEdits) != 0 {
				t.Fatalf("issue decision park %q ignored: %s (%q) edits=%q", label, rec.Stage, rec.Reason, o.adopt.prEdits)
			}
		})
	}
}

// A retry pass while the close is pending reuses the stored re-author
// target instead of reading the closing issue again (hivecommons/hive#16586).
func TestFixerExhaustedRetryPassSkipsIssueGetWhenStoreHasTarget(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	setStagePRTruth(12)

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(stageKey("acme", "widget", 90)); !rec.Reauthored() {
		t.Fatalf("first pass did not record the re-author: %+v", rec)
	}
	if o.api.issueGets[12] == 0 {
		t.Fatal("first pass never read issue 12")
	}

	o.api.mu.Lock()
	o.api.issueGets = nil
	o.api.mu.Unlock()
	o.clock.advance(time.Hour)
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if got := o.api.issueGets[12]; got != 0 {
		t.Fatalf("retry pass read issue 12 %d times, want 0", got)
	}
}

// An adopted contributor's PR (stage/074, in-place adoption live on the
// head) whose dispatcher stopped fixing it sat at 074 for hours with nobody
// fixing it: the fixer-exhausted route read the hive's own PRs only. It now
// parks at 085 fixer-exhausted:6 pass after pass (no 074/085 flap), and it
// is never re-authored, though it closes an issue a hive PR would be
// re-authored for. The comment leads with Approve and promises no fixer
// run (the dispatcher refuses every fix at the cap), whether or not the
// verdict refresh has made the head requires_human yet. Past the 074 dwell
// the park keeps its reason and note: the generic adoption-stalled
// escalation does not take over.
func TestFixerExhaustedParksAdoptedContributorPRWithoutReauthor(t *testing.T) {
	cases := []struct {
		name    string
		verdict ContributorLaneVerdict
		reason  string
		dwell   bool
	}{
		{name: "verdict at the fix cycle cap", reason: stageReasonVerdictRequiresHuman, dwell: true,
			verdict: ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionFinding: "fix cycle cap reached (6/6)", HumanSummaries: []string{"handler drops the error from Close()"}}},
		{name: "verdict not refreshed yet", reason: contributorLaneReasonChangesRequested,
			verdict: ContributorLaneVerdict{Configured: true, Verdict: "changes_requested", HumanSummaries: []string{"handler drops the error from Close()"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, done, status := fixerExhaustedHarness(t)
			defer done()
			setStagePRTruth(12)
			o.e.contributorLaneVerdict = func(string, int, string) ContributorLaneVerdict { return tc.verdict }
			key := adoptInPlaceAt(o.adoptHarness, "aaa", contributorLaneReasonChangesRequested)
			observe := func(labels []string) {
				t.Helper()
				o.e.noteStageVerdict("acme", "widget", 7, tc.verdict)
				o.observe(adoptPR(7, "aaa", labels...), tc.reason)
			}
			parked := []string{stagelabels.NeedsDecision.Label(), "role/contributor", "author/clanker"}
			wantParked := func(when string) {
				t.Helper()
				rec, _ := o.e.stageStoreOrShared().Get(key)
				if rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.FixerExhaustedReason(6) {
					t.Fatalf("%s = %s (%q), want 085 %q", when, rec.Stage, rec.Reason, stagelabels.FixerExhaustedReason(6))
				}
				if rec.Reauthored() {
					t.Fatalf("%s: re-authored a contributor's PR: %+v", when, rec)
				}
			}

			// Attempts left: the hive still owns the fixing, 074 stands.
			status[7] = review.FixDispatchStatus{Attempts: 3}
			o.clock.advance(time.Minute)
			observe(adoptedLabels)
			if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.AdoptedByHive {
				t.Fatalf("with attempts left = %s (%q), want 074", rec.Stage, rec.Reason)
			}

			status[7] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
			o.api.reset()
			labels := adoptedLabels
			for pass := 1; pass <= 3; pass++ {
				o.clock.advance(5 * time.Minute)
				observe(labels)
				wantParked(fmt.Sprintf("pass %d after exhaustion", pass))
				labels = parked
			}
			if tc.dwell {
				var overrides map[string]time.Duration
				if o.e.stageLabelPolicy != nil {
					overrides = o.e.stageLabelPolicy().Dwell
				}
				o.clock.advance(stagelabels.Dwell(stagelabels.AdoptedByHive, overrides) + time.Minute)
				observe(parked)
				wantParked("past the 074 dwell")
				if got := stalledComments(o.api); len(got) != 0 {
					t.Fatalf("adoption-stalled note posted over the fixer-exhausted park: %q", got)
				}
			}
			if len(o.adopt.prEdits) != 0 || len(o.adopt.pulls) != 0 {
				t.Fatalf("PR edits = %q pulls = %v, want the contributor's PR left open and not re-homed", o.adopt.prEdits, o.adopt.pulls)
			}
			if got := o.e.stageStoreOrShared().ReauthoredFor("acme/widget", 12); got != 0 {
				t.Fatalf("ReauthoredFor(12) = %d, want no re-author", got)
			}
			for _, c := range o.api.comments {
				if strings.HasPrefix(c, reauthorMarker) {
					t.Fatalf("re-author note posted on a contributor's PR:\n%s", c)
				}
			}
			comments := decisionComments(o.api)
			if len(comments) != 1 {
				t.Fatalf("decision comments = %d, want 1: %q", len(comments), comments)
			}
			for _, want := range []string{"gave up after 6 attempts", "**Approve to merge as is**", "GitHub **Approve** review", "Hand it to a person", "Close as not planned"} {
				if !strings.Contains(comments[0], want) {
					t.Fatalf("decision comment lacks %q:\n%s", want, comments[0])
				}
			}
			for _, unwanted := range []string{"Give direction", "one more run", "will push the fix"} {
				if strings.Contains(comments[0], unwanted) {
					t.Fatalf("decision comment promises a fixer run (%q):\n%s", unwanted, comments[0])
				}
			}
		})
	}
}

func reauthorNotes(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, reauthorMarker) {
			out = append(out, c)
		}
	}
	return out
}

// hivecommons/hive#21806: #21772 was green and reviewed, waiting only on a
// person's decision, yet its fixer "gave up after 6 attempts" and the hive
// closed it as superseded. A PR whose blocker is a person's decision is
// never re-authored or closed on the fixer's spent attempts: it parks at
// 085 for the decision.
func TestFixerExhaustedOnHumanDecisionDoesNotReauthor(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)
	setStagePRTruth(12)

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(90, "ccc", stagelabels.NeedsDecision.Label()), contributorLaneReasonChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(key)
	if rec.Reauthored() || slices.Contains(o.adopt.prEdits, "90:closed") {
		t.Fatalf("decision-blocked PR re-authored: %+v edits=%q", rec, o.adopt.prEdits)
	}
	if got := reauthorNotes(o.api); len(got) != 0 {
		t.Fatalf("re-author note posted on a decision-blocked PR: %q", got)
	}
	if slices.Contains(o.addedLabels(), stagelabels.LabelReauthored) {
		t.Fatalf("re-author marker label added: %q", o.addedLabels())
	}
	if rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("stage = %s (%q), want 085", rec.Stage, rec.Reason)
	}
	if _, exhausted := stagelabels.ParseFixerExhausted(rec.Reason); exhausted {
		t.Fatalf("reason %q counts the fixer's attempts against a decision", rec.Reason)
	}
}

// hivecommons/hive#23273: an owner's `/hive decision <text>` that meant
// "keep it as it is" sent the hive's PR to 070; the fixer ran for it and
// pushed nothing, and the PR stalled at 070 for good. When the fix
// dispatcher reports the decision's run pushed no new head, the PR goes
// back to the owner at 085, told to approve the head to merge it, and is
// neither re-authored nor closed.
func TestDecisionFixThatPushedNothingReturnsToOwner(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)
	setStagePRTruth(12)

	status[90] = review.FixDispatchStatus{Attempts: 1, Reason: review.FixDispatchExcludedDecisionNoChange}
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), autoMergeReasonHumanChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(key)
	if rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("stage = %s (%q), want 085 after a decision's fix run pushed nothing", rec.Stage, rec.Reason)
	}
	if rec.Reauthored() || slices.Contains(o.adopt.prEdits, "90:closed") {
		t.Fatalf("PR re-authored or closed: %+v edits=%q", rec, o.adopt.prEdits)
	}
	if got := decisionComments(o.api); len(got) > 0 && !strings.Contains(got[len(got)-1], "/hive decision approve <reason>") {
		t.Fatalf("085 comment does not tell the owner how to merge this head: %q", got[len(got)-1])
	}
}

// hivecommons/hive#23538: the owner's "Give direction" on a PR whose fixer
// gave up was recorded and un-parked it to 070, and the next stage pass put
// it back at 085 fixer-exhausted before the dispatcher could kick the fix
// the direction earns. The direction holds the PR on its fixing stage until
// that fix is kicked; once it is spent with no new head, 085 again.
func TestDirectionAfterFixerExhaustedStaysFixingUntilGrantSpent(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	key := stageKey("acme", "widget", 90)
	lastFix := o.clock.now().Add(-2 * time.Hour)
	o.e.humanChangeRequests = review.NewHumanChangeRequests("")
	direction := review.HumanChangeRequest{Repo: "acme/widget", Number: 90, HeadSHA: "ccc", Source: review.HumanChangeRequestSourceDecision, Actor: "octo", Body: "drop the retry loop", RecordedAt: o.clock.now().Add(-time.Minute)}
	if err := o.e.humanChangeRequests.Record(direction); err != nil {
		t.Fatal(err)
	}

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted, LastDispatched: lastFix}
	o.observeSelf(hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.Fixing {
		t.Fatalf("with the direction's fix still to run = %s (%q), want 070", rec.Stage, rec.Reason)
	}
	if got := decisionComments(o.api); len(got) != 0 {
		t.Fatalf("decision comment posted before the direction's fix ran: %q", got)
	}

	// The granted fix was kicked after the direction and pushed nothing.
	status[90] = review.FixDispatchStatus{Attempts: 7, Reason: review.FixDispatchExcludedAttemptsExhausted, LastDispatched: o.clock.now()}
	o.clock.advance(time.Minute)
	o.observeSelf(hiveFixingPRNoIssue(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	if rec, _ := o.e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.NeedsDecision || rec.Reason != stagelabels.FixerExhaustedReason(7) {
		t.Fatalf("after the granted fix = %s (%q), want 085 %s", rec.Stage, rec.Reason, stagelabels.FixerExhaustedReason(7))
	}
}

func TestHumanDecisionBlocker(t *testing.T) {
	head := "ccc"
	verdict := func(v ContributorLaneVerdict) stageObservation {
		return stageObservation{HeadSHA: head, Detail: stageDetail{VerdictKnown: true, Verdict: v}}
	}
	cases := []struct {
		name string
		obs  stageObservation
		prev string
		want bool
	}{
		{"changes requested", verdict(ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"}), "", false},
		{"decision requested", verdict(ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionRequested: true}), "", true},
		{"requires_human", verdict(ContributorLaneVerdict{Configured: true, Verdict: "requires_human"}), "", true},
		{"decision answered on head", verdict(ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionRequested: true}.WithDecisionAnswer("andy", head, "changes_requested")), "", false},
		{"decision lane reason", stageObservation{HeadSHA: head, LaneReason: stageReasonDecisionRequested}, "", true},
		{"needs-decision label", stageObservation{HeadSHA: head, Labels: []string{"needs-decision"}}, "", true},
		{"085 label on a decision", stageObservation{HeadSHA: head, Labels: []string{stagelabels.NeedsDecision.Label()}}, stageReasonDecisionRequested, true},
		{"085 label from the fixer-exhausted park", stageObservation{HeadSHA: head, Labels: []string{stagelabels.NeedsDecision.Label()}}, stagelabels.FixerExhaustedReason(6), false},
	}
	for _, tc := range cases {
		if got := humanDecisionBlocker(tc.obs, tc.prev); got != tc.want {
			t.Errorf("%s: humanDecisionBlocker = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// reauthorClaimStub answers Engine.reauthorBlockReason in place of the
// forge; the embedded client keeps every other optional transport hook.
type reauthorClaimStub struct {
	*hgithub.Client
	mu     sync.Mutex
	reason string
	asked  []int
}

func (s *reauthorClaimStub) IssueReauthorBlockReason(_ context.Context, _ string, number int, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, number)
	return s.reason, nil
}

// hivecommons/hive#21806: the hive closed #21772 as superseded, but the
// fresh PR for #21682 was refused because a scanner replica held the
// issue's claim. The re-author closes the old PR only when the fresh one
// can be opened; otherwise the PR stays open and parks for a person.
func TestFixerExhaustedReauthorLeavesPROpenWhileAnotherHoldsTheClaim(t *testing.T) {
	o, done, status := fixerExhaustedHarness(t)
	defer done()
	stub := &reauthorClaimStub{Client: o.e.transport.(*hgithub.Client), reason: "already claimed by scanner-2"}
	o.e.transport = stub
	key := stageKey("acme", "widget", 90)
	setStagePRTruth(12)

	status[90] = review.FixDispatchStatus{Attempts: 6, Reason: review.FixDispatchExcludedAttemptsExhausted}
	o.observeSelf(hiveFixingPR(90, "ccc", "stage/070-fixing"), contributorLaneReasonChangesRequested)
	rec, _ := o.e.stageStoreOrShared().Get(key)
	if len(stub.asked) == 0 || stub.asked[0] != 12 {
		t.Fatalf("claim check asked for %v, want issue 12", stub.asked)
	}
	if rec.Reauthored() || slices.Contains(o.adopt.prEdits, "90:closed") {
		t.Fatalf("closed as superseded while another principal holds the claim: %+v edits=%q", rec, o.adopt.prEdits)
	}
	if got := reauthorNotes(o.api); len(got) != 0 {
		t.Fatalf("re-author note posted: %q", got)
	}
	if slices.Contains(o.addedLabels(), stagelabels.LabelReauthored) {
		t.Fatalf("re-author marker label added: %q", o.addedLabels())
	}
	if rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("stage = %s (%q), want 085", rec.Stage, rec.Reason)
	}
}
