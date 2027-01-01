package workflowmodel

import "strings"

// This file holds the release-candidate half of the schema
// (hivecommons/hive#28730 "Release candidates as a kind of work, next to
// issues and pull requests"). A candidate is a third kind of item: one
// record per image digest or tag, with the change requests it contains.
// It has its own states, gates and row; test results belong to the digest,
// so a new digest starts again.

// Candidates declares release candidates for a workflow. A workflow whose
// model carries no Candidates section (hive-default, every unedited copy of
// it) declares none of this: no candidate is recorded and nothing changes.
//
// A candidate is a digest or a tag, the commits in it, and the statuses on
// it — none of which names a forge. Which change requests are in a
// candidate follows from the commits between two builds, not from generated
// release notes; test results may be commit statuses on the commit the
// candidate was built from, but they count for a digest only if they name
// it, so results for one digest never count for another.
type Candidates struct {
	// Tags names the tag patterns that count as candidates, matched the
	// way label patterns are (a trailing `*` matches any suffix). An image
	// digest a registry reports is a name like any other: a pattern such
	// as `sha256:*` counts digests, and the registry stays a source of its
	// own, separate from the forge that holds the code.
	Tags []string `json:"tags,omitempty"`
	// Releases names the release patterns that count as candidates.
	Releases []string `json:"releases,omitempty"`
	// Rules map a candidate's facts to its states, in order, first match
	// wins. Every rule is a candidate rule; the Rule.Kind field is not
	// read. The fact vocabulary is the shared one (Facts), whose
	// candidate.* entries a candidate record carries.
	Rules []Rule `json:"rules,omitempty"`
	// Promoted is the state a candidate reaches when a person promotes it
	// (moves the release or stable tag to its digest). The hive promotes
	// nothing by itself: at every ACMM level a promotion waits for a
	// person, so the compiler refuses a rule that reaches Promoted
	// without the candidate.promoted fact — the observed evidence that a
	// person did it — and a transition into Promoted that no human
	// releases. Empty when the workflow watches candidates without
	// declaring a promotion.
	Promoted string `json:"promoted,omitempty"`
}

// Counts says whether a candidate with this identity (an image digest or a
// tag name) counts under the declaration. A repository that builds on every
// commit would fill the board; only the names the bundle declares count.
func (c *Candidates) Counts(identity string) bool {
	if c == nil {
		return false
	}
	for _, pattern := range append(append([]string(nil), c.Tags...), c.Releases...) {
		if matchCandidateName(pattern, identity) {
			return true
		}
	}
	return false
}

// matchCandidateName matches identity against pattern, where a trailing `*`
// matches any suffix. Comparison is case-insensitive, as names are.
func matchCandidateName(pattern, identity string) bool {
	if suffix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(strings.ToLower(identity), strings.ToLower(suffix))
	}
	return strings.EqualFold(pattern, identity)
}
