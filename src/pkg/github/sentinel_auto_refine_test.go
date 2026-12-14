package github

// Tests for opt-in sentinel auto-refinement (hivecommons/hive#22248): off by
// default, N consistent releases means N distinct heads, a hard cap on the
// pairs it may suppress, behavior-class releases never count, and every
// automatic refinement is journaled with its supporting releases and
// revertible.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/sentinel"
)

// autoRefineClient is a client whose release store holds only the seeds.
func autoRefineClient(t *testing.T) *Client {
	t.Helper()
	srv := newSentinelServer(t, &sentinelFixture{})
	t.Cleanup(srv.Close)
	return newTestClient(t, srv, "o", []string{"o/r"})
}

// recordAutoRefineRelease records one release of (path, shape) at head.
func recordAutoRefineRelease(c *Client, number int, head, path, shape string, at time.Time) {
	c.RecordSentinelRelease(SentinelReleaseRecord{
		Repo: "o/r", Number: number, Head: head, Path: path, Shape: shape,
		ReleasedBy: "danathar", At: at, BehaviorAssessed: true,
	})
}

func autoRefineOn() config.SentinelAutoRefine {
	return config.SentinelAutoRefine{Enabled: true}
}

const (
	autoPath  = "web/package.json"
	autoShape = sentinel.ShapePackageJSONScriptsOnly
)

func TestSentinelAutoRefineDefaultOff(t *testing.T) {
	c := autoRefineClient(t)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i, head := range []string{"h1", "h2", "h3", "h4"} {
		recordAutoRefineRelease(c, i+1, head, autoPath, autoShape, at.Add(time.Duration(i)*time.Minute))
	}
	if got := c.ApplySentinelAutoRefine(config.SentinelAutoRefine{}, nil); len(got) != 0 {
		t.Fatalf("auto-refinement must be off by default: %+v", got)
	}
	if got := c.SentinelAutoRefinements(); len(got) != 0 {
		t.Fatalf("nothing may be journaled while off: %+v", got)
	}
	if got := c.sentinelAutoRefineAfterRelease([]SentinelReleaseRecord{{Path: autoPath, Shape: autoShape}}, SentinelSweepOptions{}); len(got) != 0 {
		t.Fatalf("the sweep hook must do nothing while off: %+v", got)
	}

	// Once applied, an automatic refinement reaches the evaluator only
	// while the setting is on: turning it off stops it applying.
	if got := c.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 1 {
		t.Fatalf("enabled auto-refinement must refine the pair: %+v", got)
	}
	if ev := c.sentinelEvaluator(SentinelSweepOptions{}); len(ev.Refinements) != 0 {
		t.Fatalf("disabled policy must not apply journaled refinements: %+v", ev.Refinements)
	}
	confirmed := sentinel.Refinement{Path: "OWNERS", Shape: sentinel.ShapeWorkflowNonPermission}
	ev := c.sentinelEvaluator(SentinelSweepOptions{AutoRefine: autoRefineOn(), Evaluator: sentinel.Config{Refinements: []sentinel.Refinement{confirmed}}})
	if len(ev.Refinements) != 2 || ev.Refinements[0] != confirmed || ev.Refinements[1] != (sentinel.Refinement{Path: autoPath, Shape: autoShape}) {
		t.Fatalf("enabled policy must add the active automatic refinement to the confirmed ones: %+v", ev.Refinements)
	}
}

func TestSentinelAutoRefineCountsDistinctHeads(t *testing.T) {
	c := autoRefineClient(t)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	// Three releases of one head (re-releases across PRs, head case
	// varying) are one consistent release, not three.
	recordAutoRefineRelease(c, 1, "h1", autoPath, autoShape, at)
	recordAutoRefineRelease(c, 2, "h1", autoPath, autoShape, at.Add(time.Minute))
	recordAutoRefineRelease(c, 3, "H1", autoPath, autoShape, at.Add(2*time.Minute))
	recordAutoRefineRelease(c, 4, "h2", autoPath, autoShape, at.Add(3*time.Minute))
	if got := c.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 0 {
		t.Fatalf("two distinct heads must not reach N=3: %+v", got)
	}
	recordAutoRefineRelease(c, 5, "h3", autoPath, autoShape, at.Add(4*time.Minute))
	got := c.ApplySentinelAutoRefine(autoRefineOn(), nil)
	if len(got) != 1 || got[0].Path != autoPath || got[0].Shape != autoShape {
		t.Fatalf("three distinct heads must refine the pair: %+v", got)
	}
	heads := map[string]bool{}
	for _, r := range got[0].Releases {
		heads[strings.ToLower(r.Head)] = true
	}
	if len(got[0].Releases) != 3 || len(heads) != 3 {
		t.Fatalf("the journal must name one supporting release per distinct head: %+v", got[0].Releases)
	}
	// N is configurable.
	c2 := autoRefineClient(t)
	for i, head := range []string{"a", "b", "c"} {
		recordAutoRefineRelease(c2, i+1, head, autoPath, autoShape, at)
	}
	if got := c2.ApplySentinelAutoRefine(config.SentinelAutoRefine{Enabled: true, MinReleases: 4}, nil); len(got) != 0 {
		t.Fatalf("N=4 must not refine on three heads: %+v", got)
	}
	// The seed pairs each have one release: never auto-refined at N=3.
	for _, a := range c.SentinelAutoRefinements() {
		if a.Path != autoPath {
			t.Fatalf("a pair below N was auto-refined: %+v", a)
		}
	}
}

