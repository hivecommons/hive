package workflowmodel

// This file holds the branch and release streams of a workflow model
// (hivecommons/hive#28729): which base branches belong to one stream, and
// the merge method and gates an item on those branches follows. A workflow
// with no streams — every model shipped today, hive-default included —
// behaves exactly as before: the field is absent, the compiled profile
// carries none and StreamFor says so.

// Merge methods a stream may declare. They are the forge-neutral spellings
// of pkg/forge's MergeStrategy values (merge, squash, rebase); the string
// identity is deliberate so an adapter never translates. The empty method
// leaves the merge to a person.
const (
	// StreamMergeMerge records a merge commit preserving full history.
	StreamMergeMerge = "merge"
	// StreamMergeSquash combines every commit into one.
	StreamMergeSquash = "squash"
	// StreamMergeRebase replays the commits onto the target branch.
	StreamMergeRebase = "rebase"
)

// MergeMethods are the merge methods a stream may declare, in display
// order. A method outside them refuses the compile.
var MergeMethods = []string{StreamMergeMerge, StreamMergeSquash, StreamMergeRebase}

// Stream is one branch or release stream of a workflow: a set of base
// branches, and the merge rules an item based on one of them follows. An
// item follows the stream of its base branch; an issue has no base branch
// and follows none.
//
// A stream can be stricter than the repository's ACMM level, never looser:
// the level caps the whole repository (#28660), a stream only adds gates or
// names a merge method within that cap, and a stream cannot name or raise a
// level — the field does not exist and a strict reader refuses it.
type Stream struct {
	// ID names the stream; unique within the model.
	ID string `json:"id"`
	// Label is the human name shown where a stream is named.
	Label string `json:"label,omitempty"`
	// Branches are the base branch names or patterns that belong to the
	// stream. A pattern is a branch name with a trailing `*` that matches
	// any suffix (`release/*` matches release/6, release/6.1, …), the same
	// shape label patterns use. Names match exactly; a bare `*` that would
	// match every branch is refused — a branch that matches no stream
	// follows the strictest rules in the workflow, and a catch-all would
	// make that fail-closed default unreachable.
	Branches []string `json:"branches"`
	// MergeMethod is the method a merge into this stream's branches uses:
	// one of MergeMethods, or empty to leave the merge to a person. A
	// method the target forge does not offer is warned about at bind or
	// import time (the #28760 warning) and leaves the merge to a person;
	// it never refuses.
	MergeMethod string `json:"mergeMethod,omitempty"`
	// Gates are the ids of the model's gates that release a merge into
	// this stream's branches. The gates themselves are declared in
	// spec.gates like any other; a stream only selects them.
	Gates []string `json:"gates,omitempty"`
}

// StreamResolution is the stream an item's base branch follows, and the
// merge rules that gives it (#28729). It is what the evaluator will read
// once merge rules are enforced from the bundle (#28660); until then it is
// computed and reported (the simulate surface and the conformance
// scenarios) and merging follows the hive-wide settings, as the
// stream-not-enforced compile warning says.
type StreamResolution struct {
	// Stream is the declared stream the base branch matched, or nil when
	// the workflow declares no streams, the branch matched none, or it
	// matched more than one.
	Stream *Stream `json:"stream,omitempty"`
	// Gates are the gate ids that release a merge for this branch: the
	// matched stream's, or — when no single stream matched — the union of
	// every stream's gates, the strictest rules in the workflow.
	Gates []string `json:"gates,omitempty"`
	// MergeMethod is the merge method for this branch: the matched
	// stream's, or empty — the merge is left to a person — when no single
	// stream matched or the stream declared none.
	MergeMethod string `json:"mergeMethod,omitempty"`
	// Strictest says no single stream matched, so the strictest rules in
	// the workflow apply (every stream's gates, no merge method) and the
	// row says so.
	Strictest bool `json:"strictest,omitempty"`
	// Reason says which stream the branch follows, or why the strictest
	// rules apply. It is the text a row or the simulate surface shows.
	Reason string `json:"reason"`
}

