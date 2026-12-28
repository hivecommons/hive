package automerge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// ciRerunFixture is one hive-authored pull request whose head carries one
// workflow run, judged by the real client through the stage pass.
type ciRerunFixture struct {
	api        *stageAPI
	engine     *Engine
	store      *stagelabels.Store
	clock      *contributorLaneClock
	number     int
	head       string
	status     string
	conclusion string
	attempt    int
	refuse     bool
	reruns     int
	noChange   bool
	author     string // "" is the hive's own App
	branch     string // head ref
	labels     []string
	jobs       []map[string]any
	annotation string
	workflow   string
	updated    time.Time // when the run's latest attempt ended
}

func newCIRerunFixture(t *testing.T, number int, conclusion string, attempt int) *ciRerunFixture {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	t.Cleanup(closeAPI)
	f := &ciRerunFixture{api: api, number: number, head: "sha", status: "completed", conclusion: conclusion, attempt: attempt,
		clock: &contributorLaneClock{at: time.Date(2026, 12, 23, 2, 15, 0, 0, time.UTC)}, labels: []string{"role/trusted", "author/hive"}}
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{
				"id": 77, "name": "Link check", "workflow_id": 5, "run_number": 1, "run_attempt": f.attempt,
				"head_sha": f.head, "status": f.status, "conclusion": f.conclusion,
				"path": ".github/workflows/link-check.yml", "updated_at": f.updated,
			}}})
			return true
		case strings.HasSuffix(r.URL.Path, "/contents/.github/workflows/link-check.yml"):
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(f.workflow))})
			return true
		case strings.Contains(r.URL.Path, "/actions/runs/77/attempts/"):
			jobs := f.jobs
			if jobs == nil {
				jobs = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
			return true
		case strings.HasSuffix(r.URL.Path, "/check-runs/901/annotations"):
			anns := []map[string]any{}
			if f.annotation != "" {
				anns = append(anns, map[string]any{"annotation_level": "failure", "message": f.annotation})
			}
			_ = json.NewEncoder(w).Encode(anns)
			return true
		case strings.Contains(r.URL.Path, "/actions/runs/77/rerun"):
			f.reruns++
			if f.refuse {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by integration"})
				return true
			}
			w.WriteHeader(http.StatusCreated)
			return true
		}
		return false
	}
	f.engine, _, f.store = newStageEngine(t, apiURLOf(t, api), f.clock)
	f.engine.headSightings = NewHeadSightings("")
	f.engine.ciAwarenessCache = NewCIAwarenessCache()
	f.engine.ciRerunPolicy = func() CIRerunPolicy {
		return CIRerunPolicy{Enabled: true, MaxPerHead: 2, RequiredCheckReportGrace: time.Hour,
			NoChangeReported: func(repo string, n int, head string) bool {
				return f.noChange && repo == "acme/widget" && n == number && head == f.head
			}}
	}
	return f
}

func (f *ciRerunFixture) pass(t *testing.T, reason string, verdict *ContributorLaneVerdict) stagelabels.Record {
	t.Helper()
	f.api.reset()
	pr := stagePR(f.number, f.labels...)
	pr.Head.Ref = gh.Ptr(f.branch)
	pr.User = &gh.User{Login: gh.Ptr(nonEmpty(f.author, testHiveAppBotLogin))}
	f.engine.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr, reason, false, nil)
	if verdict != nil {
		f.engine.noteStageVerdict("acme", "widget", f.number, *verdict)
	}
	if _, err := f.engine.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.labels = stageLabelsAfter(f.labels, f.api)
	rec, ok := f.store.Get(stageKey("acme", "widget", f.number))
	if !ok {
		t.Fatal("not staged")
	}
	return rec
}

var ciRerunApproved = ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}

