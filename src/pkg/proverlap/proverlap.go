// Package proverlap compares the heads of a repository's open pull requests
// with each other as soon as each head is known, so a hive can say early
// which pull requests touch the same code and which merge will force which
// other pull request to rebase (hivecommons/hive#26250).
//
// It makes no GitHub call. Its input is one observation per pull-request
// head: the changed paths and, per path, the base-side line ranges of the
// hunks, both of which one `GET /pulls/{n}/files` read carries. The
// comparison is an inverted index from path to the heads that change it, so
// its cost follows the number of changed files, not the number of
// pull-request pairs.
//
// Two heads on the same base are related at one of four levels:
//
//   - LevelConflict: a trial merge says they do not merge. Each head is
//     merged onto the current base tip and the two results are merged with
//     each other (TrialMerger, trialmerge.go); git's answer is exact for
//     textual conflicts. This is the only measured level.
//   - LevelLines: they change the same lines of a file, or lines within
//     Options.AdjacentLines of each other. Git cannot merge both without a
//     conflict, so whichever merges second has to rebase.
//   - LevelFileUnknown: they change the same file and the hunks of at least
//     one side are not known (a binary file, a patch too large for the API to
//     return, a rename's old path). A rebase is possible; nothing here can
//     tell.
//   - LevelFile: they change the same file in hunks that are apart. Git
//     merges both; on a base that requires up-to-date branches the second
//     still needs a branch update, which is not a rebase.
//
// Line ranges are counted against each pull request's own merge base. Two
// pull requests cut from different base commits can therefore be off by the
// lines the base gained between them in that file, which is why LevelLines
// is a prediction and a trial merge (`git merge-tree`) is the only exact
// answer. A pair whose trial merge was made carries Pair.Measured, and a
// trial merge that says the two heads do merge lowers the relation to
// LevelFile with Pair.Measured set: the prediction is then known wrong, not
// unknown.
package proverlap

import (
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Levels of relation between two heads, strongest first.
const (
	// LevelConflict is a trial merge's answer: the two heads, each already
	// merged onto the base tip the trial was made against, do not merge with
	// each other. Only a measurement sets it.
	LevelConflict    = "conflict"
	LevelLines       = "same-lines"
	LevelFileUnknown = "same-file-unknown-lines"
	LevelFile        = "same-file"
)

// Grouping modes: which relations put two pull requests in one train.
const (
	// GroupByLines groups on LevelLines and LevelFileUnknown: the pull
	// requests of one train are expected to force each other to rebase.
	GroupByLines = "lines"
	// GroupByFiles groups on every level, the rule the merge lane's own
	// train uses once pull requests are merge-ready.
	GroupByFiles = "files"
)

// DefaultAdjacentLines is how close two hunks may be before they count as
// the same lines. Git reports a conflict when the changed regions touch;
// three lines is the context git diff shows around a hunk, and a second
// hunk inside that context is the usual near miss.
const DefaultAdjacentLines = 3

// DefaultConsolidationMinFileSharePct is the default share of a train's files
// two or more members must have in common for the train to be reported as a
// consolidation candidate on file overlap alone: half.
const DefaultConsolidationMinFileSharePct = 50

// TrialMergeNotRun is Consolidation.TrialMerge when no trial merge of the
// members together was made. This package compares file lists; a trial
// merge needs the commits.
const TrialMergeNotRun = "not-run"

// TrialMergeClean and TrialMergeConflict are Consolidation.TrialMerge when
// the members were merged together on the local mirror: git merged them, or
// did not.
const (
	TrialMergeClean    = "clean"
	TrialMergeConflict = "conflict"
)

// Reasons a train is reported as a consolidation candidate.
const (
	ConsolidationSameIssue = "same-issue"
	ConsolidationSameFiles = "same-author-kind-and-files"
)

// LineRange is an inclusive range of base-side lines one hunk replaces. A
// pure insertion has Start == End: the line it is inserted after (0 for the
// top of the file, and for a file the pull request adds).
type LineRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// FileChange is one path a head changes.
type FileChange struct {
	Path string `json:"path"`
	// Ranges are the hunks' base-side line ranges, in file order. They mean
	// something only when RangesKnown is true.
	Ranges      []LineRange `json:"ranges,omitempty"`
	RangesKnown bool        `json:"ranges_known,omitempty"`
}

// Head is one observation of a pull request at one head commit.
type Head struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Base   string `json:"base"`
	SHA    string `json:"sha"`
	// Files are the changed paths. Truncated is true when the file list was
	// cut short, so the head may change more than is listed.
	Files      []FileChange `json:"files"`
	Truncated  bool         `json:"truncated,omitempty"`
	ObservedAt time.Time    `json:"observed_at"`
}

