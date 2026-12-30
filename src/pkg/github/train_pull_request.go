package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Train pull request, forge side (hivecommons/hive#26268).
//
// On a base with no usable native merge queue, the hive's merge train can
// land its ready members as ONE pull request: a branch that merges the
// members' exact heads onto the base tip in train order, opened as a
// single PR, tested once, and merged with a merge commit so GitHub marks
// every member's pull request merged (each member's head commit becomes
// an ancestor of the base). The engine side (automerge) owns the policy,
// the batch and the bisection; this file is only the GitHub API work:
// building the branch with the "Merge a branch" endpoint (a real server
// side merge, so no local mirror of the repository is needed), opening,
// reading, closing and merging the train pull request.
//
// The branch is hive-owned and throwaway: `hive-train-pr/<base>/<front>`
// (a `/` in the base name becomes `+`, so the branch stays one path).
// Nothing but the hive writes it, and it is deleted when the train pull
// request merges, is bisected away or is voided.

// TrainPRBranchPrefix names every branch a train pull request is built
// on. A push to it is an ordinary push in the repository, so the base's
// own workflows report their checks on the branch and on the train pull
// request exactly as for a person's branch.
const TrainPRBranchPrefix = "hive-train-pr/"

// TrainPRBranchName is the branch one train pull request is built on.
// A `/` in the base name is escaped to `+` so the branch stays one path
// under TrainPRBranchPrefix.
func TrainPRBranchName(base string, front int) string {
	return TrainPRBranchPrefix + strings.ReplaceAll(base, "/", "+") + "/" + fmt.Sprintf("%d", front)
}

// IsTrainPRBranch reports whether branch, with or without refs/heads/, is one
// a train pull request is built on. Any commit pushed there voids the train,
// so only the merge engine writes it (hivecommons/hive#28351).
func IsTrainPRBranch(branch string) bool {
	return strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/"), TrainPRBranchPrefix)
}

// TrainPRBranchPushRefusal is what a lane that pushes to a train branch is
// told. crux/proxy refuses the same branch with the same words
// (trainBranchRefusalText in push_person_pr.go); the two must stay in step —
// that module cannot import this one. Each module's test pins the exact
// text, so a change on one side shows as a diff against the other's.
func TrainPRBranchPushRefusal(branch string) string {
	return fmt.Sprintf("branch %q is a merge train's own branch and only the merge engine writes it: a push there closes the train. Push the fix to the branch of the pull request that causes the failure", branch)
}

// TrainBranchMergeRefusal is what a lane that asks for the merge of a pull
// request based on a train branch is told, beside the stacked person's-PR
// refusal (person_pr_head.go): the merge engine lands or splits the train
// itself, and a merge onto its branch closes it. The egress proxy refuses
// the same merge in a pod (laneStackedMergeRefusal); the two must stay in
// step — that module cannot import this one.
func TrainBranchMergeRefusal(number int, base string) string {
	return fmt.Sprintf("#%d is based on %s, a merge train's own branch and only the merge engine writes it: a merge there closes the train. The fix belongs on the branch of the pull request that causes the failure", number, base)
}

// IsTrainBranchPR reports whether pr is a merge train the hive opened: the
// hive authored it and its head is a train branch of the repository itself
// (a fork that borrows the name is not). hiveAuthored is the caller's test
// that pr's author is one of the hive's own identities (isHiveAgentAuthor
// here, IsHiveAuthorLogin in the webhook): a person's pull request on a
// borrowed train branch name is an ordinary one, so it stays in the lanes
// and reaches a person, the same authorship the webhook's Train flag
// requires (hivecommons/hive#28351). The engine splits or lands a train; no
// lane repairs it. The name says what it tests — the branch and the author
// — unlike (c *Client).IsTrainPullRequest (train_members.go), which answers
// from engine memory and reads false after a restart.
func (pr PullRequest) IsTrainBranchPR(hiveAuthored bool) bool {
	return hiveAuthored && !pr.FromFork && IsTrainPRBranch(pr.HeadRef)
}

// ErrTrainBranchConflict reports that a member's head does not merge
// cleanly into the train branch (HTTP 409 from the merge endpoint): the
// member needs a rebase against the combined tree, not a retry.
var ErrTrainBranchConflict = errors.New("train branch merge conflict")

// trainPRRepo splits owner/name; every method here takes `repo` as
// "owner/name" the way the rest of the client does.
func trainPRRepo(repo string) (string, string, error) {
	parts := strings.SplitN(strings.TrimSpace(repo), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("train pull request: repository %q is not owner/name", repo)
	}
	return parts[0], parts[1], nil
}

// CreateTrainBranch points refs/heads/<branch> at sha. It fails when the
// ref already exists, which is how a rebuild after a lost session is
// detected: the caller deletes the branch first.
func (c *Client) CreateTrainBranch(ctx context.Context, repo, branch, sha string) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	_, _, err = c.client.Git.CreateRef(ctx, owner, name, &gh.Reference{Ref: gh.Ptr(ref), Object: &gh.GitObject{SHA: gh.Ptr(sha)}})
	return err
}

// trainBranchAlreadyGone reports whether a ref delete failed only because
// the ref is not there. GitHub answers a DELETE of a missing ref with 422
// "Reference does not exist", not 404; both mean there is nothing left to
// delete. Any other answer (403, 5xx) is a real failure.
func trainBranchAlreadyGone(err error) bool {
	return isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusUnprocessableEntity)
}

