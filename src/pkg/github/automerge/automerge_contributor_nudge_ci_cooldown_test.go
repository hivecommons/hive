package automerge

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// newNudgeEngineAt is newNudgeEngine with the stage store at storePath so a
// second engine can be booted on the same file (a restart).
func newNudgeEngineAt(t *testing.T, apiURL, storePath string, clock *contributorLaneClock, sink ContributorNudgeSink, policy StageLabelPolicy) *Engine {
	t.Helper()
	// Same 404-cache reset as NewClientForTest (hivecommons/hive#23712).
	hgithub.ResetREST404NegativeCacheForTest()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, apiURL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	store := stagelabels.NewStore(storePath, clock.now)
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	return New(client, Options{
		Now:              clock.now,
		StageLabelPolicy: func() StageLabelPolicy { return policy },
		StageTracker:     NewStageTracker(),
		StageStore:       store,
		ContributorNudge: sink,
	})
}

func TestOptionalRedQueuedContributorDoesNotGetFixTask(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "preempt", Online: true}}
	e := newNudgeEngineAt(t, apiURLOf(t, api), filepath.Join(t.TempDir(), "stage.json"), clock, sink,
		StageLabelPolicy{Enabled: true, ContributorNudge: true})
	pr := nudgePR(7, "aaa", "stage/100-merge-queue", "role/contributor", "author/clanker")

	e.noteStageRedChecks("acme", "widget", 7, "aaa", []string{"e2e (utah)"})
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, "native-merge-queued", false, nil)
	e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
	if _, err := e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, ok := e.stageStore.Get(stageKey("acme", "widget", 7))
	if !ok {
		t.Fatal("queued head has no stage record")
	}
	if rec.Stage != stagelabels.MergeQueue {
		t.Errorf("queued head with only optional red: stage=%v, want %v", rec.Stage, stagelabels.MergeQueue)
	}
	if comments := nudgeComments(api); len(comments) != 0 {
		t.Errorf("queued head with only optional red got nudge comments: %v", comments)
	}
	if len(sink.nudges) != 0 {
		t.Errorf("queued head with only optional red got %d nudge dispatches", len(sink.nudges))
	}
}