// MatchStreamBranch reports whether pattern matches branch. A trailing `*`
// matches any suffix; otherwise the name matches exactly. Comparison is
// case-sensitive: git refnames are, and a pattern that fails to match sends
// the branch to the strictest rules, which is the safe side. A bare `*`
// matches nothing here even though the compiler refuses it: a model that
// smuggles one past a non-strict reader fails closed too.
func MatchStreamBranch(pattern, branch string) bool {
	if pattern == "" || pattern == "*" {
		return false
	}
	if suffix, ok := trimTrailingStar(pattern); ok {
		return len(branch) >= len(suffix) && branch[:len(suffix)] == suffix
	}
	return pattern == branch
}

func trimTrailingStar(pattern string) (string, bool) {
	if !hasTrailingStar(pattern) {
		return "", false
	}
	return pattern[:len(pattern)-1], true
}

func hasTrailingStar(pattern string) bool {
	return len(pattern) > 0 && pattern[len(pattern)-1] == '*'
}

// DeclaresStreams reports whether the model declares any stream. A model
// without streams keeps today's behaviour everywhere: no resolution, no
// warnings, no transcript section.
func (m *Model) DeclaresStreams() bool { return m != nil && len(m.Spec.Streams) > 0 }

// StreamFor returns the stream the base branch of a change request follows
// under this profile, with the merge rules that gives it. The rules:
//
//   - the workflow declares no streams: the resolution says so and carries
//     no rules — everything behaves as before;
//   - exactly one stream matches: the item follows it, with its gates and
//     merge method;
//   - no stream matches: the strictest rules in the workflow apply — the
//     union of every stream's gates, and no merge method, so a person
//     merges — and the reason says the branch matched no stream;
//   - two or more match: the same strictest rules, and the reason names
//     the streams it matched, so the overlap is visible and fixable.
//
// A pull request to a release branch can therefore never silently follow a
// looser main-branch stream: its own stream decides, and anything the
// declaration does not pin down fails closed (#28729 "What could go
// wrong"). An issue has no base branch and follows no stream; callers pass
// the base of a change request only.
func (p *Profile) StreamFor(base string) StreamResolution {
	if p == nil || len(p.Streams) == 0 {
		return StreamResolution{Reason: "the workflow declares no streams"}
	}
	var matched []*Stream
	for i := range p.Streams {
		if streamMatchesBranch(&p.Streams[i], base) {
			matched = append(matched, &p.Streams[i])
		}
	}
	switch len(matched) {
	case 1:
		s := matched[0]
		return StreamResolution{
			Stream:      s,
			Gates:       append([]string(nil), s.Gates...),
			MergeMethod: s.MergeMethod,
			Reason:      "base branch " + base + " follows stream " + s.ID,
		}
	case 0:
		return StreamResolution{
			Gates:     strictestGates(p.Streams),
			Strictest: true,
			Reason:    "base branch " + base + " matches no stream; the strictest rules in the workflow apply",
		}
	default:
		ids := make([]string, len(matched))
		for i, s := range matched {
			ids[i] = s.ID
		}
		return StreamResolution{
			Gates:     strictestGates(p.Streams),
			Strictest: true,
			Reason:    "base branch " + base + " matches streams " + joinIDs(ids) + "; the strictest rules in the workflow apply",
		}
	}
}

// streamMatchesBranch reports whether any of s's branches matches base.
func streamMatchesBranch(s *Stream, base string) bool {
	for _, b := range s.Branches {
		if MatchStreamBranch(b, base) {
			return true
		}
	}
	return false
}

// strictestGates is the union of every stream's gates, in declaration
// order, duplicates dropped: the fail-closed merge rules for a branch no
// single stream owns.
func strictestGates(streams []Stream) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range streams {
		for _, g := range s.Gates {
			if seen[g] {
				continue
			}
			seen[g] = true
			out = append(out, g)
		}
	}
	return out
}

// dedupStreamGates drops repeated gate ids from one stream's list, keeping
// the declared order.
func dedupStreamGates(gates []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range gates {
		if seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out
}

func joinIDs(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += ", "
		}
		out += id
	}
	return out
}