// hivecommons/hive#26116: a worker said there is nothing to change and the
// red check is noise. The hive re-runs it and the row reads CI pending.
func TestNoChangeReportRerunsRedCI(t *testing.T) {
	f := newCIRerunFixture(t, 9101, "failure", 1)
	if rec := f.pass(t, "check-failure", nil); rec.Stage != stagelabels.Fixing || f.reruns != 0 {
		t.Fatalf("without a report: %v %q, %d re-runs", rec.Stage, rec.Reason, f.reruns)
	}
	f.noChange = true
	for i := 0; i < 2; i++ {
		rec := f.pass(t, "check-failure", nil)
		if rec.Reason != prstage.StageReasonCIRerunRunning || rec.Stage == stagelabels.Fixing {
			t.Fatalf("pass %d: %v %q, want %s off the fixing stage", i, rec.Stage, rec.Reason, prstage.StageReasonCIRerunRunning)
		}
	}
	if f.reruns != 1 {
		t.Fatalf("re-runs = %d, want 1", f.reruns)
	}
}

// Past the budget the pull request goes to a person, names the run, and stays.
func TestSpentCIRerunParksForAPerson(t *testing.T) {
	f := newCIRerunFixture(t, 9102, "failure", 3)
	f.noChange = true
	for i := 0; i < 3; i++ {
		rec := f.pass(t, "check-failure", nil)
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunExhaustedPrefix+"Link check" {
			t.Fatalf("pass %d: %v %q, want 085 naming the run", i, rec.Stage, rec.Reason)
		}
		f.clock.at = f.clock.at.Add(5 * time.Minute)
	}
	if f.reruns != 0 {
		t.Fatalf("re-runs = %d, want none past the budget", f.reruns)
	}
}

// GitHub refuses the re-run: asked once, and the row says which permission.
func TestRefusedCIRerunParksWithThePermission(t *testing.T) {
	f := newCIRerunFixture(t, 9103, "failure", 1)
	f.noChange, f.refuse = true, true
	for i := 0; i < 3; i++ {
		rec := f.pass(t, "check-failure", nil)
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != unauthorizedReason(prstage.UnauthorizedStepRerunCI) {
			t.Fatalf("pass %d: %v %q, want 085 %s", i, rec.Stage, rec.Reason, prstage.UnauthorizedStepRerunCI)
		}
	}
	if f.reruns != 1 {
		t.Fatalf("GitHub asked %d times, want once", f.reruns)
	}
}

// The report lifts while CI stays red: the missing permission no longer blocks
// the pull request, so its mark and the 085 park it caused go.
func TestLiftedNoChangeReportClearsTheRefusedRerunMark(t *testing.T) {
	f := newCIRerunFixture(t, 9110, "failure", 1)
	f.noChange, f.refuse = true, true
	f.pass(t, "check-failure", nil)
	if !hasLabelFold(f.labels, unauthorizedLabel) {
		t.Fatalf("labels = %v, want %s after the refusal", f.labels, unauthorizedLabel)
	}
	f.noChange = false
	rec := f.pass(t, "check-failure", nil)
	if hasLabelFold(f.labels, unauthorizedLabel) {
		t.Fatalf("labels = %v: the mark outlived the report", f.labels)
	}
	if rec.Stage == stagelabels.NeedsDecision || rec.Reason != "check-failure" {
		t.Fatalf("%v %q: the row still names the permission", rec.Stage, rec.Reason)
	}
}

// hivecommons/hive#26379: GitHub does not say who cancelled a run, so none is
// re-run. The pull request goes to a person with the run named.
func TestCancelledRunIsNeverRerun(t *testing.T) {
	optional := newCIRerunFixture(t, 9111, "cancelled", 1)
	noChange := newCIRerunFixture(t, 9112, "cancelled", 1)
	noChange.noChange = true
	for i := 0; i < 2; i++ {
		for name, rec := range map[string]stagelabels.Record{
			"optional":  optional.pass(t, "ci-failed-run:Link check=cancelled", &ciRerunApproved),
			"no change": noChange.pass(t, "check-failure", nil),
		} {
			if rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunCancelledPrefix+"Link check" {
				t.Fatalf("%s, pass %d: %v %q, want 085 naming the cancelled run", name, i, rec.Stage, rec.Reason)
			}
		}
	}
	if optional.reruns != 0 || noChange.reruns != 0 {
		t.Fatalf("re-runs: optional %d, no change %d, want none", optional.reruns, noChange.reruns)
	}
}

