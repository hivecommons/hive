package github

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	annotationOperationCanceled = "The operation was canceled."
	annotationCanceledByPerson  = "The run was canceled by @octocat."
	annotationConcurrencyGroup  = "Canceling since a higher priority waiting request for CI-27681 exists"
	annotationTimeLimit         = "The job has exceeded the maximum execution time of 30m0s"
)

func cutOffJob(id int64, conclusion string, ran time.Duration) *gh.WorkflowJob {
	started := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	return &gh.WorkflowJob{ID: gh.Ptr(id), Conclusion: gh.Ptr(conclusion),
		StartedAt: &gh.Timestamp{Time: started}, CompletedAt: &gh.Timestamp{Time: started.Add(ran)}}
}

// A cancelled run is the hive's to re-run only when a job of it ran and no
// annotation says who cancelled it.
func TestRunCutOffNotCancelled(t *testing.T) {
	const ranFor = 7 * time.Minute
	says := func(byJob map[int64][]string) func(int64) ([]string, bool) {
		return func(id int64) ([]string, bool) { return byJob[id], true }
	}
	unread := func(int64) ([]string, bool) { return nil, false }
	for _, tc := range []struct {
		name        string
		conclusion  string
		jobs        []*gh.WorkflowJob
		annotations func(int64) ([]string, bool)
		want        bool
	}{
		{"the runner went away", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationOperationCanceled}}), true},
		{"the job hit its time limit", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationTimeLimit, annotationOperationCanceled}}), true},
		{"a passed job beside the cut-off one", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "success", ranFor), cutOffJob(2, "cancelled", ranFor)}, says(map[int64][]string{2: {annotationOperationCanceled}}), true},
		{"a person cancelled it", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationCanceledByPerson, annotationOperationCanceled}}), false},
		{"a newer run of its concurrency group replaced it", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationConcurrencyGroup, annotationOperationCanceled}}), false},
		{"one job of two names who cancelled", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor), cutOffJob(2, "cancelled", 0)}, says(map[int64][]string{1: {annotationOperationCanceled}, 2: {annotationCanceledByPerson}}), false},
		{"no job ever started", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", 0)}, says(nil), false},
		{"a job that ran left no annotation", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(nil), false},
		{"a job that ran carries only a workflow's own annotation", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {"warning-budget ratchet: staticcheck skipped"}}), false},
		{"one job says it was cut off, another carries nothing", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor), cutOffJob(2, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationOperationCanceled}}), true},
		{"a job failed beside the cancelled one", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "failure", ranFor), cutOffJob(2, "cancelled", ranFor)}, says(map[int64][]string{2: {annotationOperationCanceled}}), false},
		{"the annotations cannot be read", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, unread, false},
		{"no way to read annotations", "cancelled", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, nil, false},
		{"no jobs", "cancelled", nil, says(nil), false},
		{"the run failed", "failure", []*gh.WorkflowJob{cutOffJob(1, "cancelled", ranFor)}, says(map[int64][]string{1: {annotationOperationCanceled}}), false},
	} {
		if got := runCutOffNotCancelled(tc.conclusion, tc.jobs, tc.annotations); got != tc.want {
			t.Errorf("%s: cut off = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// cutOffRunJobs gives run 21 one cancelled job that ran for seven minutes and
// carries these annotations.
func cutOffRunJobs(fake *sharedCIRerunFake, annotations ...string) {
	const job = 501
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.jobs = map[int64][]map[string]any{21: {{"id": job, "name": "unit", "conclusion": "cancelled",
		"started_at": "2026-12-28T12:00:00Z", "completed_at": "2026-12-28T12:07:00Z"}}}
	fake.annotations = map[int64][]string{job: annotations}
}

func (f *sharedCIRerunFake) fullRerunCalls() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.fullReruns...)
}

// A head nobody asked about, whose red runs were all cut off, is re-run. A
// head with a real failure, and a run somebody chose to cancel, are not.
func TestRerunCutOffHead(t *testing.T) {
	run := func(conclusion string) sharedCIRerunRun {
		return sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name        string
		runs        []sharedCIRerunRun
		annotations []string
		rerun       bool
		skipped     string
	}{
		{"timed out", []sharedCIRerunRun{run("timed_out")}, nil, true, ""},
		{"stale", []sharedCIRerunRun{run("stale")}, nil, true, ""},
		{"cancelled when the runner went away", []sharedCIRerunRun{run("cancelled")}, []string{annotationOperationCanceled}, true, ""},
		{"cancelled at the job's time limit", []sharedCIRerunRun{run("cancelled")}, []string{annotationTimeLimit, annotationOperationCanceled}, true, ""},
		{"cancelled by a person", []sharedCIRerunRun{run("cancelled")}, []string{annotationCanceledByPerson, annotationOperationCanceled}, false, CIRerunSkippedCancelled},
		{"cancelled by its concurrency group", []sharedCIRerunRun{run("cancelled")}, []string{annotationConcurrencyGroup}, false, CIRerunSkippedCancelled},
		{"failed", []sharedCIRerunRun{run("failure")}, nil, false, "not-shutdown"},
		{"timed out beside a failure", []sharedCIRerunRun{run("timed_out"), failedRun(22, 2)}, nil, false, "not-shutdown"},
	} {
		c, fake := boundedRerunFixture(t, tc.runs...)
		if tc.annotations != nil {
			cutOffRunJobs(fake, tc.annotations...)
		}
		got, err := c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2)
		if err != nil || got.Rerun != tc.rerun || got.Skipped != tc.skipped {
			t.Fatalf("%s: outcome = %+v, %v, want rerun=%v skipped=%q", tc.name, got, err, tc.rerun, tc.skipped)
		}
		reruns, _, _ := fake.snap()
		if calls := len(reruns) + len(fake.fullRerunCalls()); (calls == 1) != tc.rerun || calls > 1 {
			t.Fatalf("%s: re-run calls = %d, want one only when re-run", tc.name, calls)
		}
	}
}

