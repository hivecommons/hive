package github

// The waiting-on-PR label (hivecommons/hive#23076).
//
// `blocked` alone does not say whether a person must act: the blocked sweep
// lifts a block whose `hive:blocked-on pr=owner/repo#N` marker names a PR
// once that PR merges or closes, while every other block waits on someone.
// #23073 stopped the maintainer menu on the self-clearing kind; this label
// says the same on GitHub's own issue list. The blocked sweep adds
// `hive/waiting-on-pr` while `blocked` is the issue's only parking label and
// its marker names one PR that is still open, and takes it off when the
// block lifts, the marker stops naming an open PR or a person-facing park
// label (needs-human, needs-decision, needs-direction) joins it. The unpark
// sweep drops a label left behind once `blocked` is gone. Every write goes
// through the write-back gate as a stage-label write.

import (
	"context"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	// WaitingOnPRLabel marks a blocked issue the hive clears by itself.
	WaitingOnPRLabel = "hive/waiting-on-pr"
	// WaitingOnPRLabelColor is the label's colour when the hive creates it.
	WaitingOnPRLabelColor = "c2e0c6"
	// WaitingOnPRLabelDescription is the label's description.
	WaitingOnPRLabelDescription = "Waits on an open PR; the hive clears this itself. No action needed."

	// BlockedLabelColor is `blocked`'s colour when the hive creates it.
	BlockedLabelColor = "d93f0b"
	// BlockedLabelDescription points at WaitingOnPRLabel, which is what
	// tells a self-clearing block from one a person must look at. GitHub
	// caps a label description at 100 characters.
	BlockedLabelDescription = "Waiting on another issue or PR. With hive/waiting-on-pr it clears itself; without it, see the issue."
)

// waitVerdict is what one blocked-sweep pass learned about an issue's wait.
type waitVerdict int

const (
	// waitUnknown: the pass could not tell (comments unread, a lookup
	// failed); the label is left as it is.
	waitUnknown waitVerdict = iota
	// waitNo: the issue does not wait on an open PR alone.
	waitNo
	// waitYes: the newest marker names one PR and it is open.
	waitYes
)

// syncWaitingOnPRLabels brings each target's WaitingOnPRLabel in line with
// the pass's verdict. Failures are logged and retried next pass; they do not
// count against the sweep's result.
func (c *Client) syncWaitingOnPRLabels(ctx context.Context, targets []blockedIssueTarget, verdicts []waitVerdict, logger *slog.Logger) {
	if c == nil || c.client == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	ensureFailed := map[string]bool{}
	for i, t := range targets {
		if ctx.Err() != nil {
			return
		}
		if i >= len(verdicts) || verdicts[i] == waitUnknown {
			continue
		}
		has := issueHasLabel(t.labels, WaitingOnPRLabel)
		want := verdicts[i] == waitYes && c.onlyBlockedParked(t.labels)
		switch {
		case want && !has:
			c.addWaitingOnPRLabel(ctx, t.repo, t.number, ensureFailed, logger)
		case !want && has:
			c.dropWaitingOnPRLabel(ctx, t.repo, t.number, logger)
		}
	}
}

// waitingOnPRLabelAllowed asks the write-back gate whether the label may be
// written on repo#number.
func (c *Client) waitingOnPRLabelAllowed(ctx context.Context, repo string, number int, preview string, logger *slog.Logger) bool {
	owner, name := c.splitRepo(repo)
	item, err := c.WritebackItemForNumber(ctx, repo, number)
	if err != nil {
		logger.Warn("waiting-on-pr label: reading the issue failed; retrying next sweep", "repo", repo, "issue", number, "error", err)
		return false
	}
	if d := c.WritebackAllowed(owner+"/"+name, item, writeback.KindStageLabel, preview); !d.Allowed {
		logger.Debug("waiting-on-pr label: write-back gate refused", "repo", repo, "issue", number, "write", preview)
		return false
	}
	return true
}

// addWaitingOnPRLabel creates the label on the repo once per process, then
// adds it to the issue. ensureFailed holds the repos whose label could not
// be created this pass, so they are not retried for every issue.
func (c *Client) addWaitingOnPRLabel(ctx context.Context, repo string, number int, ensureFailed map[string]bool, logger *slog.Logger) {
	owner, name := c.splitRepo(repo)
	key := strings.ToLower(owner + "/" + name)
	if ensureFailed[key] {
		return
	}
	if !c.waitingOnPRLabelAllowed(ctx, repo, number, "add "+WaitingOnPRLabel, logger) {
		return
	}
	if !c.waitingOnPRLabel.has(key) {
		if err := c.EnsureIssueLabel(ctx, repo, WaitingOnPRLabel, WaitingOnPRLabelColor, WaitingOnPRLabelDescription); err != nil {
			ensureFailed[key] = true
			logger.Warn("waiting-on-pr label: creating the label failed; retrying next sweep", "repo", repo, "error", err)
			return
		}
		c.waitingOnPRLabel.mark(key)
	}
	if err := c.AddLabelsFresh(ctx, repo, number, WaitingOnPRLabel); err != nil { // writeback:gated
		logger.Warn("waiting-on-pr label: adding failed; retrying next sweep", "repo", repo, "issue", number, "error", err)
		return
	}
	logger.Info("blocked sweep: waiting-on-pr label added", "repo", repo, "issue", number)
}

// dropWaitingOnPRLabel takes the label off an issue that no longer waits on
// an open PR alone.
func (c *Client) dropWaitingOnPRLabel(ctx context.Context, repo string, number int, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if !c.waitingOnPRLabelAllowed(ctx, repo, number, "remove "+WaitingOnPRLabel, logger) {
		return
	}
	if err := c.RemoveLabelsFresh(ctx, repo, number, WaitingOnPRLabel); err != nil { // writeback:gated
		logger.Warn("waiting-on-pr label: removing failed; retrying next sweep", "repo", repo, "issue", number, "error", err)
		return
	}
	logger.Info("blocked sweep: waiting-on-pr label removed", "repo", repo, "issue", number)
}
