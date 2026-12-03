package dashboard

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An unclaimed 010 issue with an open contributor PR that closes it, in a
// repository whose PRs the snapshot does not list, must not read "waiting for
// the scanner to pick it up" while the contributor queue already withholds it.
func TestStageTrackerLinkUnclaimedPRs(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServer(0, logger)
	s.deps = &Dependencies{GHClient: github.NewClientForTest("http://127.0.0.1:1", "o", []string{"r"}, logger), Ctx: context.Background(), Logger: logger}
	s.contributePRLinkOnce.Do(func() {
		s.contributePRLink = &prLinkResolver{
			cache: map[string]prLinkCacheEntry{},
			now:   time.Now,
			lookup: func(_ context.Context, repo string, number int) (*prLinkStatus, error) {
				switch number {
				case 1:
					return &prLinkStatus{Number: 50, URL: "https://github.com/o/r/pull/50", State: prLinkStateOpen}, nil
				case 2:
					return &prLinkStatus{Number: 51, State: prLinkStateOpen, draft: true}, nil
				}
				return nil, nil
			},
		}
	})
	issue := func(n int) StageTrackerItem {
		return StageTrackerItem{Repo: "r", Kind: "issue", Number: n, Stage: stagelabels.Actionable.Number(), Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"}
	}
	items := []StageTrackerItem{issue(1), issue(2), issue(3)}

	// The contributor queue fills the cache; the tracker only reads it.
	resolver := s.contributePRLinkResolver()
	for _, n := range []int{1, 2, 3} {
		resolver.resolve(context.Background(), "o/r", n)
	}
	vouched := s.stageTrackerLinkUnclaimedPRs(items, func(r string) string { return "o/" + r })
	stageTrackerResolveLinkedPRs(items, func(repo string, n int) bool { return vouched[repo+"#"+strconv.Itoa(n)] })

	if got := items[0].Caption; !strings.HasPrefix(got, "Covered by PR #50") || strings.Contains(got, "waiting for the scanner") {
		t.Fatalf("issue with an open closing PR: caption = %q", got)
	}
	if len(items[0].LinkedPRs) != 1 || items[0].LinkedPRs[0].Number != 50 {
		t.Fatalf("linked PRs = %+v, want #50", items[0].LinkedPRs)
	}
	for _, i := range []int{1, 2} {
		if len(items[i].LinkedPRs) != 0 || !strings.Contains(items[i].Caption, "waiting for the scanner") {
			t.Fatalf("issue %d (draft / no PR) must be unchanged: %q %+v", items[i].Number, items[i].Caption, items[i].LinkedPRs)
		}
	}
}
