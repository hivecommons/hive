package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStageTrackerPeopleCounts(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	items := []StageTrackerItem{
		// Karibhou's clanker: one PR this week (attributed), one older PR.
		{Repo: "o/r", Number: 1, Kind: "pr", Author: "Karibhou", AuthorKind: authorKindClanker, CreatedAt: &recent,
			attrAgent: "contributor", attrBackend: "claude", attrModel: "claude-opus-5-5"},
		{Repo: "o/r", Number: 2, Kind: "pr", Author: "karibhou", AuthorKind: authorKindClanker, CreatedAt: &old,
			attrBackend: "copilot", attrModel: "gpt-old"},
		// Pat files issues; one this week, one older, and holds a claim
		// taken this week on an issue someone else filed.
		{Repo: "o/r", Number: 3, Kind: "issue", Author: "pat", AuthorKind: authorKindHuman, CreatedAt: &recent},
		{Repo: "o/r", Number: 4, Kind: "issue", Author: "pat", AuthorKind: authorKindHuman, CreatedAt: &old},
		{Repo: "o/r", Number: 5, Kind: "issue", Author: "lee", CreatedAt: &old,
			Claimant: &StageTrackerClaimant{Kind: claimantKindPerson, Login: "pat", Since: &recent, Source: claimantSourceClaimLedger}},
		// A PR whose claimant is read off its author is not a second count.
		{Repo: "o/r", Number: 6, Kind: "pr", Author: "lee", CreatedAt: &old,
			Claimant: &StageTrackerClaimant{Kind: claimantKindPerson, Login: "lee", Source: claimantSourceAuthor}},
		// A hive agent's claim has no login: nobody's count.
		{Repo: "o/r", Number: 7, Kind: "issue", CreatedAt: &old,
			Claimant: &StageTrackerClaimant{Kind: claimantKindHiveAgent, Agent: "scanner", Source: claimantSourceClaimLedger}},
	}
	merged := []MergedLedgerEntry{
		{Repo: "o/r", Number: 10, Author: "KARIBHOU", MergedAt: now.Add(-time.Hour)},
		{Repo: "o/r", Number: 11, Author: "karibhou", MergedAt: old},
		{Repo: "o/r", Number: 12, MergedAt: now},
	}
	registry := func(login string) bool { return strings.EqualFold(login, "lee") }
	people := stageTrackerPeople(items, merged, registry, now)

	k := people["karibhou"]
	if !k.Clanker || k.Kind != authorKindClanker {
		t.Fatalf("karibhou should be a clanker, got %+v", k)
	}
	if k.Backend != "claude" || k.Model != "claude-opus-5-5" || k.Agent != "contributor" {
		t.Errorf("karibhou identity should come from the newest attributed PR, got %q/%q/%q", k.Agent, k.Backend, k.Model)
	}
	if want := (StageTrackerPersonCounts{PRsOpened: 4, PRsMerged: 2}); k.AllTime != want {
		t.Errorf("karibhou all-time = %+v, want %+v", k.AllTime, want)
	}
	if want := (StageTrackerPersonCounts{PRsOpened: 1, PRsMerged: 1}); k.Week != want {
		t.Errorf("karibhou week = %+v, want %+v", k.Week, want)
	}

	p := people["pat"]
	if p.Clanker {
		t.Errorf("pat has no registered clanker: plain human counts, got %+v", p)
	}
	if want := (StageTrackerPersonCounts{IssuesFiled: 2, Claims: 1}); p.AllTime != want {
		t.Errorf("pat all-time = %+v, want %+v", p.AllTime, want)
	}
	if want := (StageTrackerPersonCounts{IssuesFiled: 1, Claims: 1}); p.Week != want {
		t.Errorf("pat week = %+v, want %+v", p.Week, want)
	}

	l := people["lee"]
	if !l.Clanker || l.Kind != authorKindClanker {
		t.Errorf("lee is a registered contributor: clanker, got %+v", l)
	}
	if l.AllTime.Claims != 0 || l.AllTime.PRsOpened != 1 || l.AllTime.IssuesFiled != 1 {
		t.Errorf("lee all-time = %+v, want 1 issue, 1 PR, no claim", l.AllTime)
	}
	if len(people) != 3 {
		t.Errorf("want 3 people (no empty login), got %d: %+v", len(people), people)
	}
}

func TestStageTrackerPeopleNilRegistryAndJSON(t *testing.T) {
	now := time.Now()
	people := stageTrackerPeople([]StageTrackerItem{{Kind: "issue", Author: "@Ada", CreatedAt: &now}}, nil, nil, now)
	a, ok := people["ada"]
	if !ok || a.Login != "Ada" || a.Clanker || a.Week.IssuesFiled != 1 {
		t.Fatalf("want Ada keyed lower-case with one issue this week, got %+v (%v)", a, ok)
	}
	b, err := json.Marshal(StageTrackerResponse{People: people})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"people":{"ada":`, `"week":{"issues_filed":1`, `"all_time":{"issues_filed":1`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("payload %s lacks %s", b, want)
		}
	}
	// Attribution fields stay server-side.
	if strings.Contains(string(peopleTestJSON(t, StageTrackerItem{attrBackend: "claude"})), "claude") {
		t.Error("attribution trailer fields must not ride the item payload")
	}
}

func peopleTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
