package dashboard

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#21903: a fix queued on label:needs-rebase was sent to the
// relay 68 seconds after Prow removed the label from a head the rebase had
// already fixed. At dispatch the queued reason is re-checked against the PR
// as it reads now; one that no longer holds is dropped, not sent.
func TestFixQueueDropsFixWhoseReasonNoLongerHoldsAtDispatch(t *testing.T) {
	hub, _ := covK2Hub(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	got := captureFixDispatch(hub)
	n := bareNudge(21833)
	n.Reason = "label:needs-rebase"
	// Queued while the relay was away.
	if out := hub.Nudge(context.Background(), n); out.Mode != "queued" || out.QueueDepth != 1 {
		t.Fatalf("offline nudge = %+v, want queued", out)
	}
	fixPRStates(hub, nil)
	var reads int
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		reads++
		// Same head, label gone, GitHub reads it clean.
		return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(n.HeadSHA)}, MergeableState: gh.Ptr("clean")}, nil
	}
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil {
		t.Fatalf("selectFixTask = %+v, want nil (the queued reason cleared)", msg)
	}
	if len(*got) != 0 {
		t.Fatalf("dispatched %+v for a PR whose reason cleared", *got)
	}
	if reads != 1 {
		t.Fatalf("PR reads = %d, want one", reads)
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 || st.InFlight != 0 {
		t.Fatalf("status = %+v, want the fix out of the queue", st)
	}

	// A conflict that still holds is dispatched as before.
	n2 := bareNudge(21834)
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr(n2.HeadSHA)}, MergeableState: gh.Ptr("dirty")}, nil
	}
	hub.Nudge(context.Background(), n2)
	if len(*got) != 1 || (*got)[0].Number != 21834 {
		t.Fatalf("dispatches = %+v, want the still-conflicting PR #21834", *got)
	}
}
