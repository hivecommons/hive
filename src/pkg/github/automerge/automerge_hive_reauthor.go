package automerge

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Automatic re-author of the hive's own exhausted PR.
//
// Owner on #16456 (a hive PR parked at 085 with "Re-author ▸" after six
// fixer attempts): "we should not need a re-author pill on a hive agent's
// PR." A hive-authored PR whose fixer gave up is the hive's to redo, not
// a person's to click: the pass closes it as superseded and leaves the
// issue for the next kick to open a fresh PR from the current base. It
// is bounded to ONE automatic re-author per issue — the durable marker is
// stagelabels.LabelReauthored on the issue plus the stage store record —
// so a second exhaustion parks at 085 with the remaining answers (give
// direction, hand to a person, close as not planned); re-authoring is
// never offered as a human choice on a hive PR. Rewrites a person asks
// for on a CONTRIBUTOR's PR stay `decide:adopt`.

// reauthorMarker stamps the close note on the superseded hive PR.
const reauthorMarker = "<!-- hive:reauthor"

// reauthorTarget is what autoReauthorTarget decided for an exhausted PR.
type reauthorTarget struct {
	// Issue is the issue the fresh PR is for; 0 when the PR closes none.
	Issue int
	// PriorPR is the hive PR already re-authored for Issue (the marker is
	// set), 0 when this would be the first; -1 when only the label says
	// so and the store has no record of which PR.
	PriorPR int
	// Blocked names why the fresh PR could not be opened now: another
	// principal holds the issue's claim, the claim lookup failed, or the
	// closing issue is parked on a human decision (045-needs-decision,
	// hivecommons/hive#25235); "" when nothing stands in the way
	// (hivecommons/hive#21806).
	Blocked string
}

// reauthorRecord is what a pass that re-authored a PR writes on the store
// once the key is observed.
type reauthorRecord struct {
	issue, attempts int
	noted           bool
}

// eligible reports whether the PR is re-authored automatically now.
func (t reauthorTarget) eligible() bool { return t.Issue > 0 && t.PriorPR == 0 && t.Blocked == "" }

// reauthorClaimTransport is the optional transport hook that says whether
// the hive's fresh PR for an issue would pass the claim-target gate
// (hgithub.Client.IssueReauthorBlockReason; hivecommons/hive#21806).
type reauthorClaimTransport interface {
	IssueReauthorBlockReason(ctx context.Context, repo string, number int, agent string) (string, error)
}

// reauthorBlockReason reports why the fresh PR for issue could not be
// opened now, "" when it could. The old PR is closed only once its
// replacement can be opened: a claim another agent or person holds makes
// the fresh PR's open request refused, and closing first threw away a
// green PR with nothing to replace it (hivecommons/hive#21806). A lookup
// failure blocks too: the old PR stays open and the next pass asks again.
func (c *Engine) reauthorBlockReason(ctx context.Context, obs stageObservation, issue int) string {
	t, ok := c.transport.(reauthorClaimTransport)
	if !ok {
		return ""
	}
	agent := ""
	if meta, ok := hgithub.ParseAttributionTrailer(obs.Body); ok {
		agent = meta.Agent
	}
	reason, err := t.IssueReauthorBlockReason(ctx, obs.Owner+"/"+obs.Repo, issue, agent)
	if err != nil {
		c.warn("stage labels: re-author claim check failed; leaving the exhausted PR open", "repo", obs.Display, "pr", obs.Number, "issue", issue, "error", err)
		return "claim lookup failed"
	}
	return reason
}

