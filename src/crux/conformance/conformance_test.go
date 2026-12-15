package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/conformance"
	"github.com/hivecommons/hive/crux/cruxtest"
)

// cruxTarget builds the baseline target: a real Crux runtime from cruxtest
// with one stopped fixture agent per permission mode. Nothing is started.
func cruxTarget(t *testing.T) conformance.Target {
	t.Helper()
	dir := t.TempDir()
	defs := map[string]config.AgentConfig{
		"conf-advisory":    {Enabled: true, Backend: "claude", Model: "sonnet", Mode: "ADVISORY"},
		"conf-issues-only": {Enabled: true, Backend: "claude", Model: "sonnet", Mode: "ISSUES_ONLY"},
		"conf-writer":      {Enabled: true, Backend: "claude", Model: "sonnet", Mode: "ISSUES_AND_PRS", ClearOnKick: true},
		"conf-merger":      {Enabled: true, Backend: "claude", Model: "sonnet", Mode: "ISSUES_PRS_MERGE"},
	}
	rt := cruxtest.NewRuntime(defs, slog.New(slog.NewTextHandler(io.Discard, nil)),
		crux.ProjectContext{ACMMLevel: 6},
		cruxtest.WithUIDMapPath(filepath.Join(dir, "uid-map.json")))
	rt.SetKickLogDir(filepath.Join(dir, "kick-logs"))

	// The test runs from src/crux/conformance; the declarations are relative
	// to src/crux.
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	return conformance.Target{
		Backend: "crux",
		Runtime: rt,
		Fixtures: conformance.Fixtures{
			Advisory:   "conf-advisory",
			IssuesOnly: "conf-issues-only",
			Writer:     "conf-writer",
			Merger:     "conf-merger",
			Backend:    "claude",
			Model:      "sonnet",
			MergeRepo:  "acme/repo",
		},
		Declarations: conformance.CruxDeclarations(),
		VerifyRef:    conformance.SourceRefVerifier(root),
	}
}

// TestCruxBaseline is the phase-2 baseline run on Crux (hivecommons/hive#24097).
// Run it with -v to print the pass/gap/n/a table. Every priority requirement
// must pass on Crux, the reference implementation: a priority gap here means
// either Crux regressed or its cited evidence moved.
func TestCruxBaseline(t *testing.T) {
	rep := conformance.Run(context.Background(), cruxTarget(t))

	var table strings.Builder
	if err := rep.WriteMarkdown(&table); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + table.String())

	if gaps := rep.Gaps(true); len(gaps) > 0 {
		for _, res := range rep.Results {
			if res.Requirement.Priority && res.Status != conformance.StatusPass {
				t.Errorf("%s: %s: %s", res.Requirement.ID, res.Status, res.Evidence)
			}
		}
	}
	for _, id := range []string{"R12", "R13", "R14"} {
		for _, res := range rep.Results {
			if res.Requirement.ID == id && !strings.HasPrefix(res.Evidence, "probe: ") {
				t.Errorf("%s: want probe evidence on Crux, got %q", id, res.Evidence)
			}
		}
	}
}

func TestCatalogCoversR1ToR52(t *testing.T) {
	reqs := conformance.Requirements()
	if len(reqs) != 52 {
		t.Fatalf("catalog has %d requirements, contract %s has 52", len(reqs), conformance.ContractVersion)
	}
	priority := map[string]bool{}
	for i, r := range reqs {
		if want := fmt.Sprintf("R%d", i+1); r.ID != want {
			t.Errorf("requirement %d is %s, want %s", i, r.ID, want)
		}
		if r.Title == "" || r.Section == "" {
			t.Errorf("%s: missing title or section", r.ID)
		}
		if r.Priority {
			priority[r.ID] = true
		}
	}
	var want []string
	for _, span := range [][2]int{{1, 4}, {10, 14}, {16, 18}, {43, 52}} {
		for n := span[0]; n <= span[1]; n++ {
			want = append(want, fmt.Sprintf("R%d", n))
		}
	}
	if len(priority) != len(want) {
		t.Errorf("priority set has %d requirements, want %d", len(priority), len(want))
	}
	for _, id := range want {
		if !priority[id] {
			t.Errorf("%s should be a priority requirement", id)
		}
	}
	if _, ok := conformance.Lookup("R53"); ok {
		t.Error("Lookup found a requirement the contract does not have")
	}
}

// A backend that brings nothing gets a table of gaps, never a pass.
func TestEmptyTargetIsAllGaps(t *testing.T) {
	rep := conformance.Run(context.Background(), conformance.Target{Backend: "empty"})
	c := rep.Counts()
	if c[conformance.StatusGap] != 52 || c[conformance.StatusPass] != 0 || c[conformance.StatusNA] != 0 {
		t.Fatalf("counts = %v, want 52 gaps", c)
	}
}