// Standing is what the caller knows about a pull request that decides its
// place in a train: Ready (at the merge gate on its current head) leads,
// then the higher Priority, then the older CreatedAt, then the lower number.
type Standing struct {
	Ready     bool
	Priority  int
	CreatedAt time.Time
	// Issues are the issues the pull request closes and AuthorKind the kind
	// of its author. Neither orders a train; both feed the consolidation
	// signal.
	Issues     []int
	AuthorKind string
}

// Options tune Analyze. The zero value takes the documented defaults, except
// AdjacentLines, whose zero is a real setting.
type Options struct {
	// AdjacentLines is the gap, in lines, below which two hunks count as the
	// same lines. Negative means DefaultAdjacentLines; zero means the hunks
	// must touch or intersect.
	AdjacentLines int
	// GroupBy is GroupByLines (the default) or GroupByFiles.
	GroupBy string
	// Standing returns a pull request's standing; nil orders by number.
	Standing func(number int) Standing
	// OrdinaryAfter is the starvation guard among a train's NOT-ready
	// members (hub.priority_items.ordinary_after, hivecommons/hive#26260):
	// how many priority members lead before one ordinary member follows,
	// so an ordinary member still reaches the front while priority items
	// keep arriving. Zero or less keeps the plain sort: every priority
	// member precedes every ordinary one. Ready members lead regardless.
	OrdinaryAfter int
	// ConsolidationMinFileSharePct is the share of a train's files, in
	// percent, that at least two members must change before members by one
	// kind of author count as a consolidation candidate. Zero or less means
	// DefaultConsolidationMinFileSharePct.
	ConsolidationMinFileSharePct int
	// TrialMerge, when set, reports the measured trial merge of two pull
	// requests' heads: conflict is git's answer for the two heads, each
	// already merged onto the base tip the measurement was made against, and
	// ok is false when no trial merge of the pair was made. A pair with a
	// measurement relates at LevelConflict or, when git merged the two,
	// LevelFile, and Pair.Measured says so.
	TrialMerge func(a, b int) (conflict, ok bool)
	// TrainTrial, when set, reports the measured trial merge of one train's
	// members together: conflict is git's answer, ok false when no trial of
	// that train was made. It fills Consolidation.TrialMerge.
	TrainTrial func(members []int) (conflict, ok bool)
}

// Pair is one other pull request a head is related to.
type Pair struct {
	With  int    `json:"with"`
	Level string `json:"level"`
	// Measured is true when Level is a trial merge's answer rather than a
	// prediction from the file lists.
	Measured bool `json:"measured,omitempty"`
	// Files are the shared paths, the ones behind Level first.
	Files []string `json:"files"`
	// LevelFiles is how many of Files are at Level; the rest are shared at a
	// weaker level. A measured pair's verdict covers the whole merge, so for
	// one it is all of them.
	LevelFiles int `json:"level_files"`
}

