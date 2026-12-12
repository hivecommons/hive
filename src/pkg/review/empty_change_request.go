package review

// EmptyChangeRequest reports whether r asks for changes without saying
// what to change: a changes_requested verdict with no findings at all, no
// decision question and no named PR that already carries the change.
//
// Recorded as a verdict, such a report is a change request nobody can act
// on (hivecommons/hive#23392). The PR goes to the fixing stage, the
// self-merge gate holds on the perspective, and every review-fix kick
// carries only the "did not include structured findings" placeholder, so
// each attempt correctly pushes nothing until the attempts run out and a
// person is asked hours later. The caller decides whether the review said
// anything elsewhere (a posted comment carries what the report does not);
// this only judges the report.
func EmptyChangeRequest(r PerspectiveReport) bool {
	return r.Verdict == VerdictChangesRequested && len(r.Findings) == 0 &&
		!r.DecisionRequested && r.RedundantOf == 0
}
