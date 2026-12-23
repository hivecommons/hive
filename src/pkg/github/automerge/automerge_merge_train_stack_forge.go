package automerge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/mergestack"
)

const (
	// mergeTrainStackCaller names the stack's REST calls in the API budget.
	mergeTrainStackCaller = "hive:merge_train_stack"
	// mergeTrainStackScratch is the namespace a ref is put together in. It is
	// not under mergestack.DefaultRefPrefix, so the workflows a repository
	// runs on hive-train/** start once per ref, on the finished commit.
	mergeTrainStackScratch = "hive-train-scratch"
	// mergeTrainStackSkipCI keeps workflows that run on every branch from
	// starting on the scratch branch.
	mergeTrainStackSkipCI = "[skip ci]"
	stackPageSize         = 100
	stackMaxPages         = 10
)

// mergeTrainStackForge is mergestack.Forge over the GitHub REST API. It
// writes branches under the two namespaces above and nothing else: never a
// pull request's branch, never a base.
type mergeTrainStackForge struct {
	c           *Engine
	owner, repo string
}

func (f mergeTrainStackForge) ctx(ctx context.Context) context.Context {
	return hgithub.WithRESTCaller(ctx, mergeTrainStackCaller)
}

func (f mergeTrainStackForge) BaseTip(ctx context.Context, base string) (string, string, error) {
	b, _, err := f.c.gh.Repositories.GetBranch(f.ctx(ctx), f.owner, f.repo, base, 1)
	if err != nil {
		return "", "", err
	}
	return b.GetCommit().GetSHA(), b.GetCommit().GetCommit().GetTree().GetSHA(), nil
}

// write runs one branch write through the mutation boundary, so whatever
// stops the hive's other pushes stops these.
func (f mergeTrainStackForge) write(ctx context.Context, branch, step, at string, do func(context.Context) error) error {
	_, err := effects.Execute(f.ctx(ctx), f.c.mutation, effects.Claim{
		Repo: f.owner + "/" + f.repo, Kind: effects.KindBranchPush, Target: branch, Actor: "automerge",
		Inputs: map[string]string{"reason": "merge-train-stack", "step": step, "at": at},
	}, func(ctx context.Context) (effects.Result, error) {
		if err := do(ctx); err != nil {
			return effects.Result{}, effects.NotApplied(err)
		}
		return effects.Result{Provenance: branch + "@" + at}, nil
	})
	return err
}

func (f mergeTrainStackForge) createBranch(ctx context.Context, branch, sha string) error {
	return f.write(ctx, branch, "create", sha, func(ctx context.Context) error {
		_, _, err := f.c.gh.Git.CreateRef(ctx, f.owner, f.repo, &gh.Reference{Ref: gh.Ptr("refs/heads/" + branch), Object: &gh.GitObject{SHA: gh.Ptr(sha)}})
		return err
	})
}

// commit writes a commit object. It moves no branch.
func (f mergeTrainStackForge) commit(ctx context.Context, tree, message string, parents ...string) (string, error) {
	list := make([]*gh.Commit, len(parents))
	for i, p := range parents {
		list[i] = &gh.Commit{SHA: gh.Ptr(p)}
	}
	made, _, err := f.c.gh.Git.CreateCommit(f.ctx(ctx), f.owner, f.repo, &gh.Commit{Message: gh.Ptr(message), Tree: &gh.Tree{SHA: gh.Ptr(tree)}, Parents: list}, nil)
	if err != nil {
		return "", err
	}
	return made.GetSHA(), nil
}

