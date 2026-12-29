package github

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
)

const testActionsBot = "github-actions[bot]"

// heldBotPR is the live case (hivecommons/hive#27841): the repository's own
// Actions bot opened it from a branch in the same repository.
func heldBotPR(t *testing.T, headRepo string) (*Client, *workflowApprovalFixture, func() []PullRequest, *[]WorkflowApprovalDecision, WorkflowApprovalTrust) {
	t.Helper()
	c, f, _ := newWorkflowApprovalFixture(t)
	f.fresh.User.Login = gh.Ptr(testActionsBot)
	f.fresh.Head.Repo.FullName = gh.Ptr(headRepo)
	f.files = []string{"news/index.html"}
	prs := func() []PullRequest {
		run := gatedRun(11, "head1", testActionsBot)
		run.HeadRepository.FullName = gh.Ptr(headRepo)
		return []PullRequest{gatedPR(testActionsBot, run)}
	}
	audit := &[]WorkflowApprovalDecision{}
	trust := WorkflowApprovalTrust{TrustedBots: map[string]bool{testActionsBot: true}, Audit: func(d WorkflowApprovalDecision) { *audit = append(*audit, d) }}
	return c, f, prs, audit, trust
}

func TestSweepApprovesATrustedBotsOwnBranchOncePerHead(t *testing.T) {
	c, f, prs, audit, trust := heldBotPR(t, "org/repo")
	for range 3 {
		c.SweepWorkflowApprovals(context.Background(), prs(), config.GovernorCIConfig{}, trust)
	}
	if posts, _ := f.counts(); posts != 1 {
		t.Fatalf("%d approvals over three passes, want one per head", posts)
	}
	if len(*audit) != 1 || (*audit)[0].Outcome != WorkflowApprovalApproved || !reflect.DeepEqual((*audit)[0].RunIDs, []int64{11}) {
		t.Fatalf("audit = %+v", *audit)
	}
}

// What the hive never allows by itself, and what the person asked is told.
func TestSweepLeavesHeldRunsToAPerson(t *testing.T) {
	for _, tc := range []struct {
		name, headRepo string
		trusted        bool
		off            bool
		files          []string
		filesStatus    int
		passes         int
		why            string
		workflow       []string
		sensitive      []string
	}{
		{name: "untrusted author", headRepo: "org/repo", files: []string{"a.go"}, why: WorkflowApprovalWhyAuthor},
		{name: "trusted bot from a fork", headRepo: "fork/repo", trusted: true, files: []string{"a.go"}, why: WorkflowApprovalWhyAuthor},
		{name: "workflow file", headRepo: "org/repo", trusted: true, files: []string{"a.go", ".github/workflows/ci.yml"}, why: WorkflowApprovalWhyWorkflowFiles, workflow: []string{".github/workflows/ci.yml"}, sensitive: []string{".github/workflows/ci.yml"}},
		{name: "local action", headRepo: "org/repo", trusted: true, files: []string{"tools/x/action.yml"}, why: WorkflowApprovalWhyWorkflowFiles, workflow: []string{"tools/x/action.yml"}, sensitive: []string{"tools/x/action.yml"}},
		{name: "sensitive path", headRepo: "org/repo", trusted: true, files: []string{"Makefile"}, why: WorkflowApprovalWhySensitive, sensitive: []string{"Makefile"}},
		{name: "files never readable", headRepo: "org/repo", trusted: true, filesStatus: http.StatusBadGateway, passes: workflowApprovalDiffReads, why: WorkflowApprovalWhyUnread},
		{name: "setting off", headRepo: "org/repo", trusted: true, off: true, files: []string{"a.go"}, why: WorkflowApprovalWhyOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f, prs, audit, trust := heldBotPR(t, tc.headRepo)
			f.files, f.filesStatus = tc.files, tc.filesStatus
			if !tc.trusted {
				trust.TrustedBots = nil
			}
			policy := config.GovernorCIConfig{AutoApproveWorkflows: gh.Ptr(!tc.off)}
			var last []PullRequest
			for range max(tc.passes, 1) + 2 {
				last = prs()
				c.SweepWorkflowApprovals(context.Background(), last, policy, trust)
			}
			if posts, _ := f.counts(); posts != 0 {
				t.Fatalf("%d approvals, want none", posts)
			}
			wa := last[0].CIActivity.WorkflowApproval
			if !wa.Denied || wa.Why != tc.why || len(last[0].HeldWorkflowRunIDs()) != 1 {
				t.Fatalf("approval = %+v, want it left to a person because %s", wa, tc.why)
			}
			if tc.filesStatus == 0 {
				if wa.Diff == nil || wa.Diff.Total != len(tc.files) || !reflect.DeepEqual(wa.Diff.WorkflowFiles, tc.workflow) || !reflect.DeepEqual(wa.Diff.SensitiveFiles, tc.sensitive) {
					t.Fatalf("diff = %+v", wa.Diff)
				}
				if f.fileReads != 1 {
					t.Fatalf("files read %d times for one head", f.fileReads)
				}
			}
			if len(*audit) != 1 || (*audit)[0].Outcome != WorkflowApprovalLeftToPerson || (*audit)[0].Why != tc.why {
				t.Fatalf("audit = %+v, want one entry", *audit)
			}
		})
	}
}