// Seat is a pull request's place in its train.
type Seat struct {
	// ID names the train while its members change order:
	// "<base>#<lowest member number>".
	ID       string `json:"id"`
	Position int    `json:"position"`
	Size     int    `json:"size"`
	// Members are the train's pull requests in merge order.
	Members []int `json:"members"`
}

// PR is the comparison's result for one pull request.
type PR struct {
	Number int    `json:"number"`
	Base   string `json:"base"`
	SHA    string `json:"sha"`
	// Overlaps are the other open pull requests on the same base this head
	// shares files with, by number.
	Overlaps []Pair `json:"overlaps,omitempty"`
	// Train is nil when no relation of the grouping level ties this pull
	// request to another.
	Train *Seat `json:"train,omitempty"`
	// RebaseAfter are the train members ahead of this one whose merge is
	// expected to make this head conflict (LevelLines, or LevelConflict
	// when a trial merge measured it), in merge order. MayRebaseAfter are
	// those ahead where it cannot be told (LevelFileUnknown).
	RebaseAfter    []int `json:"rebase_after,omitempty"`
	MayRebaseAfter []int `json:"may_rebase_after,omitempty"`
	// ForcesRebaseOf are the members behind this one that its merge is
	// expected to make conflict.
	ForcesRebaseOf []int `json:"forces_rebase_of,omitempty"`
	// Truncated repeats Head.Truncated: the relations listed are a lower
	// bound.
	Truncated bool `json:"truncated,omitempty"`
}

// Train is one group of related pull requests in merge order.
type Train struct {
	ID      string `json:"id"`
	Base    string `json:"base"`
	Members []int  `json:"members"`
	// Consolidation says whether the members look like one change made in
	// several pull requests. It is a signal for a person; nothing acts on it.
	Consolidation Consolidation `json:"consolidation"`
}

// Consolidation is a train's "could this be one pull request" signal.
type Consolidation struct {
	Members int `json:"members"`
	// Files is how many distinct paths the members change between them and
	// SharedFiles how many of those at least two members change;
	// SharedFileSharePct is the second as a percentage of the first.
	Files              int `json:"files"`
	SharedFiles        int `json:"shared_files"`
	SharedFileSharePct int `json:"shared_file_share_pct"`
	// Pairs is how many member pairs share a file and SameLinePairs how many
	// of them change the same lines.
	Pairs         int `json:"pairs"`
	SameLinePairs int `json:"same_line_pairs"`
	// SameIssues are the issues every member closes. SameAuthorKind is the
	// author kind every member has, "" when they differ or it is unknown.
	SameIssues     []int  `json:"same_issues,omitempty"`
	SameAuthorKind string `json:"same_author_kind,omitempty"`
	// TrialMerge is the result of merging every member together onto the
	// base: TrialMergeClean, TrialMergeConflict, or TrialMergeNotRun when
	// no trial of the train was made (Options.TrainTrial, nil here).
	TrialMerge string `json:"trial_merge"`
	// Candidate is true when Reasons is not empty.
	Candidate bool     `json:"candidate"`
	Reasons   []string `json:"reasons,omitempty"`
}

// Report is what Analyze returns for one repository. Trains are ordered by
// their fronts under the same rule that orders the members of one train.
type Report struct {
	PRs    map[int]*PR `json:"prs"`
	Trains []Train     `json:"trains,omitempty"`
}

// levelRank orders levels strongest first.
func levelRank(level string) int {
	switch level {
	case LevelConflict:
		return 0
	case LevelLines:
		return 1
	case LevelFileUnknown:
		return 2
	}
	return 3
}

// rangesRelate reports whether any range of a lies within gap lines of any
// range of b. Both slices are in file order.
func rangesRelate(a, b []LineRange, gap int) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i].End+gap < b[j].Start:
			i++
		case b[j].End+gap < a[i].Start:
			j++
		default:
			return true
		}
	}
	return false
}

