package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// isolateReviewLedger points every review ledger the tracker and the verdict
// writer touch at one temp dir, so a test sees only what it recorded.
func isolateReviewLedger(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldVerdicts, oldLegacy := review.DefaultReportDir, review.ReviewVerdictsPath, review.LegacyReviewVerdictsPath
	oldState, oldLegacyState := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath
	review.DefaultReportDir = dir
	review.ReviewVerdictsPath = filepath.Join(dir, "review-verdicts.json")
	review.LegacyReviewVerdictsPath = filepath.Join(dir, "legacy-review-verdicts.json")
	review.ReviewDispatchStatePath = filepath.Join(dir, review.ReviewDispatchStateFile)
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "legacy-"+review.ReviewDispatchStateFile)
	t.Cleanup(func() {
		review.DefaultReportDir, review.ReviewVerdictsPath, review.LegacyReviewVerdictsPath = oldDir, oldVerdicts, oldLegacy
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath = oldState, oldLegacyState
	})
	if err := review.WriteDispatchState("", review.DispatchState{}); err != nil {
		t.Fatalf("write dispatch state: %v", err)
	}
	return dir
}

// setTrackerPRHead gives the fixture's PR number the head under review.
func setTrackerPRHead(t *testing.T, s *Server, number int, head string) {
	t.Helper()
	s.statusMu.Lock()
	for i := range s.status.Repos[0].OpenPrs {
		pr, ok := s.status.Repos[0].OpenPrs[i].(FrontendPR)
		if ok && pr.Number == number {
			pr.HeadSHA = head
			s.status.Repos[0].OpenPrs[i] = pr
		}
	}
	s.statusMu.Unlock()
}

func trackerReviewDone(t *testing.T, s *Server, now time.Time, number int) (done, total int) {
	t.Helper()
	body, _, _, _ := s.stageTrackerPayload(s.status, now)
	var resp StageTrackerResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode tracker: %v", err)
	}
	for _, it := range resp.Items {
		if it.Kind == "pr" && it.Number == number {
			if it.ReviewActivity == nil {
				t.Fatalf("pr #%d has no review activity", number)
			}
			return it.ReviewActivity.PerspectivesDone, it.ReviewActivity.PerspectivesTotal
		}
	}
	t.Fatalf("pr #%d missing from the tracker", number)
	return 0, 0
}

// externalVerdictTestReport is one perspective's report as the external route
// admits it: a bare object with the head it judged.
func externalVerdictTestReport(t *testing.T, repo string, number int, perspective, verdict, head string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"lane":        "review-swarm",
		"kind":        "review",
		"findings":    []any{},
		"prs_opened":  []any{},
		"beads_filed": []any{},
		"summary":     "judged",
		"perspective": perspective,
		"verdict":     verdict,
		"repo":        repo,
		"number":      number,
		"head_sha":    head,
	})
	if err != nil {
		t.Fatalf("marshal verdict: %v", err)
	}
	return string(raw)
}

