package configdrift

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"gopkg.in/yaml.v3"
)

// unmarshalHelper parses one layer document the way LoadIntendedForReconcile
// does (no env expansion in these fixtures).
func unmarshalHelper(cfg *config.Config, doc string) error {
	return yaml.Unmarshal([]byte(doc), cfg)
}

// layer builds a LayerSource from raw YAML so the tests read like the files
// they model, carrying the key-presence facts the raw document holds.
func layer(name, path, yaml string) LayerSource {
	var cfg config.Config
	if err := unmarshalHelper(&cfg, yaml); err != nil {
		panic(err)
	}
	presence, err := config.ParseKeyPresence([]byte(yaml))
	if err != nil {
		panic(err)
	}
	return LayerSource{Name: name, Path: path, Config: &cfg, Presence: presence}
}

func live(yaml string) *config.Config {
	var cfg config.Config
	if err := unmarshalHelper(&cfg, yaml); err != nil {
		panic(err)
	}
	return &cfg
}

func TestEvaluateFindsTheIncidentShape(t *testing.T) {
	// The 2027-01-02 shape (hivecommons/hive#29523 section 3): the reviewer
	// autoscale ran at max=1 while every persisted layer said max=5.
	got := Evaluate(
		live("review:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 1\n"),
		[]LayerSource{
			layer("persisted-config", "/data/hive.yaml.runtime", "review:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 5\n"),
			layer("dashboard-overlay", "/data/hive.yaml.dashboard", "review:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 5\n"),
		})
	if len(got) != 1 {
		t.Fatalf("expected exactly the max drift, got %d: %+v", len(got), got)
	}
	d := got[0]
	if d.Field != "review.reviewers.autoscale.max" {
		t.Fatalf("field = %q", d.Field)
	}
	if d.Live != "1" || d.Persisted != "5" {
		t.Fatalf("live/persisted = %q/%q", d.Live, d.Persisted)
	}
	// The overlay is the higher layer, so it is the one named.
	if d.Layer != "dashboard-overlay" || d.Path != "/data/hive.yaml.dashboard" {
		t.Fatalf("layer/path = %q/%q", d.Layer, d.Path)
	}
	if len(d.AlsoSetBy) != 1 || d.AlsoSetBy[0] != "persisted-config" {
		t.Fatalf("also_set_by = %+v", d.AlsoSetBy)
	}
	want := "review.reviewers.autoscale.max: live 1, persisted 5 (dashboard-overlay)"
	if d.Summary() != want {
		t.Fatalf("summary = %q, want %q", d.Summary(), want)
	}
}

func TestEvaluateCleanWhenLiveMatchesLayers(t *testing.T) {
	yaml := "review:\n  reviewers:\n    autoscale:\n      enabled: true\n      min: 2\n      max: 5\nscanner:\n  autoscale:\n    enabled: true\n    max: 3\nmax_agent_replicas: 8\n"
	got := Evaluate(live(yaml), []LayerSource{
		layer("persisted-config", "/data/hive.yaml.runtime", yaml),
		layer("dashboard-overlay", "/data/hive.yaml.dashboard", "review:\n  reviewers:\n    autoscale:\n      max: 5\n"),
	})
	if len(got) != 0 {
		t.Fatalf("expected no drift, got %+v", got)
	}
}

func TestEvaluateEveryReconciledFieldDrifts(t *testing.T) {
	// Each probe must be able to produce a finding: live set, layers unset.
	got := Evaluate(
		live("review:\n  reviewers:\n    autoscale:\n      enabled: true\n      min: 2\n      max: 5\nscanner:\n  autoscale:\n      enabled: true\n      min: 1\n      max: 4\nmax_agent_replicas: 9\n"),
		nil)
	wantFields := Fields()
	if len(got) != len(wantFields) {
		t.Fatalf("expected %d drifts, got %d: %+v", len(wantFields), len(got), got)
	}
	for _, d := range got {
		if d.Layer != "" || d.Path != "" {
			t.Fatalf("no layers carried %q, but layer/path = %q/%q", d.Field, d.Layer, d.Path)
		}
		if d.Persisted != "" {
			t.Fatalf("persisted = %q, want unset", d.Persisted)
		}
		if d.Summary() == "" {
			t.Fatalf("empty summary for %q", d.Field)
		}
	}
}

