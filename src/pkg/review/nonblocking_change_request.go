package review

import (
	"slices"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/outputschema"
)

// nonBlockingFindingsGuidance tells the reviewer what a change request made
// only of low or info findings becomes (NonBlockingChangeRequest).
const nonBlockingFindingsGuidance = "On a PR the hive did not author, low and info findings are non-blocking notes: when every in-scope finding of a perspective is low or info, that perspective's verdict is approve, with the findings listed as notes, not changes_requested. The hive records such a changes_requested as approve.\n"

// nonBlockingFindingsGuidanceAtP3 replaces nonBlockingFindingsGuidance under
// review.severity.block_at: P3, where low and info findings block too.
const nonBlockingFindingsGuidanceAtP3 = "This hive blocks on every finding (review.severity.block_at: P3): low and info findings are blockers too, so an in-scope low or info finding is changes_requested, not approve.\n"

// nonBlockingFindingsGuidanceFor is the reviewer guidance on low and info
// findings under blockAt, kept in step with NonBlockingChangeRequest: under
// P3 a reviewer told to approve them would hand in an approve the
// aggregation cannot block again.
func nonBlockingFindingsGuidanceFor(blockAt string) string {
	if blockAtP3(blockAt) {
		return nonBlockingFindingsGuidanceAtP3
	}
	return nonBlockingFindingsGuidance
}

// blockAtP3 reports whether blockAt (review.severity.block_at) is P3.
func blockAtP3(blockAt string) bool {
	b, ok := config.NormalizeReviewSeverityBlockAt(blockAt)
	return ok && b == "P3"
}

// NonBlockingChangeRequest reports whether r asks for changes on a PR the
// hive did not author when every in-scope finding it names is below the
// blocking tier (info or low), so its effective verdict is approve.
//
// A reviewer that writes "Low, non-blocking ... That doesn't block the
// merge" and still hands in changes_requested parks a PR the hive will not
// fix: another bot's PR goes on the owner's turn list, a contributor's waits
// on its author (hivecommons/hive#23644). The findings stay on the report as
// notes. On a Hive-authored PR the hive's own fixer acts on the request, so
// the verdict stands there. A finding with any other severity (medium and
// up, "required", empty or unknown) keeps the verdict, as does a request
// with no in-scope finding at all (EmptyChangeRequest is that case).
//
// blockAt is review.severity.block_at. Under P3 every finding blocks (low
// and info included), so nothing is downgraded; P1, P2 and the default (no
// line) leave low and info below the line. The rule never reaches past low
// and info, so a medium finding below a P1 line keeps the verdict. This
// covers every perspective, security included: a low-rated security finding
// on such a PR is a note, too.
func NonBlockingChangeRequest(r PerspectiveReport, blockAt string) bool {
	if r.Verdict != VerdictChangesRequested || r.HiveAuthored || r.NotApplicable {
		return false
	}
	if blockAtP3(blockAt) {
		return false
	}
	inScope := 0
	for _, f := range r.Findings {
		if !blockingFinding(r.HiveAuthored, r.Perspective, f) {
			continue
		}
		if f.Severity != outputschema.SeverityInfo && f.Severity != outputschema.SeverityLow {
			return false
		}
		inScope++
	}
	return inScope > 0
}

// notedChangeRequests lists the perspectives in reports whose change request
// NonBlockingChangeRequest reads as notes, sorted.
func notedChangeRequests(reports []PerspectiveReport, blockAt string) []Perspective {
	var out []Perspective
	for _, r := range reports {
		if NonBlockingChangeRequest(r, blockAt) {
			out = append(out, r.Perspective)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// NonBlockingNote reports whether finding f of report r is one of the notes
// NonBlockingChangeRequest lets through: in scope, rated low or info, on a PR
// the hive did not author, under a blockAt that is not P3. On a dependency
// bot's PR such a note can only be fixed on the base branch, so the review
// backlog files it as a follow-up item (hivecommons/hive#23644).
func NonBlockingNote(r PerspectiveReport, f outputschema.Finding, blockAt string) bool {
	if r.HiveAuthored || r.NotApplicable || blockAtP3(blockAt) || !blockingFinding(r.HiveAuthored, r.Perspective, f) {
		return false
	}
	return f.Severity == outputschema.SeverityInfo || f.Severity == outputschema.SeverityLow
}