func TestSweepRefusedByGitHubAsksOnce(t *testing.T) {
	c, f, prs, audit, trust := heldBotPR(t, "org/repo")
	f.approvalStatus = http.StatusForbidden
	var last []PullRequest
	for range 3 {
		last = prs()
		last[0].CIActivity.WorkflowApproval = c.workflowApprovalWithLedger("org/repo", 7, "head1", last[0].CIActivity.WorkflowApproval)
		c.SweepWorkflowApprovals(context.Background(), last, config.GovernorCIConfig{}, trust)
	}
	if posts, _ := f.counts(); posts != 1 {
		t.Fatalf("%d approvals tried, want one", posts)
	}
	if wa := last[0].CIActivity.WorkflowApproval; !wa.PermissionDenied || wa.Why != WorkflowApprovalWhyRefused || wa.Diff == nil || len(last[0].HeldWorkflowRunIDs()) == 0 {
		t.Fatalf("approval = %+v, want the refusal kept for the person", wa)
	}
	if len(*audit) != 1 || (*audit)[0].Outcome != WorkflowApprovalRefused {
		t.Fatalf("audit = %+v, want the refusal once", *audit)
	}
}

func TestAllowHeldWorkflowRuns(t *testing.T) {
	setup := func(t *testing.T) (*Client, *workflowApprovalFixture) {
		c, f, _, _, _ := heldBotPR(t, "org/repo")
		done := gatedRun(13, "head1", "x")
		done.Conclusion = gh.Ptr("success")
		f.runs = []*gh.WorkflowRun{gatedRun(11, "head1", "x"), gatedRun(12, "head1", "x"), done}
		return c, f
	}
	t.Run("approves what is held on the head shown", func(t *testing.T) {
		c, f := setup(t)
		runs, err := c.AllowHeldWorkflowRuns(context.Background(), "org/repo", 7, "head1")
		if posts, _ := f.counts(); err != nil || posts != 2 || !reflect.DeepEqual(runs, []int64{11, 12}) {
			t.Fatalf("runs %v, %d posts, %v", runs, posts, err)
		}
		if !c.HeldRunsAllowed("org/repo", 7, "head1") || c.HeldRunsAllowed("org/repo", 7, "head2") {
			t.Fatal("the answer is remembered for its head only")
		}
	})
	for _, tc := range []struct {
		name, head string
		change     func(*workflowApprovalFixture)
		want       error
	}{
		{"another head", "head0", nil, ErrHeldRunsHeadMoved},
		{"no head named", "", nil, ErrHeldRunsHeadMoved},
		{"nothing held", "head1", func(f *workflowApprovalFixture) { f.runs = f.runs[2:] }, ErrNoHeldRuns},
		{"closed", "head1", func(f *workflowApprovalFixture) { f.fresh.State = gh.Ptr("closed") }, ErrPullRequestClosed},
		{"refused", "head1", func(f *workflowApprovalFixture) { f.approvalStatus = http.StatusForbidden }, ErrHeldRunsRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f := setup(t)
			if tc.change != nil {
				tc.change(f)
			}
			if _, err := c.AllowHeldWorkflowRuns(context.Background(), "org/repo", 7, tc.head); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if c.HeldRunsAllowed("org/repo", 7, "head1") {
				t.Fatal("a refusal was remembered as allowed")
			}
		})
	}
}