// Every required check green, review approved, one optional run timed out.
func TestUnfinishedOptionalRunIsRerun(t *testing.T) {
	f := newCIRerunFixture(t, 9104, "timed_out", 1)
	if rec := f.pass(t, "ci-failed-run:Link check=timed_out", &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 {
		t.Fatalf("%v %q, %d re-runs, want one re-run", rec.Stage, rec.Reason, f.reruns)
	}
	spent := newCIRerunFixture(t, 9105, "timed_out", 3)
	if rec := spent.pass(t, "ci-failed-run:Link check=timed_out", &ciRerunApproved); rec.Stage != stagelabels.NeedsDecision || !strings.HasSuffix(rec.Reason, "Link check") {
		t.Fatalf("%v %q, want 085 naming the job", rec.Stage, rec.Reason)
	}
	failed := newCIRerunFixture(t, 9106, "failure", 1)
	if rec := failed.pass(t, "ci-failed-run:Link check=failure", &ciRerunApproved); failed.reruns != 0 || rec.Reason != "ci-failed-run:Link check=failure" {
		t.Fatalf("a real failure was re-run: %q, %d", rec.Reason, failed.reruns)
	}
}

func TestCIRerunLeavesHeldAndDisabledAlone(t *testing.T) {
	held := newCIRerunFixture(t, 9107, "failure", 1)
	held.noChange, held.labels = true, append(held.labels, "needs-human")
	held.pass(t, "check-failure", nil)
	off := newCIRerunFixture(t, 9108, "failure", 1)
	off.noChange, off.engine.ciRerunPolicy = true, func() CIRerunPolicy { return CIRerunPolicy{} }
	off.pass(t, "check-failure", nil)
	if held.reruns != 0 || off.reruns != 0 {
		t.Fatalf("re-runs: held %d, off %d, want none", held.reruns, off.reruns)
	}
}

// rationguard#565: a matrix change renamed the jobs, so the required names
// never report although every run finished.
func TestRequiredCheckThatNeverReportsIsNamed(t *testing.T) {
	const missing = "required-check-missing:build-and-test (20)"
	f := newCIRerunFixture(t, 9109, "success", 1)
	f.engine.headSightings.Sight("acme/widget", map[int]string{f.number: "sha"}, f.clock.at)
	if rec := f.pass(t, missing, &ciRerunApproved); rec.Reason != missing {
		t.Fatalf("inside the grace: %q", rec.Reason)
	}
	f.clock.at = f.clock.at.Add(2 * time.Hour)
	f.status, f.conclusion = "in_progress", ""
	if rec := f.pass(t, missing, &ciRerunApproved); rec.Reason != missing {
		t.Fatalf("with a run going: %q", rec.Reason)
	}
	f.clock.at = f.clock.at.Add(2 * ciHeadRunsTTL)
	f.status, f.conclusion = "completed", "success"
	for i := 0; i < 2; i++ {
		rec := f.pass(t, missing, &ciRerunApproved)
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != requiredCheckNeverReportedPrefix+"build-and-test (20)" {
			t.Fatalf("pass %d: %v %q, want 085 naming the check", i, rec.Stage, rec.Reason)
		}
	}
}

// hivecommons/hive#26444: Danathar/exult#608. Every required check green,
// review approved, and an optional run ended `failure` only because GitHub
// never gave its job a runner. The hive re-runs it, within the same bound; a
// real failure, and a job GitHub did not annotate, stay for a person.
func TestOptionalRunThatNeverGotARunnerIsRerun(t *testing.T) {
	const reason = "ci-failed-run:Link check=failure"
	const said = "The job was not acquired by Runner of type hosted even after multiple attempts"
	noRunner := []map[string]any{
		{"id": 901, "run_id": 77, "name": "build", "status": "completed", "conclusion": "cancelled", "runner_id": 0, "steps": []any{}},
		{"id": 902, "run_id": 77, "name": "notify", "status": "completed", "conclusion": "skipped", "runner_id": 0, "steps": []any{}},
	}
	f := newCIRerunFixture(t, 9120, "failure", 1)
	f.jobs, f.annotation = noRunner, said
	if rec := f.pass(t, reason, &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 {
		t.Fatalf("never got a runner: reason %q, %d re-runs, want %q after one re-run", rec.Reason, f.reruns, prstage.StageReasonCIRerunRunning)
	}
	spent := newCIRerunFixture(t, 9121, "failure", 9)
	spent.jobs, spent.annotation = noRunner, said
	if rec := spent.pass(t, reason, &ciRerunApproved); rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunExhaustedPrefix+"Link check" || spent.reruns != 0 {
		t.Fatalf("budget spent: %v %q, %d re-runs, want 085 naming the run and no re-run", rec.Stage, rec.Reason, spent.reruns)
	}
	failed := newCIRerunFixture(t, 9122, "failure", 1)
	failed.jobs, failed.annotation = []map[string]any{
		{"id": 901, "run_id": 77, "name": "build", "status": "completed", "conclusion": "failure", "runner_id": 5, "steps": []map[string]any{{"name": "make", "status": "completed", "conclusion": "failure", "number": 1}}},
	}, said
	if rec := failed.pass(t, reason, &ciRerunApproved); rec.Reason != reason || failed.reruns != 0 {
		t.Fatalf("a real failure: reason %q, %d re-runs, want it left alone", rec.Reason, failed.reruns)
	}
	silent := newCIRerunFixture(t, 9123, "failure", 1)
	silent.jobs = noRunner
	if rec := silent.pass(t, reason, &ciRerunApproved); rec.Reason != reason || silent.reruns != 0 {
		t.Fatalf("no annotation from GitHub: reason %q, %d re-runs, want it left alone", rec.Reason, silent.reruns)
	}
	// GitHub refuses the re-run: the row stays the failed optional run, not
	// an unauthorized park, because a refusal can come before the jobs are read.
	refused := newCIRerunFixture(t, 9124, "failure", 1)
	refused.jobs, refused.annotation, refused.refuse = noRunner, said, true
	for i := 0; i < 2; i++ {
		rec := refused.pass(t, reason, &ciRerunApproved)
		if rec.Reason != reason || rec.Stage == stagelabels.NeedsDecision || hasLabelFold(refused.labels, unauthorizedLabel) {
			t.Fatalf("refused pass %d: %v %q, labels %v, want the row left %q with no unauthorized mark", i, rec.Stage, rec.Reason, refused.labels, reason)
		}
	}
	if refused.reruns != 1 {
		t.Fatalf("refused: GitHub asked %d times, want once", refused.reruns)
	}
}

// hivecommons/hive#27211: GitHub had no macOS runner for hours, and both
// re-runs of a run went out within minutes of the attempt before. Re-runs of a
// run that never got a runner are spaced, and have their own bound.
func TestRerunsForAMissingRunnerAreSpaced(t *testing.T) {
	const reason = "ci-failed-run:Link check=failure"
	for _, tc := range []struct {
		name    string
		number  int
		attempt int
		ended   time.Duration
		reruns  int
		want    string
	}{
		{"second attempt ended an hour ago", 9150, 2, time.Hour, 0, prstage.StageReasonCIRerunRunning},
		{"third attempt ended four hours ago", 9151, 3, 4 * time.Hour, 1, prstage.StageReasonCIRerunRunning},
		{"ninth attempt ended four hours ago", 9152, 9, 4 * time.Hour, 0, prstage.StageReasonCIRerunExhaustedPrefix + "Link check"},
	} {
		f := newCIRerunFixture(t, tc.number, "failure", tc.attempt)
		f.updated = time.Now().Add(-tc.ended).UTC()
		f.jobs = []map[string]any{{"id": 901, "run_id": 77, "name": "build", "status": "completed", "conclusion": "cancelled", "runner_id": 0, "steps": []any{}}}
		f.annotation = "The job was not acquired by Runner of type hosted even after multiple attempts"
		for i := 0; i < 2; i++ {
			if rec := f.pass(t, reason, &ciRerunApproved); rec.Reason != tc.want || f.reruns != tc.reruns {
				t.Fatalf("%s, pass %d: reason %q, %d re-runs, want %q and %d", tc.name, i, rec.Reason, f.reruns, tc.want, tc.reruns)
			}
		}
	}
}

// hivecommons/hive#27329 (dibs#783): a workflow's deploy pull request went red
// on a network error. Nobody here pushes to it, so its red runs are re-run
// within the bound, and past it the row waits for the bot's next run instead
// of a person.
func TestAnotherBotsRedPullRequestIsRerun(t *testing.T) {
	const optional = "ci-failed-run:Link check=failure"
	bot := func(number int, conclusion string, attempt int) *ciRerunFixture {
		f := newCIRerunFixture(t, number, conclusion, attempt)
		f.author, f.labels = "github-actions[bot]", []string{"role/trusted"}
		f.engine.trustedBotAuthors = func() map[string]bool { return map[string]bool{"github-actions[bot]": true} }
		return f
	}
	for i, reason := range []string{"check-failure", optional} {
		f := bot(9130+i, "failure", 1)
		if rec := f.pass(t, reason, &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 {
			t.Fatalf("%s: %q, %d re-runs, want one re-run", reason, rec.Reason, f.reruns)
		}
	}
	for name, f := range map[string]*ciRerunFixture{"budget spent": bot(9132, "failure", 3), "cancelled": bot(9133, "cancelled", 1)} {
		if rec := f.pass(t, "check-failure", nil); rec.Stage == stagelabels.NeedsDecision || rec.Reason != "check-failure" || f.reruns != 0 {
			t.Fatalf("%s: %v %q, %d re-runs, want the row left red for the bot's next run", name, rec.Stage, rec.Reason, f.reruns)
		}
	}
	off := bot(9134, "failure", 1)
	off.engine.ciRerunPolicy = func() CIRerunPolicy { return CIRerunPolicy{} }
	off.pass(t, "check-failure", nil)
	adopted := bot(9135, "failure", 1)
	adopted.labels = append(adopted.labels, stagelabels.AdoptedByHive.Label())
	adopted.pass(t, "check-failure", nil)
	if off.reruns != 0 || adopted.reruns != 0 {
		t.Fatalf("re-runs: switched off %d, adopted %d, want none", off.reruns, adopted.reruns)
	}
}

// hivecommons/hive#27407: a branch named `renovate/...` does not make a
// person's pull request a bot's, and a "[bot]" login nobody listed is left to
// whatever agent opened it.
func TestBotRerunNeedsABotLogin(t *testing.T) {
	for i, tc := range []struct {
		name, author, branch string
		reruns               int
	}{
		{"person", "zoe", "fix/widget", 0},
		{"person on a renovate branch", "zoe", "renovate/go-deps", 0},
		{"unlisted bot", "some-app[bot]", "fix/widget", 0},
		{"self-hosted renovate app", "acme-renovate[bot]", "renovate/go-deps", 1},
		{"dependency bot", "dependabot[bot]", "dependabot/go_modules/x", 1},
	} {
		f := newCIRerunFixture(t, 9160+i, "failure", 1)
		f.author, f.branch, f.labels = tc.author, tc.branch, []string{"role/trusted"}
		f.pass(t, "check-failure", nil)
		if f.reruns != tc.reruns {
			t.Fatalf("%s: %d re-runs, want %d", tc.name, f.reruns, tc.reruns)
		}
	}
}

// A held or parked bot pull request is a person's — the hold family and
// needs-human alike, whoever applied the label (hivecommons/hive#27407) — a
// closed write-back gate leaves the row red, and a refused re-run names the
// missing permission.
func TestBotRerunHoldsGateAndRefusal(t *testing.T) {
	bot := func(number int, labels ...string) *ciRerunFixture {
		f := newCIRerunFixture(t, number, "failure", 1)
		f.author, f.labels = "dependabot[bot]", append([]string{"role/trusted"}, labels...)
		return f
	}
	for name, f := range map[string]*ciRerunFixture{"held": bot(9170, "hold"), "needs-human": bot(9171, "needs-human"), "do-not-merge/hold": bot(9174, "do-not-merge/hold")} {
		if f.pass(t, "check-failure", nil); f.reruns != 0 {
			t.Fatalf("%s: %d re-runs, want none", name, f.reruns)
		}
	}

	closed := bot(9172)
	client, ok := closed.engine.transport.(*hgithub.Client)
	if !ok {
		t.Fatalf("transport is %T", closed.engine.transport)
	}
	client.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{
		"acme/widget": {Mode: writeback.RepoModeOff},
	}}, writeback.Deps{}, ""))
	if rec := closed.pass(t, "check-failure", nil); closed.reruns != 0 || rec.Reason != "check-failure" || rec.Stage == stagelabels.NeedsDecision {
		t.Fatalf("closed gate: %v %q, %d re-runs, want the row left red", rec.Stage, rec.Reason, closed.reruns)
	}

	refused := bot(9173)
	refused.refuse = true
	for i := 0; i < 2; i++ {
		rec := refused.pass(t, "check-failure", nil)
		if rec.Stage != stagelabels.NeedsDecision || rec.Reason != unauthorizedReason(prstage.UnauthorizedStepRerunCI) {
			t.Fatalf("refused pass %d: %v %q, want 085 %s", i, rec.Stage, rec.Reason, prstage.UnauthorizedStepRerunCI)
		}
	}
	if refused.reruns != 1 {
		t.Fatalf("refused: GitHub asked %d times, want once", refused.reruns)
	}
}

