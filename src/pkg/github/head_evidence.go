package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// HeadCheck is one check run or commit status on a pull request head.
type HeadCheck struct {
	Name string
	// Done is false while the check is queued or running.
	Done bool
	// Conclusion is how a finished check ended, in GitHub's words. A commit
	// status reads "success" or "failure".
	Conclusion string
	// Queue marks the merge queue's own status (tide, enforce-guardrails,
	// native-queue-policy).
	Queue bool
}

// HeadEvidence is what GitHub says about a pull request's current head, read
// for the check on an adjudicator's recommendation (hivecommons/hive#28793).
type HeadEvidence struct {
	Open    bool
	HeadSHA string
	Author  string
	Title   string
	Labels  []string
	// Agent is the hive agent the description's attribution line names.
	Agent string

	ChecksRead bool
	Checks     []HeadCheck

	CommitsRead    bool
	CommitMessages []string

	PathsRead bool
	Paths     []string
}

// ReadHeadEvidence reads repo#number, then every check on its head, its
// commits and its changed files, all from GitHub and none from a cache. Unlike
// SummarizeCommitChecks it leaves no check out, advisory ones included: a
// person who approves several items at once is told about every red or cut-off
// check. A part that fails to load, or loads only in part, is marked unread.
func (c *Client) ReadHeadEvidence(ctx context.Context, repo string, number int) (HeadEvidence, error) {
	if c == nil || c.client == nil {
		return HeadEvidence{}, ErrNoGitHubClient
	}
	ctx = WithRESTCaller(ctx, "hive:recommendation_check")
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return HeadEvidence{}, fmt.Errorf("reading pull request %s#%d: %w", repo, number, err)
	}
	out := HeadEvidence{
		Open:    strings.EqualFold(pr.GetState(), "open") && !pr.GetMerged(),
		HeadSHA: pr.GetHead().GetSHA(), Author: pr.GetUser().GetLogin(), Title: pr.GetTitle(), Labels: labelNames(pr.Labels),
	}
	if meta, ok := ParseAttributionTrailer(pr.GetBody()); ok {
		out.Agent = meta.Agent
	}
	if !out.Open || out.HeadSHA == "" {
		return out, nil
	}
	if statuses, runs, err := fetchCommitChecks(ctx, c.client, owner, name, out.HeadSHA); err == nil {
		out.ChecksRead, out.Checks = true, headChecks(statuses, runs, number, out.Labels)
	}
	if commits, complete, err := ListPRRepositoryCommits(ctx, c.client, owner, name, number); err == nil && complete {
		out.CommitsRead = len(commits) > 0 && len(commits) >= pr.GetCommits()
		for _, rc := range commits {
			out.CommitMessages = append(out.CommitMessages, rc.GetCommit().GetMessage())
		}
	}
	if files, err := ListPRChangedFiles(ctx, c.client, owner, name, pr); err == nil {
		out.PathsRead = true
		for _, f := range files {
			for _, p := range []string{f.Filename, f.PreviousFilename} {
				if p = strings.TrimSpace(p); p != "" {
					out.Paths = append(out.Paths, p)
				}
			}
		}
	}
	return out, nil
}

// headChecks lists every status and the newest run of every check. While
// needs-human is on, native-queue-policy is red for that label alone
// (IsHeldPolicyCheck), so that red is the queue waiting for the person and
// counts as not done yet.
func headChecks(statuses []*gh.RepoStatus, runs []*gh.CheckRun, number int, labels []string) []HeadCheck {
	var out []HeadCheck
	for _, s := range statuses {
		hc := HeadCheck{Name: strings.TrimSpace(s.GetContext()), Done: s.GetState() != "pending", Conclusion: "failure"}
		if s.GetState() == "success" {
			hc.Conclusion = "success"
		}
		out = append(out, hc)
	}
	for _, r := range latestCheckRunsForPR(runs, number) {
		out = append(out, HeadCheck{Name: strings.TrimSpace(r.GetName()), Done: r.GetStatus() == "completed", Conclusion: strings.ToLower(r.GetConclusion())})
	}
	for i := range out {
		hc := &out[i]
		hc.Queue = isProwMergeGateContext(hc.Name) || strings.EqualFold(hc.Name, NativeQueuePolicyCheck)
		if hc.Done && hc.Conclusion == "failure" && IsHeldPolicyCheck(labels, hc.Name) {
			hc.Done = false
		}
	}
	return out
}
