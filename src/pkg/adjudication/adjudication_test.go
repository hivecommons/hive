package adjudication

import (
	"slices"
	"strings"
	"testing"
)

const judged = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// clean is a change every fact of which supports an approval.
func clean() Facts {
	return Facts{
		Type: TypeChange, Open: true, Revision: judged,
		ChecksRead: true, Checks: []CheckResult{{Name: "test", State: CheckPassed}, {Name: "tide", State: CheckRunning, Queue: true}},
		RequiredRead: true,
		Review:       Review{Finished: true, Approved: true}, CommitsRead: true, PathsRead: true, Paths: []string{"src/a.go"},
		Author: "sam", AuthorTrusted: true, Level: 6, LevelNeeded: 6,
	}
}

func facts(refusals []Refusal) []Fact {
	var out []Fact
	for _, r := range refusals {
		out = append(out, r.Fact)
	}
	return out
}

func TestCheckLetsACleanApprovalStand(t *testing.T) {
	if got := Check(judged, clean()); len(got) != 0 {
		t.Fatalf("refused a clean change: %v", got)
	}
	issue := Facts{Type: TypeIssue, Open: true, Revision: judged, Level: 5, LevelNeeded: 5}
	if got := Check(judged, issue); len(got) != 0 {
		t.Fatalf("refused a clean issue: %v", got)
	}
}

func TestCheckRefusals(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Facts)
		want Fact
		// says is text the sentence must carry, so it names the fact.
		says string
	}{
		{"unread revision", func(f *Facts) { f.Revision = "" }, FactRevisionUnread, "could not read"},
		{"closed", func(f *Facts) { f.Open = false }, FactClosed, "closed"},
		{"moved", func(f *Facts) { f.Revision = "bbbbbbbbbbbbbbbb" }, FactRevisionMoved, "bbbbbbbbbb"},
		{"checks unread", func(f *Facts) { f.ChecksRead = false }, FactChecksUnread, "could not read the checks"},
		{"no check", func(f *Facts) { f.Checks = nil }, FactNoChecks, "No check"},
		{"only the queue reported", func(f *Facts) { f.Checks = f.Checks[1:] }, FactNoChecks, "No check"},
		{"failed", func(f *Facts) { f.Checks = append(f.Checks, CheckResult{Name: "docs links", State: CheckFailed}) }, FactCheckFailed, "docs links"},
		{"cancelled", func(f *Facts) { f.Checks = append(f.Checks, CheckResult{Name: "coverage", State: CheckCancelled}) }, FactCheckCancelled, "coverage"},
		{"running", func(f *Facts) { f.Checks = append(f.Checks, CheckResult{Name: "shard 4", State: CheckRunning}) }, FactCheckRunning, "shard 4"},
		{"queue status failed", func(f *Facts) { f.Checks[1].State = CheckFailed }, FactCheckFailed, "tide"},
		{"required check not reported", func(f *Facts) { f.RequiredNotReported = []string{"e2e"} }, FactRequiredMissing, "e2e"},
		{"required list unread", func(f *Facts) { f.RequiredRead = false }, FactRequiredUnread, "requires"},
		{"review unfinished", func(f *Facts) { f.Review = Review{} }, FactReviewUnfinished, "not finished"},
		{"review not approved", func(f *Facts) { f.Review.Approved = false }, FactReviewBlocks, "did not approve"},
		{"perspective blocks", func(f *Facts) { f.Review.Approved, f.Review.Blocking = false, []string{"style"} }, FactReviewBlocks, "style"},
		{"defect in an approval", func(f *Facts) { f.Review.Defects = []string{"alert never fires"} }, FactReviewDefect, "alert never fires"},
		{"person asked for changes", func(f *Facts) { f.ChangesRequestedBy = []string{"bob"} }, FactPersonChanges, "bob"},
		{"commits unread", func(f *Facts) { f.CommitsRead = false }, FactCommitsUnread, "commits"},
		{"ai credit", func(f *Facts) { f.AICreditLines = []string{"Assisted-by: SomeTool"} }, FactAICredit, "SomeTool"},
		{"files unread", func(f *Facts) { f.PathsRead = false }, FactPathsUnread, "changed files"},
		{"github workflow", func(f *Facts) { f.Paths = []string{".github/workflows/ci.yml"} }, FactProtectedPath, "ci.yml"},
		{"gitlab pipeline", func(f *Facts) { f.Paths = []string{".gitlab-ci.yml"} }, FactProtectedPath, ".gitlab-ci.yml"},
		{"repository's own path", func(f *Facts) { f.ProtectedPaths, f.Paths = []string{"deploy/**"}, []string{"deploy/x.yaml"} }, FactProtectedPath, "deploy/x.yaml"},
		{"adopters", func(f *Facts) { f.Paths = []string{"docs/Adopters.md"} }, FactAdopters, "docs/Adopters.md"},
		{"kept for a person", func(f *Facts) { f.PersonMerges = "its title marks a breaking change" }, FactPersonMerges, "breaking"},
		{"security alert", func(f *Facts) { f.SecurityAlert = "changes 1 sensitive path(s)" }, FactSecurityAlert, "sensitive"},
		{"red team", func(f *Facts) { f.RedTeam = true }, FactRedTeam, "red-team"},
		{"untrusted author", func(f *Facts) { f.AuthorTrusted = false }, FactAuthorUntrusted, "sam"},
		{"unknown author", func(f *Facts) { f.Author, f.AuthorTrusted = "", false }, FactAuthorUntrusted, "does not know"},
		{"level", func(f *Facts) { f.Level = 5 }, FactLevel, "level 5"},
		{"merging off", func(f *Facts) { f.MergeOff = true }, FactMergeOff, "switched off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := clean()
			tc.edit(&f)
			got := Check(judged, f)
			if !slices.Equal(facts(got), []Fact{tc.want}) {
				t.Fatalf("refusals = %v, want only %s", got, tc.want)
			}
			if !strings.Contains(got[0].Detail, tc.says) {
				t.Fatalf("sentence %q does not name %q", got[0].Detail, tc.says)
			}
		})
	}
}

