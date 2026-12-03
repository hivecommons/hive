package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// TestHiveIssuesBrief pins the open-issues answer for the meeting
// attendee: the actionable issues, highest priority first then newest,
// from the same status snapshot the Overview counts.
func TestHiveIssuesBrief(t *testing.T) {
	s := &Server{}
	if _, err := s.HiveIssuesBrief(context.Background()); !errors.Is(err, errHiveStatusUnavailable) {
		t.Fatalf("no snapshot: err = %v", err)
	}
	now := time.Now()
	issues := []any{
		github.Issue{Repo: "hivecommons/hive", Number: 13990, Title: "low thing", Priority: "low", CreatedAt: now.Add(-2 * 24 * time.Hour)},
		github.Issue{Repo: "hivecommons/hive", Number: 13991, Title: "high thing", Priority: "high", CreatedAt: now.Add(-5 * 24 * time.Hour), Assignees: []string{"alice"}},
		github.Issue{Repo: "hivecommons/hive", Number: 13992, Title: "unranked thing", CreatedAt: now.Add(-1 * 24 * time.Hour)},
	}
	s.status = &StatusPayload{
		HiveID:        "hive-test",
		Repos:         []FrontendRepo{{Name: "hive", Full: "hivecommons/hive", ActionableIssues: issues}},
		ActionableNow: FrontendActionableNow{Issues: 3, Total: 3},
		OpenItems:     FrontendOpenItems{Issues: 40, PRs: 12, Total: 52},
	}
	got, err := s.HiveIssuesBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Actionable open issues (the queue the hive works): 3.",
		"Highest priority first, then newest: hivecommons/hive#13991 high thing (priority high, opened 5 days ago, assigned to alice);",
		"hivecommons/hive#13990 low thing (priority low, opened 2 days ago);",
		"hivecommons/hive#13992 unranked thing (opened 1 day ago).",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if len(got) > hiveIssuesMaxChars {
		t.Fatalf("brief is %d bytes", len(got))
	}
}

func TestHiveIssuesBriefEmpty(t *testing.T) {
	s := &Server{}
	s.status = &StatusPayload{HiveID: "hive-test", OpenItems: FrontendOpenItems{Issues: 0, PRs: 2, Total: 2}}
	got, err := s.HiveIssuesBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Actionable open issues (the queue the hive works): 0.") || !strings.Contains(got, "None right now") {
		t.Fatalf("an empty queue says so: %s", got)
	}
}
