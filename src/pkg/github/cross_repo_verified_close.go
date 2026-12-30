package github

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Cross-repo verified close (hivecommons/crux#175).
//
// A Hive agent can file a finding in a repository that is a published copy of
// a source-of-truth tree. hivecommons/crux was one, a synced copy of hive's
// src/crux, until its mirror retired on 2026-12-14 (src/docs/crux-publish.md);
// it carries no .hive-sync now and takes the ordinary same-repo path. For a
// synced copy the fix lands in the source repository, merges there, and
// reaches the copy's default branch through its sync. In hivecommons/crux#175
// the agent verified that correctly, then refused to close, posting
// "verified complete, closing left to a maintainer" nine times while
// contradictory labels (has-open-pr, hive/partially-addressed, stage/stalled)
// stayed on the issue.
//
// DecideCrossRepoClose is the close decision those paths share. An issue may
// be closed when ALL of these hold:
//
//   - the verifying PR is merged;
//   - the change is confirmed present on the target repository's default
//     branch (a same-repo file/line or merged commit, or, for a synced copy,
//     the .hive-sync metadata at that branch naming the source repository and
//     a non-empty synced sha);
//   - no open PR still references the issue;
//   - no draft/RFC dependency is pending on it.
//
// An unmet condition is a single explanation, never a repeat. Stale state
// comes off with the close; provenance labels stay.

// CrossRepoCloseFacts is everything DecideCrossRepoClose reads. It is built
// from the issue, its timeline and, for a synced copy, the .hive-sync file at
// the target default branch.
type CrossRepoCloseFacts struct {
	// VerifyingPRMerged is true when the PR that delivered the fix merged.
	VerifyingPRMerged bool
	// SourceOfTruthRepo is the owner/repo the fix actually landed in, read
	// from a synced copy's .hive-sync ("source=") or a cross-repo cited PR.
	// Empty when neither names one.
	SourceOfTruthRepo string
	// TargetDefaultBranch is the default branch of the repository that holds
	// the issue (the synced copy). It is named in the evidence so a reader
	// can check it.
	TargetDefaultBranch string
	// PresentOnDefaultBranch is true when the change is confirmed on the
	// target default branch.
	PresentOnDefaultBranch bool
	// SyncSHA is the source-repository sha the synced copy recorded, when
	// PresentOnDefaultBranch was proved by sync metadata.
	SyncSHA string
	// OpenPRReferences is how many PRs the issue timeline still shows open
	// and referencing the issue.
	OpenPRReferences int
	// PendingDependency names a draft PR, open child RFC, or needs-spec /
	// blocked dependency the issue still waits on. Empty means none.
	PendingDependency string
}

// Evidence renders the default-branch confirmation for the one close
// summary. A synced copy cites the source repository and the synced sha; a
// same-repo fix cites the branch.
func (f CrossRepoCloseFacts) Evidence() string {
	if f.SyncSHA != "" {
		src := strings.TrimSpace(f.SourceOfTruthRepo)
		if src == "" {
			src = "the source-of-truth repository"
		}
		return fmt.Sprintf("synced from %s at %s and present on %s", src, f.SyncSHA, f.TargetDefaultBranch)
	}
	return "present on " + f.TargetDefaultBranch
}

// DecideCrossRepoClose applies the four conditions. It returns true and an
// evidence phrase when the issue is eligible, or false and the single unmet
// condition. A caller that gets false must not repeat the close request; it
// leaves at most one summary per state change.
func DecideCrossRepoClose(f CrossRepoCloseFacts) (bool, string) {
	switch {
	case !f.VerifyingPRMerged:
		return false, "the verifying PR is not merged"
	case strings.TrimSpace(f.SourceOfTruthRepo) == "" && f.SyncSHA == "":
		return false, "no source-of-truth repository is named by the sync metadata or a cited cross-repo PR"
	case strings.TrimSpace(f.TargetDefaultBranch) == "":
		return false, "the target repository's default branch is unknown"
	case !f.PresentOnDefaultBranch:
		return false, "the change is not confirmed on " + f.TargetDefaultBranch
	case f.OpenPRReferences > 0:
		return false, "an open PR still references the issue"
	case strings.TrimSpace(f.PendingDependency) != "":
		return false, "a dependency is still pending: " + f.PendingDependency
	}
	return true, f.Evidence()
}

// StaleVerifiedCloseLabels returns the labels a verified close must strip.
// Only Hive automation and stage state come off; provenance labels (agent/*,
// kind/*, area/*) stay because they describe who filed the issue and why.
func StaleVerifiedCloseLabels(labels []string) []string {
	strip := map[string]bool{
		strings.ToLower(HasOpenPRLabel):                      true,
		strings.ToLower(stagelabels.PartiallyAddressedLabel): true,
		strings.ToLower(VerifiedOpenLabel):                   true,
		strings.ToLower(VerifyCloseLabel):                    true,
		strings.ToLower(stagelabels.StalledLabel):            true,
	}
	var out []string
	seen := map[string]bool{}
	for _, label := range labels {
		key := strings.ToLower(strings.TrimSpace(label))
		if key == "" || seen[key] {
			continue
		}
		if !strip[key] && !strings.HasPrefix(key, stagelabels.Prefix) {
			continue
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(label))
	}
	sort.Strings(out)
	return out
}

// stripStaleVerifiedCloseLabels removes stale Hive state from an issue that
// was just closed through the relay, so a verified-complete close never
// leaves has-open-pr, hive/partially-addressed, hive/verified-open,
// hive/verify-close or stage labels contradicting the closed state. It is
// best-effort: a failed removal is logged, never surfaced to the agent.
func (c *Client) stripStaleVerifiedCloseLabels(ctx context.Context, repo string, number int) {
	if c == nil || c.client == nil || number <= 0 {
		return
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil || issue == nil {
		return
	}
	for _, label := range StaleVerifiedCloseLabels(issueLabelNames(issue.Labels)) {
		if rmErr := c.RemoveLabel(ctx, repo, number, label); rmErr != nil && c.logger != nil { // writeback:gated: RemoveLabel routes through effects.Execute with the mutation boundary

			c.logger.Debug("issue close: stripping stale label failed",
				"repo", repo, "issue", number, "label", label, "error", rmErr)
		}
	}
}

// ParseHiveSyncMetadata reads the provenance file a published copy carries
// (.hive-sync): "source=" names the URL of the source-of-truth tree and
// "hive_sha=" the commit it was published from. It returns "" for anything
// absent, so a copy with no usable provenance is not treated as synced.
func ParseHiveSyncMetadata(content string) (sourceRepo, hiveSHA string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "source":
			sourceRepo = repoFromSourceURL(strings.TrimSpace(value))
		case "hive_sha":
			hiveSHA = strings.TrimSpace(value)
		}
	}
	return sourceRepo, hiveSHA
}

// repoFromSourceURL extracts owner/repo from a source URL such as
// https://github.com/hivecommons/hive/tree/<sha>/src/crux.
func repoFromSourceURL(raw string) string {
	const host = "github.com/"
	i := strings.Index(raw, host)
	if i < 0 {
		return ""
	}
	rest := strings.Trim(raw[i+len(host):], "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return strings.ToLower(parts[0] + "/" + parts[1])
}
