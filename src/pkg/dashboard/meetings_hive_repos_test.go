package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestHiveReposBrief pins the repo-overview answer for the meeting
// attendee: the managed repos with their open items, from the same status
// snapshot the Overview counts.
func TestHiveReposBrief(t *testing.T) {
	s := &Server{}
	if _, err := s.HiveReposBrief(context.Background()); !errors.Is(err, errHiveStatusUnavailable) {
		t.Fatalf("no snapshot: err = %v", err)
	}
	st := chatEvalStatus(time.Now())
	st.Repos = append(st.Repos,
		FrontendRepo{Name: "console", Full: "hivecommons/console"},
		FrontendRepo{Name: "docs", Full: "hivecommons/docs"},
	)
	st.OpenItems.Repos = []FrontendRepoOpenItems{
		{Repo: "hivecommons/hive", Issues: 40, PRs: 12},
		{Repo: "hivecommons/console", Issues: 3, PRs: 5, Stale: true},
		{Repo: "hivecommons/docs", Issues: 0, PRs: 2, IssuesSyncing: true},
	}
	st.ReferenceRepos = []FrontendReferenceRepo{{Full: "kubernetes/kubernetes"}}
	s.status = st
	got, err := s.HiveReposBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"This hive manages 3 repositories (and studies 1 reference repository it does not work).",
		"Largest open backlogs first: hivecommons/hive (40 open issues, 12 open PRs);",
		"hivecommons/console (3 open issues, 5 open PRs, last-good figures);",
		"hivecommons/docs (issues still syncing, 2 open PRs).",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if len(got) > hiveReposMaxChars {
		t.Fatalf("brief is %d bytes", len(got))
	}
}

func TestHiveReposBriefEmpty(t *testing.T) {
	s := &Server{}
	s.status = &StatusPayload{HiveID: "hive-test"}
	got, err := s.HiveReposBrief(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "manages 0 repositories") || !strings.Contains(got, "No repository is configured") {
		t.Fatalf("an empty hive says so: %s", got)
	}
}
