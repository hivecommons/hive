package dashboard

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// workFlowPeopleInputs adds to workFlowTestInputs who did the work: the
// scanner wrote pull request 101 for issue 1 and the hive merged it; alice
// wrote 102 for issue 2 and Bob merged it.
func workFlowPeopleInputs() workFlowInputs {
	in := workFlowTestInputs()
	in.Authored = []ghpkg.PullRequest{{Repo: workFlowTestRepo, Number: 101, HiveAgent: "scanner"}, {Repo: workFlowTestRepo, Number: 102, HiveAgent: workFlowNoAgent}}
	in.Merged = []MergedLedgerEntry{
		{Repo: workFlowTestRepo, Number: 101, MergedBy: MergedByHive},
		{Repo: workFlowTestRepo, Number: 102, Issue: 2, Author: "alice", MergedBy: "Bob"},
	}
	before := in.PRs
	in.PRs = func(repo string, n int) (ghpkg.IssueChurn, bool) {
		if n == 1 {
			return ghpkg.IssueChurn{Merged: []ghpkg.IssuePRRecord{{PRNumber: 101, PRAuthor: "hive-app[bot]"}}}, true
		}
		return before(repo, n)
	}
	return in
}

func workFlowNumbers(dto WorkFlow) string {
	var ns []int
	for _, it := range dto.items {
		ns = append(ns, it.Number)
	}
	slices.Sort(ns)
	var out []string
	for _, n := range ns {
		out = append(out, jsonNumber(n))
	}
	return strings.Join(out, " ")
}

func TestWorkFlowOfPeople(t *testing.T) {
	ask := func(as []string, ids ...string) WorkFlow {
		in := workFlowPeopleInputs()
		in.People, in.As = ids, as
		return buildWorkFlow(in)
	}
	for _, c := range []struct {
		name, want string
		as, ids    []string
	}{
		{"a role that wrote the pull request", "1", nil, []string{"role:scanner"}},
		{"a role that filed", "1 10 11 12 15", nil, []string{"role:guide"}},
		{"a person who wrote the pull request", "2", nil, []string{"person:alice"}},
		{"a person who merged, whatever the case of the login", "2", nil, []string{"person:bob"}},
		{"only in the way asked for", "", []string{workFlowAsFiled}, []string{"person:bob"}},
		{"the hive: its own filings and its merges", "1 13", nil, []string{workFlowPeopleHive}},
		{"the hive's merges alone", "1", []string{workFlowAsMerged}, []string{workFlowPeopleHive}},
		{"a person who filed, a lane label or not", "5 6 7 8 9 16", nil, []string{"person:someone"}},
		{"either of two, each issue once", "1 2 10 11 12 15", nil, []string{"role:guide", "person:alice"}},
	} {
		dto := ask(c.as, c.ids...)
		if got := workFlowNumbers(dto); got != c.want {
			t.Errorf("%s: issues %q, want %q", c.name, got, c.want)
		}
		if n := workFlowSum(dto.Sources); n != dto.Total || workFlowSum(dto.Outcomes) != n || dto.Stages[0].Entered != n {
			t.Errorf("%s: total %d, sources %d, outcomes %d, stages %d", c.name, dto.Total, n, workFlowSum(dto.Outcomes), dto.Stages[0].Entered)
		}
	}
	// The number beside each choice is what choosing it gives.
	for _, as := range [][]string{nil, {workFlowAsFiled}, {workFlowAsWorked}, {workFlowAsMerged}} {
		options := ask(as).PeopleOptions
		if len(options) == 0 {
			t.Fatalf("no options for %v", as)
		}
		for _, o := range options {
			if o.Label == "" || strings.Contains(o.Label, ":") {
				t.Errorf("label of %s = %q", o.ID, o.Label)
			}
			if got := ask(as, o.ID).Total; got != o.Count {
				t.Errorf("%s as %v: offers %d, gives %d", o.ID, as, o.Count, got)
			}
		}
	}
	// Somebody chosen who has nothing here stays on the list.
	if o := ask(nil, "person:nobody").PeopleOptions; !slices.ContainsFunc(o, func(p WorkFlowPerson) bool { return p.ID == "person:nobody" && p.Count == 0 }) {
		t.Errorf("options = %+v", o)
	}
}

