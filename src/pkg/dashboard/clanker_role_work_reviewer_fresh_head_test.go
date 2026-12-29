package dashboard

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25983, measured on a live hive: the reviewer lane and the
// review queue took each PR's head from the last enumeration snapshot, which
// can be tens of minutes old. A PR whose OLD head was fully reviewed was
// withheld as review_settled while the board said a review of the new head
// was in progress, and a PR whose old head was unreviewed was offered at the
// stale head, so the reviewer's verdict was refused as stale. Both surfaces
// now take the head from the freshest source the hive knows: a push the stage
// engine recorded after the snapshot.

const (
	freshHeadPRReviewedOld = 1
	freshHeadPRRedOld      = 2
)

// freshHeadTestServer serves a 40-minute-old snapshot of two PRs whose heads
// moved after it was taken, with the stage engine having recorded the new
// heads five minutes ago:
//
//	#1 old head reviewed (verdict on disk) and green at 050 -> offered at new1
//	#2 old head unreviewed and red                    -> offered at new2
//
// storeSeenAt overrides when the stage engine last observed the records; the
// zero value uses the default five-minutes-ago clock.
func freshHeadTestServer(t *testing.T, storeSeenAt time.Time) *Server {
	t.Helper()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	verdictsPath := filepath.Join(t.TempDir(), "review-verdicts.json")
	verdicts := review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: freshHeadPRReviewedOld, HeadSHA: "old1",
		Verdict:    review.VerdictApprove,
		Confidence: review.Confidence{Score: review.ConfidenceMax},
	}}}
	if err := review.WriteArtifact(verdictsPath, verdicts); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := reviewQueueTestServer(t, verdictsPath)

	snapshotAt := time.Now().Add(-40 * time.Minute)
	opened := snapshotAt.Add(-time.Hour)
	red := ghpkg.PullRequest{Repo: "repo1", Number: freshHeadPRRedOld, Title: "fix: red at the old head",
		Author: "alice", HeadSHA: "old2", CIStatus: "failure", FailingChecks: []string{"unit"},
		Protection: &ghpkg.ProtectionFacts{RequiredChecksKnown: true}, CreatedAt: opened}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: snapshotAt,
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
			{Repo: "repo1", Number: freshHeadPRReviewedOld, Title: "fix: reviewed at the old head",
				Author: "alice", HeadSHA: "old1", CIStatus: "success", CreatedAt: opened},
			red,
		}},
	}}

	if storeSeenAt.IsZero() {
		storeSeenAt = time.Now().Add(-5 * time.Minute)
	}
	store := stagelabels.NewStore("", func() time.Time { return storeSeenAt })
	for number, head := range map[int]string{
		freshHeadPRReviewedOld: "new1",
		freshHeadPRRedOld:      "new2",
	} {
		key := stagelabels.Key("myorg/repo1", number)
		store.Observe(key, stagelabels.ReviewPending, "test")
		store.NoteActivity(key, stagelabels.Activity{Head: fmt.Sprintf("old%d", number), Comments: -1, Reviews: -1})
		store.NotePush(key, head, storeSeenAt)
	}
	s.stageStore = store

	forge := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(forge.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(forge.URL, "myorg", []string{"repo1"},
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: admissionReviewer, Role: "reviewer"}}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: admissionReviewer, Role: "reviewer", Repos: []string{"myorg/repo1"},
		}},
	}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: admissionReviewer, ContributorID: "c-rev", TrustTier: "trusted",
	})
	return s
}

