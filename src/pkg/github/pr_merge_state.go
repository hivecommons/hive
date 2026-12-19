package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// PRMergeState is a fresh (uncached) read of what the dashboard's
// rebase-then-merge follow-through needs to decide its next move: the head,
// GitHub's mergeability verdict, whether the hive can push to the head,
// and whether CI on the head is red.
type PRMergeState struct {
	State               string
	Merged              bool
	MergedAt            time.Time
	HeadSHA             string
	HeadRef             string
	BaseRef             string
	Author              string
	MergeableState      string
	FromFork            bool
	MaintainerCanModify bool
	// WorkflowPushPaths names workflow files on either side of a fork rebase.
	// Maintainer edits alone do not make such an App-token push deliverable.
	WorkflowPushPaths []string
	// CIRed is true when a check or status on HeadSHA concluded red.
	CIRed bool
	// RedChecks names them.
	RedChecks []string
	// CITotal is how many gating checks and statuses were read on HeadSHA
	// (SummarizeCommitChecks' Total: merge-metadata contexts and ignorable
	// advisory checks excluded, DCO excluded because the DCO app reports on
	// every commit whether or not a workflow ran). Zero with CIKnown true is
	// a head nothing gating ran on; merge-now refuses it rather than reading
	// that silence as green.
	CITotal int
	// CIPending counts the checks and statuses on HeadSHA still running
	// (SummarizeCommitChecks' Pending plus a DCO context that has not
	// concluded). The dashboard's merge-now refuses while it is above zero.
	CIPending int
	// CIKnown is true when the checks on HeadSHA were read. It is false when
	// the PR is not open, has no head, or the read failed; merge-now fails
	// closed on false.
	CIKnown bool
}

// NeedsRebase reports a head GitHub will not merge as it stands: behind
// its base or conflicting with it. "unknown" (GitHub still computing)
// counts as not-needing so a stale read never turns a plain merge into a
// rebase.
func (s PRMergeState) NeedsRebase() bool {
	switch strings.ToLower(strings.TrimSpace(s.MergeableState)) {
	case "dirty", "behind":
		return true
	}
	return false
}

// Conflicting is the dirty case: a plain update-branch will not do.
func (s PRMergeState) Conflicting() bool {
	return strings.EqualFold(strings.TrimSpace(s.MergeableState), "dirty")
}

// PushReachable reports whether the hive's token can push to the head.
func (s PRMergeState) PushReachable() bool {
	return (!s.FromFork || s.MaintainerCanModify) && len(s.WorkflowPushPaths) == 0
}

