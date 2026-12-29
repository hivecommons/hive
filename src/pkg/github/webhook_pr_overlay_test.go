package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestWithNewerPRs(t *testing.T) {
	const repo = "org/repo"
	listed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	read := listed.Add(5 * time.Minute)
	base := &ActionableResult{GeneratedAt: listed,
		PRs: PRResult{Items: []PullRequest{
			{Repo: repo, Number: 1, HeadSHA: "a1", CIStatus: "failure", FailingChecks: []string{"unit"}, UpdatedAt: listed},
			{Repo: repo, Number: 2, HeadSHA: "b1", CIStatus: "success", UpdatedAt: listed},
			{Repo: repo, Number: 3, HeadSHA: "c1", UpdatedAt: listed},
		}},
		WorkDetailsByRepo: map[string]RepoWorkDetails{repo: {PRs: []RepoWorkPR{{Repo: repo, Number: 4, Draft: true, UpdatedAt: listed}}}},
	}
	live := base.Clone()
	open := func(number int, head string, labels ...string) WebhookItemSnapshot {
		return WebhookItemSnapshot{Repo: repo, Number: number, IsPR: true, State: "open", HeadSHA: head, FetchedAt: read, UpdatedAt: read,
			Patch: WebhookItemPatch{Bucket: WebhookBucketActionable,
				PR: &PullRequest{Repo: repo, Number: number, HeadSHA: head, State: "open", Labels: labels, UpdatedAt: read}}}
	}
	for _, snap := range []WebhookItemSnapshot{
		open(1, "a1", "priority"), // relabelled, same head
		open(2, "b2"),             // new commit
		{Repo: repo, Number: 3, IsPR: true, State: "closed", FetchedAt: read, UpdatedAt: read},
		open(4, "d1"), // draft marked ready
		open(5, "e1"), // opened since the listing
	} {
		if !live.ApplyWebhookItem(snap) {
			t.Fatalf("#%d did not patch the live snapshot", snap.Number)
		}
	}

	got := map[int]PullRequest{}
	for _, pr := range WithNewerPRs(base, live).PRs.Items {
		got[pr.Number] = pr
	}
	if len(got) != 4 || got[3].Number != 0 {
		t.Fatalf("rows = %+v, want 1, 2, 4 and 5", got)
	}
	if pr := got[1]; pr.CIStatus != "failure" || len(pr.FailingChecks) != 1 || len(pr.Labels) != 1 {
		t.Errorf("#1 = %+v, want its check facts kept and its label read", pr)
	}
	if pr := got[2]; pr.HeadSHA != "b2" || pr.CIStatus != "" {
		t.Errorf("#2 = %+v, want the new head without the old head's checks", pr)
	}
	if got[4].HeadSHA != "d1" || got[5].HeadSHA != "e1" {
		t.Errorf("ready draft or new pull request missing: %+v", got)
	}
	if len(base.PRs.Items) != 3 || base.PRs.Items[1].HeadSHA != "b1" {
		t.Errorf("base was modified: %+v", base.PRs.Items)
	}

	newer := &ActionableResult{GeneratedAt: read}
	if WithNewerPRs(base, newer) != newer || WithNewerPRs(base, nil) != base || WithNewerPRs(newer, live) != newer {
		t.Error("want the newer listing, and the last one when nothing is newer")
	}
}

// The stage engine's record can lag a re-read: it must not take the row back
// to the push before.
func TestReviewQueueKeepsAHeadReadAfterTheLastRecordedPush(t *testing.T) {
	listed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	pushed, read := listed.Add(time.Minute), listed.Add(2*time.Minute)
	store := stagelabels.NewStore("", func() time.Time { return pushed })
	key := stagelabels.Key("org/repo", 1)
	store.Observe(key, stagelabels.ReviewPending, "test")
	store.NoteActivity(key, stagelabels.Activity{Head: "h1", Comments: -1, Reviews: -1})
	store.NotePush(key, "h2", pushed)
	prs := []PullRequest{{Repo: "org/repo", Number: 1, HeadSHA: "h3"}}
	meta := map[string]ItemPatchMeta{ItemPatchKey("org/repo", 1, true): {HeadSHA: "h3", FetchedAt: read}}
	if refreshReviewQueueHeads(prs, store, "org", listed, meta); prs[0].HeadSHA != "h3" {
		t.Fatalf("head = %s, want h3", prs[0].HeadSHA)
	}
	if refreshReviewQueueHeads(prs, store, "org", listed, nil); prs[0].HeadSHA != "h2" {
		t.Fatalf("head = %s, want h2 without a later read", prs[0].HeadSHA)
	}
}

func TestReadyPRWithUnlistedHeadAsksForItsChecksOnce(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	t.Cleanup(resetPRDetailCacheForTest(func() time.Time { return now }, 0))
	t.Cleanup(ResetCIEvidenceForTest(func() time.Time { return now }))
	resetRESTAccountingForTest(t, now)
	ResetRateLimitPacingForTest()
	t.Cleanup(ResetRateLimitPacingForTest)
	draft := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 30, "title": "x", "state": "open", "draft": draft,
			"user": map[string]any{"login": "bob"}, "head": map[string]any{"sha": "abc", "ref": "fix"}, "base": map[string]any{"ref": "main"}})
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})
	c.ciRefetch = &ciRefetcher{newTimer: func(time.Duration, func()) ciRefetchTimer { return &ciTestTimer{} }}
	pending := func(step string, want int) {
		t.Helper()
		if _, err := c.FetchWebhookItemSnapshot(context.Background(), "repo", 30, true); err != nil {
			t.Fatal(err)
		}
		if got := c.ciRefetch.pendingCount(); got != want {
			t.Fatalf("%s: pending listings = %d, want %d", step, got, want)
		}
	}
	pending("draft", 0)
	draft = false
	pending("marked ready", 1)
	pending("read again", 1)
	c.ciRefetch.pending = map[ciHeadKey]ciRefetchTarget{}
	RecordCIListingForTest("org/repo", "abc", &PRCIActivity{Head: "abc", Source: "github-check-runs", ObservedAt: &now})
	pending("already listed", 0)
}
