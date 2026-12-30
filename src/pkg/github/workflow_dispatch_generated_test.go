package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/ingest"
)

// generatedWorkflowClient binds acme/widgets to the workflow the
// marketplace generates from the repository's CI, with live, an optional
// edit applied to the model before it compiles.
func generatedWorkflowClient(t *testing.T, edit func(*workflowmodel.Model)) *Client {
	t.Helper()
	files := map[string][]byte{".github/workflows/ci.yml": []byte("name: CI\non: [pull_request]\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make test\n")}
	m := ingest.Lifecycle(workflowmodel.Scope{Forge: "github.com", Repository: "acme/widgets"}, files)
	if edit != nil {
		edit(m)
	}
	p, diags, err := workflowmodel.Compile(m)
	if err != nil {
		t.Fatalf("compile: %v\n%v", err, diags)
	}
	c := &Client{org: "acme"}
	c.SetStageWorkflowFor(func(owner, repo string) *workflowmodel.Profile {
		if owner == "acme" && repo == "widgets" {
			return p
		}
		return nil
	})
	return c
}

// A repository bound to a workflow generated from its CI has its issues
// worked the way hive-default works them (hivecommons/hive#28697): from a
// filed issue, through a claim and a pull request in progress, to the
// pull request under review, no item is handed to a model profile, so the
// hive's own lanes keep it (WithholdWorkflowOwned withholds nothing).
// The same walk with explicit dispatch blocks does hand items out, which
// proves the walk reaches the states hive-default's grants name.
func TestGeneratedWorkflowWorksIssueToPullRequestLikeHiveDefault(t *testing.T) {
	filed := Issue{Repo: "acme/widgets", Number: 1, Title: "Widget crashes", AuthorTrusted: true, AuthorIsHuman: true, Author: "alice"}
	claimed := filed
	claimed.Number, claimed.ClaimedBy, claimed.ClaimKind = 2, "worker", "agent"
	started := claimed
	started.Number, started.ClaimPRStarted = 3, true
	pr := PullRequest{Repo: "acme/widgets", Number: 4, Title: "Fix widget crash"}

	c := generatedWorkflowClient(t, nil)
	if p := c.WorkflowModelFor("acme/widgets"); p == nil || p.Dispatches() {
		t.Fatalf("generated workflow bound %v, dispatches %+v", p != nil, p)
	}
	for _, issue := range []Issue{filed, claimed, started} {
		if d, ok := c.WorkflowDispatchForIssue(issue); ok {
			t.Fatalf("issue #%d handed to %q in %q; hive-default works it", issue.Number, d.Target.Profile, d.State)
		}
	}
	if d, ok := c.WorkflowDispatchForPR(pr); ok {
		t.Fatalf("pull request handed to %q in %q; hive-default works it", d.Target.Profile, d.State)
	}
	if c.WorkflowStopped("acme/widgets") {
		t.Fatal("generated workflow stopped")
	}

	// Positive control: the same grants with explicit dispatch blocks.
	live := generatedWorkflowClient(t, func(m *workflowmodel.Model) {
		for i := range m.Spec.Agents {
			a := &m.Spec.Agents[i]
			a.Dispatch = &workflowmodel.AgentDispatch{States: append([]string(nil), a.States...)}
		}
	})
	d, ok := live.WorkflowDispatchForIssue(filed)
	if !ok || d.Target.Profile != "scanner" || !d.Target.Explicit {
		t.Fatalf("explicit scanner dispatch on the filed issue = %+v %v", d, ok)
	}
}