func TestDeclarationRules(t *testing.T) {
	ok := func(conformance.Ref) error { return nil }
	bad := func(conformance.Ref) error { return errors.New("gone") }
	ref := []conformance.Ref{{Path: "x.go"}}
	cases := []struct {
		name   string
		decl   conformance.Declaration
		verify func(conformance.Ref) error
		probe  conformance.Probe
		want   conformance.Status
	}{
		{"pass with verified ref", conformance.Declaration{Status: conformance.StatusPass, Refs: ref}, ok, nil, conformance.StatusPass},
		{"pass without refs is not evidence", conformance.Declaration{Status: conformance.StatusPass}, ok, nil, conformance.StatusGap},
		{"pass with no verifier", conformance.Declaration{Status: conformance.StatusPass, Refs: ref}, nil, nil, conformance.StatusGap},
		{"pass whose ref does not verify", conformance.Declaration{Status: conformance.StatusPass, Refs: ref}, bad, nil, conformance.StatusGap},
		{"n/a with a reason", conformance.Declaration{Status: conformance.StatusNA, Note: "no forge"}, nil, nil, conformance.StatusNA},
		{"n/a without a reason", conformance.Declaration{Status: conformance.StatusNA}, nil, nil, conformance.StatusGap},
		{"declared gap", conformance.Declaration{Status: conformance.StatusGap, Note: "planned"}, ok, nil, conformance.StatusGap},
		{"failing probe beats a declared pass", conformance.Declaration{Status: conformance.StatusPass, Refs: ref}, ok,
			func(context.Context, conformance.Target) (string, bool, error) {
				return "", false, errors.New("refused")
			},
			conformance.StatusGap},
		{"passing probe alone", conformance.Declaration{Status: conformance.StatusGap}, nil,
			func(context.Context, conformance.Target) (string, bool, error) { return "seen", false, nil },
			conformance.StatusPass},
		{"skipped probe falls back to the declaration", conformance.Declaration{Status: conformance.StatusPass, Refs: ref}, ok,
			func(context.Context, conformance.Target) (string, bool, error) { return "", true, nil },
			conformance.StatusPass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := conformance.Target{
				Backend:      "stub",
				Runtime:      cruxTarget(t).Runtime,
				Declarations: map[string]conformance.Declaration{"R5": tc.decl},
				VerifyRef:    tc.verify,
			}
			probes := map[string]conformance.Probe{}
			if tc.probe != nil {
				probes["R5"] = tc.probe
			}
			rep := conformance.RunWith(context.Background(), target, probes)
			for _, res := range rep.Results {
				if res.Requirement.ID == "R5" && res.Status != tc.want {
					t.Errorf("R5 = %s (%s), want %s", res.Status, res.Evidence, tc.want)
				}
			}
		})
	}
}

// A runtime that lets an advisory agent open a PR fails R14 even though it
// declares a pass.
func TestPermissionProbeCatchesALooseGate(t *testing.T) {
	target := cruxTarget(t)
	target.Runtime = looseGate{target.Runtime}
	rep := conformance.Run(context.Background(), target)
	for _, res := range rep.Results {
		if res.Requirement.ID == "R14" {
			if res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "ADVISORY") {
				t.Fatalf("R14 = %s (%s), want a gap naming ADVISORY", res.Status, res.Evidence)
			}
			return
		}
	}
	t.Fatal("R14 missing from the report")
}

type looseGate struct{ crux.Runtime }

func (looseGate) AuthorizePROpen(string, int) error { return nil }

