package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// TestHiveMergeBrief pins the merge-pipeline answer for the meeting
// attendee: the eligible PRs, then the ones held back with the reason the
// hive holds, from the same status snapshot the Overview counts.
func TestHiveMergeBrief(t *testing.T) {
	s := &Server{}
	if _, err := s.HiveMergeBrief(context.Background()); !errors.Is(err, errHiveStatusUnavailable) {
		t.Fatalf("no snapshot: err = %v", err)
	}
	day := time.Now().Add(-26 * time.Hour)
	prs := []any{
		FrontendPR{PullRequest: github.PullRequest{Repo: "hivecommons/hive", Number: 21001, Title: "feat: eligible thing", Author: "hive-bot", CreatedAt: day},
			MergeVerdict: &github.MergeVerdict{State: github.MergeVerdictEligible}},
		FrontendPR{PullRequest: github.PullRequest{Repo: "hivecommons/hive", Number: 21002, Title: "fix: ci red", Author: "alice", CreatedAt: day, CIStatus: "failure", FailingChecks: []string{"go-test"}},
			MergeVerdict: &github.MergeVerdict{State: github.MergeVerdictBlocked}},
		FrontendPR{PullRequest: github.PullRequest{Repo: "hivecommons/hive", Number: 21003, Title: "wip draft", Author: "bob", Draft: true, CreatedAt: day},
			MergeVerdict: &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "waiting on the owner"}},
		FrontendPR{PullRequest: github.PullRequest{Repo: "hivecommons/hive", Number: 21004, Title: "not swept", Author: "carol", CreatedAt: day}},
	}
	s.status = &StatusPayload{
		HiveID:    "hive-test",
		Repos:     []FrontendRepo{{Name: "hive", Full: "hivecommons/hive", OpenPrs: prs}},
		OpenItems: FrontendOpenItems{Issues: 40, PRs: 4, Total: 44},
	}
	got, err := s.HiveMergeBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Merge pipeline: 4 open PRs.",
		"Eligible to merge: hivecommons/hive#21001 feat: eligible thing.",
		"Held back: hivecommons/hive#21002 fix: ci red (CI failing: go-test)",
		"hivecommons/hive#21003 wip draft (waiting on the owner; still a draft; no CI result recorded)",
		"No merge verdict recorded yet: hivecommons/hive#21004 not swept.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if len(got) > hiveMergeMaxChars {
		t.Fatalf("brief is %d bytes", len(got))
	}
}

func TestHiveMergeBriefEmpty(t *testing.T) {
	s := &Server{}
	s.status = &StatusPayload{HiveID: "hive-test", OpenItems: FrontendOpenItems{Issues: 3, PRs: 0, Total: 3}}
	got, err := s.HiveMergeBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "The pipeline is empty") {
		t.Fatalf("an empty pipeline says so: %s", got)
	}
}
