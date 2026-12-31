package workflowmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

// streamModel is the techdocs fixture with streams declared on it
// (hivecommons/hive#28729), naming gates the model already declares.
func streamModel(t *testing.T) *Model {
	t.Helper()
	m := techdocs(t)
	m.Spec.Streams = []Stream{
		{ID: "main", Branches: []string{"main"}, MergeMethod: StreamMergeSquash},
		{ID: "testing", Branches: []string{"testing"}, MergeMethod: StreamMergeMerge, Gates: []string{"gate-a"}},
		{ID: "lts", Branches: []string{"lts", "release/*"}, MergeMethod: StreamMergeRebase, Gates: []string{"gate-b"}},
	}
	m.Spec.Gates = append(m.Spec.Gates,
		Gate{ID: "gate-a", ReleasedBy: "techdocs-maintainer"},
		Gate{ID: "gate-b", ReleasedBy: "techdocs-maintainer"})
	return m
}

func TestMatchStreamBranch(t *testing.T) {
	cases := []struct {
		pattern, branch string
		want            bool
	}{
		{"main", "main", true},
		{"main", "mainline", false},
		{"main", "Main", false}, // git refnames are case-sensitive
		{"release/*", "release/6", true},
		{"release/*", "release/6.1", true},
		{"release/*", "release", false},
		{"release/*", "releases/6", false},
		{"", "main", false},
		{"*", "anything", false}, // a bare star matches nothing: it is refused at compile
	}
	for _, c := range cases {
		if got := MatchStreamBranch(c.pattern, c.branch); got != c.want {
			t.Errorf("MatchStreamBranch(%q, %q) = %v, want %v", c.pattern, c.branch, got, c.want)
		}
	}
}

func TestStreamForResolution(t *testing.T) {
	p, diags, err := Compile(streamModel(t))
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	if len(p.Streams) != 3 {
		t.Fatalf("compiled streams = %+v", p.Streams)
	}

	// One match: the stream's own gates and merge method.
	res := p.StreamFor("testing")
	if res.Stream == nil || res.Stream.ID != "testing" || res.MergeMethod != StreamMergeMerge {
		t.Fatalf("testing = %+v", res)
	}
	if len(res.Gates) != 1 || res.Gates[0] != "gate-a" || res.Strictest {
		t.Fatalf("testing gates = %+v", res)
	}
	// A pattern match, not only literals.
	if res := p.StreamFor("release/6.1"); res.Stream == nil || res.Stream.ID != "lts" || res.MergeMethod != StreamMergeRebase {
		t.Fatalf("release/6.1 = %+v", res)
	}

	// No match: the strictest rules in the workflow — every stream's
	// gates in declaration order, no merge method — and the reason says
	// so, so a row can show it.
	res = p.StreamFor("scratch")
	if res.Stream != nil || !res.Strictest || res.MergeMethod != "" {
		t.Fatalf("scratch = %+v", res)
	}
	if len(res.Gates) != 2 || res.Gates[0] != "gate-a" || res.Gates[1] != "gate-b" {
		t.Fatalf("strictest gates = %v", res.Gates)
	}
	if !strings.Contains(res.Reason, "scratch") || !strings.Contains(res.Reason, "matches no stream") {
		t.Fatalf("scratch reason = %q", res.Reason)
	}

	// Two matches: the same strictest rules, and the reason names both
	// streams, so the overlap is visible and fixable. The compiler
	// refuses the same branch spelled twice; two patterns that meet only
	// show up here, failing closed.
	m := streamModel(t)
	m.Spec.Streams = append(m.Spec.Streams, Stream{ID: "pinned", Branches: []string{"release/6.x"}, Gates: []string{"gate-a"}})
	p2, _, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	res = p2.StreamFor("release/6.x")
	if res.Stream != nil || !res.Strictest || len(res.Gates) != 2 {
		t.Fatalf("release/6.x = %+v", res)
	}
	if !strings.Contains(res.Reason, "lts") || !strings.Contains(res.Reason, "pinned") || !strings.Contains(res.Reason, "matches streams") {
		t.Fatalf("two-match reason = %q", res.Reason)
	}

	// A workflow that declares no streams resolves nothing and changes no
	// behaviour: the resolution says so and carries no rules.
	plain, _, err := Compile(techdocs(t))
	if err != nil {
		t.Fatal(err)
	}
	res = plain.StreamFor("main")
	if res.Stream != nil || res.Strictest || len(res.Gates) != 0 || res.MergeMethod != "" {
		t.Fatalf("streamless = %+v", res)
	}
	if !strings.Contains(res.Reason, "declares no streams") {
		t.Fatalf("streamless reason = %q", res.Reason)
	}
}