func TestCheckNamesEveryFact(t *testing.T) {
	f := clean()
	f.Checks = append(f.Checks, CheckResult{Name: "lint", State: CheckFailed}, CheckResult{Name: "coverage", State: CheckCancelled})
	f.Review.Finished = false
	want := []Fact{FactCheckFailed, FactCheckCancelled, FactReviewUnfinished}
	if got := facts(Check(judged, f)); !slices.Equal(got, want) {
		t.Fatalf("facts = %v, want %v", got, want)
	}
}

func TestCheckOnAnIssue(t *testing.T) {
	f := Facts{Type: TypeIssue, Open: true, Revision: judged, Level: 3, LevelNeeded: 5, RedTeam: true}
	if got := facts(Check(judged, f)); !slices.Equal(got, []Fact{FactRedTeam, FactLevel}) {
		t.Fatalf("facts = %v, want the red-team mark and the level", got)
	}
}

func TestRefuseOnlyTouchesApprovals(t *testing.T) {
	why := []Refusal{{FactCheckFailed, "x"}}
	r := Record{Recommendation: Approve, Reason: "Looks right."}
	r.Refuse(why)
	if r.Recommendation != NeedsOwner || r.Requested != Approve || len(r.Refusals) != 1 || r.Reason != "Looks right." {
		t.Fatalf("refused approval = %+v", r)
	}
	h := Record{Recommendation: Hold}
	h.Refuse(why)
	if h.Recommendation != Hold || h.Requested != "" || h.Refusals != nil {
		t.Fatalf("a hold was changed: %+v", h)
	}
}

func TestStandsOnlyAtItsRevision(t *testing.T) {
	r := Record{Type: TypeChange, Revision: judged}
	if !r.Stands(TypeChange, judged) {
		t.Fatal("void at its own revision")
	}
	if r.Stands(TypeChange, "bbbb") || r.Stands(TypeChange, "") || r.Stands(TypeIssue, judged) {
		t.Fatal("stands on another revision, an unknown one or another type")
	}
}

