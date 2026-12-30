package hivenews

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testWindow() (time.Time, time.Time) {
	start := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	return start, start.Add(24 * time.Hour)
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name   string
		isPR   bool
		title  string
		labels []string
		want   string
	}{
		{"emoji feature", true, "✨ Add Hive News section", nil, KindFeature},
		{"emoji fix", true, "🐛 Fix ledger double count", nil, KindFix},
		{"emoji security", true, "🔒 Patch token leak", nil, KindSecurity},
		{"emoji docs", true, "📖 Document the CLI", nil, KindDocs},
		{"emoji chore", true, "🌱 Bump dependencies", nil, KindUpkeep},
		{"label bug", true, "Rewrite the sweep", []string{"bug"}, KindFix},
		{"label enhancement", false, "Please add a dark mode", []string{"enhancement"}, KindFeature},
		{"label security on issue", false, "Report a problem", []string{"security"}, KindSecurity},
		{"unmarked pr is upkeep", true, "Rewrite the sweep", nil, KindUpkeep},
		{"unmarked issue is a problem", false, "Something is off", nil, KindFix},
	}
	for _, c := range cases {
		if got := Classify(c.isPR, c.title, c.labels); got != c.want {
			t.Errorf("%s: Classify = %q, want %q", c.name, got, c.want)
		}
	}
}

// Every sentence of a plain story must be assembled from the group's own
// counts and repository name: the fact rule slice 1 must hold before any
// model-written wording is added (#28998).
func TestStoryCitesOnlyGroupFacts(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged: []MergedEntry{
			{Repo: "acme/widget", Number: 11, Title: "🐛 Fix the sweep", URL: "https://example/pr/11", MergedAt: start.Add(2 * time.Hour)},
			{Repo: "acme/widget", Number: 12, Title: "🐛 Fix the ledger", URL: "https://example/pr/12", MergedAt: start.Add(3 * time.Hour)},
		},
		Open: []OpenItem{
			{Repo: "acme/widget", Number: 13, Kind: "pr", Title: "🐛 Fix the queue", Labels: []string{"bug"}},
			{Repo: "acme/widget", Number: 7, Kind: "issue", Title: "Sweep skips drafts", CreatedAt: start.Add(time.Hour)},
		},
		Repos:    []Repo{{Name: "acme/widget"}},
		IsPublic: func(string) bool { return true },
	}
	ed := Build(f)
	if len(ed.Stories) != 1 {
		t.Fatalf("stories = %d, want 1 (one repo, one kind): %+v", len(ed.Stories), ed.Stories)
	}
	s := ed.Stories[0]
	if s.Merged != 2 || s.Open != 1 || s.IssuesOpened != 1 {
		t.Errorf("counts = merged %d open %d issues %d, want 2/1/1", s.Merged, s.Open, s.IssuesOpened)
	}
	if len(s.Items) != 4 {
		t.Fatalf("items = %d, want 4 (every item the story covers)", len(s.Items))
	}
	for _, ref := range s.Items {
		if ref.Repo != "acme/widget" || ref.Number <= 0 {
			t.Errorf("item citation must name repo and number, got %+v", ref)
		}
	}
	if s.Headline != "2 fixes merged in acme/widget" {
		t.Errorf("headline = %q", s.Headline)
	}
	wantSummary := "2 pull requests were merged and 1 pull request is still open. 1 new issue opened in the period."
	if s.Summary != wantSummary {
		t.Errorf("summary = %q, want %q", s.Summary, wantSummary)
	}
	if ed.GeneratedFrom != 4 {
		t.Errorf("generated_from = %d, want 4", ed.GeneratedFrom)
	}
	if ed.Lead != s.ID {
		t.Errorf("lead = %q, want the only story %q", ed.Lead, s.ID)
	}
}

func TestBuildGroupsByRepoAndKind(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged: []MergedEntry{
			{Repo: "acme/widget", Number: 1, Title: "✨ One", MergedAt: start},
			{Repo: "acme/gadget", Number: 2, Title: "✨ Two", MergedAt: start},
			{Repo: "acme/widget", Number: 3, Title: "🐛 Three", MergedAt: start},
		},
		IsPublic: func(string) bool { return true },
	}
	ed := Build(f)
	if len(ed.Stories) != 3 {
		t.Fatalf("stories = %d, want 3 (two repos × kinds)", len(ed.Stories))
	}
	// Theme sections: feature first, then fix, in KindOrder.
	if len(ed.Sections) != 2 || ed.Sections[0].Slug != KindFeature || ed.Sections[1].Slug != KindFix {
		t.Fatalf("sections = %+v, want feature then fix", ed.Sections)
	}
	// The lead is the biggest story; with equal weights the tie is broken
	// deterministically by repository name (acme/gadget before acme/widget).
	if ed.Lead != ed.Stories[0].ID {
		t.Errorf("lead %q is not the first story %q", ed.Lead, ed.Stories[0].ID)
	}
}