// The re-run a worker asked for restarts a run that was cut off, and still
// leaves a person's cancel alone.
func TestRerunNoChangeHeadRerunsACutOffCancel(t *testing.T) {
	cancelled := sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"}
	c, fake := boundedRerunFixture(t, cancelled)
	cutOffRunJobs(fake, annotationOperationCanceled)
	got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("cut off: outcome = %+v, %v, want a re-run", got, err)
	}
	if full := fake.fullRerunCalls(); len(full) != 1 || full[0] != 21 {
		t.Fatalf("whole-run re-runs = %v, want run 21", full)
	}

	c, fake = boundedRerunFixture(t, cancelled)
	cutOffRunJobs(fake, annotationCanceledByPerson, annotationOperationCanceled)
	got, err = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || got.Rerun || got.Skipped != CIRerunSkippedCancelled {
		t.Fatalf("a person's cancel: outcome = %+v, %v, want %s", got, err, CIRerunSkippedCancelled)
	}
	if full := fake.fullRerunCalls(); len(full) != 0 {
		t.Fatalf("whole-run re-runs = %v, want none", full)
	}
}

// The cut-off re-run is bounded by the run attempt, and nobody asked for it:
// on a pull request the hive did not open the write-back gate wants its label.
func TestRerunCutOffHeadIsBoundedAndGated(t *testing.T) {
	const maxPerHead = 2
	spent := sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: maxPerHead + 1, Status: "completed", Conclusion: "timed_out"}
	c, fake := boundedRerunFixture(t, spent)
	got, err := c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", maxPerHead)
	if err != nil || got.Rerun || got.Skipped != CIRerunSkippedExhausted {
		t.Fatalf("after %d re-runs: outcome = %+v, %v, want %s", maxPerHead, got, err, CIRerunSkippedExhausted)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 0 {
		t.Fatalf("re-run calls = %v, want none", reruns)
	}

	fresh := spent
	fresh.Attempt = 1
	c, fake = boundedRerunFixture(t, fresh)
	c.SetWritebackGate(ciRerunLevelSixGate())
	got, err = c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", maxPerHead)
	if err != nil || got.Rerun || got.Skipped != writeback.ReasonNeedsLabel {
		t.Fatalf("a contributor's pull request without the label: outcome = %+v, %v, want %s", got, err, writeback.ReasonNeedsLabel)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 0 {
		t.Fatalf("re-run calls = %v, want none", reruns)
	}
}

// Every bounded re-run is kept for the dashboard to record on its pull
// request, once, with the runs named.
func TestCIHeadRerunEvents(t *testing.T) {
	c, _ := boundedRerunFixture(t, sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "timed_out"})
	if got, err := c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2); err != nil || !got.Rerun {
		t.Fatalf("outcome = %+v, %v, want a re-run", got, err)
	}
	last, ok := LastCIHeadRerun("Org/Repo", 1, "aaaaaaaaaa")
	if !ok || last.Caller != ciRerunCauseCutOff.caller || len(last.Runs()) != 1 || last.Runs()[0] != "CI" {
		t.Fatalf("last re-run = %+v, %v, want the cut-off re-run of CI", last, ok)
	}
	if _, ok := LastCIHeadRerun("org/repo", 1, "bbbbbbbbbb"); ok {
		t.Fatal("another head reads as re-run")
	}
	events := TakeCIHeadRerunEvents()
	if len(events) != 1 || events[0].Repo != "org/repo" || events[0].Number != 1 || events[0].HeadSHA != "aaaaaaaaaa" {
		t.Fatalf("events = %+v, want the one re-run", events)
	}
	if again := TakeCIHeadRerunEvents(); len(again) != 0 {
		t.Fatalf("events taken twice = %+v, want none", again)
	}
}