func TestSentinelAutoRefineHardCap(t *testing.T) {
	c := autoRefineClient(t)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	paths := []string{"a/package.json", "b/package.json", "c/package.json"}
	for p, path := range paths {
		for i, head := range []string{"h1", "h2", "h3"} {
			recordAutoRefineRelease(c, p*10+i+1, path+head, path, autoShape, at.Add(time.Duration(i)*time.Minute))
		}
	}
	policy := config.SentinelAutoRefine{Enabled: true, MaxShapes: 2}
	if got := c.ApplySentinelAutoRefine(policy, nil); len(got) != 2 {
		t.Fatalf("the cap must bound the pairs refined: %+v", got)
	}
	if got := c.ApplySentinelAutoRefine(policy, nil); len(got) != 0 {
		t.Fatalf("at the cap nothing more is refined: %+v", got)
	}
	if n := len(c.sentinelReleases.activeAutoRefinements()); n != 2 {
		t.Fatalf("active=%d, want 2", n)
	}
	// A configured cap above the ceiling is clamped to it.
	if got := (config.SentinelAutoRefine{MaxShapes: 10 * config.MaxSentinelAutoRefineShapes}).MaxShapesOrDefault(); got != config.MaxSentinelAutoRefineShapes {
		t.Fatalf("cap=%d", got)
	}
	// Reverting one frees a slot for the pair the cap held back.
	first := c.SentinelAutoRefinements()[0]
	if !c.RevertSentinelAutoRefinement(first.Path, first.Shape, "clubanderson") {
		t.Fatal("revert must find the active refinement")
	}
	got := c.ApplySentinelAutoRefine(policy, nil)
	if len(got) != 1 || got[0].Path == first.Path {
		t.Fatalf("the held-back pair must take the freed slot: %+v", got)
	}
}

func TestSentinelAutoRefineNeverBehaviorClass(t *testing.T) {
	c := autoRefineClient(t)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	// A hold that carried a behavior-class finding next to the refinable
	// sensitive path: recorded for a maintainer's decision, flagged, and
	// never counted toward auto-refinement.
	findings := []sentinel.Finding{
		{Rule: sentinel.RuleSensitivePath, Paths: []string{"discord/package.json"}},
		{Rule: sentinel.RuleSecretExposure, Paths: []string{"discord/bot.js"}},
	}
	files := []sentinel.File{{Path: "discord/package.json", Status: "modified", Patch: releaseScriptsOnlyPatch}}
	for i, head := range []string{"b1", "b2", "b3"} {
		recs := c.noteSentinelRelease("o/r", &gh.PullRequest{Number: gh.Ptr(i + 1)}, findings, files, head, "danathar", at)
		if len(recs) != 1 || !recs[0].BehaviorClass {
			t.Fatalf("a release with a behavior-class finding must be flagged: %+v", recs)
		}
	}
	// Recorded directly too, with a shape that is not refinable.
	for i, head := range []string{"x1", "x2", "x3"} {
		recordAutoRefineRelease(c, 20+i, head, ".github/workflows/ci.yml", "permission widening", at)
	}
	if got := c.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 0 {
		t.Fatalf("behavior-class releases must never auto-refine: %+v", got)
	}
	// Dismissed and maintainer-confirmed pairs are not auto-refined either.
	for i, head := range []string{"d1", "d2", "d3"} {
		recordAutoRefineRelease(c, 30+i, head, "d/package.json", autoShape, at)
		recordAutoRefineRelease(c, 40+i, head, "e/package.json", autoShape, at)
	}
	c.DismissSentinelRefinement("d/package.json", autoShape, "clubanderson")
	confirmed := []sentinel.Refinement{{Path: "e/package.json", Shape: autoShape}}
	if got := c.ApplySentinelAutoRefine(autoRefineOn(), confirmed); len(got) != 0 {
		t.Fatalf("dismissed or confirmed pairs must not auto-refine: %+v", got)
	}
}