// ciRerunWorkerOnly is the policy of a hive whose operator set nothing under
// auto_merge.ci_rerun: the re-run a worker asked for is on, the others are off.
func (f *ciRerunFixture) ciRerunWorkerOnly(number int) {
	f.engine.ciRerunPolicy = func() CIRerunPolicy {
		return CIRerunPolicy{NoChange: true, MaxPerHead: 2,
			NoChangeReported: func(repo string, n int, head string) bool {
				return f.noChange && repo == "acme/widget" && n == number && head == f.head
			}}
	}
}

// hivecommons/hive#27632: with auto_merge.ci_rerun not set, a worker's "nothing
// to change, it only needs a re-run" is still answered by the hive. Before, the
// report had nobody to act on it and the pull request went to a person.
func TestNoChangeReportRerunsRedCIWithTheSettingUnset(t *testing.T) {
	f := newCIRerunFixture(t, 9120, "failure", 1)
	f.ciRerunWorkerOnly(9120)
	if rec := f.pass(t, "check-failure", nil); rec.Stage != stagelabels.Fixing || f.reruns != 0 {
		t.Fatalf("without a report: %v %q, %d re-runs", rec.Stage, rec.Reason, f.reruns)
	}
	f.noChange = true
	if rec := f.pass(t, "check-failure", nil); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 {
		t.Fatalf("with a report: %v %q, %d re-runs, want one re-run and %s", rec.Stage, rec.Reason, f.reruns, prstage.StageReasonCIRerunRunning)
	}

	// The bound holds: past it a person is asked, and the ask names the run.
	spent := newCIRerunFixture(t, 9121, "failure", 3)
	spent.ciRerunWorkerOnly(9121)
	spent.noChange = true
	if rec := spent.pass(t, "check-failure", nil); rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunExhaustedPrefix+"Link check" || spent.reruns != 0 {
		t.Fatalf("past the bound: %v %q, %d re-runs, want 085 naming the run", rec.Stage, rec.Reason, spent.reruns)
	}

	// A person's needs-human stops it, as it does with the setting on.
	held := newCIRerunFixture(t, 9122, "failure", 1)
	held.ciRerunWorkerOnly(9122)
	held.noChange, held.labels = true, append(held.labels, "needs-human")
	held.pass(t, "check-failure", nil)
	if held.reruns != 0 {
		t.Fatalf("a held pull request was re-run %d times", held.reruns)
	}
}