func TestEvaluateStrippedKeyIsDriftInTheOtherDirection(t *testing.T) {
	// A hand edit to the files that the running config never adopted: the
	// live value is unset while a layer carries 5. A restart would change
	// behaviour, so this is drift too.
	got := Evaluate(
		live(""),
		[]LayerSource{layer("persisted-config", "/data/hive.yaml.runtime", "review:\n  reviewers:\n    autoscale:\n      max: 5\n")})
	if len(got) != 1 || got[0].Field != "review.reviewers.autoscale.max" {
		t.Fatalf("expected the max drift, got %+v", got)
	}
	if got[0].Live != "" || got[0].Persisted != "5" {
		t.Fatalf("live/persisted = %q/%q", got[0].Live, got[0].Persisted)
	}
}

func TestEvaluateEnabledFalseIsUnset(t *testing.T) {
	// enabled is a plain bool, so false and unset are indistinguishable on
	// the wire; both sides read "(unset)" effectively and produce no
	// finding — even though the layer CARRIES the key explicitly.
	got := Evaluate(
		live("review:\n  reviewers:\n    autoscale:\n      enabled: false\n"),
		[]LayerSource{layer("persisted-config", "/data/hive.yaml.runtime", "review:\n  reviewers:\n    autoscale:\n      enabled: false\n")})
	if len(got) != 0 {
		t.Fatalf("expected no drift, got %+v", got)
	}
}

func TestEvaluateOverlayThatTurnsAKeyOffIsNotDrift(t *testing.T) {
	// The #29596 review finding: the primary carries enabled: true and the
	// overlay explicitly turns it off; the boot merge copies the overlay
	// wholesale, so the live config runs false. Resolving the winner by
	// VALUE would skip the overlay (false renders empty) and let the
	// primary's true masquerade as the persisted intent, warning every 15
	// minutes. Key presence must let the overlay win, and the effective
	// comparison reads both sides as off.
	got := Evaluate(
		live("review:\n  reviewers:\n    autoscale:\n      enabled: false\n"),
		[]LayerSource{
			layer("persisted-config", "/primary", "review:\n  reviewers:\n    autoscale:\n      enabled: true\n"),
			layer("dashboard-overlay", "/overlay", "review:\n  reviewers:\n    autoscale:\n      enabled: false\n"),
		})
	if len(got) != 0 {
		t.Fatalf("an overlay that turns a key off must not drift, got %+v", got)
	}
}

func TestEvaluateOverlayTurnedAKeyOffThatLiveStillCarries(t *testing.T) {
	// The same files with the live config still running true (booted before
	// the overlay edit, or the key changed at runtime): that IS drift — a
	// restart would turn the band off — naming the overlay as the winner,
	// the primary in also_set_by, and the persisted value as the literal
	// false the overlay carries.
	got := Evaluate(
		live("review:\n  reviewers:\n    autoscale:\n      enabled: true\n"),
		[]LayerSource{
			layer("persisted-config", "/primary", "review:\n  reviewers:\n    autoscale:\n      enabled: true\n"),
			layer("dashboard-overlay", "/overlay", "review:\n  reviewers:\n    autoscale:\n      enabled: false\n"),
		})
	if len(got) != 1 || got[0].Field != "review.reviewers.autoscale.enabled" {
		t.Fatalf("expected the enabled drift, got %+v", got)
	}
	d := got[0]
	if d.Live != "true" || d.Persisted != "false" {
		t.Fatalf("live/persisted = %q/%q", d.Live, d.Persisted)
	}
	if d.Layer != "dashboard-overlay" || d.Path != "/overlay" {
		t.Fatalf("layer/path = %q/%q", d.Layer, d.Path)
	}
	if len(d.AlsoSetBy) != 1 || d.AlsoSetBy[0] != "persisted-config" {
		t.Fatalf("also_set_by = %+v", d.AlsoSetBy)
	}
	want := "review.reviewers.autoscale.enabled: live true, persisted false (dashboard-overlay)"
	if d.Summary() != want {
		t.Fatalf("summary = %q, want %q", d.Summary(), want)
	}
}