// fileLevel is the level at which two changes of the same path relate.
func fileLevel(a, b FileChange, gap int) string {
	if !a.RangesKnown || !b.RangesKnown {
		return LevelFileUnknown
	}
	if rangesRelate(a.Ranges, b.Ranges, gap) {
		return LevelLines
	}
	return LevelFile
}

// groups reports whether a relation at level puts two pull requests in one
// train under mode.
func groups(level, mode string) bool {
	return mode == GroupByFiles || level != LevelFile
}

type pairKey struct{ lo, hi int }

func keyOf(a, b int) pairKey {
	if a > b {
		a, b = b, a
	}
	return pairKey{a, b}
}

type pairFiles struct {
	level    string
	measured bool
	files    map[string]string // path -> level
}

// Analyze compares the heads of one repository. Heads with a different Base
// are never related. A pull request listed twice keeps its last entry.
func Analyze(heads []Head, opts Options) Report {
	gap := opts.AdjacentLines
	if gap < 0 {
		gap = DefaultAdjacentLines
	}
	mode := opts.GroupBy
	if mode != GroupByFiles {
		mode = GroupByLines
	}
	standing := opts.Standing
	if standing == nil {
		standing = func(int) Standing { return Standing{} }
	}
	trialMerge, trainTrial := opts.TrialMerge, opts.TrainTrial
	byNumber := map[int]Head{}
	for _, h := range heads {
		if h.Number > 0 {
			byNumber[h.Number] = h
		}
	}
	numbers := make([]int, 0, len(byNumber))
	for n := range byNumber {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)

	report := Report{PRs: make(map[int]*PR, len(numbers))}
	// The inverted index: base and path to the changes of that path.
	type entry struct {
		number int
		change FileChange
	}
	index := map[string][]entry{}
	var keys []string
	for _, n := range numbers {
		h := byNumber[n]
		report.PRs[n] = &PR{Number: n, Base: h.Base, SHA: h.SHA, Truncated: h.Truncated}
		seen := map[string]bool{}
		for _, f := range h.Files {
			path := strings.TrimSpace(f.Path)
			if path == "" || seen[path] {
				continue
			}
			seen[path] = true
			key := h.Base + "\x00" + path
			if _, ok := index[key]; !ok {
				keys = append(keys, key)
			}
			index[key] = append(index[key], entry{number: n, change: f})
		}
	}
	sort.Strings(keys)

	pairs := map[pairKey]*pairFiles{}
	var pairOrder []pairKey
	for _, key := range keys {
		list := index[key]
		if len(list) < 2 {
			continue
		}
		path := key[strings.IndexByte(key, 0)+1:]
		for i := 0; i < len(list); i++ {
			for j := i + 1; j < len(list); j++ {
				k := keyOf(list[i].number, list[j].number)
				p := pairs[k]
				if p == nil {
					p = &pairFiles{level: LevelFile, files: map[string]string{}}
					pairs[k] = p
					pairOrder = append(pairOrder, k)
				}
				level := fileLevel(list[i].change, list[j].change, gap)
				p.files[path] = level
				if levelRank(level) < levelRank(p.level) {
					p.level = level
				}
			}
		}
	}

	// A measurement replaces the prediction for the pair: conflict is git's
	// answer, and a clean trial merge lowers the relation to LevelFile, the
	// level that says git merges both and only a branch update is needed.
	// The per-path levels stay the prediction; the verdict is the whole
	// heads', not one file's.
	if trialMerge != nil {
		for _, k := range pairOrder {
			if conflict, ok := trialMerge(k.lo, k.hi); ok {
				p := pairs[k]
				p.measured = true
				p.level = LevelFile
				if conflict {
					p.level = LevelConflict
				}
			}
		}
	}

	// Union the pairs that group into trains; the lowest number roots one.
	parent := map[int]int{}
	var find func(int) int
	find = func(n int) int {
		p, ok := parent[n]
		if !ok || p == n {
			return n
		}
		root := find(p)
		parent[n] = root
		return root
	}
	for _, k := range pairOrder {
		p := pairs[k]
		report.PRs[k.lo].Overlaps = append(report.PRs[k.lo].Overlaps, pairOf(k.hi, p))
		report.PRs[k.hi].Overlaps = append(report.PRs[k.hi].Overlaps, pairOf(k.lo, p))
		if !groups(p.level, mode) {
			continue
		}
		if a, b := find(k.lo), find(k.hi); a < b {
			parent[b] = a
		} else if b < a {
			parent[a] = b
		}
	}
	members := map[int][]int{}
	for _, n := range numbers {
		pr := report.PRs[n]
		sort.Slice(pr.Overlaps, func(a, b int) bool { return pr.Overlaps[a].With < pr.Overlaps[b].With })
		members[find(n)] = append(members[find(n)], n)
	}
	level := func(a, b int) string {
		if p := pairs[keyOf(a, b)]; p != nil {
			return p.level
		}
		return ""
	}
	for _, root := range numbers {
		ms := members[root]
		if len(ms) < 2 {
			continue
		}
		sort.SliceStable(ms, func(a, b int) bool { return leads(ms[a], ms[b], standing) })
		ms = arrangeTrainMembers(ms, standing, opts.OrdinaryAfter)
		id := byNumber[root].Base + "#" + strconv.Itoa(root)
		train := Train{ID: id, Base: byNumber[root].Base, Members: append([]int(nil), ms...)}
		train.Consolidation = consolidationOf(ms, byNumber, standing, opts.ConsolidationMinFileSharePct, level, trainTrial)
		report.Trains = append(report.Trains, train)
		for pos, n := range ms {
			pr := report.PRs[n]
			pr.Train = &Seat{ID: id, Position: pos + 1, Size: len(ms), Members: append([]int(nil), ms...)}
			for other, m := range ms {
				switch l := level(n, m); {
				case other < pos && (l == LevelLines || l == LevelConflict):
					pr.RebaseAfter = append(pr.RebaseAfter, m)
				case other < pos && l == LevelFileUnknown:
					pr.MayRebaseAfter = append(pr.MayRebaseAfter, m)
				case other > pos && (l == LevelLines || l == LevelConflict):
					pr.ForcesRebaseOf = append(pr.ForcesRebaseOf, m)
				}
			}
		}
	}
	// Trains compete for shared limits in the order of their fronts.
	sort.SliceStable(report.Trains, func(a, b int) bool {
		return leads(report.Trains[a].Members[0], report.Trains[b].Members[0], standing)
	})
	return report
}

