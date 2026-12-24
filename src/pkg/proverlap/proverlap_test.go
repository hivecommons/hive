package proverlap

import (
	"reflect"
	"testing"
	"time"
)

func known(path string, ranges ...LineRange) FileChange {
	return FileChange{Path: path, Ranges: ranges, RangesKnown: true}
}

func head(number int, base string, files ...FileChange) Head {
	return Head{Repo: "acme/widget", Number: number, Base: base, SHA: "sha", Files: files}
}

func TestPatchRanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch string
		want  []LineRange
		ok    bool
	}{
		{"one hunk", "@@ -10,4 +10,6 @@ func a() {\n ctx\n-old\n+new", []LineRange{{10, 13}}, true},
		{"two hunks in file order", "@@ -3,2 +3,2 @@\n-a\n+b\n@@ -40,5 +40,9 @@\n+c", []LineRange{{3, 4}, {40, 44}}, true},
		{"insertion has no base lines", "@@ -10,0 +11,2 @@\n+a\n+b", []LineRange{{10, 10}}, true},
		{"count omitted is one line", "@@ -7 +7 @@\n-a\n+b", []LineRange{{7, 7}}, true},
		{"added file", "@@ -0,0 +1,3 @@\n+a", []LineRange{{0, 0}}, true},
		{"no patch", "", nil, false},
		{"text without a hunk header", "Binary files differ", nil, false},
		{"unreadable start", "@@ -x,4 +1,2 @@", nil, false},
		{"unreadable count", "@@ -4,y +1,2 @@", nil, false},
		{"negative count", "@@ -4,-2 +1,2 @@", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PatchRanges(tc.patch)
			if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PatchRanges = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// The three levels: same lines, same file with the lines of one side
// unknown, same file with hunks apart. A pair is reported at its strongest
// level and lists the files behind that level first.
func TestAnalyzeLevels(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20}), known("z.md", LineRange{1, 2})),
		head(2, "v6", known("a.go", LineRange{18, 30}), known("z.md", LineRange{200, 210})),
		head(3, "v6", known("a.go", LineRange{400, 410})),
		head(4, "v6", FileChange{Path: "a.go"}),
		head(5, "v6", known("other.go", LineRange{1, 2})),
	}
	report := Analyze(heads, Options{AdjacentLines: 0})
	level := func(a, b int) string {
		for _, p := range report.PRs[a].Overlaps {
			if p.With == b {
				return p.Level
			}
		}
		return ""
	}
	for _, tc := range []struct {
		a, b int
		want string
	}{{1, 2, LevelLines}, {2, 1, LevelLines}, {1, 3, LevelFile}, {2, 3, LevelFile}, {1, 4, LevelFileUnknown}, {3, 4, LevelFileUnknown}, {1, 5, ""}, {5, 4, ""}} {
		if got := level(tc.a, tc.b); got != tc.want {
			t.Errorf("level(#%d, #%d) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
	pair := report.PRs[1].Overlaps[0]
	if pair.With != 2 || !reflect.DeepEqual(pair.Files, []string{"a.go", "z.md"}) || pair.LevelFiles != 1 {
		t.Fatalf("pair of #1 with #2 = %+v, want a.go (same lines) before z.md, one file at the level", pair)
	}
	if got := report.PRs[5]; got == nil || len(got.Overlaps) != 0 || got.Train != nil {
		t.Fatalf("#5 shares no file and must stand alone, got %+v", got)
	}
}

// AdjacentLines is the gap that still counts as the same lines; negative
// takes the default and zero is a real setting.
func TestAnalyzeAdjacentLines(t *testing.T) {
	heads := []Head{head(1, "v6", known("a.go", LineRange{10, 20})), head(2, "v6", known("a.go", LineRange{23, 30}))}
	for _, tc := range []struct {
		gap  int
		want string
	}{{0, LevelFile}, {2, LevelFile}, {3, LevelLines}, {-1, LevelLines}} {
		report := Analyze(heads, Options{AdjacentLines: tc.gap})
		if got := report.PRs[1].Overlaps[0].Level; got != tc.want {
			t.Errorf("gap %d: level = %q, want %q", tc.gap, got, tc.want)
		}
	}
	touching := []Head{head(1, "v6", known("a.go", LineRange{10, 20})), head(2, "v6", known("a.go", LineRange{20, 30}))}
	if got := Analyze(touching, Options{AdjacentLines: 0}).PRs[2].Overlaps[0].Level; got != LevelLines {
		t.Fatalf("hunks that share line 20 = %q, want %q", got, LevelLines)
	}
	apart := []Head{head(1, "v6", known("a.go", LineRange{30, 40})), head(2, "v6", known("a.go", LineRange{1, 5}, LineRange{60, 70}))}
	if got := Analyze(apart, Options{AdjacentLines: 0}).PRs[1].Overlaps[0].Level; got != LevelFile {
		t.Fatalf("a hunk between two others = %q, want %q", got, LevelFile)
	}
}

// Pull requests on different bases never relate, whatever they change.
func TestAnalyzeKeepsBasesApart(t *testing.T) {
	report := Analyze([]Head{head(1, "v6", known("a.go", LineRange{1, 9})), head(2, "v7", known("a.go", LineRange{1, 9}))}, Options{})
	if len(report.PRs[1].Overlaps) != 0 || len(report.Trains) != 0 {
		t.Fatalf("different bases related: %+v", report)
	}
}

// By default a train holds the pull requests expected to force each other
// to rebase; group_by files also takes the same-file pairs.
func TestAnalyzeGrouping(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{15, 25}), known("b.go", LineRange{1, 5})),
		head(3, "v6", known("b.go", LineRange{2, 3})),
		head(4, "v6", known("a.go", LineRange{900, 910})),
		head(5, "v6", FileChange{Path: "b.go"}),
	}
	report := Analyze(heads, Options{AdjacentLines: 0})
	if len(report.Trains) != 1 || !reflect.DeepEqual(report.Trains[0].Members, []int{1, 2, 3, 5}) || report.Trains[0].ID != "v6#1" {
		t.Fatalf("trains by lines = %+v, want one train v6#1 of 1,2,3,5", report.Trains)
	}
	if report.PRs[4].Train != nil || len(report.PRs[4].Overlaps) != 2 {
		t.Fatalf("#4 shares a.go apart from the others: no train, two overlaps; got %+v", report.PRs[4])
	}
	byFiles := Analyze(heads, Options{AdjacentLines: 0, GroupBy: GroupByFiles})
	if len(byFiles.Trains) != 1 || len(byFiles.Trains[0].Members) != 5 {
		t.Fatalf("trains by files = %+v, want all five in one", byFiles.Trains)
	}
	seat := report.PRs[3].Train
	if seat == nil || seat.Position != 3 || seat.Size != 4 || !reflect.DeepEqual(seat.Members, []int{1, 2, 3, 5}) {
		t.Fatalf("seat of #3 = %+v", seat)
	}
}