// Build merges m's head onto parent on a scratch branch, which gives the
// tree GitHub's own merge of the two gives, and then creates ref at a commit
// with that tree: a single-parent commit for a squash, so the next member
// sees the history it will see after this one landed, or a merge commit.
//
// Calls: start commit, scratch branch, merge, final commit, ref, delete
// scratch: 6.
func (f mergeTrainStackForge) Build(ctx context.Context, ref, parent, parentTree string, m mergestack.Member) (mergestack.Built, error) {
	title := fmt.Sprintf("merge train: #%d at %s on %s", m.Number, shortSHA(m.Head), shortSHA(parent))
	start, err := f.commit(ctx, parentTree, title+" (start) "+mergeTrainStackSkipCI, parent)
	if err != nil {
		return mergestack.Built{}, err
	}
	scratch := stackScratch(ref)
	if err := f.createBranch(ctx, scratch, start); err != nil {
		return mergestack.Built{}, err
	}
	defer func() { _ = f.deleteBranch(context.WithoutCancel(ctx), scratch) }()
	var merged *gh.RepositoryCommit
	status := 0
	err = f.write(ctx, scratch, "merge", m.Head, func(ctx context.Context) error {
		var resp *gh.Response
		var apiErr error
		merged, resp, apiErr = f.c.gh.Repositories.Merge(ctx, f.owner, f.repo, &gh.RepositoryMergeRequest{
			Base: gh.Ptr(scratch), Head: gh.Ptr(m.Head), CommitMessage: gh.Ptr(title + " " + mergeTrainStackSkipCI)})
		if resp != nil {
			status = resp.StatusCode
		}
		return apiErr
	})
	switch {
	case status == http.StatusConflict:
		return mergestack.Built{Refused: "does not merge cleanly on top of the members ahead", Conflict: true}, nil
	case err != nil && hgithub.IsWorkflowPermissionRefusal(err):
		return mergestack.Built{Refused: "changes workflow files, which the hive's App may not push"}, nil
	case err != nil:
		return mergestack.Built{}, err
	case status == http.StatusNoContent:
		return mergestack.Built{Refused: "the members ahead already contain it", Conflict: true}, nil
	}
	tree := merged.GetCommit().GetTree().GetSHA()
	if tree == "" {
		return mergestack.Built{}, errors.New("merge train stack: GitHub returned a merge without a tree")
	}
	parents := []string{parent}
	if m.Method == mergestack.MethodMerge {
		parents = append(parents, m.Head)
	}
	final, err := f.commit(ctx, tree, title, parents...)
	if err != nil {
		return mergestack.Built{}, err
	}
	if err := f.createBranch(ctx, ref, final); err != nil {
		if hgithub.IsWorkflowPermissionRefusal(err) {
			return mergestack.Built{Refused: "changes workflow files, which the hive's App may not push"}, nil
		}
		return mergestack.Built{}, err
	}
	return mergestack.Built{Commit: final, Tree: tree}, nil
}

func (f mergeTrainStackForge) deleteBranch(ctx context.Context, branch string) error {
	if !strings.HasPrefix(branch, mergestack.DefaultRefPrefix+"/") && !strings.HasPrefix(branch, mergeTrainStackScratch+"/") {
		return fmt.Errorf("merge train stack: refusing to delete branch %q outside its own namespaces", branch)
	}
	return f.write(ctx, branch, "delete", "", func(ctx context.Context) error {
		_, err := f.c.gh.Git.DeleteRef(ctx, f.owner, f.repo, "heads/"+branch)
		if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusUnprocessableEntity) {
			return nil // GitHub answers 422 for a ref that does not exist
		}
		return err
	})
}

// stackScratch is the branch ref is put together on.
func stackScratch(ref string) string {
	return mergeTrainStackScratch + strings.TrimPrefix(ref, mergestack.DefaultRefPrefix)
}

func (f mergeTrainStackForge) Abandon(ctx context.Context, ref string) error {
	return errors.Join(f.deleteBranch(ctx, stackScratch(ref)), f.deleteBranch(ctx, ref))
}

func (f mergeTrainStackForge) DeleteRef(ctx context.Context, ref string) error {
	return f.deleteBranch(ctx, ref)
}

