package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// Fixer-reported supersession (hivecommons/hive#25979).
//
// A pull request whose change already landed through another pull request was
// offered to fixers again and again: each one verified the same thing, found
// nothing to push, and stopped, because closing a pull request is not an
// agent's action. Measured on hive#25820 (its change merged as #25857): two
// scanner workers spent a turn on it within three minutes, and it was closed by
// hand.
//
// The fixer now reports "superseded by <repo>#<n>" as its release outcome and
// the hive decides. The report only NAMES the superseding pull request; nothing
// is closed on it. The hive checks two things itself:
//
//  1. the named pull request is merged, in the same repository, into the same
//     base branch;
//  2. the reported branch's change is contained in the base. The test is the
//     already-landed closer's (closeHiveRedundantPR): the compare
//     base...head lists no files, or every file it lists is byte-identical on
//     the base tip, so merging the branch would change nothing. A branch that
//     still carries a change the base lacks is never closed.
//
// When both hold and the hive opened the pull request, it is closed through
// that closer: the same `hive/superseded` close, comment, write-back gate and
// autonomy level (governor.auto_close_superseded, ACMM L6) as every other
// supersession close. Otherwise the pull request is parked ONCE for the owner
// with the reason and the one-comment close, including when a person authored
// it: a contributor's pull request is not closed on an agent's report.

const (
	// FixerSupersededAuditPrefix prefixes the dashboard audit action for every
	// outcome of a fixer's superseded report.
	FixerSupersededAuditPrefix = "fixer-superseded-"
	// FixerSupersededActionClosed: the report was verified and the hive closed
	// its own pull request.
	FixerSupersededActionClosed = "closed"
	// FixerSupersededActionParked: the hive did not close; it asked the owner
	// once (one comment, `needs-human`, a Parked fact).
	FixerSupersededActionParked = "parked"
	// FixerSupersededActionAlreadyParked: the question from an earlier report
	// stands, so nothing was written again.
	FixerSupersededActionAlreadyParked = "already-parked"
	// FixerSupersededActionSuppressed: the write-back gate kept the question
	// off the forge; the outcome is on the dashboard only.
	FixerSupersededActionSuppressed = "suppressed"
	// FixerSupersededActionKept: a person already holds the pull request (a
	// hold, hive/keep-open, their own needs-human), it is a draft, or a stack
	// carries it. Nothing is written.
	FixerSupersededActionKept = "kept"
	// FixerSupersededActionNotOpen: the pull request is already merged or
	// closed.
	FixerSupersededActionNotOpen = "not-open"

	// fixerSupersededMarker tags the owner question so it is posted at most
	// once per pull request.
	fixerSupersededMarker = "<!-- hive:fixer-superseded-claim -->"

	// The reasons a report fails verification before the diff is measured.
	fixerSupersededReasonNoPR      = "no-superseding-pr"
	fixerSupersededReasonOtherRepo = "superseding-pr-other-repo"
	fixerSupersededReasonNotFound  = "superseding-pr-not-found"
	fixerSupersededReasonNotMerged = "superseding-pr-not-merged"
	fixerSupersededReasonOtherBase = "superseding-pr-other-base"
	fixerSupersededReasonNotOpen   = "not-open"
)

// FixerSupersededClaim is what ResolveFixerSupersededClaim did with one
// report.
type FixerSupersededClaim struct {
	// Action is one of the FixerSupersededAction* values.
	Action string
	// Reason is why the hive did not close (a fixerSupersededReason* value or
	// the closer's keep reason), or the closer's action when it closed.
	Reason string
	// HeadSHA is the head the report was checked against.
	HeadSHA string
	// SupersededBy is the pull request the report named.
	SupersededBy int
	// Verified is true when the named pull request is merged into the same
	// base AND the branch's change was measured as contained in the base.
	Verified bool
}