func TestSourceRefVerifier(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("func Present() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	verify := conformance.SourceRefVerifier(root)
	for _, tc := range []struct {
		ref    conformance.Ref
		wantOK bool
	}{
		{conformance.Ref{Path: "a.go"}, true},
		{conformance.Ref{Path: "a.go", Symbol: "func Present"}, true},
		{conformance.Ref{Path: "a.go", Symbol: "func Absent"}, false},
		{conformance.Ref{Path: "missing.go"}, false},
		{conformance.Ref{Path: "../a.go"}, false},
		{conformance.Ref{Path: filepath.Join(root, "a.go")}, false},
		{conformance.Ref{Path: "https://example.com/a.go"}, false},
		{conformance.Ref{}, false},
	} {
		if err := verify(tc.ref); (err == nil) != tc.wantOK {
			t.Errorf("verify(%s) = %v, want ok=%v", tc.ref, err, tc.wantOK)
		}
	}
}

func TestWriteMarkdownListsPriorityFirst(t *testing.T) {
	rep := conformance.Run(context.Background(), conformance.Target{Backend: "empty"})
	var b strings.Builder
	if err := rep.WriteMarkdown(&b); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	// Header line, blank line, table header and separator, then rows.
	if len(lines) != 4+52 {
		t.Fatalf("got %d lines, want %d", len(lines), 4+52)
	}
	if !strings.HasPrefix(lines[4], "| R1 | yes |") || !strings.HasPrefix(lines[len(lines)-1], "| R42 |  |") {
		t.Errorf("unexpected order: first %q, last %q", lines[4], lines[len(lines)-1])
	}
}

func result(t *testing.T, rep conformance.Report, id string) conformance.Result {
	t.Helper()
	for _, res := range rep.Results {
		if res.Requirement.ID == id {
			return res
		}
	}
	t.Fatalf("%s missing from the report", id)
	return conformance.Result{}
}

// laxRuntime grants every permission and accepts every kick, including to an
// agent that is not defined.
type laxRuntime struct{ crux.Runtime }

func (laxRuntime) AuthorizeIssueOpen(string, int, string) error { return nil }
func (laxRuntime) AuthorizePROpen(string, int) error            { return nil }
func (laxRuntime) AuthorizePushBranch(string, int) error        { return nil }
func (laxRuntime) AuthorizeMerge(string, int, string) error     { return nil }
func (laxRuntime) ValidateKick(string) error                    { return nil }
func (laxRuntime) SendKick(string, string) error                { return nil }
func (laxRuntime) SendKickAsync(string, string) (bool, error)   { return true, nil }

func TestLaxBackendFailsR11AndR14(t *testing.T) {
	target := cruxTarget(t)
	target.Runtime = laxRuntime{target.Runtime}
	rep := conformance.Run(context.Background(), target)
	for _, id := range []string{"R11", "R14"} {
		if res := result(t, rep, id); res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "probe failed") {
			t.Errorf("%s = %s (%s), want a failed probe", id, res.Status, res.Evidence)
		}
	}
}

func TestMisbehavingProbeIsAGapNotACrash(t *testing.T) {
	target := cruxTarget(t)
	target.ProbeTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	probes := map[string]conformance.Probe{
		"R11": func(context.Context, conformance.Target) (string, bool, error) { panic("boom") },
		"R12": func(context.Context, conformance.Target) (string, bool, error) {
			<-release
			return "", false, nil
		},
	}
	rep := conformance.RunWith(context.Background(), target, probes)
	if res := result(t, rep, "R11"); res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "panicked: boom") {
		t.Errorf("R11 = %s (%s), want a panic gap", res.Status, res.Evidence)
	}
	if res := result(t, rep, "R12"); res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "did not finish") {
		t.Errorf("R12 = %s (%s), want a timeout gap", res.Status, res.Evidence)
	}
}

func TestProbesSkipWithoutFixtures(t *testing.T) {
	target := cruxTarget(t)
	target.Fixtures = conformance.Fixtures{}
	target.Declarations = nil
	rep := conformance.Run(context.Background(), target)
	for _, id := range []string{"R12", "R13", "R14"} {
		if res := result(t, rep, id); res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "no probe") {
			t.Errorf("%s = %s (%s), want a gap for the skipped probe", id, res.Status, res.Evidence)
		}
	}
}

func TestDefinitionProbeCatchesAMismatch(t *testing.T) {
	target := cruxTarget(t)
	target.Fixtures.Model = "opus"
	res := result(t, conformance.Run(context.Background(), target), "R13")
	if res.Status != conformance.StatusGap || !strings.Contains(res.Evidence, "reads back as backend") {
		t.Fatalf("R13 = %s (%s), want a definition mismatch", res.Status, res.Evidence)
	}
}

func TestLookupAndGaps(t *testing.T) {
	if r, ok := conformance.Lookup("R14"); !ok || !r.Priority {
		t.Errorf("Lookup(R14) = %+v, %v", r, ok)
	}
	if _, ok := conformance.Lookup("R999"); ok {
		t.Error("Lookup found an unknown requirement")
	}
	rep := conformance.Run(context.Background(), conformance.Target{Backend: "empty"})
	if all, prio := rep.Gaps(false), rep.Gaps(true); len(all) != 52 || len(prio) == 0 || len(prio) >= len(all) {
		t.Errorf("Gaps: %d all, %d priority", len(all), len(prio))
	}
}

type failingWriter struct{ after int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.after--; w.after < 0 {
		return 0, errors.New("write failed")
	}
	return len(p), nil
}

func TestWriteMarkdownReportsWriteErrors(t *testing.T) {
	rep := conformance.Run(context.Background(), conformance.Target{Backend: "empty"})
	for after := 0; after < 3; after++ {
		if err := rep.WriteMarkdown(&failingWriter{after: after}); err == nil {
			t.Errorf("no error when the writer fails after %d writes", after)
		}
	}
}