// humanDecisionBlocker reports whether what holds the PR is a person's
// decision rather than something the fixer can fix (hivecommons/hive#21806):
// a reviewer verdict that asks a person (requires_human, a decision
// question) and is not answered on this head, a decision lane reason, or a
// needs-decision label. Such a PR is not the fixer's to give up on: its
// exhausted attempts do not count, and it is never re-authored or closed;
// it parks at 085 for the person instead. prevReason is the stored
// reason: a 085 label the fixer-exhausted park itself put on the PR is not
// a decision.
func humanDecisionBlocker(obs stageObservation, prevReason string) bool {
	if d := obs.Detail; d.VerdictKnown {
		v := d.Verdict
		if v.DecisionAnswered && v.DecisionAnsweredHead == obs.HeadSHA {
			return false
		}
		if v.DecisionRequested || strings.TrimSpace(v.DecisionQuestion) != "" {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(v.Verdict), "requires_human") && strings.TrimSpace(d.HumanApprover) == "" {
			return true
		}
	}
	for _, r := range []string{obs.Reason, obs.LaneReason} {
		switch strings.TrimSpace(r) {
		case stageReasonVerdictRequiresHuman, stageReasonDecisionRequested:
			return true
		}
	}
	if hasLabelFold(obs.Labels, "needs-decision") || hasLabelFold(obs.Labels, stagelabels.IssueNeedsDecision.Label()) {
		return true
	}
	if hasLabelFold(obs.Labels, stagelabels.NeedsDecision.Label()) {
		if _, exhausted := stagelabels.ParseFixerExhausted(prevReason); !exhausted {
			if _, reauthoring := stagelabels.ParseReauthoring(prevReason); !reauthoring {
				return true
			}
		}
	}
	return false
}

// hiveOwnPR reports whether obs is a PR the hive App itself opened — the
// only PR the hive re-authors on its own.
func (c *Engine) hiveOwnPR(obs stageObservation) bool {
	if obs.AuthorKind == authorkind.Hive {
		return true
	}
	app := c.transport.AppBotLogin()
	return app != "" && normalizeBotLogin(obs.Author) == normalizeBotLogin(app)
}

// autoReauthorTarget reads the exhausted PR's closing issue and whether
// that issue has been re-authored before (store record, else the issue's
// marker label). Issue 0 means nothing to re-author for.
func (c *Engine) autoReauthorTarget(ctx context.Context, store *stagelabels.Store, obs stageObservation) reauthorTarget {
	if !c.hiveOwnPR(obs) {
		return reauthorTarget{}
	}
	refs := hgithub.ClosingIssueRefs(obs.Body, obs.Owner+"/"+obs.Repo)
	if len(refs) == 0 {
		return reauthorTarget{}
	}
	t := reauthorTarget{Issue: refs[0]}
	if prior := store.ReauthoredFor(obs.Owner+"/"+obs.Repo, t.Issue); prior > 0 && prior != obs.Number {
		t.PriorPR = prior
		return t
	}
	issue, _, err := c.gh.Issues.Get(ctx, obs.Owner, obs.Repo, t.Issue)
	if err != nil {
		// Unknown marker state: do not re-author on a guess.
		c.warn("stage labels: re-author marker unreadable; parking the exhausted PR for a person", "repo", obs.Display, "pr", obs.Number, "issue", t.Issue, "error", err)
		t.PriorPR = -1
		return t
	}
	for _, l := range issue.Labels {
		if strings.EqualFold(l.GetName(), stagelabels.LabelReauthored) {
			t.PriorPR = -1
			return t
		}
	}
	// A person's decision parked on the closing issue holds the PR too
	// (the agent's question may name this PR): never close it under that
	// question. The park set is the merge gate's (linkedIssueParkLabels:
	// 045, 085, needs-human and the retired spellings) so the two
	// judgements agree. The gate's approval release does not apply here:
	// an approval on the exhausted head makes it mergeable, and this path
	// only runs once the fixer gave up on an unmergeable one.
	if label := linkedIssueParkLabel(labelNames(issue.Labels)); label != "" {
		c.info("stage labels: closing issue is parked for a person's decision; leaving the exhausted PR open", "repo", obs.Display, "pr", obs.Number, "issue", t.Issue, "label", label)
		t.Blocked = "closing issue #" + strconv.Itoa(t.Issue) + " is parked for a person's decision (" + label + ")"
		return t
	}
	if blocked := c.reauthorBlockReason(ctx, obs, t.Issue); blocked != "" {
		c.info("stage labels: fresh PR for the issue could not be opened now; leaving the exhausted PR open", "repo", obs.Display, "pr", obs.Number, "issue", t.Issue, "blocked", blocked)
		t.Blocked = blocked
	}
	return t
}