func TestValidate(t *testing.T) {
	good := Record{Repo: "group/sub/project", ID: "!42", Type: "Change", Recommendation: "Approve", Reason: " Fine. ", Note: "dropped", Revision: "r1", Checked: []string{" a ", ""}}
	good.Normalize()
	if err := good.Validate(); err != nil || good.Note != "" || len(good.Checked) != 1 || good.ID != "!42" {
		t.Fatalf("normalized = %+v, err %v", good, err)
	}
	for name, edit := range map[string]func(*Record){
		"no repo": func(r *Record) { r.Repo = "" }, "no id": func(r *Record) { r.ID = "" }, "long id": func(r *Record) { r.ID = strings.Repeat("9", MaxOpaqueLength+1) },
		"type": func(r *Record) { r.Type = "pr" }, "recommendation": func(r *Record) { r.Recommendation = "merge" }, "reason": func(r *Record) { r.Reason = "" },
		"note": func(r *Record) { r.Recommendation = SendBack }, "revision": func(r *Record) { r.Revision = "" },
	} {
		bad := good
		edit(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, bad)
		}
	}
}

// The owner's decision (hivecommons/hive#28793, #28737): these five always need
// the owner. The decision is recorded in #28793 under "What it may never
// change" and restated by #28737; the adjudicator may explain such an item,
// never approve it. They are refusals, not flags beside an approval: do not
// turn one into the other here without a new decision by the owner. The table
// has six rows for the five: a workflow file and a repository's own protected
// path are the second category's two shapes.
func TestFiveThingsAlwaysNeedTheOwner(t *testing.T) {
	for name, edit := range map[string]func(*Facts){
		"sentinel alert":   func(f *Facts) { f.SecurityAlert = "changes a sensitive path" },
		"workflow file":    func(f *Facts) { f.Paths = []string{".github/workflows/ci.yml"} },
		"protected path":   func(f *Facts) { f.ProtectedPaths, f.Paths = []string{"deploy/**"}, []string{"deploy/x.yaml"} },
		"red-team item":    func(f *Facts) { f.RedTeam = true },
		"ADOPTERS change":  func(f *Facts) { f.Paths = []string{"ADOPTERS.md"} },
		"untrusted author": func(f *Facts) { f.AuthorTrusted = false },
	} {
		f := clean()
		edit(&f)
		r := Record{Type: TypeChange, Recommendation: Approve, Revision: judged}
		r.Refuse(Check(judged, f))
		if r.Recommendation != NeedsOwner || r.Requested != Approve || len(r.Refusals) != 1 {
			t.Errorf("%s: stored %q with %v, want an approval turned into needs-owner for this one fact", name, r.Recommendation, r.Refusals)
		}
	}
}

func TestShowWordsTheRecommendation(t *testing.T) {
	r := Record{Recommendation: SendBack}
	shown := r.Show(false)
	if shown.Shadow || shown.Says != "The adjudicator recommends: send it back with a note." {
		t.Fatalf("shown = %+v", shown)
	}
	if shown = (Record{Recommendation: NeedsOwner}).Show(true); !shown.Shadow || shown.Says != "The adjudicator would recommend: the owner decides." {
		t.Fatalf("shadowed = %+v", shown)
	}
	if r.Says != "" || r.Shadow {
		t.Fatal("Show changed the stored record")
	}
}

func TestClipPutsTextOnOneLineAndCutsIt(t *testing.T) {
	if got := clip("a\n  b\t c ", 10); got != "a b c" {
		t.Fatalf("clip = %q, want the text on one line", got)
	}
	cut := clip(strings.Repeat("x", MaxTextRunes+50), MaxTextRunes)
	if len([]rune(cut)) != MaxTextRunes || !strings.HasSuffix(cut, "…") {
		t.Fatalf("clip = %q, want it cut to %d runes with the cut mark", cut, MaxTextRunes)
	}
}

func TestNamesBoundsTheList(t *testing.T) {
	list := []string{"a", "b", "c", "d", "e", "f"}
	if got := names(list); got != "a, b, c, d, e and 1 more" {
		t.Fatalf("names of six = %q", got)
	}
	if got := names(list[:5]); got != "a, b, c, d, e" {
		t.Fatalf("names of five = %q", got)
	}
}

func TestShortShowsTheFirstTen(t *testing.T) {
	if got := short("  abcdefghij  "); got != "abcdefghij" {
		t.Fatalf("short of ten = %q", got)
	}
	if got := short("1234567890abcdef"); got != "1234567890" {
		t.Fatalf("short of sixteen = %q", got)
	}
}