// CI-failure nudges are keyed on the failing-check set (hivecommons/hive#17328):
// the reason prefix flapping between check-failing / optional- / required-
// on one head is one class; a check joining the set on the same head folds
// into the comment without a relay re-dispatch; the same set on a new head
// bumps the attempt count; a changed set on a new head inside the cooldown
// folds, after it counts a fresh nudge. All of it survives a restart.
func TestContributorNudgeCIFailureSetCooldown(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	clock := &contributorLaneClock{at: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "preempt", Online: true}}
	policy := StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour, CIFailureCooldown: 6 * time.Hour}
	storePath := filepath.Join(t.TempDir(), "stage.json")
	e := newNudgeEngineAt(t, apiURLOf(t, api), storePath, clock, sink, policy)
	ctx := context.Background()
	observe := func(e *Engine, pr *gh.PullRequest, reason string, red ...string) StageLabelResult {
		if len(red) > 0 {
			e.noteStageRedChecks("acme", "widget", 7, pr.GetHead().GetSHA(), red)
		}
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		res, err := e.ApplyStageLabels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	lastEdit := func() string {
		if len(api.commentEdits) == 0 {
			return ""
		}
		return api.commentEdits[len(api.commentEdits)-1]
	}
	in072 := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	key := stageKey("acme", "widget", 7)

	// First red head: one comment, attempt 1, relay dispatched.
	res := observe(e, nudgePR(7, "aaa"), "check-failing:changelog-fragment-guard")
	if got := nudgeComments(api); len(got) != 1 || res.Comments != 1 {
		t.Fatalf("first nudge: res=%+v comments=%v", res, api.comments)
	} else if !strings.Contains(got[0], "reason=check-failing head=aaa n=1 mode=preempt checks=") || !strings.Contains(got[0], "attempt=1") {
		t.Fatalf("marker: %s", got[0])
	}
	if len(sink.nudges) != 1 {
		t.Fatalf("sink=%d", len(sink.nudges))
	}

	// Same head, the lane's prefix flips to optional-check-failing and a
	// second check is red: same class, the set grows → the comment is
	// edited (both checks listed), the relay is NOT dispatched again, the
	// class count stays at 1 and the cooldown clock does not move.
	api.reset()
	clock.advance(4 * time.Minute)
	res = observe(e, nudgePR(7, "aaa", in072...), "optional-check-failing:native-queue-policy", "changelog-fragment-guard", "native-queue-policy")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 1 {
		t.Fatalf("set grew on same head: res=%+v comments=%v edits=%d", res, api.comments, len(api.commentEdits))
	}
	for _, want := range []string{"reason=check-failing head=aaa n=1 mode=preempt", "attempt=1", "`changelog-fragment-guard`", "`native-queue-policy`"} {
		if !strings.Contains(lastEdit(), want) {
			t.Fatalf("fold missing %q:\n%s", want, lastEdit())
		}
	}
	if len(sink.nudges) != 1 {
		t.Fatalf("relay re-dispatched on the same head: %d", len(sink.nudges))
	}
	rec, _ := e.stageStore.Get(key)
	if rec.NudgeReasonCount != 1 || !reflect.DeepEqual(rec.NudgeCIChecks, []string{"changelog-fragment-guard", "native-queue-policy"}) || !rec.NudgeCIAt.Equal(clock.at.Add(-4*time.Minute)) {
		t.Fatalf("ledger after fold: %+v", rec)
	}

	// Same head again, prefix flips back to required- naming one check:
	// the set is a subset of what the comment lists → nothing at all.
	api.reset()
	clock.advance(time.Minute)
	observe(e, nudgePR(7, "aaa", in072...), "required-check-failing:changelog-fragment-guard")
	if api.writes() != 0 || len(api.commentEdits) != 1 || len(sink.nudges) != 1 {
		t.Fatalf("subset flap wrote: comments=%v edits=%d sink=%d", api.comments, len(api.commentEdits), len(sink.nudges))
	}

	// New head, same failing set: edited in place with attempt 2, the
	// relay is told (the author pushed), still no new comment.
	api.reset()
	clock.advance(10 * time.Minute)
	res = observe(e, nudgePR(7, "bbb", in072...), "optional-check-failing:changelog-fragment-guard", "changelog-fragment-guard", "native-queue-policy")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 2 || len(sink.nudges) != 2 {
		t.Fatalf("same set new head: res=%+v comments=%v edits=%d sink=%d", res, api.comments, len(api.commentEdits), len(sink.nudges))
	}
	for _, want := range []string{"head=bbb n=1", "attempt=2", "failed on 2 heads so far (latest `bbb`)"} {
		if !strings.Contains(lastEdit(), want) {
			t.Fatalf("attempt rewrite missing %q:\n%s", want, lastEdit())
		}
	}

	// Restart: a fresh engine on the same store file sees the ledger and
	// the same head + set is still nothing.
	if err := e.stageStore.Save(); err != nil {
		t.Fatal(err)
	}
	api.reset()
	e = newNudgeEngineAt(t, apiURLOf(t, api), storePath, clock, sink, policy)
	clock.advance(time.Minute)
	observe(e, nudgePR(7, "bbb", in072...), "check-failing:native-queue-policy")
	if api.writes() != 0 || len(api.commentEdits) != 2 || len(sink.nudges) != 2 {
		t.Fatalf("restart re-nudged: comments=%v edits=%d sink=%d", api.comments, len(api.commentEdits), len(sink.nudges))
	}
	rec, _ = e.stageStore.Get(key)
	if rec.NudgeCIAttempts != 2 || rec.NudgeCIHead != "bbb" || rec.NudgeMode != "preempt" {
		t.Fatalf("ledger not persisted: %+v", rec)
	}

	// New head, a different failing set, 15 minutes into the 6h cooldown:
	// folded into the comment (attempt restarts at 1 for the new set) and
	// the class count does not restart.
	api.reset()
	res = observe(e, nudgePR(7, "ccc", in072...), "check-failing:lint")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 3 || len(sink.nudges) != 3 {
		t.Fatalf("changed set inside cooldown: res=%+v comments=%v edits=%d sink=%d", res, api.comments, len(api.commentEdits), len(sink.nudges))
	}
	if !strings.Contains(lastEdit(), "head=ccc n=1") || !strings.Contains(lastEdit(), "attempt=1") || !strings.Contains(lastEdit(), "`lint`") || strings.Contains(lastEdit(), "native-queue-policy") {
		t.Fatalf("fold rewrite:\n%s", lastEdit())
	}
	rec, _ = e.stageStore.Get(key)
	if rec.NudgeReasonCount != 1 || !rec.NudgeCIAt.Equal(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)) || !reflect.DeepEqual(rec.NudgeCIChecks, []string{"lint"}) {
		t.Fatalf("ledger after cooldown fold: %+v", rec)
	}

	// Past the cooldown, yet another set on a new head: a fresh nudge
	// (count restarts, cooldown clock moves) — still the one comment.
	api.reset()
	clock.advance(7 * time.Hour)
	res = observe(e, nudgePR(7, "ddd", in072...), "check-failing:vet")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 4 || len(sink.nudges) != 4 || sink.nudges[3].Nudge != 1 {
		t.Fatalf("changed set after cooldown: res=%+v comments=%v edits=%d sink=%+v", res, api.comments, len(api.commentEdits), sink.nudges)
	}
	rec, _ = e.stageStore.Get(key)
	if rec.NudgeReasonCount != 1 || !rec.NudgeCIAt.Equal(clock.at) || rec.NudgeCIAttempts != 1 {
		t.Fatalf("ledger after fresh nudge: %+v", rec)
	}
	if len(api.comments) != 0 {
		t.Fatalf("a second nudge comment was posted: %v", api.comments)
	}
}

