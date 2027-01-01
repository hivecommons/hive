package review

import (
	"encoding/json"
	"strings"
)

// Per-repository perspective resolution (#28661): which set a repository is
// reviewed with is the bound workflow's choice, not only the hive's own
// review.perspectives setting. These helpers sit in their own file because
// review.go is pinned by the file-size ratchet and may not grow.

// perspectivesForRepo resolves the set one repository is reviewed with: the
// caller's PerspectivesFor hook when it supplies one (cmd/hive wires it to the
// repository's bound workflow), otherwise the hive-wide Perspectives.
func (o AggregateOptions) perspectivesForRepo(repo string) PerspectiveSet {
	if o.PerspectivesFor != nil {
		return o.PerspectivesFor(repo)
	}
	return o.Perspectives
}

// reportSetFor resolves the set a report already on disk is validated
// against. The report names its repository, so the set is the one that
// repository's workflow resolves to, widened by every perspective the planner
// already asked for on that head: a perspective toggled off or changed after
// its report landed must not make the whole collect fail on a file the hive
// itself wrote.
func reportSetFor(raw []byte, opts AggregateOptions) PerspectiveSet {
	var peek struct {
		Repo    string `json:"repo"`
		Number  int    `json:"number"`
		HeadSHA string `json:"head_sha"`
	}
	if json.Unmarshal(raw, &peek) != nil || strings.TrimSpace(peek.Repo) == "" {
		return opts.Perspectives
	}
	set := opts.perspectivesForRepo(peek.Repo)
	var extra []Perspective
	for _, a := range opts.Asked {
		if sameAskedHead(a.Repo, a.Number, a.HeadSHA, peek.Repo, peek.Number, peek.HeadSHA) {
			extra = append(extra, a.Perspective)
		}
	}
	return set.AcceptingExtra(extra...)
}

// recordedApproveCovered reports whether a previously recorded aggregate is a
// complete approve: an approve verdict that already covers every perspective
// the head still owed. Such a record stays valid when the workflow's
// perspective set later changes, so approved pull requests are not reviewed
// again (#28661).
func recordedApproveCovered(prev Aggregate) bool {
	if prev.Verdict != VerdictApprove || len(prev.Perspectives) == 0 || len(prev.Owed) == 0 {
		return false
	}
	for _, p := range prev.Owed {
		if prev.Perspectives[p] != VerdictApprove {
			return false
		}
	}
	return true
}