// A train is ordered ready first, then priority, then oldest, then number,
// and each member names whose merge makes it rebase and whom it forces.
func TestAnalyzeOrderAndRebasePrediction(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
		head(3, "v6", known("a.go", LineRange{11, 13})),
		head(4, "v6", FileChange{Path: "a.go"}),
		head(5, "v6", known("a.go", LineRange{15, 16})),
	}
	standing := map[int]Standing{
		1: {CreatedAt: t0},                                       // oldest, ordinary
		2: {CreatedAt: t0.Add(2 * time.Hour), Ready: true},       // newest but ready
		3: {CreatedAt: t0.Add(time.Hour), Priority: 1},           // priority
		4: {CreatedAt: t0.Add(30 * time.Minute)},                 // ordinary, younger than #1
		5: {CreatedAt: t0.Add(30 * time.Minute), AuthorKind: ""}, // same age as #4, higher number
	}
	report := Analyze(heads, Options{AdjacentLines: 0, Standing: func(n int) Standing { return standing[n] }})
	want := []int{2, 3, 1, 4, 5}
	if len(report.Trains) != 1 || !reflect.DeepEqual(report.Trains[0].Members, want) {
		t.Fatalf("order = %+v, want %v (ready, priority, oldest, number)", report.Trains, want)
	}
	first := report.PRs[2]
	if len(first.RebaseAfter) != 0 || !reflect.DeepEqual(first.ForcesRebaseOf, []int{3, 1}) {
		t.Fatalf("front #2: rebase_after %v forces %v, want none and [3 1]", first.RebaseAfter, first.ForcesRebaseOf)
	}
	third := report.PRs[1]
	if !reflect.DeepEqual(third.RebaseAfter, []int{2, 3}) || !reflect.DeepEqual(third.ForcesRebaseOf, []int{5}) || len(third.MayRebaseAfter) != 0 {
		t.Fatalf("#1: rebase_after %v forces %v may %v", third.RebaseAfter, third.ForcesRebaseOf, third.MayRebaseAfter)
	}
	unknown := report.PRs[4]
	if !reflect.DeepEqual(unknown.MayRebaseAfter, []int{2, 3, 1}) || len(unknown.RebaseAfter) != 0 || len(unknown.ForcesRebaseOf) != 0 {
		t.Fatalf("#4 (lines unknown): may %v rebase_after %v forces %v", unknown.MayRebaseAfter, unknown.RebaseAfter, unknown.ForcesRebaseOf)
	}
	// #5 and #2 do not touch (15-16 against 12-14): only #1 ahead forces it.
	if last := report.PRs[5]; !reflect.DeepEqual(last.RebaseAfter, []int{1}) {
		t.Fatalf("#5 rebase_after = %v, want [1]", last.RebaseAfter)
	}
	// Without standing the order is by number, and a zero creation time
	// trails a known one.
	plain := Analyze(heads, Options{AdjacentLines: 0})
	if !reflect.DeepEqual(plain.Trains[0].Members, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("order without standing = %v", plain.Trains[0].Members)
	}
	dated := Analyze(heads[:2], Options{AdjacentLines: 0, Standing: func(n int) Standing {
		if n == 2 {
			return Standing{CreatedAt: t0}
		}
		return Standing{}
	}})
	if !reflect.DeepEqual(dated.Trains[0].Members, []int{2, 1}) {
		t.Fatalf("a dated pull request leads an undated one, got %v", dated.Trains[0].Members)
	}
}