// GetPRMergeState reads the PR fresh (no detail cache: the follow-through
// acts on what it sees) and, when the PR is open, folds in its head's
// check summary.
func (c *Client) GetPRMergeState(ctx context.Context, repo string, number int) (PRMergeState, error) {
	if c == nil || c.client == nil {
		return PRMergeState{}, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:rebase_merge_state"), owner, repoName, number)
	if err != nil {
		return PRMergeState{}, fmt.Errorf("reading PR %s#%d: %w", repo, number, err)
	}
	c.storePRDetail(owner+"/"+repoName, number, pr)
	st := PRMergeState{
		State: pr.GetState(), Merged: pr.GetMerged() || !pr.GetMergedAt().IsZero(),
		HeadSHA: pr.GetHead().GetSHA(), HeadRef: pr.GetHead().GetRef(), BaseRef: prBaseRef(pr),
		Author: pr.GetUser().GetLogin(), MergeableState: pr.GetMergeableState(),
		MaintainerCanModify: pr.GetMaintainerCanModify(),
	}
	if !pr.GetMergedAt().IsZero() {
		st.MergedAt = pr.GetMergedAt().Time
	}
	if head, base := pr.GetHead().GetRepo(), pr.GetBase().GetRepo(); head != nil && base != nil && head.GetFullName() != "" && base.GetFullName() != "" {
		st.FromFork = !strings.EqualFold(head.GetFullName(), base.GetFullName())
	}
	if strings.EqualFold(st.State, "open") && st.FromFork && st.MaintainerCanModify && st.NeedsRebase() {
		// Match the adoption lane's conservative workflow push fence: a base
		// installation's grants do not establish workflow push access on a
		// contributor's fork. Check both the PR and the incoming base changes.
		for _, pair := range [][2]string{{st.BaseRef, st.HeadSHA}, {st.HeadSHA, st.BaseRef}} {
			files, err := c.compareFiles(ctx, owner, repoName, pair[0], pair[1])
			if err != nil {
				return PRMergeState{}, err
			}
			for file := range files {
				if strings.HasPrefix(file, ".github/workflows/") {
					st.WorkflowPushPaths = append(st.WorkflowPushPaths, file)
				}
			}
		}
		slices.Sort(st.WorkflowPushPaths)
		st.WorkflowPushPaths = slices.Compact(st.WorkflowPushPaths)
	}
	if strings.EqualFold(st.State, "open") && st.HeadSHA != "" {
		if sum, err := SummarizeCommitChecks(ctx, c.client, owner, repoName, st.HeadSHA); err == nil {
			st.CIKnown = true
			st.CITotal = sum.Total
			st.CIPending = sum.Pending
			st.RedChecks = slices.Clone(sum.Red)
			// The DCO context is reported apart from the CI counts, but it
			// still gates the merge: a red sign-off refuses and a pending one
			// waits, like any other check (hivecommons/hive#25431). It does
			// not add to CITotal: the DCO app reports on every commit, so it
			// is no evidence that a workflow ran.
			switch {
			case sum.DCO < 0:
				st.CIRed = true
				st.RedChecks = append(st.RedChecks, "DCO")
			case sum.DCOPending:
				st.CIPending++
			}
			if len(st.RedChecks) > 0 {
				st.CIRed = true
				slices.Sort(st.RedChecks)
			}
		}
	}
	return st, nil
}

// CommitByHive reports whether the commit at sha is the hive's own work:
// its committer resolves to the App bot (by login or noreply address) or to
// an address in the pane identity domain, or its author resolves by login
// to the App bot on a commit GitHub verified, as on GitHub's update-branch
// under the App (web-flow commits and signs it). When GitHub
// resolves no login for the committer, the email-only match also requires
// the commit's signature to be verified by GitHub, which binds the signing
// key to the committer address only (hivecommons/hive#15182); the author is
// free text GitHub never vouches for, so no email-only author match counts.
// GitHub resolves the author login from that same free-text email, so a
// pusher setting the App's noreply address gets the bot login on an
// unsigned commit; the author login therefore counts only on a verified
// commit. A web-flow committer login is no proof either (it too resolves
// from an email anyone can set), while update-branch commits are always
// verified (hivecommons/hive#15421).
// The fixer's plain-git rebase of a contributor PR is an unsigned,
// email-only pane committer (the push broker sets commit.gpgsign=false and
// the signed reconcile pass only walks App-authored PRs), so it does not
// count unless the fixer host signs its pushes — the follow-through then
// settles foreign-head rather than trusting a spoofable address. A head a
// person pushed after a rebase-then-merge approval is new content the
// approval never covered, so the follow-through fails closed on it
// (hivecommons/hive#15104).
func (c *Client) CommitByHive(ctx context.Context, repo, sha string) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return false, errors.New("commit by hive: empty SHA")
	}
	owner, repoName := c.splitRepo(repo)
	rc, _, err := c.client.Repositories.GetCommit(WithRESTCaller(ctx, "hive:rebase_merge_head_identity"), owner, repoName, sha, nil)
	if err != nil {
		return false, fmt.Errorf("reading %s/%s@%s: %w", owner, repoName, shortSHA(sha), err)
	}
	committerLogin := safeGetLogin(rc.GetCommitter())
	if c.hiveCommitIdentity(committerLogin, rc.GetCommit().GetCommitter().GetEmail()) {
		// An email-only match (no login resolved) counts only on a commit
		// GitHub verified; a login resolved to the App bot counts as is.
		if committerLogin != "" || rc.GetCommit().GetVerification().GetVerified() {
			return true, nil
		}
	}
	// The author counts only by a login resolved to the App bot on a commit
	// GitHub verified: a signature never covers the author address, so a
	// verified commit proves nothing about an email-only author match, and an
	// unverified one proves nothing about a login GitHub derived from a
	// spoofable noreply address.
	if !rc.GetCommit().GetVerification().GetVerified() {
		return false, nil
	}
	authorLogin := safeGetLogin(rc.GetAuthor())
	return authorLogin != "" && c.hiveCommitIdentity(authorLogin, rc.GetCommit().GetAuthor().GetEmail()), nil
}

// PRConflictCandidates names the files a PR changed that its base also
// changed since their merge base: the files a rebase will have to resolve.
// GitHub does not report conflicting paths, so this is the honest
// approximation from two compares (base...head for the PR's side,
// head...base for what moved under it). Errors are returned; an empty list
// means the compares agree nothing overlaps.
func (c *Client) PRConflictCandidates(ctx context.Context, repo, base, head string) ([]string, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	prFiles, err := c.compareFiles(ctx, owner, repoName, base, head)
	if err != nil {
		return nil, err
	}
	baseFiles, err := c.compareFiles(ctx, owner, repoName, head, base)
	if err != nil {
		return nil, err
	}
	var out []string
	for f := range prFiles {
		if baseFiles[f] {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (c *Client) compareFiles(ctx context.Context, owner, repo, base, head string) (map[string]bool, error) {
	out := map[string]bool{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		cmp, resp, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:rebase_merge_conflicts"), owner, repo, base, head, opts)
		if err != nil {
			return nil, fmt.Errorf("comparing %s/%s %s...%s: %w", owner, repo, base, head, err)
		}
		for _, f := range cmp.Files {
			for _, name := range []string{f.GetFilename(), f.GetPreviousFilename()} {
				if name != "" {
					out[name] = true
				}
			}
		}
		if resp == nil || resp.NextPage == 0 || len(cmp.Files) == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

// Conflicting reports whether GitHub's mergeable_state is "dirty": the head
// overlaps its base and a rebase must resolve conflicts. MergeableNo is NOT
// the same thing — "blocked" (a required review or status is missing),
// "behind" (the base moved ahead) and "draft" are all not mergeable without
// being merge conflicts. Advice that tells an owner to rebase must ask this,
// not MergeableNo, or it reports branch-protection review gates as conflicts
// (hivecommons/hive#21122).
func (p PullRequest) Conflicting() bool {
	return strings.EqualFold(strings.TrimSpace(p.MergeableState), "dirty")
}