// Every managed repository is named, also the ones where nothing happened.
func TestBuildNamesEveryManagedRepo(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged:      []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: start}},
		Repos: []Repo{
			{Name: "acme/widget"},
			{Name: "acme/quiet-one", Private: true},
		},
		IsPublic: func(repo string) bool { return repo == "acme/widget" },
	}
	ed := Build(f)
	if len(ed.Repos) != 2 {
		t.Fatalf("repos = %d, want 2 (every managed repository named)", len(ed.Repos))
	}
	// Coverage rows are sorted by repository name, so the quiet one is not
	// necessarily last: find it by name rather than by position.
	var quiet *RepoCoverage
	for i := range ed.Repos {
		if ed.Repos[i].Repo == "acme/quiet-one" {
			quiet = &ed.Repos[i]
		}
	}
	if quiet == nil {
		t.Fatalf("repos = %+v, want acme/quiet-one named", ed.Repos)
	}
	if !quiet.Quiet || !quiet.Private || !quiet.Managed {
		t.Errorf("quiet repo coverage = %+v", *quiet)
	}
	if quiet.Merged != 0 || quiet.OpenPRs != 0 || quiet.IssuesOpened != 0 {
		t.Errorf("quiet repo must have zero counts, got %+v", *quiet)
	}
}

// A repository that appears in the facts but is not managed is still
// covered, and reads as private when no public test is available.
func TestBuildUnmanagedFactRepoIsPrivateByDefault(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged:      []MergedEntry{{Repo: "other/repo", Number: 5, Title: "🐛 Fix", MergedAt: start}},
		IsPublic:    nil, // no test available: private stays private
	}
	ed := Build(f)
	if len(ed.Repos) != 1 {
		t.Fatalf("repos = %d, want 1", len(ed.Repos))
	}
	c := ed.Repos[0]
	if c.Repo != "other/repo" || !c.Private || c.Managed {
		t.Errorf("unmanaged coverage = %+v, want private and unmanaged", c)
	}
}

// The same unmanaged repository reads as public when the public test
// allows it.
func TestBuildUnmanagedFactRepoHonoursPublicTest(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged:      []MergedEntry{{Repo: "other/repo", Number: 5, Title: "🐛 Fix", MergedAt: start}},
		IsPublic:    func(string) bool { return true },
	}
	ed := Build(f)
	if c := ed.Repos[0]; c.Private {
		t.Errorf("a repository the public test allows must not be marked private: %+v", c)
	}
}

// Highlights spread across repositories so one busy repository cannot
// fill the page.
func TestHighlightsSpreadAcrossRepos(t *testing.T) {
	start, end := testWindow()
	var merged []MergedEntry
	for i := 1; i <= 5; i++ {
		merged = append(merged, MergedEntry{Repo: "acme/busy", Number: i, Title: "✨ Feature", MergedAt: start})
	}
	merged = append(merged,
		MergedEntry{Repo: "acme/other", Number: 10, Title: "✨ Feature", MergedAt: start},
		MergedEntry{Repo: "acme/third", Number: 11, Title: "🐛 Fix", MergedAt: start},
	)
	f := Facts{Date: "2026-12-30", WindowStart: start, WindowEnd: end, GeneratedAt: end, Merged: merged,
		IsPublic: func(string) bool { return true }}
	ed := Build(f)
	if len(ed.Highlights) != 2 {
		t.Fatalf("highlights = %v, want the two stories from the other repositories", ed.Highlights)
	}
	perRepo := map[string]int{}
	for _, id := range ed.Highlights {
		perRepo[strings.ToLower(storyByID(ed, id).Repo)]++
	}
	for repo, n := range perRepo {
		if n > 1 {
			t.Errorf("repository %s has %d highlight stories; spread the page across repositories", repo, n)
		}
	}
	if perRepo["acme/busy"] != 0 {
		t.Errorf("the lead's repository must not also fill the highlights: %v", ed.Highlights)
	}
}

func storyByID(ed Edition, id string) Story {
	for _, s := range ed.Stories {
		if s.ID == id {
			return s
		}
	}
	return Story{}
}