func TestCompileStreams(t *testing.T) {
	// The honest warning, in the gate-not-enforced style (#28682): the
	// resolution is computed and reported, but the evaluator does not
	// read stream merge rules yet (#28660).
	p, diags, err := Compile(streamModel(t))
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	var warned []string
	for _, d := range diags {
		if d.Code == CodeStreamNotEnforced {
			warned = append(warned, d.Subject)
		}
	}
	// Every stream that declares a merge method or gates; the streamless
	// main stream with only a method warns too.
	if len(warned) != 3 || warned[0] != "main" || warned[1] != "testing" || warned[2] != "lts" {
		t.Fatalf("stream-not-enforced subjects = %v (diags %+v)", warned, diags)
	}
	if len(p.Streams) != 3 || p.Streams[1].Gates[0] != "gate-a" {
		t.Fatalf("compiled streams = %+v", p.Streams)
	}

	// A stream that declares neither a method nor gates asks for nothing
	// new and warns about nothing.
	m := techdocs(t)
	m.Spec.Gates = append(m.Spec.Gates, Gate{ID: "gate-a", ReleasedBy: "techdocs-maintainer"})
	m.Spec.Streams = []Stream{{ID: "quiet", Branches: []string{"quiet"}}}
	_, diags, err = Compile(m)
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	for _, d := range diags {
		if d.Code == CodeStreamNotEnforced {
			t.Errorf("quiet stream warned: %+v", d)
		}
	}

	// Duplicate gates inside one stream are collapsed, keeping the order.
	m = techdocs(t)
	m.Spec.Gates = append(m.Spec.Gates, Gate{ID: "gate-a", ReleasedBy: "techdocs-maintainer"}, Gate{ID: "gate-b", ReleasedBy: "techdocs-maintainer"})
	m.Spec.Streams = []Stream{{ID: "s", Branches: []string{"main"}, Gates: []string{"gate-a", "gate-b", "gate-a"}}}
	p, _, err = Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Streams[0].Gates; len(got) != 2 || got[0] != "gate-a" || got[1] != "gate-b" {
		t.Fatalf("deduped gates = %v", got)
	}
}

func TestCompileStreamRefusals(t *testing.T) {
	cases := []struct {
		name    string
		fix     func(m *Model)
		code    string
		subject string
	}{
		{"empty id", func(m *Model) {
			m.Spec.Streams = []Stream{{Branches: []string{"main"}}}
		}, CodeStreamDuplicate, ""},
		{"duplicate id", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"main"}}, {ID: "a", Branches: []string{"next"}}}
		}, CodeStreamDuplicate, "a"},
		{"no branches", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a"}}
		}, CodeStreamNoBranches, "a"},
		{"blank branch", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"main", " "}}}
		}, CodeStreamBadBranch, "a  "},
		{"catch-all", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"*"}}}
		}, CodeStreamBadBranch, "a *"},
		{"bad merge method", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"main"}, MergeMethod: "ff-only"}}
		}, CodeStreamBadMethod, "a"},
		{"unknown gate", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"main"}, Gates: []string{"nope"}}}
		}, CodeStreamUnknownGate, "a"},
		{"branch in two streams", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"main"}}, {ID: "b", Branches: []string{"next", "main"}}}
		}, CodeStreamBranchOverlap, "b main"},
		{"pattern in two streams", func(m *Model) {
			m.Spec.Streams = []Stream{{ID: "a", Branches: []string{"release/*"}}, {ID: "b", Branches: []string{"release/*"}}}
		}, CodeStreamBranchOverlap, "b release/*"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := techdocs(t)
			c.fix(m)
			_, diags, err := Compile(m)
			if err == nil {
				t.Fatalf("compiled: %+v", diags)
			}
			for _, d := range diags {
				if d.Code == c.code && d.Subject == c.subject && d.Severity == DiagError {
					return
				}
			}
			t.Fatalf("no %s/%s diagnostic: %+v", c.code, c.subject, diags)
		})
	}
}

// TestStreamsJSONAbsentLeavesModelUnchanged pins the rollback story: a
// model that declares no stream grows no streams key, so its spec hash —
// and with it every published entry, bundle and golden transcript — is
// byte for byte what it was (#28696).
func TestStreamsJSONAbsentLeavesModelUnchanged(t *testing.T) {
	plain := techdocs(t)
	before := plain.Hash()
	b, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\"streams\"") {
		t.Fatalf("streamless model grew a streams key: %s", b)
	}

	// A model with streams round-trips them.
	m := streamModel(t)
	b, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back Model
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&back); err != nil {
		t.Fatal(err)
	}
	if len(back.Spec.Streams) != 3 || back.Spec.Streams[2].MergeMethod != StreamMergeRebase {
		t.Fatalf("round trip lost streams: %+v", back.Spec.Streams)
	}
	if back.Hash() != m.Hash() {
		t.Fatalf("hash moved on round trip: %s -> %s", m.Hash(), back.Hash())
	}
	if plain.Hash() != before {
		t.Fatalf("streamless model's hash moved: %s -> %s", before, plain.Hash())
	}
}
