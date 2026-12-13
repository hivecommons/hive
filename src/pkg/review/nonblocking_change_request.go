package review

import "github.com/hivecommons/hive/pkg/outputschema"

// nonBlockingFindingsGuidance tells the reviewer what a change request made
// only of low or info findings becomes (NonBlockingChangeRequest).
const nonBlockingFindingsGuidance = "On a PR the hive did not author, low and info findings are non-blocking notes: when every in-scope finding of a perspective is low or info, that perspective's verdict is approve, with the findings listed as notes, not changes_requested. The hive records such a changes_requested as approve.\n"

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
func NonBlockingChangeRequest(r PerspectiveReport) bool {
	if r.Verdict != VerdictChangesRequested || r.HiveAuthored || r.NotApplicable {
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