// An issue opened before the window, or one whose opening time the record
// does not know, is open work its repository counts, not a story: only
// issues opened in the window are a collected fact.
func TestBuildExcludesIssuesOpenedBeforeWindow(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Open: []OpenItem{
			{Repo: "acme/widget", Number: 2, Kind: "issue", Title: "Old issue", CreatedAt: start.Add(-48 * time.Hour)},
			{Repo: "acme/widget", Number: 4, Kind: "issue", Title: "Unknown-age issue"},
			{Repo: "acme/widget", Number: 3, Kind: "issue", Title: "New issue", CreatedAt: start.Add(time.Hour)},
		},
		Repos:    []Repo{{Name: "acme/widget"}},
		IsPublic: func(string) bool { return true },
	}
	ed := Build(f)
	if len(ed.Stories) != 1 {
		t.Fatalf("stories = %d, want 1 (only the new issue)", len(ed.Stories))
	}
	if ed.Stories[0].IssuesOpened != 1 {
		t.Errorf("issues_opened = %d, want 1", ed.Stories[0].IssuesOpened)
	}
	if ed.Repos[0].OpenIssues != 3 {
		t.Errorf("open_issues = %d, want 3 (coverage counts every open issue)", ed.Repos[0].OpenIssues)
	}
}

// An old issue on its own leaves no empty story: its repository reads
// quiet, with the issue counted as open work.
func TestBuildOldIssueAloneLeavesNoEmptyStory(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Open:        []OpenItem{{Repo: "acme/old", Number: 2, Kind: "issue", Title: "Old issue", CreatedAt: start.Add(-48 * time.Hour)}},
		Repos:       []Repo{{Name: "acme/old"}},
		IsPublic:    func(string) bool { return true },
	}
	ed := Build(f)
	if len(ed.Stories) != 0 {
		t.Fatalf("stories = %d, want 0 (no facts, no story)", len(ed.Stories))
	}
	if len(ed.Repos) != 1 || !ed.Repos[0].Quiet {
		t.Fatalf("repos = %+v, want the managed repository marked quiet", ed.Repos)
	}
	if ed.Repos[0].OpenIssues != 1 {
		t.Errorf("open_issues = %d, want 1", ed.Repos[0].OpenIssues)
	}
}

func TestBuildSingularAndPluralWording(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Merged:      []MergedEntry{{Repo: "acme/one", Number: 1, Title: "🐛 Only fix", MergedAt: start}},
		IsPublic:    func(string) bool { return true },
	}
	ed := Build(f)
	s := ed.Stories[0]
	if s.Headline != "1 fix merged in acme/one" {
		t.Errorf("headline = %q, want singular noun", s.Headline)
	}
	if s.Summary != "1 pull request was merged." {
		t.Errorf("summary = %q, want singular verb", s.Summary)
	}
}

// A story of only open work says so, and its why-it-matters line talks
// about what happens when it merges rather than claiming it landed.
func TestOpenOnlyStoryWording(t *testing.T) {
	start, end := testWindow()
	f := Facts{
		Date:        "2026-12-30",
		WindowStart: start,
		WindowEnd:   end,
		GeneratedAt: end,
		Open:        []OpenItem{{Repo: "acme/wip", Number: 4, Kind: "pr", Title: "✨ WIP feature"}},
		IsPublic:    func(string) bool { return true },
	}
	ed := Build(f)
	s := ed.Stories[0]
	if s.Headline != "1 new feature in progress in acme/wip" {
		t.Errorf("headline = %q", s.Headline)
	}
	if !strings.HasPrefix(s.WhyItMatters, "When this work merges") {
		t.Errorf("why_it_matters = %q, must not claim unfinished work landed", s.WhyItMatters)
	}
}

func TestBuildDeterministic(t *testing.T) {
	start, end := testWindow()
	facts := func() Facts {
		return Facts{
			Date: "2026-12-30", WindowStart: start, WindowEnd: end, GeneratedAt: end,
			Merged: []MergedEntry{
				{Repo: "acme/b", Number: 2, Title: "✨ F", MergedAt: start},
				{Repo: "acme/a", Number: 1, Title: "🐛 F", MergedAt: start},
				{Repo: "acme/a", Number: 3, Title: "🔒 F", MergedAt: start},
			},
			Open:  []OpenItem{{Repo: "acme/c", Number: 9, Kind: "issue", Title: "New", CreatedAt: start.Add(time.Hour)}},
			Repos: []Repo{{Name: "acme/a"}, {Name: "acme/b"}, {Name: "acme/c"}},
		}
	}
	a, err := json.Marshal(Build(facts()))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Build(facts()))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Error("Build is not deterministic for identical facts")
	}
}
