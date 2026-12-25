package automerge

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// linkCheckWorkflow gives the fixture's jobs their timeout-minutes: mutation
// one hour, the rest less. A job cut off by its own limit has a recorded span
// that covers it; a job a person cancelled does not.
const linkCheckWorkflow = "jobs:\n  mutation:\n    timeout-minutes: 60\n  test:\n    timeout-minutes: 30\n  badge:\n    timeout-minutes: 5\n  lint:\n    timeout-minutes: 5\n"

// Danathar/atomic-image-builder#1079, run 51672625955 (2026-12-24): review
// approved, the required check green, and an optional job cut off by its own
// timeout-minutes. GitHub ends such a run `cancelled` and says why in an
// annotation on the job, so the hive can tell it from a person's cancel - but
// the annotation text alone is not proof, since a job's own code can print one
// with the same words, so the job must also have run at least the
// timeout-minutes its workflow gives it (the security review of
// hivecommons/hive#26947).
func TestRunCutOffByItsTimeLimitIsRerun(t *testing.T) {
	const reason = "ci-failed-run:Link check=cancelled"
	const said = "The job has exceeded the maximum execution time of 1h0m0s"
	started := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	job := func(id int, name, conclusion string, minutes int) map[string]any {
		return map[string]any{"id": id, "run_id": 77, "name": name, "status": "completed", "conclusion": conclusion,
			"runner_id": 5, "steps": []any{},
			"started_at":   started.Format(time.RFC3339),
			"completed_at": started.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)}
	}
	cutOff := []map[string]any{job(901, "mutation", "cancelled", 61), job(902, "test", "success", 20), job(903, "badge", "skipped", 1)}

	f := newCIRerunFixture(t, 9130, "cancelled", 1)
	f.jobs, f.annotation, f.workflow = cutOff, said, linkCheckWorkflow
	if rec := f.pass(t, reason, &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 {
		t.Fatalf("cut off by its time limit: reason %q, %d re-runs, want %q after one re-run", rec.Reason, f.reruns, prstage.StageReasonCIRerunRunning)
	}

	// The same bound as every other re-run.
	spent := newCIRerunFixture(t, 9131, "cancelled", 3)
	spent.jobs, spent.annotation, spent.workflow = cutOff, said, linkCheckWorkflow
	if rec := spent.pass(t, reason, &ciRerunApproved); rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunExhaustedPrefix+"Link check" || spent.reruns != 0 {
		t.Fatalf("budget spent: %v %q, %d re-runs, want 085 naming the run and no re-run", rec.Stage, rec.Reason, spent.reruns)
	}

	// Anything else keeps the cancelled run for a person.
	for i, tc := range []struct {
		name       string
		jobs       []map[string]any
		annotation string
		workflow   string
	}{
		{"a person's cancel", cutOff, "The operation was canceled.", linkCheckWorkflow},
		{"no annotation", cutOff, "", linkCheckWorkflow},
		{"a forged annotation on a job stopped before its limit", []map[string]any{job(901, "mutation", "cancelled", 20)}, said, linkCheckWorkflow},
		{"the workflow's timeout cannot be read", cutOff, said, ""},
		{"a second job cancelled for another cause", []map[string]any{job(901, "mutation", "cancelled", 61), job(904, "lint", "cancelled", 6)}, said, linkCheckWorkflow},
		{"a failed job beside it", []map[string]any{job(901, "mutation", "cancelled", 61), job(905, "lint", "failure", 1)}, said, linkCheckWorkflow},
	} {
		kept := newCIRerunFixture(t, 9132+i, "cancelled", 1)
		kept.jobs, kept.annotation, kept.workflow = tc.jobs, tc.annotation, tc.workflow
		served := kept.api.extra
		kept.api.extra = func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/check-runs/904/annotations") {
				_ = json.NewEncoder(w).Encode([]map[string]any{{"annotation_level": "failure", "message": "The operation was canceled."}})
				return true
			}
			return served(w, r)
		}
		if rec := kept.pass(t, reason, &ciRerunApproved); rec.Stage != stagelabels.NeedsDecision || rec.Reason != prstage.StageReasonCIRerunCancelledPrefix+"Link check" || kept.reruns != 0 {
			t.Fatalf("%s: %v %q, %d re-runs, want 085 naming the cancelled run and no re-run", tc.name, rec.Stage, rec.Reason, kept.reruns)
		}
	}
}

// The never-got-a-runner path also re-runs a run cut off by its time limit
// that sits on the same head.
func TestTimeLimitRunBesideUnassignedRunnerRunIsRerun(t *testing.T) {
	f := newCIRerunFixture(t, 9140, "cancelled", 1)
	started := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f.jobs = []map[string]any{{"id": 901, "run_id": 77, "name": "mutation", "status": "completed", "conclusion": "cancelled",
		"runner_id": 5, "steps": []any{},
		"started_at": started.Format(time.RFC3339), "completed_at": started.Add(61 * time.Minute).Format(time.RFC3339)}}
	f.annotation = "The job has exceeded the maximum execution time of 1h0m0s"
	f.workflow = linkCheckWorkflow
	served := f.api.extra
	reran := 0
	f.api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		run := func(id int, name, conclusion string) map[string]any {
			return map[string]any{"id": id, "name": name, "workflow_id": id, "run_number": 1, "run_attempt": 1,
				"head_sha": f.head, "status": "completed", "conclusion": conclusion, "path": ".github/workflows/link-check.yml"}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "workflow_runs": []map[string]any{
				run(77, "Link check", "cancelled"), run(78, "Build", "failure")}})
		case strings.Contains(r.URL.Path, "/actions/runs/78/attempts/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []map[string]any{
				{"id": 906, "run_id": 78, "name": "build", "status": "completed", "conclusion": "cancelled", "runner_id": 0, "steps": []any{}}}})
		case strings.HasSuffix(r.URL.Path, "/check-runs/906/annotations"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{"annotation_level": "failure", "message": "The job was not acquired by Runner of type hosted even after multiple attempts"}})
		case strings.Contains(r.URL.Path, "/actions/runs/78/rerun"):
			reran++
			w.WriteHeader(http.StatusCreated)
		default:
			return served(w, r)
		}
		return true
	}
	if rec := f.pass(t, "ci-failed-run:Build=failure", &ciRerunApproved); rec.Reason != prstage.StageReasonCIRerunRunning || f.reruns != 1 || reran != 1 {
		t.Fatalf("reason %q, re-runs: cut off %d, no runner %d, want one each", rec.Reason, f.reruns, reran)
	}
}
