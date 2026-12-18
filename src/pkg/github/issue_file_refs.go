package github

// Issue file-reference extraction, exported for the dispatch-time work
// bundling (hivecommons/hive#22364).
//
// The PR-overlap guard (pr_duplicate_guard.go) and the rejected-twin gate
// (issue_rejection.go) already compute a normalized file set from prose: the
// paths a text cites, minus generated artefacts and ubiquitous files. The
// dispatch path needs the same evidence to decide whether two decomposed
// children edit the same file, so the unexported helpers are surfaced here
// unchanged rather than reimplemented. One computation, one meaning: a caller
// that bundles children by file overlap and a guard that parks PRs by file
// overlap cannot drift apart.

// IssueFileRefSet extracts the normalized set of file paths a text
// references. It is the same computation the PR-overlap guard runs over PR
// bodies and the rejected-twin gate over issue text: generated artefacts
// carry no weight, so an empty set means "no citation evidence", never "no
// files". Ubiquitous paths (README.md, go.mod, ...) stay in the set; the
// primary-file pick below is where they stop counting.
func IssueFileRefSet(text string) map[string]bool {
	return issueFileRefSet(text)
}

// IssuePrimaryFileRef is the file a text is mainly about: the first cited
// path, in text order, that survives normalization and is not a ubiquitous
// file. Empty when the text cites no usable path.
func IssuePrimaryFileRef(text string) string {
	return primaryFileRef(text, issueFileRefSet(text))
}

// FileRefSetsOverlap reports whether two file-reference sets overlap the way
// the PR-overlap guard counts overlap between two PRs' changed files
// (fileSetContained): identical sets, or one set entirely contained in the
// other. A single shared path is not enough - that is where the false
// positives live - and an empty set never overlaps anything, so a child with
// no citation evidence never groups by overlap.
func FileRefSetsOverlap(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	return fileSetContained(a, fileRefSetKeys(b))
}

// fileRefSetKeys returns set's paths in slice form for the containment rule,
// which is written against the guard's (map, slice) shape.
func fileRefSetKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	return out
}