// reauthorExhaustedHivePR closes the hive's exhausted PR as superseded so
// the issue returns to the queue for a fresh PR. Order: marker label on
// the issue first (durable before anything else, so a crash can never
// re-author twice), note, superseded label, close. Returns the number of
// comments posted and whether the note is out; the caller records both
// on the store once the pass has observed the key (MarkReauthored /
// MarkReauthorNoted), so the next pass neither re-labels nor re-notes.
func (c *Engine) reauthorExhaustedHivePR(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, fixer review.FixDispatchStatus, issue int, now time.Time) (comments int, noted bool, err error) {
	logArgs := []any{"repo", obs.Display, "pr", obs.Number, "issue", issue, "head", obs.HeadSHA, "attempts", fixer.Attempts}
	rec, _ := store.Get(key)
	noted = rec.ReauthorNoted
	if !rec.Reauthored() {
		if _, _, err := c.gh.Issues.AddLabelsToIssue(ctx, obs.Owner, obs.Repo, issue, []string{stagelabels.LabelReauthored}); err != nil { // writeback:gated
			c.warn("stage labels: re-author marker label failed; parking the exhausted PR for a person", append(logArgs, "error", err)...)
			return 0, false, err
		}
		c.info("stage labels: hive PR's fixer exhausted; re-authoring it for the issue from the current base", logArgs...)
	}
	body := reauthorCloseComment(obs, issue, fixer.Attempts)
	item := writebackItemForObservation(obs)
	item.HiveAuthored = true
	if d := c.writebackAllowed(obs.Display, item, writeback.KindSupersessionClose, body); !d.Allowed {
		c.info("stage labels: re-author close withheld by the write-back gate", append(logArgs, "writeback_reason", d.Reason)...)
		return 0, noted, nil
	}
	if !noted {
		if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
			c.warn("stage labels: re-author close note failed", append(logArgs, "error", err)...)
			return 0, false, err
		}
		// The note is out: the close below may be retried, the note never.
		noted, comments = true, 1
		if _, _, err := c.gh.Issues.AddLabelsToIssue(ctx, obs.Owner, obs.Repo, obs.Number, []string{hgithub.SupersededLabel}); err != nil { // writeback:gated
			c.warn("stage labels: re-author superseded label failed", append(logArgs, "label", hgithub.SupersededLabel, "error", err)...)
		}
	}
	if _, _, err := c.gh.PullRequests.Edit(ctx, obs.Owner, obs.Repo, obs.Number, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil { // writeback:gated
		if isGitHubStatus(err, http.StatusForbidden) || isGitHubStatus(err, http.StatusNotFound) {
			c.warn("stage labels: cannot close re-authored PR (permission); left open with the note", append(logArgs, "error", err)...)
			return comments, noted, nil
		}
		c.warn("stage labels: closing re-authored PR failed; retried next pass", append(logArgs, "error", err)...)
		return comments, noted, err
	}
	return comments, noted, nil
}

// reauthorCloseComment is the one note the superseded hive PR gets.
func reauthorCloseComment(obs stageObservation, issue, attempts int) string {
	base := nonEmpty(obs.BaseRef, "the base branch")
	return fmt.Sprintf("%s issue=%d head=%s -->\n**Re-authoring:** the hive's fixer gave up on this PR after %d attempts on `%s`. Closing it as superseded; the hive opens a fresh PR for #%d from the current `%s` on its next cycle. Nothing from this branch is merged.\n",
		reauthorMarker, issue, obs.HeadSHA, attempts, shortSHA(obs.HeadSHA), issue, base)
}