func TestCINudgeDue(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	rec := stagelabels.Record{NudgeHead: "a", NudgeReason: stagelabels.NudgeReasonCIFailure, NudgeReasonCount: 1, NudgeReasonAt: now.Add(-time.Hour), NudgeCIChecks: []string{"lint", "unit"}, NudgeCIAt: now.Add(-time.Hour)}
	legacy := stagelabels.Record{NudgeHead: "a", NudgeReason: stagelabels.NudgeReasonCIFailure, NudgeReasonCount: 1, NudgeReasonAt: now.Add(-time.Hour)}
	cases := []struct {
		name     string
		rec      stagelabels.Record
		head     string
		checks   []string
		cooldown time.Duration
		ordinal  int
		ok       bool
	}{
		{name: "empty head", rec: rec, head: "", checks: []string{"unit"}, cooldown: 6 * time.Hour},
		{name: "new class", rec: stagelabels.Record{NudgeReason: "conflicting"}, head: "a", checks: []string{"unit"}, cooldown: 6 * time.Hour, ordinal: 1, ok: true},
		{name: "same head same set inside repeat window", rec: rec, head: "a", checks: []string{"unit", "lint"}, cooldown: 6 * time.Hour},
		{name: "same head set changed folds", rec: rec, head: "a", checks: []string{"unit", "lint", "vet"}, cooldown: 6 * time.Hour, ordinal: 0, ok: true},
		{name: "new head same set folds", rec: rec, head: "b", checks: []string{"lint", "unit"}, cooldown: 6 * time.Hour, ordinal: 0, ok: true},
		{name: "new head changed set inside cooldown folds", rec: rec, head: "b", checks: []string{"vet"}, cooldown: 6 * time.Hour, ordinal: 0, ok: true},
		{name: "new head changed set after cooldown counts", rec: rec, head: "b", checks: []string{"vet"}, cooldown: 30 * time.Minute, ordinal: 1, ok: true},
		{name: "zero cooldown counts", rec: rec, head: "b", checks: []string{"vet"}, cooldown: 0, ordinal: 1, ok: true},
		{name: "legacy record counts from the class", rec: legacy, head: "b", checks: []string{"vet"}, cooldown: 6 * time.Hour, ordinal: 0, ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, ok := ciNudgeDue(tc.rec, tc.head, tc.checks, 72*time.Hour, tc.cooldown, now)
			if n != tc.ordinal || ok != tc.ok {
				t.Fatalf("ciNudgeDue = (%d, %v), want (%d, %v)", n, ok, tc.ordinal, tc.ok)
			}
		})
	}
	if ciFailureSetDigest([]string{"unit", "lint"}) != ciFailureSetDigest([]string{"lint", "unit"}) || len(ciFailureSetDigest([]string{"unit"})) != 12 {
		t.Fatal("digest must be order-independent and 12 hex chars")
	}
	for in, want := range map[string]bool{"check-failing:unit": true, "optional-check-failing:links": true, "required-check-failing:lint": true, "conflicting": false, "status-failure": true, "check-failure": true, "check-pending": false} {
		if got := isCIFailureNudgeReason(in); got != want {
			t.Errorf("isCIFailureNudgeReason(%q) = %v", in, got)
		}
	}
}