// A later entry for the same pull request replaces the earlier one, and
// blank or repeated paths are ignored.
func TestAnalyzeInputHygiene(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{1, 2})),
		head(1, "v6", known("b.go", LineRange{1, 2}), known("b.go", LineRange{50, 60}), known(" ", LineRange{1, 2})),
		head(2, "v6", known("b.go", LineRange{2, 3}), known(" ", LineRange{1, 2})),
		head(0, "v6", known("b.go", LineRange{2, 3})),
	}
	heads[1].Truncated = true
	report := Analyze(heads, Options{AdjacentLines: 0})
	if len(report.PRs) != 2 || !report.PRs[1].Truncated {
		t.Fatalf("PRs = %+v, want #1 (truncated) and #2", report.PRs)
	}
	pair := report.PRs[2].Overlaps
	if len(pair) != 1 || !reflect.DeepEqual(pair[0].Files, []string{"b.go"}) || pair[0].Level != LevelLines {
		t.Fatalf("#2 overlaps = %+v, want b.go at same-lines only", pair)
	}
}

// The consolidation signal: counts, the issues and author kind every member
// shares, and the two reasons a train is a candidate.
func TestAnalyzeConsolidation(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20}), known("only1.go", LineRange{1, 1})),
		head(2, "v6", known("a.go", LineRange{12, 14}), known("b.go", LineRange{5, 9})),
		head(3, "v6", known("b.go", LineRange{6, 7}), known("a.go", LineRange{500, 501})),
	}
	facts := map[int]Standing{
		1: {Issues: []int{7, 7, 9}, AuthorKind: "clanker"},
		2: {Issues: []int{7}, AuthorKind: "clanker"},
		3: {Issues: []int{7, 9, 0}, AuthorKind: "clanker"},
	}
	opts := Options{AdjacentLines: 0, Standing: func(n int) Standing { return facts[n] }}
	c := Analyze(heads, opts).Trains[0].Consolidation
	want := Consolidation{Members: 3, Files: 3, SharedFiles: 2, SharedFileSharePct: 66, Pairs: 3, SameLinePairs: 2,
		SameIssues: []int{7}, SameAuthorKind: "clanker", TrialMerge: TrialMergeNotRun, Candidate: true,
		Reasons: []string{ConsolidationSameIssue, ConsolidationSameFiles}}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("consolidation = %+v\nwant %+v", c, want)
	}
	// A higher bar drops the file reason, a different issue the issue reason,
	// a different author kind the kind.
	opts.ConsolidationMinFileSharePct = 67
	if c := Analyze(heads, opts).Trains[0].Consolidation; !reflect.DeepEqual(c.Reasons, []string{ConsolidationSameIssue}) {
		t.Fatalf("at 67%% reasons = %v, want the issue only", c.Reasons)
	}
	opts.ConsolidationMinFileSharePct = 66
	if c := Analyze(heads, opts).Trains[0].Consolidation; len(c.Reasons) != 2 {
		t.Fatalf("at 66%% reasons = %v, want both", c.Reasons)
	}
	facts[2] = Standing{Issues: []int{8}, AuthorKind: "human"}
	c = Analyze(heads, opts).Trains[0].Consolidation
	if c.Candidate || len(c.Reasons) != 0 || len(c.SameIssues) != 0 || c.SameAuthorKind != "" {
		t.Fatalf("mixed issue and author kind must not be a candidate: %+v", c)
	}
	// Unknown author kinds are not "the same kind".
	if c := Analyze(heads, Options{AdjacentLines: 0}).Trains[0].Consolidation; c.Candidate || c.SameAuthorKind != "" {
		t.Fatalf("no facts must not be a candidate: %+v", c)
	}
}

