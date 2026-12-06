package config

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// hivecommons/hive#21829: review.spare_ci_pending parses from both shapes,
// round-trips, validates, and resolves against the lowest provider headroom.
func TestReviewSpareCIPendingYAMLShapesAndAllows(t *testing.T) {
	for _, c := range []struct {
		src      string
		mode     string
		pct      float64
		headroom float64
		allows   bool
	}{
		{src: "{}", mode: "", headroom: 5, allows: true},
		{src: "spare_ci_pending: always", mode: "always", headroom: 5, allows: true},
		{src: "spare_ci_pending: never", mode: "never", headroom: 95, allows: false},
		{src: "spare_ci_pending:\n  when_headroom_above: 40", mode: "when_headroom_above", pct: 40, headroom: 41, allows: true},
		{src: "spare_ci_pending:\n  when_headroom_above: 40", mode: "when_headroom_above", pct: 40, headroom: 40, allows: false},
		{src: "spare_ci_pending:\n  when_headroom_above: 40", mode: "when_headroom_above", pct: 40, headroom: 9, allows: false},
		// No provider reading: hold rather than spend.
		{src: "spare_ci_pending:\n  when_headroom_above: 40", mode: "when_headroom_above", pct: 40, headroom: -1, allows: false},
	} {
		var rc ReviewConfig
		if err := yaml.Unmarshal([]byte(c.src), &rc); err != nil {
			t.Fatalf("%q: %v", c.src, err)
		}
		if err := rc.ValidateSpareCIPending(); err != nil {
			t.Fatalf("%q: validate: %v", c.src, err)
		}
		gotMode := ""
		if rc.SpareCIPending != nil {
			gotMode = rc.SpareCIPending.Mode
			if rc.SpareCIPending.HeadroomAbovePct != c.pct {
				t.Fatalf("%q: pct = %v, want %v", c.src, rc.SpareCIPending.HeadroomAbovePct, c.pct)
			}
		}
		if gotMode != c.mode {
			t.Fatalf("%q: mode = %q, want %q", c.src, gotMode, c.mode)
		}
		if got := rc.SpareCIPendingAllows(c.headroom); got != c.allows {
			t.Fatalf("%q at headroom %v: allows = %v, want %v", c.src, c.headroom, got, c.allows)
		}

		out, err := yaml.Marshal(rc)
		if err != nil {
			t.Fatalf("%q: marshal: %v", c.src, err)
		}
		var back ReviewConfig
		if err := yaml.Unmarshal(out, &back); err != nil {
			t.Fatalf("%q: re-read %s: %v", c.src, out, err)
		}
		if back.SpareCIPendingAllows(c.headroom) != c.allows {
			t.Fatalf("%q: YAML round trip changed the decision: %s", c.src, out)
		}
		if c.mode == "" && strings.Contains(string(out), "spare_ci_pending") {
			t.Fatalf("unset value written out: %s", out)
		}
	}
}

func TestReviewSpareCIPendingRejectsBadValues(t *testing.T) {
	for _, src := range []string{
		"spare_ci_pending: sometimes",
		"spare_ci_pending:\n  when_headroom_above: 100",
		"spare_ci_pending:\n  when_headroom_above: -1",
	} {
		var rc ReviewConfig
		if err := yaml.Unmarshal([]byte(src), &rc); err != nil {
			continue
		}
		if err := rc.ValidateSpareCIPending(); err == nil {
			t.Fatalf("%q: accepted", src)
		}
	}
	var rc ReviewConfig
	if err := yaml.Unmarshal([]byte("spare_ci_pending:\n  other: 1"), &rc); err == nil {
		t.Fatal("object without when_headroom_above accepted")
	}
}

func TestReviewSpareCIPendingJSONShapes(t *testing.T) {
	var s ReviewSpareCIPending
	if err := json.Unmarshal([]byte(`{"when_headroom_above": 25}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Mode != ReviewSpareCIPendingWhenHeadroomAbove || s.HeadroomAbovePct != 25 {
		t.Fatalf("object: %+v", s)
	}
	b, err := json.Marshal(s)
	if err != nil || string(b) != `{"when_headroom_above":25}` {
		t.Fatalf("marshal object = %s, %v", b, err)
	}
	if err := json.Unmarshal([]byte(`" Never "`), &s); err != nil || s.Mode != ReviewSpareCIPendingNever {
		t.Fatalf("string: %+v %v", s, err)
	}
	if b, _ := json.Marshal(s); string(b) != `"never"` {
		t.Fatalf("marshal string = %s", b)
	}
}