// pairOf builds the Pair one side of a relation reports.
func pairOf(with int, p *pairFiles) Pair {
	out := Pair{With: with, Level: p.level, Measured: p.measured}
	for path := range p.files {
		out.Files = append(out.Files, path)
	}
	sort.Slice(out.Files, func(a, b int) bool {
		ra, rb := levelRank(p.files[out.Files[a]]), levelRank(p.files[out.Files[b]])
		if ra != rb {
			return ra < rb
		}
		return out.Files[a] < out.Files[b]
	})
	if p.measured {
		// The verdict is the whole heads', so every shared file is behind it.
		out.LevelFiles = len(out.Files)
		return out
	}
	for _, path := range out.Files {
		if p.files[path] == p.level {
			out.LevelFiles++
		}
	}
	return out
}

// arrangeTrainMembers applies the starvation guard to a train's members
// once leads has sorted them: the ready members keep their lead, and the
// not-ready tail is arranged by ghpkg.ArrangePriorityItems with
// ordinaryAfter, the one interleave the hand-out lanes use
// (hub.priority_items.ordinary_after, hivecommons/hive#26260), so an
// ordinary member still reaches the front of its train instead of waiting
// behind every priority member. ordinaryAfter <= 0 returns ms as it came:
// the sort already put every priority member first.
func arrangeTrainMembers(ms []int, standing func(int) Standing, ordinaryAfter int) []int {
	cut := 0
	for cut < len(ms) && standing(ms[cut]).Ready {
		cut++
	}
	if cut >= len(ms)-1 || ordinaryAfter <= 0 {
		return ms
	}
	rest := ghpkg.ArrangePriorityItems(ms[cut:], func(n int) bool { return standing(n).Priority > 0 }, ordinaryAfter)
	return append(ms[:cut:cut], rest...)
}

