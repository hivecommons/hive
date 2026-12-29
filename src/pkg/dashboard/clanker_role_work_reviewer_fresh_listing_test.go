package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func reviewerLaneOffers(resp clankerRoleWorkResponse, number int) bool {
	for _, it := range resp.Items {
		if it.Number == number {
			return true
		}
	}
	return false
}

// A head whose five verdicts are on file is refused as a duplicate by the
// verdict route although its aggregate is not collected yet: the lane drops it
// and a claim made just before the turn is refused (hivecommons/hive#28079).
func TestReviewerLaneDropsAHeadWithEveryVerdictOnFile(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	old := review.DefaultReportDir
	review.DefaultReportDir = t.TempDir()
	t.Cleanup(func() { review.DefaultReportDir = old })
	var head string
	for _, pr := range s.reviewQueueListing().PRs.Items {
		if pr.Number == admissionPRGreen050 {
			head = pr.HeadSHA
		}
	}
	record := func(p review.Perspective, sha string) {
		t.Helper()
		raw, err := json.Marshal(review.PerspectiveReport{Repo: "myorg/repo1", Number: admissionPRGreen050, HeadSHA: sha, Perspective: p, Verdict: review.VerdictApprove})
		if err != nil {
			t.Fatal(err)
		}
		name := review.ReportFilePrefix("myorg/repo1", admissionPRGreen050) + string(p) + review.ReviewReportFileSuffix
		if err := os.WriteFile(filepath.Join(review.DefaultReportDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	last := len(review.DefaultPerspectives) - 1
	for _, p := range review.DefaultPerspectives[:last] {
		record(p, head)
	}
	record(review.DefaultPerspectives[last], "an-older-head")
	before := admissionRoleWork(t, s)
	if !reviewerLaneOffers(before, admissionPRGreen050) {
		t.Fatal("a head that still owes a perspective must be offered")
	}

	record(review.DefaultPerspectives[last], head)
	after := admissionRoleWork(t, s)
	if reviewerLaneOffers(after, admissionPRGreen050) || after.OfferableTotal != before.OfferableTotal-1 {
		t.Fatalf("offerable_total = %d (was %d), items = %+v: want the reviewed head gone", after.OfferableTotal, before.OfferableTotal, after.Items)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || out["withheld_reason"] != withheldReasonReviewSettled {
		t.Fatalf("claim = %d %v, want 409 %s", rec.Code, out, withheldReasonReviewSettled)
	}
}

// The listing and the claim both read what webhook deliveries changed since
// the last cycle.
func TestReviewerLaneReadsTheListingWebhooksKeepCurrent(t *testing.T) {
	const opened = 77
	s := reviewerLaneAdmissionTestServer(t)
	if reviewerLaneOffers(admissionRoleWork(t, s), opened) {
		t.Fatal("fixture already lists the pull request")
	}
	s.deps.WithNewerPRs = func(last *ghpkg.ActionableResult) *ghpkg.ActionableResult {
		out := last.Clone()
		pr := out.PRs.Items[0]
		pr.Number, pr.HeadSHA, pr.Author, pr.CIStatus, pr.FailingChecks = opened, "h77", "alice", "success", nil
		out.PRs.Items = append(out.PRs.Items, pr)
		return out
	}
	if !reviewerLaneOffers(admissionRoleWork(t, s), opened) {
		t.Fatal("a pull request read since the last cycle is not offered")
	}
	if _, found, err := s.reviewQueueEntryFor("myorg/repo1", opened, time.Now()); err != nil || !found {
		t.Fatalf("claim path does not know it: found=%v err=%v", found, err)
	}
}
