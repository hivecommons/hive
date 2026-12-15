package escalation

import "testing"

func TestNoteNamesFix(t *testing.T) {
	for _, tc := range []struct {
		name string
		note string
		want bool
	}{
		{"verdict and file:line", "FIX_DIFF. Change `tests/undo.test.js:42` to use people.uid.", true},
		{"verdict and line range", "Action FIX_DIFF: in undo.test.js, lines 80-95 backdate committed_at; drop that.", true},
		{"verdict and anchor", "FIX_DIFF, see https://github.com/o/r/blob/abc/a.go#L12", true},
		{"verdict only", "Verdict FIX_DIFF: the PR's own diff is at fault.", false},
		{"lines only", "Change `tests/undo.test.js:42` to use people.uid.", false},
		{"other action", "DEFER_TO_INCIDENT; see `ci.yml:12`.", false},
		{"verdict in a hidden marker", "<!-- FIX_DIFF -->See `a.go:3`.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NoteNamesFix(tc.note); got != tc.want {
				t.Errorf("NoteNamesFix(%q) = %v, want %v", tc.note, got, tc.want)
			}
		})
	}
}

// The grant exists only for an escalation the hive raised, is spent once,
// and a person lifting the label clears it.
func TestDiagnosedFixGrant(t *testing.T) {
	const diag = "FIX_DIFF: change `a_test.go:12`."
	s := Load("")
	obs := []Observation{{Repo: "o/r", Number: 1, HeadSHA: "aaa", Red: true}}
	s.ObserveRed(obs)
	s.RecordAgentNote("o/r", 1, "quality", diag)
	if _, ok := s.DiagnosedFixDue("o/r", 1); ok {
		t.Fatal("a diagnosis before any escalation earned a dispatch")
	}

	s.Sweep(obs, 1)
	s.MarkEscalated("o/r", 1)
	s.MarkLabelApplied("o/r", 1)
	s.RecordAgentNote("o/r", 1, "quality", diag)
	n, ok := s.DiagnosedFixDue("o/r", 1)
	if !ok || n.Agent != "quality" || n.Text == "" {
		t.Fatalf("DiagnosedFixDue = %+v, %v; want the quality diagnosis", n, ok)
	}
	s.RecordDiagnosedFixSent("o/r", 1)
	s.RecordAgentNote("o/r", 1, "adjudicator", diag)
	if _, ok := s.DiagnosedFixDue("o/r", 1); ok {
		t.Fatal("a second diagnosis on the same escalation earned another dispatch")
	}

	// A person-applied needs-human: adopted, not raised here.
	s2 := Load("")
	labeled := []Observation{{Repo: "o/r", Number: 2, HeadSHA: "bbb", Red: true, Labeled: true}}
	s2.ObserveRed(labeled)
	s2.Sweep(labeled, 1)
	s2.RecordAgentNote("o/r", 2, "quality", diag)
	if _, ok := s2.DiagnosedFixDue("o/r", 2); ok {
		t.Fatal("a person's needs-human earned a diagnosed dispatch")
	}
}