// Somebody chosen stays in the picker, however long the list is.
func TestWorkFlowPickerKeepsTheChosen(t *testing.T) {
	in := workFlowPeopleInputs()
	in.People = []string{"person:zz-nobody"}
	know := newWorkFlowRecords(in)
	var placed []workFlowPlaced
	for i := range workFlowPeopleListed + 5 {
		placed = append(placed, workFlowPlaced{people: map[string][]string{workFlowAsFiled: {"person:p" + jsonNumber(i)}}})
	}
	got := know.peopleOptions(placed)
	if len(got) != workFlowPeopleListed+1 || got[len(got)-1].ID != "person:zz-nobody" {
		t.Errorf("%d options, last %+v", len(got), got[len(got)-1])
	}
}

// An end user is only ever one of the end users: the login is not offered.
func TestWorkFlowEndUsersAreOneGroup(t *testing.T) {
	ghpkg.SetEndUserResolver(func(login string) bool { return login == "someone" })
	t.Cleanup(func() { ghpkg.SetEndUserResolver(nil) })
	in := workFlowPeopleInputs()
	in.People = []string{workFlowPeopleEndUsers}
	dto := buildWorkFlow(in)
	if got := workFlowNumbers(dto); got != "5 6 7 8 9 16" {
		t.Errorf("issues of end users = %q", got)
	}
	for _, o := range dto.PeopleOptions {
		if strings.Contains(o.ID+o.Label, "someone") {
			t.Errorf("offers an end user by login: %+v", o)
		}
	}
	in.People = []string{"person:someone"}
	if dto = buildWorkFlow(in); dto.Total != 0 {
		t.Errorf("an end user's login gives %d issues", dto.Total)
	}
}

// What the collector stamped answers when the links are gone, and an issue
// that was still open at the age compared has not been merged by anybody.
func TestWorkFlowPeopleFromStampsAndAtAnAge(t *testing.T) {
	in := workFlowPeopleInputs()
	in.PRs, in.Merged, in.Authored = nil, nil, nil
	key := ghpkg.IssueActivityKey(workFlowTestRepo, 1)
	a := in.Rollup.Issues[key]
	a.Workers, a.MergedBy = []string{"role:scanner", "person:Alice"}, []string{"person:Bob"}
	in.Rollup.Issues[key] = a
	for _, id := range []string{"role:scanner", "person:alice", "person:bob"} {
		in.People = []string{id}
		if got := workFlowNumbers(buildWorkFlow(in)); got != "1" {
			t.Errorf("%s: %q", id, got)
		}
	}
	know := newWorkFlowRecords(in)
	if n := len(know.chosen(know.place(a.CreatedAt, in.Now, a.ClosedAt.Add(-time.Second)))); n != 0 {
		t.Errorf("merged before it closed: %d", n)
	}
	if notes := strings.Join(buildWorkFlow(in).Notes, " "); strings.Contains(notes, "who merged it since") {
		t.Errorf("a window inside the links' reach needs no note: %s", notes)
	}
	if n := workFlowPeopleNotes(in, in.Now.Add(-90*24*time.Hour)); len(n) != 1 {
		t.Errorf("an old window: notes = %v", n)
	}
}

