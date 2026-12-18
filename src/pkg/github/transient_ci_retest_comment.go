package github

// The one /retest for diagnosed infra-outage reds (hivecommons/hive#24307
// change 3, RFC #24265).
//
// RerunTransientCIFailures re-runs the failed jobs of a head an agent
// triaged as transient, but only GitHub Actions hosts those jobs: when every
// failing check is external CI (Prow presubmits, an App the repository does
// not run), there is no Actions run to re-run and the head sat for a
// maintainer's /retest - four dependabot PRs during the prow minio outage,
// each with the "no test step ever ran" diagnosis already on record.
//
// PostTransientRetestComment is the /retest-equivalent for that case: ONE
// comment per head, posted through the ci_rerun write-back gate (the kind
// that already governs the hive's re-runs and its /ok-to-test label) and
// carrying the transientRetestMarker every hive comment carries so the hive
// can always find its own retest ask on the PR. The once-per-head discipline
// is the caller's, the same escalation-ledger record the Actions re-run uses
// (cmd/hive transient_ci_rerun.go), so a head never gets both a re-run and a
// retest comment, and the audit trail names the head and the triage that
// justified it. The comment only clears CI where the external system trusts
// the hive's account; the knob that admits it
// (decisions.infra_retest.enabled, default off) is the operator's assertion
// that it does.

import (
	"context"
	"fmt"

	"github.com/hivecommons/hive/pkg/writeback"
)

// transientRetestMarker opens the one /retest comment the hive posts for a
// transient-triaged head, the idempotence marker every hive comment carries.
const transientRetestMarker = "<!-- hive:transient-retest -->"

// transientRetestProse is the explanation under the command and marker: it
// says what the hive did and why, for the person reading the PR.
func transientRetestProse(pr PullRequest) string {
	return fmt.Sprintf("Hive's CI triage diagnosed every failing check on head %s as infrastructure (no test step ran, the class of a runner or storage outage), and the hive cannot re-run external CI itself. This is the one retest it asks for on this head; it is recorded in the hive's audit log.",
		shortSHA(pr.HeadSHA))
}

// PostTransientRetestComment posts the one /retest comment on pr, for a head
// whose every failing check an agent triaged as transient but whose reds no
// failed GitHub Actions run backs. It reports whether the comment reached
// GitHub; skipped names the write-back gate reason when it did not. The
// caller records the attempt in the escalation ledger once settled, so a
// head gets at most one retest comment.
func (c *Client) PostTransientRetestComment(ctx context.Context, pr PullRequest) (posted bool, skipped string, err error) {
	if c == nil || c.client == nil {
		return false, "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(pr.Repo)
	repo := owner + "/" + name
	// The command on its own line, as external CI command parsers (Prow)
	// expect, under the marker every hive comment carries.
	body := "/retest\n\n" + transientRetestMarker + "\n\n" + transientRetestProse(pr)
	preview := fmt.Sprintf("post /retest on %s#%d at %s (transient CI triage, external CI)", repo, pr.Number, shortSHA(pr.HeadSHA))
	if d := c.WritebackAllowed(repo, c.WritebackItemForPR(pr), writeback.KindCIRerun, preview); !d.Allowed {
		return false, d.Reason, nil
	}
	if err := c.CreateIssueComment(ctx, repo, pr.Number, body); err != nil { // writeback:gated
		return false, "", fmt.Errorf("posting /retest on %s#%d: %w", repo, pr.Number, err)
	}
	return true, "", nil
}