// leads reports whether pull request a merges before b: ready first, then
// the higher priority, then the older, then the lower number.
func leads(a, b int, standing func(int) Standing) bool {
	sa, sb := standing(a), standing(b)
	if sa.Ready != sb.Ready {
		return sa.Ready
	}
	if sa.Priority != sb.Priority {
		return sa.Priority > sb.Priority
	}
	if !sa.CreatedAt.Equal(sb.CreatedAt) {
		if sa.CreatedAt.IsZero() != sb.CreatedAt.IsZero() {
			return !sa.CreatedAt.IsZero()
		}
		return sa.CreatedAt.Before(sb.CreatedAt)
	}
	return a < b
}

// percent is the whole a percentage is counted against.
const percent = 100

// consolidationOf builds a train's consolidation signal. level returns the
// relation between two members, "" when they share no file; trainTrial, when
// not nil, reports the measured trial merge of the members together.
func consolidationOf(members []int, heads map[int]Head, standing func(int) Standing, minSharePct int, level func(a, b int) string, trainTrial func([]int) (bool, bool)) Consolidation {
	if minSharePct <= 0 {
		minSharePct = DefaultConsolidationMinFileSharePct
	}
	out := Consolidation{Members: len(members), TrialMerge: TrialMergeNotRun}
	if trainTrial != nil {
		if conflict, ok := trainTrial(members); ok {
			out.TrialMerge = TrialMergeClean
			if conflict {
				out.TrialMerge = TrialMergeConflict
			}
		}
	}
	touched := map[string]int{}
	for _, n := range members {
		seen := map[string]bool{}
		for _, f := range heads[n].Files {
			if path := strings.TrimSpace(f.Path); path != "" && !seen[path] {
				seen[path] = true
				touched[path]++
			}
		}
	}
	out.Files = len(touched)
	for _, count := range touched {
		if count > 1 {
			out.SharedFiles++
		}
	}
	if out.Files > 0 {
		out.SharedFileSharePct = out.SharedFiles * percent / out.Files
	}
	for i := 0; i < len(members); i++ {
		for j := i + 1; j < len(members); j++ {
			switch level(members[i], members[j]) {
			case "":
			case LevelLines, LevelConflict:
				out.Pairs++
				out.SameLinePairs++
			default:
				out.Pairs++
			}
		}
	}
	issues := map[int]int{}
	kind, sameKind := "", true
	for i, n := range members {
		st := standing(n)
		seen := map[int]bool{}
		for _, issue := range st.Issues {
			if issue > 0 && !seen[issue] {
				seen[issue] = true
				issues[issue]++
			}
		}
		k := strings.TrimSpace(st.AuthorKind)
		if i == 0 {
			kind = k
		} else if k != kind {
			sameKind = false
		}
	}
	for issue, count := range issues {
		if count == len(members) {
			out.SameIssues = append(out.SameIssues, issue)
		}
	}
	sort.Ints(out.SameIssues)
	if sameKind {
		out.SameAuthorKind = kind
	}
	if len(out.SameIssues) > 0 {
		out.Reasons = append(out.Reasons, ConsolidationSameIssue)
	}
	if out.SameAuthorKind != "" && out.SharedFileSharePct >= minSharePct {
		out.Reasons = append(out.Reasons, ConsolidationSameFiles)
	}
	out.Candidate = len(out.Reasons) > 0
	return out
}
