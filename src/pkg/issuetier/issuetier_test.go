package issuetier

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/standby"
)

const completeDraft = `## Current behaviour

The relay retries forever when the repo is archived.

## Wanted behaviour

It stops after the first 410.

## Steps

1. In pkg/github/issue_request_watcher.go:384 treat a 410 as terminal.
2. Return the reason in the result file.

## Tests

Add TestIssueRequestWatcher_ArchivedRepo in pkg/github/issue_request_watcher_test.go and run the package tests.

## Out of scope

Retry tuning for other status codes.
`

func TestMissingPartsFindsEverythingMissingInABareDraft(t *testing.T) {
	got := MissingParts("The relay retries too much. Please make it stop.")
	want := []Part{PartFiles, PartTests, PartOutOfScope}
	if len(got) != len(want) {
		t.Fatalf("MissingParts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("MissingParts = %v, want %v", got, want)
		}
	}
}

func TestMissingPartsPassesACompleteDraft(t *testing.T) {
	if got := MissingParts(completeDraft); len(got) != 0 {
		t.Fatalf("a complete draft is missing %v", got)
	}
}

func TestMissingPartsHeuristics(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		part Part
		want bool // true when the part is found
	}{
		{"path with a directory", "Change src/pkg/a/b.go.", PartFiles, true},
		{"file and line without a directory", "See main.go:12 for the call.", PartFiles, true},
		{"backticked root file", "Update `README.md` too.", PartFiles, true},
		{"prose without a path", "Fix the relay so it stops.", PartFiles, false},
		{"version number is not a file", "Bump to v1.2.3 now.", PartFiles, false},
		{"tests heading", "## Tests\n\nrun them", PartTests, true},
		{"acceptance criteria label", "Acceptance criteria: the result says why.", PartTests, true},
		{"bold how to verify", "**How to verify** run the suite", PartTests, true},
		{"done when label", "- Done when: the queue drains", PartTests, true},
		{"the word test in prose is not a section", "This is a test of patience.", PartTests, false},
		{"numbered label", "4. Tests: run the package tests", PartTests, true},
		{"numbered heading", "## 4. Tests\n\nrun them", PartTests, true},
		{"numbered bold", "**4. Tests**\n\nrun them", PartTests, true},
		{"unit tests heading", "### Unit tests\n\nadd one", PartTests, true},
		{"regression test heading", "## Regression test\n\nadd one", PartTests, true},
		{"regression test label", "Regression test: add one for the 410 case", PartTests, true},
		{"validation heading", "## Validation\n\nrun it", PartTests, true},
		{"success criteria label", "Success criteria: the queue drains", PartTests, true},
		{"tests to add label", "Tests to add: TestRelayStopsOn410", PartTests, true},
		{"regression testing in prose is not a section", "Regression testing is hard to love.", PartTests, false},
		{"out of scope heading", "### Out of scope\n\nnothing", PartOutOfScope, true},
		{"non-goals", "Non-goals: rewriting the relay.", PartOutOfScope, true},
		{"scope without out", "The scope is small.", PartOutOfScope, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missing := MissingParts(tc.body)
			found := true
			for _, p := range missing {
				if p == tc.part {
					found = false
				}
			}
			if found != tc.want {
				t.Fatalf("part %s found = %v, want %v (missing %v)", tc.part, found, tc.want, missing)
			}
		})
	}
}

func TestGuidanceNamesTheTierAndTheChecklist(t *testing.T) {
	for _, tier := range []standby.Tier{standby.T1, standby.T2, standby.T3} {
		g := Guidance(tier)
		if !strings.Contains(g, "FOR A "+tier.String()+" MODEL") {
			t.Errorf("%s guidance does not name the tier:\n%s", tier, g)
		}
		for _, want := range []string{"file:line", "current behaviour", "wanted behaviour", "numbered steps", "tests to add", "how to run or check", "Out of scope", "One task per issue", "--parent"} {
			if !strings.Contains(g, want) {
				t.Errorf("%s guidance is missing %q", tier, want)
			}
		}
		for _, bad := range []string{"\u2014", "\u2013", "\u0040"} {
			if strings.Contains(g, bad) {
				t.Errorf("%s guidance contains %q", tier, bad)
			}
		}
	}
	if Guidance(standby.T1) == Guidance(standby.T3) {
		t.Fatal("the checklist must be scaled to the tier, but T1 and T3 read the same")
	}
	if !strings.Contains(Guidance(standby.T3), "mechanical") {
		t.Fatal("T3 guidance must ask for mechanical steps")
	}
	g := Guidance(standby.T3)
	for _, want := range []string{"gh issue create", "hive-open-issue", "The relay always files the issue", "what is missing for a weaker model", "only when a parent issue already exists", "hive/tracking"} {
		if !strings.Contains(g, want) {
			t.Errorf("guidance is missing %q", want)
		}
	}
	for _, bad := range []string{"split the decision out", "refuse"} {
		if strings.Contains(g, bad) {
			t.Errorf("guidance must not say %q:\n%s", bad, g)
		}
	}
	if got := Guidance(standby.TierUnknown); !strings.Contains(got, "FOR A T3 MODEL") {
		t.Fatalf("an unknown tier must write for T3, the most explicit:\n%s", got)
	}
}