// The re-runs nobody asked for stay the operator's to turn on: with the
// setting unset a timed-out optional run and another bot's red pull request
// are left as they were.
func TestUnaskedRerunsStayOffWithTheSettingUnset(t *testing.T) {
	optional := newCIRerunFixture(t, 9123, "timed_out", 1)
	optional.ciRerunWorkerOnly(9123)
	if rec := optional.pass(t, "ci-failed-run:Link check=timed_out", &ciRerunApproved); optional.reruns != 0 || rec.Reason != "ci-failed-run:Link check=timed_out" {
		t.Fatalf("optional run: %v %q, %d re-runs, want it left alone", rec.Stage, rec.Reason, optional.reruns)
	}
	bot := newCIRerunFixture(t, 9124, "failure", 1)
	bot.ciRerunWorkerOnly(9124)
	// The same pull request TestAnotherBotsRedPullRequestIsRerun re-runs with
	// the setting on.
	bot.author, bot.labels = "github-actions[bot]", []string{"role/trusted"}
	bot.engine.trustedBotAuthors = func() map[string]bool { return map[string]bool{"github-actions[bot]": true} }
	if rec := bot.pass(t, "check-failure", &ciRerunApproved); bot.reruns != 0 || rec.Reason == prstage.StageReasonCIRerunRunning {
		t.Fatalf("bot pull request: %v %q, %d re-runs, want it left alone", rec.Stage, rec.Reason, bot.reruns)
	}
}