// DeleteTrainBranch removes refs/heads/<branch>. A branch that is already
// gone is success: the branch is throwaway and only the hive writes it,
// and every build deletes a possible left-over before it creates the
// branch, so on a first build there is nothing to delete.
func (c *Client) DeleteTrainBranch(ctx context.Context, repo, branch string) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return err
	}
	_, err = c.client.Git.DeleteRef(ctx, owner, name, "heads/"+branch)
	if trainBranchAlreadyGone(err) {
		return nil
	}
	return err
}

// ReadBranchSHA is the current tip of refs/heads/<branch>.
func (c *Client) ReadBranchSHA(ctx context.Context, repo, branch string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return "", err
	}
	ref, _, err := c.client.Git.GetRef(ctx, owner, name, "heads/"+branch)
	if err != nil {
		return "", err
	}
	sha := ref.GetObject().GetSHA()
	if sha == "" {
		return "", fmt.Errorf("train pull request: branch %s reports no tip", branch)
	}
	return sha, nil
}

// MergeIntoTrainBranch merges head (a branch name or a commit SHA, so a
// fork member's head works too) into refs/heads/<branch> with a real
// server-side merge commit. It returns the new tip, or "" when the branch
// already contained head (nothing to merge), and ErrTrainBranchConflict
// when the two do not merge cleanly.
func (c *Client) MergeIntoTrainBranch(ctx context.Context, repo, branch, head, message string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return "", err
	}
	result, _, err := c.client.Repositories.Merge(ctx, owner, name, &gh.RepositoryMergeRequest{
		Base:          gh.Ptr(branch),
		Head:          gh.Ptr(head),
		CommitMessage: gh.Ptr(message),
	})
	if err != nil {
		if isGitHubStatus(err, http.StatusConflict) {
			return "", ErrTrainBranchConflict
		}
		return "", err
	}
	return result.GetSHA(), nil
}

// OpenTrainPullRequest opens one pull request from branch to base and
// returns its number.
func (c *Client) OpenTrainPullRequest(ctx context.Context, repo, branch, base, title, body string) (int, error) {
	if c == nil || c.client == nil {
		return 0, ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return 0, err
	}
	pr, _, err := c.client.PullRequests.Create(ctx, owner, name, &gh.NewPullRequest{
		Title: gh.Ptr(title),
		Head:  gh.Ptr(branch),
		Base:  gh.Ptr(base),
		Body:  gh.Ptr(body),
	})
	if err != nil {
		return 0, err
	}
	if pr.GetNumber() <= 0 {
		return 0, fmt.Errorf("train pull request: GitHub returned no number")
	}
	return pr.GetNumber(), nil
}

// ReadTrainPullRequest reads one train pull request.
func (c *Client) ReadTrainPullRequest(ctx context.Context, repo string, number int) (*gh.PullRequest, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return nil, err
	}
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return nil, err
	}
	return pr, nil
}

// MergeTrainPullRequest merges the train pull request with a MERGE
// commit, pinned to head, so every member's exact head becomes an
// ancestor of the base and GitHub marks the member pull requests merged.
// It returns the merge commit's SHA.
func (c *Client) MergeTrainPullRequest(ctx context.Context, repo string, number int, head string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return "", err
	}
	result, _, err := c.client.PullRequests.Merge(ctx, owner, name, number, "", &gh.PullRequestOptions{
		MergeMethod: "merge",
		SHA:         head,
	})
	if err != nil {
		return "", err
	}
	if !result.GetMerged() {
		return "", fmt.Errorf("train pull request: GitHub did not merge #%d", number)
	}
	return result.GetSHA(), nil
}

// CloseTrainPullRequest closes the train pull request without merging
// (a bisection or a voided proof).
func (c *Client) CloseTrainPullRequest(ctx context.Context, repo string, number int) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return err
	}
	_, _, err = c.client.PullRequests.Edit(ctx, owner, name, number, &gh.PullRequest{State: gh.Ptr("closed")})
	return err
}

// ListOpenTrainPullRequests lists the open pull requests on base whose
// head branch is one of the hive's train branches, so a restarted hive
// can adopt the train pull requests it left open.
func (c *Client) ListOpenTrainPullRequests(ctx context.Context, repo, base string) ([]*gh.PullRequest, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return nil, err
	}
	prs, _, err := c.client.PullRequests.List(ctx, owner, name, &gh.PullRequestListOptions{
		State: "open",
		Base:  base,
		ListOptions: gh.ListOptions{
			PerPage: 100,
		},
	})
	if err != nil {
		return nil, err
	}
	var out []*gh.PullRequest
	for _, pr := range prs {
		if pr != nil && strings.HasPrefix(pr.GetHead().GetRef(), TrainPRBranchPrefix) {
			out = append(out, pr)
		}
	}
	return out, nil
}

// ReadAllowMergeCommit reports whether the repository allows merge
// commits. The train pull request must land with one (GitHub then marks
// every member merged), so a repository that allows only squash or
// rebase merges cannot use it.
func (c *Client) ReadAllowMergeCommit(ctx context.Context, repo string) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, name, err := trainPRRepo(repo)
	if err != nil {
		return false, err
	}
	r, _, err := c.client.Repositories.Get(ctx, owner, name)
	if err != nil {
		return false, err
	}
	return r.GetAllowMergeCommit(), nil
}