func TestMarkerRoundTripsAndReplaces(t *testing.T) {
	body := WithMarker("Body text.", standby.T2, "scanner")
	tier, lane, ok := ParseMarker(body)
	if !ok || tier != standby.T2 || lane != "scanner" {
		t.Fatalf("ParseMarker = %s, %q, %v from %q", tier, lane, ok, body)
	}
	again := WithMarker(body, standby.T3, "quality")
	if strings.Count(again, "hive:written-for-tier") != 1 {
		t.Fatalf("WithMarker must replace an existing marker:\n%s", again)
	}
	if tier, lane, _ := ParseMarker(again); tier != standby.T3 || lane != "quality" {
		t.Fatalf("replaced marker = %s, %q", tier, lane)
	}
	if got := WithMarker("x", standby.T1, "bad lane<>"); strings.Contains(got, "<>") {
		t.Fatalf("lane must be sanitized: %q", got)
	}
}

func TestMissingNoteNamesTheMissingParts(t *testing.T) {
	if got := MissingNote(nil); got != "" {
		t.Fatalf("nothing missing must add no note, got %q", got)
	}
	got := MissingNote([]Part{PartTests, PartOutOfScope})
	if got != "_Missing for a weaker model: tests, out of scope._" {
		t.Fatalf("MissingNote = %q", got)
	}
}

// The resolver reads the switch, the lane and its floor, and the recent
// observations, and caches the observations.
func TestResolverTargetFor(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{}
	reads := 0
	floors := map[string]standby.Tier{"scanner": standby.T3, "quality": standby.T2}
	r := New(Options{
		Config: func() *config.Config { return cfg },
		Floor:  func(_ *config.Config, lane string) standby.Tier { return floors[lane] },
		Observations: func() ([]standby.TierObservation, bool) {
			reads++
			return []standby.TierObservation{{Tier: standby.T3, At: now.Add(-time.Hour)}}, true
		},
		Now: func() time.Time { return now },
	})
	if r.Enabled() {
		t.Fatal("the switch is off by default")
	}
	cfg.Issues.WriteForFloorTier = true
	if !r.Enabled() {
		t.Fatal("the switch is on")
	}
	if got := r.TargetFor("[scanner] fix it", nil); got.Tier != standby.T3 || got.Lane != "scanner" {
		t.Fatalf("scanner target = %+v, want T3", got)
	}
	if got := r.TargetFor("[quality] fix it", nil); got.Tier != standby.T2 || got.Lane != "quality" {
		t.Fatalf("quality target = %+v, want the T2 floor", got)
	}
	if got := r.TargetFor("no tag here", nil); got.Tier != standby.T3 {
		t.Fatalf("a lane with no floor is not clamped: %+v", got)
	}
	if reads != 1 {
		t.Fatalf("observations read %d times, want the cache to serve them", reads)
	}

	// A source that is not ready yet (the dashboard is not up) is not
	// cached: the next call asks again and picks up the data.
	ready := false
	calls := 0
	r2 := New(Options{
		Config: func() *config.Config { return cfg },
		Observations: func() ([]standby.TierObservation, bool) {
			calls++
			if !ready {
				return nil, false
			}
			return []standby.TierObservation{{Tier: standby.T1, At: now}}, true
		},
		Now: func() time.Time { return now },
	})
	if got := r2.TargetFor("[x] fix", nil); got.Tier != standby.T3 {
		t.Fatalf("not ready: target = %s, want T3", got.Tier)
	}
	ready = true
	if got := r2.TargetFor("[x] fix", nil); got.Tier != standby.T1 || calls != 2 {
		t.Fatalf("after the source is ready: target = %s, calls = %d, want T1 and a second read", got.Tier, calls)
	}
	var nilResolver *Resolver
	if nilResolver.Enabled() {
		t.Fatal("a nil resolver is off")
	}
}

// LaneFloor counts only a floor the owner configured. A lane with no standby
// block has none, and a block whose floor resolves to the implicit T1 default
// clamps nothing either (T1 cannot be told apart from that default once the
// config was saved, and skipping it only makes issues more explicit). T2 and
// T3 floors, which only hive.yaml can set, are covered in pkg/config, the one
// place a test may name the floor's key.
func TestLaneFloorReadsOnlyAConfiguredFloor(t *testing.T) {
	if got := LaneFloor(nil, "quality"); got != standby.TierUnknown {
		t.Fatalf("nil config: %s", got)
	}
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"plain":   {Role: "quality"},
		"standby": {Role: "quality", Standby: &config.StandbyConfig{Enabled: true}},
	}}}
	for _, lane := range []string{"missing", "plain", "standby", ""} {
		if got := LaneFloor(cfg, lane); got != standby.TierUnknown {
			t.Errorf("lane %q: floor = %s, want none", lane, got)
		}
	}
	// With no floor and no data the resolver writes for T3, not the T1
	// standby default.
	cfg.Issues.WriteForFloorTier = true
	r := New(Options{Config: func() *config.Config { return cfg }})
	if got := r.TargetFor("[standby] fix it", nil); got.Tier != standby.T3 || got.Lane != "standby" {
		t.Fatalf("target = %+v, want T3", got)
	}
}