func TestSentinelAutoRefineJournalAndRevert(t *testing.T) {
	srv := newSentinelServer(t, &sentinelFixture{})
	defer srv.Close()
	state := filepath.Join(t.TempDir(), "sentinel-releases.json")
	c := newTestClient(t, srv, "o", []string{"o/r"})
	c.SetSentinelReleasesPath(state)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i, head := range []string{"h1", "h2", "h3"} {
		recordAutoRefineRelease(c, i+1, head, autoPath, autoShape, at.Add(time.Duration(i)*time.Minute))
	}
	applied := c.ApplySentinelAutoRefine(autoRefineOn(), nil)
	if len(applied) != 1 {
		t.Fatalf("applied=%+v", applied)
	}

	// The journal survives a restart with its supporting releases.
	c2 := newTestClient(t, srv, "o", []string{"o/r"})
	c2.SetSentinelReleasesPath(state)
	journal := c2.SentinelAutoRefinements()
	if len(journal) != 1 || !journal[0].Active() || journal[0].AppliedAt.IsZero() || len(journal[0].Releases) != 3 {
		t.Fatalf("journal after restart=%+v", journal)
	}
	if ev := c2.sentinelEvaluator(SentinelSweepOptions{AutoRefine: autoRefineOn()}); len(ev.Refinements) != 1 {
		t.Fatalf("the restored refinement must apply: %+v", ev.Refinements)
	}

	// Revert keeps the entry, names who reverted it, and stops it applying.
	if !c2.RevertSentinelAutoRefinement(autoPath, autoShape, "clubanderson") {
		t.Fatal("revert must find the active refinement")
	}
	if c2.RevertSentinelAutoRefinement(autoPath, autoShape, "clubanderson") {
		t.Fatal("a second revert has nothing active to revert")
	}
	journal = c2.SentinelAutoRefinements()
	if len(journal) != 1 || journal[0].Active() || journal[0].RevertedBy != "clubanderson" || journal[0].RevertedAt == nil {
		t.Fatalf("journal after revert=%+v", journal)
	}
	if ev := c2.sentinelEvaluator(SentinelSweepOptions{AutoRefine: autoRefineOn()}); len(ev.Refinements) != 0 {
		t.Fatalf("a reverted refinement must not apply: %+v", ev.Refinements)
	}
	// The same releases never re-apply it; N new releases at distinct
	// heads after the revert do.
	if got := c2.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 0 {
		t.Fatalf("the releases behind a reverted refinement must not re-apply it: %+v", got)
	}
	later := journal[0].RevertedAt.Add(time.Hour)
	for i, head := range []string{"n1", "n2"} {
		recordAutoRefineRelease(c2, 10+i, head, autoPath, autoShape, later)
	}
	if got := c2.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 0 {
		t.Fatalf("two new heads after a revert are not N: %+v", got)
	}
	recordAutoRefineRelease(c2, 12, "n3", autoPath, autoShape, later)
	got := c2.ApplySentinelAutoRefine(autoRefineOn(), nil)
	if len(got) != 1 || len(got[0].Releases) != 3 || got[0].Releases[0].Head != "n1" {
		t.Fatalf("N new heads after the revert must refine again: %+v", got)
	}
	if journal := c2.SentinelAutoRefinements(); len(journal) != 2 || journal[0].Active() || !journal[1].Active() {
		t.Fatalf("journal keeps the reverted entry and adds the new one: %+v", journal)
	}
}

// Records persisted before #22248 carry no behavior_class: unknown, not
// "none". Loaded from such a state file they stay listed for a maintainer's
// decision but never count toward N, while the seeds, whose assessment
// #22233 records, keep counting.
func TestSentinelAutoRefineIgnoresUnassessedLegacyRecords(t *testing.T) {
	srv := newSentinelServer(t, &sentinelFixture{})
	defer srv.Close()
	state := filepath.Join(t.TempDir(), "sentinel-releases.json")
	legacy := `{"records":[
{"repo":"o/r","number":1,"head":"l1","path":"web/package.json","shape":"` + autoShape + `","released_by":"danathar","at":"2026-12-08T09:00:00Z"},
{"repo":"o/r","number":2,"head":"l2","path":"web/package.json","shape":"` + autoShape + `","released_by":"danathar","at":"2026-12-08T09:01:00Z"},
{"repo":"o/r","number":3,"head":"l3","path":"web/package.json","shape":"` + autoShape + `","released_by":"danathar","at":"2026-12-08T09:02:00Z"},
{"repo":"hivecommons/hive","number":22173,"head":"c01691d6fc7cd6ade2c7aeed18bb4bb15868e029","path":"discord/package.json","shape":"` + autoShape + `","released_by":"clubanderson","at":"2026-12-07T22:35:20Z"}
]}`
	if err := os.WriteFile(state, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, srv, "o", []string{"o/r"})
	c.SetSentinelReleasesPath(state)
	if n := len(c.SentinelReleaseRecords()); n != 5 {
		t.Fatalf("legacy records must still load (want 3 + 2 seeds): %d", n)
	}
	if got := c.ApplySentinelAutoRefine(autoRefineOn(), nil); len(got) != 0 {
		t.Fatalf("legacy records without behavior_assessed must not count toward N: %+v", got)
	}
	// The legacy copy of a seed takes on the seed's assessment: with two
	// assessed releases it reaches N=3.
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i, head := range []string{"s1", "s2"} {
		recordAutoRefineRelease(c, 50+i, head, "discord/package.json", autoShape, at)
	}
	got := c.ApplySentinelAutoRefine(autoRefineOn(), nil)
	if len(got) != 1 || got[0].Path != "discord/package.json" {
		t.Fatalf("the seed plus two assessed releases must refine: %+v", got)
	}
}