// Trains are the connected components of the grouping relation: disjoint
// file sets make separate trains, a pull request that bridges two joins
// them under the lower id, and when the bridge leaves they are two again.
func TestAnalyzeSeveralTrainsBridgeAndSplit(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
		head(3, "v6", known("b.go", LineRange{10, 20})),
		head(4, "v6", known("b.go", LineRange{12, 14})),
		head(5, "v6", known("c.go", LineRange{1, 2})),
	}
	report := Analyze(heads, Options{AdjacentLines: 0})
	if len(report.Trains) != 2 || report.Trains[0].ID != "v6#1" || report.Trains[1].ID != "v6#3" ||
		!reflect.DeepEqual(report.Trains[0].Members, []int{1, 2}) || !reflect.DeepEqual(report.Trains[1].Members, []int{3, 4}) {
		t.Fatalf("disjoint file sets = %+v, want trains v6#1 [1 2] and v6#3 [3 4]", report.Trains)
	}
	if report.PRs[5].Train != nil {
		t.Fatalf("an unrelated pull request is in no train, got %+v", report.PRs[5].Train)
	}
	bridge := head(6, "v6", known("a.go", LineRange{13, 13}), known("b.go", LineRange{13, 13}))
	joined := Analyze(append(heads, bridge), Options{AdjacentLines: 0})
	if len(joined.Trains) != 1 || joined.Trains[0].ID != "v6#1" || !reflect.DeepEqual(joined.Trains[0].Members, []int{1, 2, 3, 4, 6}) {
		t.Fatalf("bridged = %+v, want one train v6#1 of 1,2,3,4,6", joined.Trains)
	}
	if again := Analyze(heads, Options{AdjacentLines: 0}); len(again.Trains) != 2 {
		t.Fatalf("after the bridge left = %+v, want two trains again", again.Trains)
	}
	// Trains are listed in the order of their fronts: the train whose front
	// is ready, then of higher priority, comes first.
	second := Analyze(heads, Options{AdjacentLines: 0, Standing: func(n int) Standing {
		return Standing{Ready: n == 4, Priority: map[int]int{2: 1}[n]}
	}})
	if second.Trains[0].ID != "v6#3" || !reflect.DeepEqual(second.Trains[0].Members, []int{4, 3}) || !reflect.DeepEqual(second.Trains[1].Members, []int{2, 1}) {
		t.Fatalf("trains by front = %+v, want v6#3 [4 3] (ready front) before v6#1 [2 1]", second.Trains)
	}
}