// The old head's verdict must not settle the new one: the PR the lane would
// have withheld as review_settled is offered at the head the stage engine
// recorded, and the PR whose old head was unreviewed (and red) is offered at
// its new head too, not at the stale one.
func TestReviewerLaneOffersTheHeadTheStageEngineRecorded(t *testing.T) {
	s := freshHeadTestServer(t, time.Time{})
	// By default a new head waits until the hive has seen its checks finish
	// (hivecommons/hive#27819), and it is not settled by the old verdict.
	for _, row := range admissionRoleWork(t, s).Withheld {
		if row.Reason != withheldReasonReviewChecksRunning {
			t.Fatalf("#%d withheld as %s, want %s", row.Number, row.Reason, withheldReasonReviewChecksRunning)
		}
	}
	s.deps.Config.Review.SpareCIPending = config.SpareCIPendingAlways
	resp := admissionRoleWork(t, s)

	offered := map[int]clankerRoleWorkItem{}
	for _, item := range resp.Items {
		offered[item.Number] = item
	}
	first, ok := offered[freshHeadPRReviewedOld]
	if !ok {
		t.Fatalf("the reviewed-old-head PR is not offered: items=%+v withheld=%+v", resp.Items, resp.Withheld)
	}
	if first.HeadSHA != "new1" {
		t.Fatalf("offered head = %q, want the recorded new1", first.HeadSHA)
	}
	second, ok := offered[freshHeadPRRedOld]
	if !ok {
		t.Fatalf("the red-old-head PR is not offered: items=%+v withheld=%+v", resp.Items, resp.Withheld)
	}
	if second.HeadSHA != "new2" {
		t.Fatalf("offered head = %q, want the recorded new2 (not the stale old2)", second.HeadSHA)
	}
	for _, row := range resp.Withheld {
		if row.Number == freshHeadPRReviewedOld || row.Number == freshHeadPRRedOld {
			t.Errorf("PR #%d withheld as %q, want it offered at its new head", row.Number, row.Reason)
		}
	}
}

// The queue the lane is built from serves the same refreshed heads, and says
// per row how old its snapshot is and when the head itself was confirmed, so
// a client can tell a refreshed head from a snapshot one.
func TestReviewQueueServesRefreshedHeadAndItsAge(t *testing.T) {
	s := freshHeadTestServer(t, time.Time{})
	resp := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))

	items := map[int]reviewQueueItem{}
	for _, item := range resp.Items {
		items[item.Number] = item
	}
	first, ok := items[freshHeadPRReviewedOld]
	if !ok {
		t.Fatalf("PR #%d not in the queue: %+v", freshHeadPRReviewedOld, resp.Items)
	}
	if first.HeadSHA != "new1" || first.Reviewed {
		t.Fatalf("reviewed-old-head PR = %q reviewed=%v, want new1 unreviewed", first.HeadSHA, first.Reviewed)
	}
	if !first.SnapshotAt.Equal(resp.SnapshotAt) {
		t.Fatalf("snapshot_at = %v, want the response's %v", first.SnapshotAt, resp.SnapshotAt)
	}
	if !first.HeadKnownAt.After(first.SnapshotAt) {
		t.Fatalf("head_known_at = %v, want it after the snapshot at %v", first.HeadKnownAt, first.SnapshotAt)
	}
	if !strings.Contains(strings.Join(first.Reasons, "\n"), "from a push the stage engine recorded after the snapshot") {
		t.Fatalf("reasons = %v, want the head-refresh line", first.Reasons)
	}
	second, ok := items[freshHeadPRRedOld]
	if !ok {
		t.Fatalf("PR #%d not in the queue: %+v", freshHeadPRRedOld, resp.Items)
	}
	if second.HeadSHA != "new2" || second.CIState != ghpkg.ReviewQueueCIPending {
		t.Fatalf("red-old-head PR = %q ci=%q, want new2 pending", second.HeadSHA, second.CIState)
	}
}

// A store that has not observed anything since the snapshot keeps the
// snapshot's own head, and the old head's verdict still settles it: the
// refresh only moves the head forward in knowledge.
func TestReviewerLaneKeepsTheSnapshotHeadWhenTheStoreIsNotNewer(t *testing.T) {
	s := freshHeadTestServer(t, time.Now().Add(-50*time.Minute))
	resp := admissionRoleWork(t, s)
	for _, item := range resp.Items {
		if item.Number == freshHeadPRReviewedOld {
			t.Fatalf("a PR settled at the snapshot's head is offered: %+v", item)
		}
	}
	for _, row := range resp.Withheld {
		if row.Number == freshHeadPRReviewedOld && row.Reason == withheldReasonReviewSettled {
			return
		}
	}
	t.Fatalf("the snapshot-settled PR is not withheld as review_settled: items=%+v withheld=%+v", resp.Items, resp.Withheld)
}

// The claim path agrees with the listing: a refreshed head is claimable.
func TestClaimInTheLaneTakesARefreshedHead(t *testing.T) {
	s := freshHeadTestServer(t, time.Time{})
	// The default waits for the new head's checks; this test is about the head.
	s.deps.Config.Review.SpareCIPending = config.SpareCIPendingAlways
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": freshHeadPRReviewedOld, "instance": "w1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of a refreshed head = %d: %s", rec.Code, rec.Body.String())
	}
}