// ciRerunBeforeAsking is the policy of a hive whose operator set nothing under
// auto_merge.ci_rerun: the re-run a worker asked for and the re-run of a head
// whose red runs were all cut off are on, the others are off. listed says
// whether the pull request listing shows the head as cut off.
func (f *ciRerunFixture) ciRerunBeforeAsking(number int, listed bool) {
	f.engine.ciRerunPolicy = func() CIRerunPolicy {
		return CIRerunPolicy{NoChange: true, CutOff: true, MaxPerHead: 2,
			NoChangeReported: func(repo string, n int, head string) bool {
				return f.noChange && repo == "acme/widget" && n == number && head == f.head
			},
			CutOffReported: func(repo string, n int, head string) bool {
				return listed && repo == "acme/widget" && n == number && head == f.head
			}}
	}
}

// cutOffJob gives the fixture's run one cancelled job that ran for seven
// minutes and carries this annotation.
func (f *ciRerunFixture) cutOffJob(annotation string) {
	f.jobs = []map[string]any{{"id": 901, "name": "link-check", "conclusion": "cancelled",
		"started_at": "2026-12-23T01:00:00Z", "completed_at": "2026-12-23T01:07:00Z"}}
	f.annotation = annotation
}

// A red head whose runs were all cut off has nothing on it for a worker or
// the author to fix. Nobody asked, and the hive re-runs it: the row reads CI
// pending and no person is asked.
func TestCutOffHeadIsRerunWithNobodyAsking(t *testing.T) {
	timedOut := newCIRerunFixture(t, 9730, "timed_out", 1)
	timedOut.ciRerunBeforeAsking(9730, true)
	if rec := timedOut.pass(t, "check-failure", nil); rec.Reason != prstage.StageReasonCIRerunRunning || timedOut.reruns != 1 {
		t.Fatalf("timed out: %v %q, %d re-runs, want one re-run and %s", rec.Stage, rec.Reason, timedOut.reruns, prstage.StageReasonCIRerunRunning)
	}

	cut := newCIRerunFixture(t, 9731, "cancelled", 1)
	cut.ciRerunBeforeAsking(9731, true)
	cut.cutOffJob("The operation was canceled.")
	if rec := cut.pass(t, "check-failure", nil); rec.Reason != prstage.StageReasonCIRerunRunning || cut.reruns != 1 {
		t.Fatalf("cancelled when the runner went away: %v %q, %d re-runs, want one re-run", rec.Stage, rec.Reason, cut.reruns)
	}

	// An optional run that timed out is the same case, told by its own reason.
	optional := newCIRerunFixture(t, 9732, "timed_out", 1)
	optional.ciRerunBeforeAsking(9732, false)
	if rec := optional.pass(t, "ci-failed-run:Link check=timed_out", &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || optional.reruns != 1 {
		t.Fatalf("optional run: %v %q, %d re-runs, want one re-run", rec.Stage, rec.Reason, optional.reruns)
	}
}

// What the cut-off re-run leaves alone stays the red head it was: it is not
// re-run, and it is not parked for a person by this pass either.
func TestCutOffRerunLeavesTheRestAsItWas(t *testing.T) {
	const reason = "check-failure"
	for _, tc := range []struct {
		name       string
		number     int
		conclusion string
		attempt    int
		listed     bool
		annotation string
		held       bool
	}{
		{"a person cancelled the run", 9733, "cancelled", 1, true, "The run was canceled by @octocat.", false},
		{"a concurrency group replaced the run", 9734, "cancelled", 1, true, "Canceling since a higher priority waiting request for CI-9734 exists", false},
		{"a run really failed", 9735, "failure", 1, true, "", false},
		{"the listing shows a failing check", 9736, "timed_out", 1, false, "", false},
		{"the re-runs are spent", 9737, "timed_out", 3, true, "", false},
		{"a person holds the pull request", 9738, "timed_out", 1, true, "", true},
	} {
		f := newCIRerunFixture(t, tc.number, tc.conclusion, tc.attempt)
		f.ciRerunBeforeAsking(tc.number, tc.listed)
		if tc.annotation != "" {
			f.cutOffJob(tc.annotation)
		}
		if tc.held {
			f.labels = append(f.labels, "needs-human")
		}
		rec := f.pass(t, reason, nil)
		if f.reruns != 0 || rec.Reason == prstage.StageReasonCIRerunRunning ||
			strings.HasPrefix(rec.Reason, prstage.StageReasonCIRerunExhaustedPrefix) || strings.HasPrefix(rec.Reason, prstage.StageReasonCIRerunCancelledPrefix) {
			t.Fatalf("%s: %v %q, %d re-runs, want it left as it was", tc.name, rec.Stage, rec.Reason, f.reruns)
		}
	}

	// A spent optional run is not parked by the re-run nobody asked for:
	// parking it with the run named is what auto_merge.ci_rerun.enabled does.
	spent := newCIRerunFixture(t, 9739, "timed_out", 3)
	spent.ciRerunBeforeAsking(9739, false)
	if rec := spent.pass(t, "ci-failed-run:Link check=timed_out", &ciRerunApproved); spent.reruns != 0 || rec.Reason != "ci-failed-run:Link check=timed_out" {
		t.Fatalf("spent optional run: %v %q, %d re-runs, want it left alone", rec.Stage, rec.Reason, spent.reruns)
	}

	// With the setting off nothing nobody asked for is re-run.
	off := newCIRerunFixture(t, 9740, "timed_out", 1)
	off.ciRerunWorkerOnly(9740)
	if rec := off.pass(t, reason, nil); off.reruns != 0 || rec.Reason == prstage.StageReasonCIRerunRunning {
		t.Fatalf("setting off: %v %q, %d re-runs, want none", rec.Stage, rec.Reason, off.reruns)
	}
}