// The order's drain property: whenever a train has a ready member, its
// front is ready, whatever the priority and age of the members that are
// not. A front that is not ready therefore never stands before a ready one.
func TestAnalyzeReadyMemberAlwaysFronts(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
		head(3, "v6", known("a.go", LineRange{11, 13})),
	}
	for ready := 1; ready <= 3; ready++ {
		standing := func(n int) Standing {
			if n == ready {
				return Standing{Ready: true, CreatedAt: t0.Add(time.Duration(n) * time.Hour)}
			}
			return Standing{Priority: 5, CreatedAt: t0}
		}
		members := Analyze(heads, Options{AdjacentLines: 0, Standing: standing}).Trains[0].Members
		if members[0] != ready {
			t.Fatalf("ready #%d: order %v, want it first ahead of older priority members", ready, members)
		}
	}
}

// OrdinaryAfter is the starvation guard among a train's not-ready members
// (hivecommons/hive#26260): one ordinary member follows every ordinaryAfter
// priority ones, so an ordinary member still reaches the front of its train
// instead of waiting behind every priority item, while the ready members
// keep their lead whatever the guard says.
func TestAnalyzeOrdinaryAfterStarvationGuard(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
		head(3, "v6", known("a.go", LineRange{11, 13})),
		head(4, "v6", known("a.go", LineRange{15, 16})),
		head(5, "v6", known("a.go", LineRange{10, 12})),
	}
	standing := func(n int) Standing {
		if n == 1 {
			// The one ready member: it fronts whatever the guard says.
			return Standing{Ready: true, CreatedAt: t0.Add(5 * time.Hour)}
		}
		if n == 5 {
			// The ordinary member, the newest of all: a plain sort puts it
			// behind every priority member.
			return Standing{CreatedAt: t0.Add(4*time.Hour + 30*time.Minute)}
		}
		return Standing{Priority: 1, CreatedAt: t0.Add(time.Duration(n) * time.Hour)}
	}
	plain := Analyze(heads, Options{AdjacentLines: 0, Standing: standing})
	if want := []int{1, 2, 3, 4, 5}; !reflect.DeepEqual(plain.Trains[0].Members, want) {
		t.Fatalf("order without the guard = %v, want %v (ready, priority oldest first, ordinary last)", plain.Trains[0].Members, want)
	}
	guarded := Analyze(heads, Options{AdjacentLines: 0, Standing: standing, OrdinaryAfter: 2})
	if want := []int{1, 2, 3, 5, 4}; !reflect.DeepEqual(guarded.Trains[0].Members, want) {
		t.Fatalf("order with ordinary_after 2 = %v, want %v (ready, then one ordinary after every two priority)", guarded.Trains[0].Members, want)
	}
	// The seats follow the guarded order, not the plain sort's.
	if seat := guarded.PRs[5].Train; seat == nil || seat.Position != 4 || seat.Size != 5 {
		t.Fatalf("#5 seat = %+v, want position 4 of 5", seat)
	}
	// Zero keeps the plain sort: every priority member first.
	zero := Analyze(heads, Options{AdjacentLines: 0, Standing: standing, OrdinaryAfter: 0})
	if !reflect.DeepEqual(zero.Trains[0].Members, plain.Trains[0].Members) {
		t.Fatalf("order with ordinary_after 0 = %v, want the plain order %v", zero.Trains[0].Members, plain.Trains[0].Members)
	}
}