// The Activity Monitor's Review chevrons read the review-verdicts.json
// aggregate, which only the eval cycle rewrites. This pins the whole chain an
// external verdict now takes: the recorded verdict asks for the verdict wake,
// that cycle refreshes the ledger and drops the tracker cache, and the very
// next GET (still inside the cache TTL) reports the new count. Without the
// wake the cached body kept its old "Review n/5" until the TTL expired.
func TestExternalVerdictRefreshesTrackerChevronsInsideCacheTTL(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const (
		repo    = "acme/console"
		number  = 103
		current = "0123456789abcdef0123456789abcdef01234567"
	)
	s, _ := stageTrackerFixture(t, now)
	isolateReviewLedger(t)
	setTrackerPRHead(t, s, number, current)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/console/pulls/103", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"number":103,"title":"Relay PR","body":"","user":{"login":"zoe"},"base":{"ref":"v6"},"head":{"sha":"` + current + `"}}`))
	})
	mux.HandleFunc("POST /repos/acme/console/pulls/103/reviews", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7,"html_url":"https://github.example/review/7"}`))
	})
	ghSrv := httptest.NewServer(mux)
	defer ghSrv.Close()

	client := ghpkg.NewClientForTest(ghSrv.URL, "acme", []string{"console"}, s.logger)
	client.SetExternalReviewerFunc(func(login, _ string) (bool, string) { return login == "granted", "no grant for " + login })
	// The governor's verdict wake: refresh the aggregate the tracker reads
	// (main_eval_cycle.go calls refreshReviewVerdictsForPRs) and publish,
	// which drops the memoised tracker body (server.go's status publish).
	client.SetReviewVerdictHook(func(string, int) {
		if _, err := review.CollectAndMerge("", "", review.AggregateOptions{}, now); err != nil {
			t.Errorf("collect verdicts: %v", err)
		}
		s.invalidateStageTrackerCache()
	})
	s.deps = &Dependencies{GHClient: client, Ctx: context.Background()}

	// Prime the cache: the queued swarm has posted nothing for this head.
	if done, total := trackerReviewDone(t, s, now, number); done != 0 || total == 0 {
		t.Fatalf("initial chevrons = %d/%d, want 0 of the expected set", done, total)
	}

	out, err := client.SubmitExternalVerdict(context.Background(), ghpkg.ExternalVerdictRequest{
		Repo: repo, Number: number, HeadSHA: current, Login: "granted", Body: "Reviewed the change.",
		Report: externalVerdictTestReport(t, repo, number, "correctness", "approve", current),
	})
	if err != nil || !out.OK {
		t.Fatalf("submit: %+v err=%v", out, err)
	}

	// Same now, so the TTL cannot have expired: only the invalidation can
	// have dropped the body.
	if done, total := trackerReviewDone(t, s, now, number); done != 1 {
		t.Fatalf("chevrons after the external verdict = %d/%d, want 1 recorded", done, total)
	}
}

// A verdict for an older head is not this head's: the current head keeps its
// count until a reviewer reports on it.
func TestStageTrackerOlderHeadVerdictDoesNotCountForCurrentHead(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const (
		repo    = "acme/console"
		number  = 103
		current = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		older   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	s, _ := stageTrackerFixture(t, now)
	isolateReviewLedger(t)
	setTrackerPRHead(t, s, number, current)

	writeAggregate := func(head string) {
		t.Helper()
		if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{Items: []review.Aggregate{{
			Repo: repo, Number: number, HeadSHA: head, Verdict: review.VerdictApprove,
			Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove},
		}}}); err != nil {
			t.Fatalf("write artifact: %v", err)
		}
		// What the eval cycle's publish does after refreshing the ledger.
		s.invalidateStageTrackerCache()
	}

	writeAggregate(older)
	if done, _ := trackerReviewDone(t, s, now, number); done != 0 {
		t.Fatalf("an older head's verdict counted for the current head: done=%d", done)
	}

	writeAggregate(current)
	if done, _ := trackerReviewDone(t, s, now, number); done != 1 {
		t.Fatalf("the current head's verdict did not count: done=%d, want 1", done)
	}
}

// trackerExternalVerdictHarness wires a stage tracker and an external-verdict
// client to one temp review ledger, with the verdict wake refreshing the
// aggregate the tracker reads and a counter for the comments the hive posts.
func trackerExternalVerdictHarness(t *testing.T, now time.Time, repo string, number int, head string) (*Server, *ghpkg.Client, *atomic.Int64) {
	t.Helper()
	s, _ := stageTrackerFixture(t, now)
	isolateReviewLedger(t)
	setTrackerPRHead(t, s, number, head)

	var posted atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("GET /repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"number":%d,"title":"Relay PR","body":"","user":{"login":"zoe"},"base":{"ref":"v6"},"head":{"sha":%q}}`, number, head)))
	})
	mux.HandleFunc(fmt.Sprintf("POST /repos/%s/pulls/%d/reviews", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		posted.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7,"html_url":"https://github.example/review/7"}`))
	})
	ghSrv := httptest.NewServer(mux)
	t.Cleanup(ghSrv.Close)

	client := ghpkg.NewClientForTest(ghSrv.URL, "acme", []string{"console"}, s.logger)
	client.SetExternalReviewerFunc(func(login, _ string) (bool, string) { return login == "granted", "no grant for " + login })
	// The governor's verdict wake: refresh the aggregate the tracker reads and
	// publish, which drops the memoised tracker body.
	client.SetReviewVerdictHook(func(string, int) {
		if _, err := review.CollectAndMerge("", "", review.AggregateOptions{}, now); err != nil {
			t.Errorf("collect verdicts: %v", err)
		}
		s.invalidateStageTrackerCache()
	})
	s.deps = &Dependencies{GHClient: client, Ctx: context.Background()}
	return s, client, &posted
}

// postCommentOff is the post_comment:false option a suppressed
// per-perspective verdict carries.
func postCommentOff() *bool {
	off := false
	return &off
}

// The Review chevrons must climb while the review is still incomplete: each
// suppressed single-perspective verdict is client-observable at 1/5, 2/5, ...
// on the very next tracker read, without waiting for the bundle to finish.
func TestPerPerspectiveVerdictsAdvanceTrackerBeforeCoverageCompletes(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	const (
		repo   = "acme/console"
		number = 103
		head   = "0123456789abcdef0123456789abcdef01234567"
	)
	s, client, posted := trackerExternalVerdictHarness(t, now, repo, number, head)

	expected := review.DefaultPerspectives
	if done, total := trackerReviewDone(t, s, now, number); done != 0 || total == 0 {
		t.Fatalf("initial chevrons = %d/%d, want 0 of the expected set", done, total)
	}

	// Every perspective but the last, so coverage stays incomplete throughout.
	for i, perspective := range expected[:len(expected)-1] {
		out, err := client.SubmitExternalVerdict(context.Background(), ghpkg.ExternalVerdictRequest{
			Repo: repo, Number: number, HeadSHA: head, Login: "granted", Body: "Reviewed the change.",
			Report:      externalVerdictTestReport(t, repo, number, string(perspective), "approve", head),
			PostComment: postCommentOff(),
		})
		if err != nil || !out.OK || !out.Recorded {
			t.Fatalf("suppressed submit %s: %+v err=%v", perspective, out, err)
		}
		if out.CommentPosted {
			t.Fatalf("suppressed submit %s posted a comment before coverage completed", perspective)
		}
		done, total := trackerReviewDone(t, s, now, number)
		if done != i+1 {
			t.Fatalf("after %d perspective verdict(s) the Review chevrons read %d/%d, want %d/%d",
				i+1, done, total, i+1, len(expected))
		}
		if total < len(expected) {
			t.Fatalf("Review total = %d, want at least the %d expected perspectives", total, len(expected))
		}
	}
	if posted.Load() != 0 {
		t.Fatalf("the suppressed steps posted %d comments, want 0 before coverage completes", posted.Load())
	}
}

// The batch fallback is unchanged: an old client's single combined call still
// posts ONE comment and lands the tracker at 5/5.
func TestBatchSubmissionStillReachesEveryPerspective(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	const (
		repo   = "acme/console"
		number = 103
		head   = "0123456789abcdef0123456789abcdef01234567"
	)
	s, client, posted := trackerExternalVerdictHarness(t, now, repo, number, head)

	expected := review.DefaultPerspectives
	reports := make([]any, 0, len(expected))
	for _, perspective := range expected {
		var one map[string]any
		if err := json.Unmarshal([]byte(externalVerdictTestReport(t, repo, number, string(perspective), "approve", head)), &one); err != nil {
			t.Fatalf("decode report: %v", err)
		}
		reports = append(reports, one)
	}
	raw, err := json.Marshal(reports)
	if err != nil {
		t.Fatalf("marshal array: %v", err)
	}

	out, err := client.SubmitExternalVerdict(context.Background(), ghpkg.ExternalVerdictRequest{
		Repo: repo, Number: number, HeadSHA: head, Login: "granted", Body: "Reviewed the change.", Report: string(raw),
	})
	if err != nil || !out.OK || !out.Recorded {
		t.Fatalf("batch submit: %+v err=%v", out, err)
	}
	if !out.CommentPosted || out.CommentDeferred {
		t.Fatalf("batch outcome = %+v, want the comment posted immediately", out)
	}
	if posted.Load() != 1 {
		t.Fatalf("the batch call posted %d comments, want exactly 1", posted.Load())
	}
	done, total := trackerReviewDone(t, s, now, number)
	if done != len(expected) || done != total {
		t.Fatalf("after the batch call the Review chevrons read %d/%d, want %d/%d", done, total, len(expected), len(expected))
	}
}