func TestWorkFlowOfAnRFC(t *testing.T) {
	const rfc, parent = 7, "o/r#7"
	inputs := func() workFlowInputs {
		in := workFlowTestInputs()
		set := func(n int, change func(*ghpkg.IssueActivity)) {
			key := ghpkg.IssueActivityKey(workFlowTestRepo, n)
			a := in.Rollup.Issues[key]
			change(&a)
			in.Rollup.Issues[key] = a
		}
		set(rfc, func(a *ghpkg.IssueActivity) { a.Title = "RFC: one thing" })
		set(9, func(a *ghpkg.IssueActivity) { a.Title = "Do as RFC #7 says" })
		set(1, func(a *ghpkg.IssueActivity) { a.Parent = "O/R#7" })
		set(6, func(a *ghpkg.IssueActivity) { a.Parent = parent }) // closed as done, and split:
		set(17, func(a *ghpkg.IssueActivity) { a.Parent = parent })
		// 10 is under 6 by the hive's own record, 11 and 12 are each other's.
		in.Splits = map[string]ghpkg.SplitParent{"o/r#10": {Parent: 6}, "o/r#11": {Parent: 12}, "o/r#12": {Parent: 11}, "o/r#1": {Parent: 900}}
		in.RFCs = map[string]string{"o/r#900": "RFC: watched"}
		in.IsRFC = func(title string, _ []string) bool { return strings.HasPrefix(title, "RFC:") }
		in.Rollup.Facts = issueActivityFacts
		return in
	}
	in := inputs()
	dto := buildWorkFlow(in)
	if len(dto.RFCOptions) != 1 || dto.RFCsUnlinked != 1 {
		t.Fatalf("options = %+v, %d without issues", dto.RFCOptions, dto.RFCsUnlinked)
	}
	o := dto.RFCOptions[0]
	if o.ID != parent || o.Title != "RFC: one thing" || o.Count != 3 || o.Total != 4 || o.FirstOpened == nil || !o.FirstOpened.Equal(in.Now.Add(-3*workFlowTestDay*time.Hour)) {
		t.Errorf("option = %+v", o)
	}
	if slices.ContainsFunc(dto.Outcomes, func(b WorkFlowBand) bool { return b.Key == workFlowOutcomeSplit }) {
		t.Error("the whole chart has no split band")
	}
	in.RFC, in.Compare = parent, true
	dto = buildWorkFlow(in)
	if got := workFlowNumbers(dto); got != "1 6 10" {
		t.Errorf("under the RFC: %q", got)
	}
	if workFlowSum(dto.Sources) != dto.Total || workFlowSum(dto.Outcomes) != dto.Total {
		t.Errorf("does not add up: %+v", dto)
	}
	for _, it := range dto.items {
		if it.Number == 6 && it.outcomeKey != workFlowOutcomeSplit || it.Number == 10 && it.outcomeKey != workFlowOutcomeRedCI {
			t.Errorf("issue %d is %s", it.Number, it.outcomeKey)
		}
	}
	// Both filters at once.
	in.People = []string{"person:someone"}
	if got := workFlowNumbers(buildWorkFlow(in)); got != "6" {
		t.Errorf("under the RFC by one person: %q", got)
	}
	// While the links are being read again, the chart says so.
	in = inputs()
	in.RFC, in.Rollup.Facts = parent, 0
	if notes := strings.Join(buildWorkFlow(in).Notes, " "); !strings.Contains(notes, "which issues belong to which RFC") {
		t.Errorf("notes = %s", notes)
	}
	// Issues nobody touched since before the links were read may lack theirs.
	in = inputs()
	in.RFC, in.Rollup.LinksSince = parent, in.Now
	if notes := strings.Join(buildWorkFlow(in).Notes, " "); !strings.Contains(notes, "nobody has touched since 29 Dec 2026") {
		t.Errorf("notes = %s", notes)
	}
	// A circle of links ends, and does not make an RFC its own sub-issue.
	in.RFC = "o/r#11"
	if got := workFlowNumbers(buildWorkFlow(in)); got != "12" {
		t.Errorf("under 11, whose sub-issue 12 names it back: %q", got)
	}
	in.RFC = "o/r#99"
	if dto = buildWorkFlow(in); dto.Total != 0 {
		t.Errorf("an RFC without issues has %d", dto.Total)
	}
}

func TestParseWorkFlowPeopleAndRFC(t *testing.T) {
	windows := []int{workFlowTestDay}
	parse := func(raw string) (workFlowQuery, error) {
		q, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parseWorkFlowQuery(q, windows, workFlowTestNow)
	}
	a, err := parse("person=person:Alice&person=role:guide&person=person:alice&as=worked&as=filed&rfc=O/R%237")
	if err != nil || strings.Join(a.People, " ") != "person:alice role:guide" || strings.Join(a.As, " ") != "filed worked" || a.RFC != "o/r#7" {
		t.Errorf("parsed %+v, %v", a, err)
	}
	b, err := parse("person=role:guide&person=person:alice&as=filed&as=worked&as=merged&rfc=o/r%237")
	if err != nil || b.As != nil || a.id() == b.id() {
		t.Errorf("all ways = none given, and its own cache entry: %+v, %v", b, err)
	}
	if c, err := parse("as=filed"); err != nil || c.As != nil {
		t.Errorf("a way without people says nothing: %+v, %v", c, err)
	}
	many := "person=person:a&"
	for i := range workFlowMaxPeople {
		many += "person=person:b" + jsonNumber(i) + "&"
	}
	for _, bad := range []string{"person=alice", "person=role:", "person=person:a%20b", "person=role:a&as=wrote", "rfc=7", "rfc=o/r", "rfc=o/r%23x", "rfc=o/r%230", many} {
		if _, err := parse(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