// ResolveFixerSupersededClaim verifies a fixer's report that repo#number is
// superseded by byRepo#by and acts on it: close the hive's own pull request
// when the report holds, else ask the owner once. byRepo may be empty (the
// same repository). An error means the forge could not be read or written; the
// caller must not treat the report as settled then.
func (c *Client) ResolveFixerSupersededClaim(ctx context.Context, repo string, number int, byRepo string, by int) (FixerSupersededClaim, error) {
	out := FixerSupersededClaim{SupersededBy: by}
	if c == nil || c.client == nil {
		return out, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	repo = owner + "/" + name
	ctx = WithRESTCaller(ctx, "hive:fixer_superseded_claim")
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return out, fmt.Errorf("reading %s#%d for a fixer's superseded report: %w", repo, number, err)
	}
	out.HeadSHA = strings.TrimSpace(pr.GetHead().GetSHA())
	if !strings.EqualFold(pr.GetState(), "open") {
		out.Action, out.Reason = FixerSupersededActionNotOpen, fixerSupersededReasonNotOpen
		return out, nil
	}
	reason, err := c.fixerSupersededClaimRefusal(ctx, owner, name, pr, byRepo, by)
	if err != nil {
		return out, err
	}
	if reason == "" {
		res, err := c.closeHiveRedundantPR(ctx, repo, pr, by, true)
		if err != nil {
			return out, err
		}
		out.Verified = res.Empty
		if res.Closed {
			out.Action, out.Reason = FixerSupersededActionClosed, res.Reason
			return out, nil
		}
		reason = res.Reason
	} else if reason == hiveSupersededReasonNotHive {
		// Never closed on a report, but the owner is told whether the whole
		// change was measured on the base.
		out.Verified = c.branchChangeOnBase(ctx, owner, name, pr)
	}
	return c.parkFixerSupersededClaim(ctx, repo, pr, by, reason, out)
}

// branchChangeOnBase reports that every file the branch changes is identical on
// the base tip, so no commit of it is missing there. An unreadable or too large
// diff is not a confirmation.
func (c *Client) branchChangeOnBase(ctx context.Context, owner, name string, pr *gh.PullRequest) bool {
	files, _, known, _ := c.prDiffAgainstBase(ctx, owner, name, pr)
	if !known {
		return false
	}
	match, matchKnown := c.prFilesIdenticalOnBase(ctx, owner, name, strings.TrimSpace(pr.GetBase().GetRef()), files)
	return match && matchKnown
}

// fixerSupersededClaimRefusal checks the half of the report that is about the
// NAMED pull request, and the author: it returns the reason the hive will not
// close on this report, "" when the named pull request is merged into the same
// base of the same repository and the hive opened the reported one.
func (c *Client) fixerSupersededClaimRefusal(ctx context.Context, owner, name string, pr *gh.PullRequest, byRepo string, by int) (string, error) {
	if by <= 0 || by == pr.GetNumber() {
		return fixerSupersededReasonNoPR, nil
	}
	if r := strings.Trim(strings.TrimSpace(byRepo), "/"); r != "" && !strings.EqualFold(r, owner+"/"+name) && !strings.EqualFold(r, name) {
		// A pull request in another repository cannot have landed this
		// change on this base.
		return fixerSupersededReasonOtherRepo, nil
	}
	named, resp, err := c.client.PullRequests.Get(ctx, owner, name, by)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return fixerSupersededReasonNotFound, nil
		}
		return "", fmt.Errorf("reading %s/%s#%d, named as superseding #%d: %w", owner, name, by, pr.GetNumber(), err)
	}
	if !named.GetMerged() && named.GetMergedAt().IsZero() {
		return fixerSupersededReasonNotMerged, nil
	}
	if !strings.EqualFold(strings.TrimSpace(named.GetBase().GetRef()), strings.TrimSpace(pr.GetBase().GetRef())) {
		return fixerSupersededReasonOtherBase, nil
	}
	if !c.IsHiveAuthorLogin(safeGetLogin(pr.GetUser())) {
		// A person's pull request is the owner's to close, whatever the
		// diff says.
		return hiveSupersededReasonNotHive, nil
	}
	return "", nil
}

// parkFixerSupersededClaim hands a report the hive did not close on to the
// owner, once: one comment under fixerSupersededMarker, then the supersession
// park (parkSupersededPR: `needs-human` and a Parked fact). A pull request a
// person already holds is left exactly as it is.
func (c *Client) parkFixerSupersededClaim(ctx context.Context, repo string, pr *gh.PullRequest, by int, reason string, out FixerSupersededClaim) (FixerSupersededClaim, error) {
	out.Reason = reason
	labels := labelNames(pr.Labels)
	switch {
	case c.isHeld(labels) || c.isExempt(labels):
		out.Action, out.Reason = FixerSupersededActionKept, hiveSupersededReasonHeld
		return out, nil
	case supersessionHasLabel(pr, SupersessionKeepOpenLabel):
		out.Action, out.Reason = FixerSupersededActionKept, hiveSupersededReasonKeepOpen
		return out, nil
	case pr.GetDraft():
		out.Action, out.Reason = FixerSupersededActionKept, hiveEmptyDiffReasonDraft
		return out, nil
	case reason == hiveSupersededReasonPerson || reason == hiveEmptyDiffReasonCarried:
		out.Action = FixerSupersededActionKept
		return out, nil
	}
	owner, name := c.splitRepo(repo)
	if _, asked, err := c.findOwnMarkerComment(ctx, owner, name, pr.GetNumber(), fixerSupersededMarker); err != nil {
		return out, err
	} else if asked {
		out.Action = FixerSupersededActionAlreadyParked
		return out, nil
	}
	body := renderFixerSupersededQuestion(pr, by, reason, out.Verified)
	if d := c.WritebackAllowed(repo, c.sentinelWritebackItem(pr), writeback.KindSupersessionNotice, body); !d.Allowed {
		out.Action = FixerSupersededActionSuppressed
		return out, nil
	}
	if err := c.CreateIssueComment(ctx, repo, pr.GetNumber(), body); err != nil { // writeback:gated
		return out, fmt.Errorf("asking the owner about superseded PR %s#%d: %w", repo, pr.GetNumber(), err)
	}
	if err := c.parkSupersededPR(ctx, repo, pr.GetNumber()); err != nil {
		return out, err
	}
	out.Action = FixerSupersededActionParked
	return out, nil
}