func TestCutOffReportedAt(t *testing.T) {
	PublishCutOffHeads(map[string]string{"Org/Repo#7": "abc123"})
	t.Cleanup(func() { PublishCutOffHeads(nil) })
	if !CutOffReportedAt("org/repo", 7, "ABC123") {
		t.Fatal("the published head is not read")
	}
	if CutOffReportedAt("org/repo", 7, "def456") || CutOffReportedAt("org/repo", 8, "abc123") || CutOffReportedAt("org/repo", 7, "") {
		t.Fatal("another head or pull request reads as cut off")
	}
}

// A workflow run that waits for a maintainer's approval is never approved and
// never started by the cut-off re-run: only a run that already ran and was cut
// off is restarted, through the re-run endpoints alone.
func TestRerunCutOffHeadNeverStartsARunHeldForApproval(t *testing.T) {
	timedOut := sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "timed_out"}
	held := sharedCIRerunRun{ID: 22, WorkflowID: 2, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "action_required"}
	c, fake := boundedRerunFixture(t, timedOut, held)
	got, err := c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("outcome = %+v, %v, want the timed-out run re-run", got, err)
	}
	reruns, _, _ := fake.snap()
	for _, id := range append(reruns, fake.fullRerunCalls()...) {
		if id != timedOut.ID {
			t.Fatalf("run %d was started again; only the cut-off run %d may be", id, timedOut.ID)
		}
	}

	// A head whose only run waits for approval has nothing to re-run.
	c, fake = boundedRerunFixture(t, held)
	got, err = c.RerunCutOffHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || got.Rerun {
		t.Fatalf("held run only: outcome = %+v, %v, want nothing re-run", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns)+len(fake.fullRerunCalls()) != 0 {
		t.Fatalf("re-run calls = %v %v, want none", reruns, fake.fullRerunCalls())
	}
}

// The coordinator's case from another repository of the hive's: its own pull
// request, one check failed on an infrastructure download, and a worker
// reported that the head needs no change, only a re-run it may not do itself.
// The hive re-runs the failed job, bounded by the run attempt; and where
// GitHub refuses the hive the re-run, the refusal is remembered for the
// repository so that the owner is asked instead of a worker.
func TestWorkerRequestedRerunOfAnInfrastructureFailure(t *testing.T) {
	c, fake := boundedRerunFixture(t, failedRun(21, 1))
	if c.CIRerunRefused("org/repo") {
		t.Fatal("setup: the re-run reads as refused")
	}
	got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("outcome = %+v, %v, want the failed job re-run", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 1 || reruns[0] != 21 {
		t.Fatalf("re-run calls = %v, want the failed jobs of run 21 once", reruns)
	}

	spent := failedRun(21, 1)
	spent.Attempt = 3
	c, _ = boundedRerunFixture(t, spent)
	if got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2); err != nil || got.Rerun || got.Skipped != CIRerunSkippedExhausted {
		t.Fatalf("after two re-runs: outcome = %+v, %v, want %s", got, err, CIRerunSkippedExhausted)
	}

	c, fake = boundedRerunFixture(t, failedRun(21, 1))
	fake.mu.Lock()
	fake.forbidRerun = true
	fake.mu.Unlock()
	got, err = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "hive[bot]", 2)
	if err != nil || got.Rerun || got.Skipped != CIRerunSkippedForbidden {
		t.Fatalf("refused by GitHub: outcome = %+v, %v, want %s", got, err, CIRerunSkippedForbidden)
	}
	if !c.CIRerunRefused("org/repo") || c.CIRerunRefused("org/other") {
		t.Fatal("the refusal is not remembered for the repository alone")
	}
}
