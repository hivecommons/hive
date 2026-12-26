package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/pushbroker"
)

// workflowTierScoper records the token tier each push token is minted at.
type workflowTierScoper struct{ tiers []agentmode.TokenTier }

func (s *workflowTierScoper) ScopedTokenForRepos(_ context.Context, tier agentmode.TokenTier, _ []string) (string, error) {
	s.tiers = append(s.tiers, tier)
	return testPushToken, nil
}

// Only the trusted tier asks GitHub for `workflows: write`, so a branch that
// changes .github/workflows/ can be pushed only with a trusted-tier token.
func TestUserSessionPushSessionBranchWorkflowsTier(t *testing.T) {
	for _, tc := range []struct {
		workflows bool
		want      agentmode.TokenTier
	}{
		{true, agentmode.TokenTierTrusted},
		{false, agentmode.TokenTierContributor},
	} {
		f := newPushFixture(t)
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		if _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, tc.workflows); err != nil {
			t.Fatalf("workflows=%v: %v", tc.workflows, err)
		}
		if len(scoper.tiers) != 1 {
			t.Fatalf("workflows=%v minted %d tokens, want 1", tc.workflows, len(scoper.tiers))
		}
		if scoper.tiers[0] != tc.want {
			t.Errorf("workflows=%v minted tier %q, want %q", tc.workflows, scoper.tiers[0], tc.want)
		}
		f.assertNoTokenAnywhere(t)
	}
}

// GitHub's refusal alone does not tell the person what to do next.
func TestUserSessionPushSessionBranchExplainsWorkflowRefusal(t *testing.T) {
	const refusal = "! [remote rejected] (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)"
	f := newPushFixture(t)
	git := f.r.git
	f.r.git = func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		if pushSubcommand(args) == "push" {
			return []byte(refusal), errors.New("exit 1")
		}
		return git(ctx, dir, env, args...)
	}
	_, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, false)
	if err == nil {
		t.Fatal("a refused push reported success")
	}
	if !strings.Contains(err.Error(), "push the branch yourself") {
		t.Errorf("the workflow refusal does not say what to do next: %v", err)
	}
	if !strings.Contains(err.Error(), ".github/workflows/ci.yml") {
		t.Errorf("the error lost GitHub's own message: %v", err)
	}
	f.assertNoTokenAnywhere(t)
}
