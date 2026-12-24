package cruxhost

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/api/callback"
)

// CreatePR asks the per-repo open-PRs gate before it opens anything, and a
// refusal reads as forbidden to the runtime.
func TestCreatePRRepoPRRefusal(t *testing.T) {
	f := &fakeDeps{}
	deps := allDeps(f)
	deps.RepoPRRefusal = func(repo, agent string) string {
		if repo == "o/docs" {
			return "pull requests are off for o/docs"
		}
		return ""
	}
	caps := New(deps)
	ctx := context.Background()
	_, err := caps.CreatePR(ctx, callback.CreatePRRequest{Repo: "o/docs", Head: "h", Base: "b", Title: "t"})
	if !errors.Is(err, callback.ErrForbidden) || !strings.Contains(err.Error(), "off for o/docs") {
		t.Fatalf("refused repo: err = %v", err)
	}
	pr, err := caps.CreatePR(ctx, callback.CreatePRRequest{Repo: "o/r", Head: "h", Base: "b", Title: "t"})
	if err != nil || pr.Number != 9 {
		t.Fatalf("another repo must be unaffected: pr=%+v err=%v", pr, err)
	}
}

// The gate learns which agent the create is for (hivecommons/hive#26375): the
// request's Agent reaches the refusal resolver, trimmed, and an agentless
// request still asks with the empty name.
func TestCreatePRRepoPRRefusalCarriesAgent(t *testing.T) {
	f := &fakeDeps{}
	deps := allDeps(f)
	var gotRepo, gotAgent string
	deps.RepoPRRefusal = func(repo, agent string) string {
		gotRepo, gotAgent = repo, agent
		return ""
	}
	caps := New(deps)
	ctx := context.Background()
	if _, err := caps.CreatePR(ctx, callback.CreatePRRequest{Repo: "o/r", Head: "h", Base: "b", Agent: " scanner ", Title: "t"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if gotRepo != "o/r" || gotAgent != "scanner" {
		t.Fatalf("gate saw repo=%q agent=%q, want o/r scanner", gotRepo, gotAgent)
	}
	if _, err := caps.CreatePR(ctx, callback.CreatePRRequest{Repo: "o/r", Head: "h", Base: "b", Title: "t"}); err != nil {
		t.Fatalf("agentless create: %v", err)
	}
	if gotAgent != "" {
		t.Fatalf("agentless create reached the gate as %q", gotAgent)
	}
}