func TestEvaluateExplicitZeroIntWinsByPresence(t *testing.T) {
	// The int twin of the off switch: the overlay explicitly carries max: 0
	// over a primary max: 5. A restart runs the default cap (<=0 reads as
	// the default), and so does a live max left unset — no drift. A live 5
	// against the same files is drift, with the persisted rendered as the
	// literal 0 the overlay carries.
	layers := []LayerSource{
		layer("persisted-config", "/primary", "scanner:\n  autoscale:\n    max: 5\n"),
		layer("dashboard-overlay", "/overlay", "scanner:\n  autoscale:\n    max: 0\n"),
	}
	if got := Evaluate(live("scanner:\n  autoscale:\n    max: 0\n"), layers); len(got) != 0 {
		t.Fatalf("explicit zero against an unset live must not drift, got %+v", got)
	}
	got := Evaluate(live("scanner:\n  autoscale:\n    max: 5\n"), layers)
	if len(got) != 1 || got[0].Field != "scanner.autoscale.max" {
		t.Fatalf("expected the scanner max drift, got %+v", got)
	}
	if got[0].Live != "5" || got[0].Persisted != "0" || got[0].Layer != "dashboard-overlay" {
		t.Fatalf("live/persisted/layer = %q/%q/%q", got[0].Live, got[0].Persisted, got[0].Layer)
	}
}

func TestEvaluateHighestLayerWinsForAttribution(t *testing.T) {
	// The overlay carries 3, the primary 7: the merged intent is 3 (the
	// overlay wins, the boot rule), and the finding names the overlay.
	got := Evaluate(
		live("scanner:\n  autoscale:\n    max: 9\n"),
		[]LayerSource{
			layer("persisted-config", "/primary", "scanner:\n  autoscale:\n    max: 7\n"),
			layer("dashboard-overlay", "/overlay", "scanner:\n  autoscale:\n    max: 3\n"),
		})
	if len(got) != 1 {
		t.Fatalf("expected one drift, got %+v", got)
	}
	if got[0].Persisted != "3" || got[0].Layer != "dashboard-overlay" {
		t.Fatalf("persisted/layer = %q/%q", got[0].Persisted, got[0].Layer)
	}
}

func TestEvaluateAbsentLayerContributesNothing(t *testing.T) {
	// A nil Config is an absent layer, exactly as at boot: only the primary
	// is consulted.
	got := Evaluate(
		live("max_agent_replicas: 4\n"),
		[]LayerSource{
			layer("persisted-config", "/primary", "max_agent_replicas: 6\n"),
			{Name: "dashboard-overlay", Path: "/overlay", Config: nil},
		})
	if len(got) != 1 || got[0].Field != "max_agent_replicas" || got[0].Layer != "persisted-config" {
		t.Fatalf("expected the replica-cap drift from the primary, got %+v", got)
	}
}

func TestSnapshotReplaceAndFindings(t *testing.T) {
	t.Cleanup(func() { Replace(Snapshot{}) })
	if s := Findings(); s.HasDrift() || s.Unknown {
		t.Fatalf("zero snapshot must be clean, got %+v", s)
	}
	Replace(Snapshot{At: time.Now(), Drifts: []Drift{{Field: "f", Live: "1", Persisted: "2", Layer: "l"}}})
	s := Findings()
	if !s.HasDrift() || len(s.Drifts) != 1 {
		t.Fatalf("snapshot = %+v", s)
	}
	if s.Line() == "" {
		t.Fatalf("line must render the drift")
	}
	Replace(Snapshot{Unknown: true, Detail: "reading persisted config: gone"})
	s = Findings()
	if s.HasDrift() {
		t.Fatalf("unknown is not drift")
	}
	if s.Line() != "config drift unknown: reading persisted config: gone" {
		t.Fatalf("line = %q", s.Line())
	}
	Replace(Snapshot{})
	if s := Findings(); s.HasDrift() || s.Unknown {
		t.Fatalf("replace with zero must clear, got %+v", s)
	}
}

func TestCounts(t *testing.T) {
	t.Cleanup(func() { Replace(Snapshot{}) })
	if d, unknown := Counts(); d != 0 || unknown {
		t.Fatalf("counts = %d/%v", d, unknown)
	}
	Replace(Snapshot{Drifts: []Drift{{Field: "a"}, {Field: "b"}}})
	if d, unknown := Counts(); d != 2 || unknown {
		t.Fatalf("counts = %d/%v", d, unknown)
	}
}