// CancelRuns stops the workflow runs still going on commit.
func (f mergeTrainStackForge) CancelRuns(ctx context.Context, commit string) error {
	runs, _, err := f.c.gh.Actions.ListRepositoryWorkflowRuns(f.ctx(ctx), f.owner, f.repo,
		&gh.ListWorkflowRunsOptions{HeadSHA: commit, ListOptions: gh.ListOptions{PerPage: stackPageSize}})
	if err != nil {
		return err
	}
	var errs []error
	for _, run := range runs.WorkflowRuns {
		if run.GetStatus() == "completed" {
			continue
		}
		_, err := f.c.gh.Actions.CancelWorkflowRunByID(f.ctx(ctx), f.owner, f.repo, run.GetID())
		var accepted *gh.AcceptedError
		if err != nil && !errors.As(err, &accepted) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Checks reads the required checks on commit. Only success is a pass: a
// check that was skipped, cancelled or neutral did not test the ref and
// counts as not reported. Every run of a name must have passed. Commit
// statuses are read only for names no check run carries.
func (f mergeTrainStackForge) Checks(ctx context.Context, commit string, required []string) (mergestack.CheckResult, error) {
	const (
		passed = iota + 1
		pending
		notRun
		failed
	)
	state := map[string]int{}
	note := func(name string, s int) { state[name] = max(state[name], s) }
	opts := &gh.ListCheckRunsOptions{Filter: gh.Ptr("latest"), ListOptions: gh.ListOptions{PerPage: stackPageSize}}
	for page := 0; ; page++ {
		list, resp, err := f.c.gh.Checks.ListCheckRunsForRef(f.ctx(ctx), f.owner, f.repo, commit, opts)
		if err != nil {
			return mergestack.CheckResult{}, err
		}
		for _, run := range list.CheckRuns {
			switch {
			case !strings.EqualFold(run.GetStatus(), "completed"):
				note(run.GetName(), pending)
			case strings.EqualFold(run.GetConclusion(), "success"):
				note(run.GetName(), passed)
			case strings.EqualFold(run.GetConclusion(), "failure"), strings.EqualFold(run.GetConclusion(), "timed_out"):
				note(run.GetName(), failed)
			default:
				note(run.GetName(), notRun)
			}
		}
		if resp.NextPage == 0 {
			break
		}
		if page+1 >= stackMaxPages {
			return mergestack.CheckResult{}, fmt.Errorf("merge train stack: more than %d check runs on %s", stackMaxPages*stackPageSize, shortSHA(commit))
		}
		opts.Page = resp.NextPage
	}
	for _, name := range required {
		if state[name] != 0 {
			continue
		}
		combined, _, err := f.c.gh.Repositories.GetCombinedStatus(f.ctx(ctx), f.owner, f.repo, commit, &gh.ListOptions{PerPage: stackPageSize})
		if err != nil {
			return mergestack.CheckResult{}, err
		}
		for _, s := range combined.Statuses {
			switch strings.ToLower(s.GetState()) {
			case "success":
				note(s.GetContext(), passed)
			case "pending":
				note(s.GetContext(), pending)
			default:
				note(s.GetContext(), failed)
			}
		}
		break
	}
	// A failure decides the ref at once; a missing check outranks a pending
	// one, because it is the one somebody may have to act on.
	res := mergestack.CheckResult{State: mergestack.ChecksGreen}
	for _, name := range required {
		switch state[name] {
		case passed:
		case failed:
			return mergestack.CheckResult{State: mergestack.ChecksFailed, Check: name}, nil
		case pending:
			if res.State == mergestack.ChecksGreen {
				res = mergestack.CheckResult{State: mergestack.ChecksPending, Check: name}
			}
		default:
			if res.State != mergestack.ChecksMissing {
				res = mergestack.CheckResult{State: mergestack.ChecksMissing, Check: name}
			}
		}
	}
	return res, nil
}

// PredictedMergeTree is the tree of GitHub's own test merge of the pull
// request, when that test merge is of exactly head onto exactly baseTip.
func (f mergeTrainStackForge) PredictedMergeTree(ctx context.Context, number int, baseTip, head string) (string, bool, error) {
	pr, _, err := f.c.gh.PullRequests.Get(f.ctx(ctx), f.owner, f.repo, number)
	if err != nil {
		return "", false, err
	}
	if pr.GetHead().GetSHA() != head || pr.Mergeable == nil || !pr.GetMergeable() || pr.GetMergeCommitSHA() == "" {
		return "", false, nil // GitHub is still computing it, or it conflicts
	}
	commit, _, err := f.c.gh.Git.GetCommit(f.ctx(ctx), f.owner, f.repo, pr.GetMergeCommitSHA())
	if err != nil {
		return "", false, err
	}
	const testMergeParents = 2
	if len(commit.Parents) != testMergeParents || commit.Parents[0].GetSHA() != baseTip || commit.Parents[1].GetSHA() != head {
		return "", false, nil
	}
	return commit.GetTree().GetSHA(), true, nil
}
