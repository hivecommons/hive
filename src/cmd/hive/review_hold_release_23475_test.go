package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/github"
)

// Exercise the merge gate's GitHub review lookup and the real sweep recorder
// at their shared boundary: the owner-qualified ledger entry the dashboard reads.
func TestReviewHoldReleaseRecorderSavesApprovedReview23475(t *testing.T) {
	const head = "488ce26502d3026939e15920d1d8fe7da26ee998"
	since := time.Date(2026, 12, 9, 16, 19, 36, 0, time.UTC)
	approved := time.Date(2026, 12, 10, 12, 1, 46, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/projectbluefin/common/pulls/1857/reviews", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"state":"APPROVED","commit_id":"` + head + `","submitted_at":"2026-12-10T12:01:46Z","user":{"login":"Danathar","type":"User"}}]`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	logger := slog.New(slog.DiscardHandler)
	client := github.NewClientForTest(srv.URL, "projectbluefin", []string{"common"}, logger)
	hold := github.ReviewVerdictHold{Held: true, Verdict: "requires_human", HeadSHA: head, RecordedAt: since}
	release, found, err := github.FindReviewHoldRelease(t.Context(), client.GoGitHub(), "projectbluefin", "common", 1857, hold, func(u *gh.User) bool {
		return github.IsPersonLogin(u, "hivecommons-hive[bot]")
	}, nil)
	if err != nil || !found {
		t.Fatalf("find approving review: found=%t, err=%v", found, err)
	}

	oldPath := github.ReviewHoldReleasesPath
	t.Cleanup(func() { github.ReviewHoldReleasesPath = oldPath })
	github.ReviewHoldReleasesPath = filepath.Join(t.TempDir(), github.ReviewHoldReleasesFile)
	reviewHoldReleaseRecorder(logger)("projectbluefin/common", 1857, release)
	ledger, err := github.LoadReviewHoldReleases("")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := github.ReviewHoldReleaseFor(ledger, "projectbluefin/common", 1857)
	if !ok || got.By != "Danathar" || got.Via != github.ReviewHoldReleaseViaReview || !got.At.Equal(approved) ||
		got.HoldHeadSHA != head || !got.HeldSince.Equal(since) || !github.ReleasesRecordedReviewHold(head, since, got) {
		t.Fatalf("recorded release = %+v, found=%t; want Danathar's approval releasing the held head", got, ok)
	}
}