// fixerSupersededWhy is the one clause of the owner question that says why the
// hive did not close on the report.
func fixerSupersededWhy(reason string, by int, base string) string {
	switch reason {
	case fixerSupersededReasonNoPR:
		return "the report names no other pull request"
	case fixerSupersededReasonOtherRepo:
		return fmt.Sprintf("the pull request it names is in another repository, so it cannot have landed this change on `%s`", base)
	case fixerSupersededReasonNotFound:
		return fmt.Sprintf("#%d is not a pull request in this repository", by)
	case fixerSupersededReasonNotMerged:
		return fmt.Sprintf("#%d is not merged", by)
	case fixerSupersededReasonOtherBase:
		return fmt.Sprintf("#%d merged into a different base branch than this pull request's `%s`", by, base)
	case hiveSupersededReasonNotHive:
		return fmt.Sprintf("#%d is merged into `%s`, but a person authored this pull request and the hive does not close a contributor's pull request on an agent's report", by, base)
	case hiveEmptyDiffReasonHasDiff:
		return fmt.Sprintf("#%d is merged into `%s`, but this branch still carries a change that is not on `%s` (at least one file it touches differs on the base tip)", by, base, base)
	case hiveEmptyDiffReasonUnknown:
		return fmt.Sprintf("#%d is merged into `%s`, but the hive could not measure this branch's whole diff against `%s` (a failed read, or more than %d files)", by, base, base, alreadyLandedMaxFiles)
	case hiveSupersededReasonLevel:
		return fmt.Sprintf("the change is already on `%s` via #%d, but this repository is below the autonomy level at which the hive closes pull requests itself", base, by)
	case hiveSupersededReasonDisabled:
		return fmt.Sprintf("#%d is merged into `%s`, but closing superseded pull requests automatically is switched off here (governor.auto_close_superseded)", by, base)
	case hiveEmptyDiffReasonGated:
		return fmt.Sprintf("the change is already on `%s` via #%d, but the write-back gate does not let the hive close this pull request", base, by)
	}
	return "the check ended with `" + reason + "`"
}

// renderFixerSupersededQuestion is the owner question: what the fixer
// reported, why the hive did not close, and the one comment that closes it.
// It addresses the maintainers without naming an account.
func renderFixerSupersededQuestion(pr *gh.PullRequest, by int, reason string, verified bool) string {
	base := strings.TrimSpace(pr.GetBase().GetRef())
	named := "another pull request"
	if by > 0 {
		named = fmt.Sprintf("#%d", by)
	}
	var b strings.Builder
	fmt.Fprintln(&b, fixerSupersededMarker)
	fmt.Fprintf(&b, "**Decision needed (maintainers):** a fixer agent reported this pull request as superseded by %s and found nothing left to push. The hive checked the report and did not close the pull request: %s.\n", named, fixerSupersededWhy(reason, by, base))
	if reason == hiveSupersededReasonNotHive && !verified {
		fmt.Fprintf(&b, "\nThe hive could not confirm that every change on this branch is on `%s`. Check that before you close it.\n", base)
	}
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "- Head checked: %s against `%s`\n", shortHeadSHA(pr), base)
	fmt.Fprintln(&b)
	if by > 0 {
		fmt.Fprintf(&b, "To close it, reply `/hive decision close superseded by #%d`. To keep it open, reply `/hive decision approve`.\n", by)
	} else {
		fmt.Fprintln(&b, "To close it, reply `/hive decision reject`. To keep it open, reply `/hive decision approve`.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "_The hive asks this once. It does not offer this head to another fixer; a new push puts the pull request back in the fix lanes._")
	return b.String()
}