// A trial merge's answer replaces the prediction: a measured conflict is
// the strongest level, a measured clean merge lowers the relation to
// same-file, and Pair.Measured says which is which. The measured levels
// order and group a train exactly as the predicted ones do.
func TestAnalyzeTrialMergeLevels(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
		head(3, "v6", known("a.go", LineRange{400, 410})),
	}
	measured := map[[2]int]bool{} // true = conflict, present = measured
	opts := Options{AdjacentLines: 0, TrialMerge: func(a, b int) (bool, bool) {
		if a > b {
			a, b = b, a
		}
		conflict, ok := measured[[2]int{a, b}]
		return conflict, ok
	}}
	report := Analyze(heads, opts)
	pair := func(a, b int) Pair {
		for _, p := range report.PRs[a].Overlaps {
			if p.With == b {
				return p
			}
		}
		t.Fatalf("#%d has no relation with #%d", a, b)
		return Pair{}
	}
	// Nothing measured: the predictions stand, unflagged.
	if p := pair(1, 2); p.Level != LevelLines || p.Measured {
		t.Fatalf("unmeasured pair = %+v, want same-lines estimated", p)
	}
	// A measured conflict upgrades the pair and still forces the rebase.
	measured[[2]int{1, 2}] = true
	report = Analyze(heads, opts)
	if p := pair(1, 2); p.Level != LevelConflict || !p.Measured || p.LevelFiles != len(p.Files) {
		t.Fatalf("conflicting pair = %+v, want conflict measured with the verdict behind every file", p)
	}
	if got := report.PRs[2].RebaseAfter; !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("#2 rebase_after = %v, want [1]", got)
	}
	if got := report.PRs[1].ForcesRebaseOf; !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("#1 forces_rebase_of = %v, want [2]", got)
	}
	if train := report.Trains[0]; len(train.Members) != 2 || train.Consolidation.SameLinePairs != 1 {
		t.Fatalf("train = %+v, want #1 and #2 grouped with the conflict counted as same lines", train)
	}
	// A measured clean merge lowers the same pair to same-file: the exact
	// answer says only a branch update is needed, and the train dissolves.
	measured[[2]int{1, 2}] = false
	report = Analyze(heads, opts)
	if p := pair(1, 2); p.Level != LevelFile || !p.Measured {
		t.Fatalf("clean pair = %+v, want same-file measured", p)
	}
	if len(report.Trains) != 0 || report.PRs[1].Train != nil {
		t.Fatalf("trains = %+v, want none: git merges both", report.Trains)
	}
	if got := report.PRs[2].RebaseAfter; len(got) != 0 {
		t.Fatalf("#2 rebase_after = %v, want none behind a clean merge", got)
	}
}

// TrainTrial fills the train's consolidation signal: clean, conflict, or
// not-run when no trial of that train was made.
func TestAnalyzeTrainTrial(t *testing.T) {
	heads := []Head{
		head(1, "v6", known("a.go", LineRange{10, 20})),
		head(2, "v6", known("a.go", LineRange{12, 14})),
	}
	opts := Options{AdjacentLines: 0}
	if c := Analyze(heads, opts).Trains[0].Consolidation; c.TrialMerge != TrialMergeNotRun {
		t.Fatalf("trial merge = %q, want not-run without a hook", c.TrialMerge)
	}
	opts.TrainTrial = func(members []int) (bool, bool) {
		if !reflect.DeepEqual(members, []int{1, 2}) {
			t.Fatalf("train trial members = %v, want [1 2]", members)
		}
		return false, true
	}
	if c := Analyze(heads, opts).Trains[0].Consolidation; c.TrialMerge != TrialMergeClean {
		t.Fatalf("trial merge = %q, want clean", c.TrialMerge)
	}
	opts.TrainTrial = func([]int) (bool, bool) { return true, true }
	if c := Analyze(heads, opts).Trains[0].Consolidation; c.TrialMerge != TrialMergeConflict {
		t.Fatalf("trial merge = %q, want conflict", c.TrialMerge)
	}
}