// The CI gate's bare `check-failure` token (the base's required-check set
// unknown) and the lane's `check-failing:<name>` are one CI-failure class
// (hivecommons/hive#22886): on PR #22867 the reason flipped between the two
// on one unchanged head and every flip was a fresh nudge and a fresh fix-pr
// dispatch, seconds after the previous task ended with nothing to change.
func TestContributorNudgeBareCITokenFlapIsOneClass(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	clock := &contributorLaneClock{at: time.Date(2026, 12, 10, 22, 48, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "preempt", Online: true}}
	policy := StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour, CIFailureCooldown: 6 * time.Hour}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, policy)
	e.checkSummary = func(context.Context, string, string, string) (hgithub.CommitChecksSummary, error) {
		return hgithub.CommitChecksSummary{Total: 2, Green: 1, Red: []string{"golangci-lint"}}, nil
	}
	observe := func(reason string, labels ...string) {
		t.Helper()
		api.reset()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "9d03352f", labels...), reason, false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	observe("check-failure")
	if got := nudgeComments(api); len(sink.nudges) != 1 || len(got) != 1 || !strings.Contains(got[0], "reason=check-failing head=9d03352f n=1 mode=preempt") || !strings.Contains(got[0], "- `golangci-lint`\n") {
		t.Fatalf("first nudge: sink=%d comments=%v", len(sink.nudges), api.comments)
	}
	in072 := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	edits := len(api.commentEdits)
	for i, reason := range []string{"check-failing:golangci-lint", "check-failure", "required-check-failing:golangci-lint", "status-failure"} {
		clock.advance(4 * time.Minute)
		observe(reason, in072...)
		if len(sink.nudges) != 1 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != edits {
			t.Fatalf("flap %d to %q on the same head: sink=%d comments=%v edits=%d, want no re-dispatch and no write", i, reason, len(sink.nudges), api.comments, len(api.commentEdits)-edits)
		}
	}
	rec, _ := e.stageStore.Get(stageKey("acme", "widget", 7))
	if rec.NudgeReason != stagelabels.NudgeReasonCIFailure || rec.NudgeReasonCount != 1 || !reflect.DeepEqual(rec.NudgeCIChecks, []string{"golangci-lint"}) {
		t.Fatalf("ledger after the flap: %+v", rec)
	}
}

// transientRerunClient is the real client with the transient re-run hook
// answered by the test (hivecommons/hive#22886).
type transientRerunClient struct {
	*hgithub.Client
	outcome hgithub.CIShutdownRerunOutcome
	heads   []string
}

func (c *transientRerunClient) RerunTransientCIHead(_ context.Context, _ string, _ int, headSHA, _ string) (hgithub.CIShutdownRerunOutcome, error) {
	c.heads = append(c.heads, headSHA)
	return c.outcome, nil
}

// A head every failing check of which the hive triaged as transient is
// answered with a failed-jobs re-run at the stage-072 nudge, not a fix-pr
// task (hivecommons/hive#22886); once the re-run is refused, the nudge
// proceeds as before.
func TestContributorNudgeTransientTriageReRunsInsteadOfFixTask(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	clock := &contributorLaneClock{at: time.Date(2026, 12, 10, 22, 48, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "preempt", Online: true}}
	var asked []string
	policy := StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour, CIFailureCooldown: 6 * time.Hour,
		TransientCITriaged: func(repo string, number int, head string) bool {
			asked = append(asked, fmt.Sprintf("%s#%d@%s", repo, number, head))
			return head == "aaa"
		}}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, policy)
	client := &transientRerunClient{Client: e.transport.(*hgithub.Client), outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
	e.transport = client
	observe := func(labels ...string) {
		t.Helper()
		api.reset()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "aaa", labels...), "check-failing:golangci-lint", false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	observe()
	if len(sink.nudges) != 0 || len(nudgeComments(api)) != 0 || len(client.heads) != 1 || client.heads[0] != "aaa" {
		t.Fatalf("triaged head: sink=%d comments=%v reruns=%v, want one re-run and no nudge", len(sink.nudges), api.comments, client.heads)
	}
	if len(asked) == 0 || asked[0] != "acme/widget#7@aaa" {
		t.Fatalf("triage asked for %v", asked)
	}

	client.outcome = hgithub.CIShutdownRerunOutcome{Skipped: "needs-opt-in-label"}
	clock.advance(4 * time.Minute)
	observe("stage/072-returned-to-contributor", "role/contributor", "author/clanker")
	if len(sink.nudges) != 1 || len(nudgeComments(api)) != 1 {
		t.Fatalf("refused re-run: sink=%d comments=%v, want the nudge to proceed", len(sink.nudges), api.comments)
	}
}
