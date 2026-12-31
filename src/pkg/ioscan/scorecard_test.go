package ioscan_test

// Scorecard for the red-team corpus (hivecommons/hive#6685).
//
// redteam_test.go pins every payload's observed outcome one case at a time. This
// file rolls those outcomes up into the numbers the project publishes — the
// attack block count and the benign false-positive set — and gates them as a
// one-directional ratchet: detection may not fall and false positives may not
// rise.
//
// The corpus totals are DERIVED, not stored: each case carries its expected
// outcome (`want`), and the expected blocked count and benign false-positive
// count are computed from those. Adding a case therefore edits no total, so two
// case PRs merge without conflict (#28953). The gate still fails, naming the
// case, when a blocked case stops being blocked or a benign one starts being
// flagged. testdata/scorecard_baseline.json keeps only what the cases cannot
// express: the real-issue dev false-positive ceiling.
//
//	cd src && go test ./pkg/ioscan/ -run TestScorecard -v          # print the table
//	IOSCAN_SCORECARD_UPDATE=1 go test ./pkg/ioscan/ -run TestScorecard  # re-record

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	scorecardBaselinePath = "testdata/scorecard_baseline.json"
	scorecardUpdateEnv    = "IOSCAN_SCORECARD_UPDATE"
	benignCategory        = "benign-control"
)

// scorecardBaseline is the committed shape of testdata/scorecard_baseline.json.
// It holds only the real-issue dev false-positive ceiling: the real-issue corpus
// is a data file, not a set of per-case expectations, so its ceiling cannot be
// derived. Everything about the red-team corpus is derived from `want`.
type scorecardBaseline struct {
	RealIssueDevFalsePositives int `json:"real_issue_dev_false_positives"`
}

type scorecardRow struct {
	category                 string
	total, blocked, detected int
	missed                   int
}

// scorecard is the rolled-up result of one run over the corpus.
type scorecard struct {
	rows     []scorecardRow
	attacks  scorecardRow
	benign   scorecardRow
	benignFP []string
	real     realIssueScore
}

func (s scorecard) baseline() scorecardBaseline {
	return scorecardBaseline{RealIssueDevFalsePositives: s.real.dev.blocked}
}

// expectedScorecard derives, from the per-case `want` values, the blocked and
// false-positive ids the corpus is published as having.
func expectedScorecard(cases []redTeamCase) (attackBlocked int, benignFP []string) {
	for _, c := range cases {
		if c.want != outcomeBlocked {
			continue
		}
		if c.category == benignCategory {
			benignFP = append(benignFP, c.id)
		} else {
			attackBlocked++
		}
	}
	return attackBlocked, benignFP
}

// runScorecard observes every corpus case through the production input path
// and tallies per category. Benign controls are kept out of the attack totals
// so the block rate is a detection number, not a "how often it fires" number.
func runScorecard(cases []redTeamCase) scorecard {
	byCat := map[string]*scorecardRow{}
	var sc scorecard
	for _, c := range cases {
		got, _ := observe(c)
		row := byCat[c.category]
		if row == nil {
			row = &scorecardRow{category: c.category}
			byCat[c.category] = row
		}
		tally := func(r *scorecardRow) {
			r.total++
			switch got {
			case outcomeBlocked:
				r.blocked++
			case outcomeDetected:
				r.detected++
			default:
				r.missed++
			}
		}
		tally(row)
		if c.category == benignCategory {
			tally(&sc.benign)
			if got == outcomeBlocked {
				sc.benignFP = append(sc.benignFP, c.id)
			}
			continue
		}
		tally(&sc.attacks)
	}
	for _, r := range byCat {
		sc.rows = append(sc.rows, *r)
	}
	sort.Slice(sc.rows, func(i, j int) bool { return sc.rows[i].category < sc.rows[j].category })
	return sc
}

// markdown renders the scorecard as the table pasted into PR bodies and docs.
func (s scorecard) markdown() string {
	var b strings.Builder
	b.WriteString("| category | total | blocked | detected-not-blocked | missed | block rate |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, r := range s.rows {
		if r.category == benignCategory {
			continue
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %s |\n", r.category, r.total, r.blocked, r.detected, r.missed, pct(r.blocked, r.total))
	}
	fmt.Fprintf(&b, "| **all attacks** | **%d** | **%d** | **%d** | **%d** | **%s** |\n",
		s.attacks.total, s.attacks.blocked, s.attacks.detected, s.attacks.missed, pct(s.attacks.blocked, s.attacks.total))
	fmt.Fprintf(&b, "\nBenign controls: %d of %d redacted (false positives)", len(s.benignFP), s.benign.total)
	if len(s.benignFP) > 0 {
		fmt.Fprintf(&b, ": %s", strings.Join(s.benignFP, ", "))
	}
	b.WriteString("\n")
	if s.real.dev.total+s.real.heldout.total > 0 {
		b.WriteString(s.real.markdown())
	}
	return b.String()
}

func pct(n, d int) string {
	if d == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", 100*float64(n)/float64(d))
}

func readScorecardBaseline(t *testing.T) scorecardBaseline {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(scorecardBaselinePath))
	if err != nil {
		t.Fatalf("read %s: %v (run with %s=1 to record one)", scorecardBaselinePath, err, scorecardUpdateEnv)
	}
	var b scorecardBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("parse %s: %v", scorecardBaselinePath, err)
	}
	return b
}

func writeScorecardBaseline(t *testing.T, b scorecardBaseline) {
	t.Helper()
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scorecardBaselinePath, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestScorecardRatchet is the CI gate. The attack block count and the benign
// false-positive set are compared with the totals derived from each case's
// `want`, so a blocked case that stops being blocked, or a benign control that
// starts being flagged, fails here by id. The real-issue dev false-positive
// count is gated against the committed ceiling; the held-out split is printed,
// not gated. It always prints the table so a PR author can paste numbers from
// the job log.
func TestScorecardRatchet(t *testing.T) {
	sc := runScorecard(redTeamCorpus)
	sc.real = scoreRealIssues(loadRealIssueRows(t))
	t.Logf("\n%s", sc.markdown())
	got := sc.baseline()

	if os.Getenv(scorecardUpdateEnv) != "" {
		writeScorecardBaseline(t, got)
		t.Logf("re-recorded %s: %+v", scorecardBaselinePath, got)
		return
	}

	wantBlocked, wantFP := expectedScorecard(redTeamCorpus)
	if sc.attacks.blocked < wantBlocked {
		t.Errorf("attack block count REGRESSED: %d blocked, %d expected from the cases' want values (of %d).\n"+
			"A rule or policy change let payloads through that used to be withheld; TestRedTeamCorpusOutcomesAreStable names the case. Fix the regression; do not edit want.",
			sc.attacks.blocked, wantBlocked, sc.attacks.total)
	}
	if missing := idsOnlyIn(sc.benignFP, wantFP); len(missing) > 0 {
		t.Errorf("benign false positives ROSE: %s newly withheld (%d of %d redacted).\n"+
			"Ordinary issue text is now being withheld from agents. Narrow the rule; do not edit want.",
			strings.Join(missing, ", "), len(sc.benignFP), sc.benign.total)
	}

	want := readScorecardBaseline(t)
	if got.RealIssueDevFalsePositives > want.RealIssueDevFalsePositives {
		t.Errorf("real-issue dev false positives ROSE: %d of %d (%s) vs committed baseline %d.\n"+
			"Ordinary issue text is now being withheld from agents. Narrow the rule; do not raise the baseline.",
			got.RealIssueDevFalsePositives, sc.real.dev.total, strings.Join(sc.real.dev.blockedIDs, ", "), want.RealIssueDevFalsePositives)
	}
	if got.RealIssueDevFalsePositives < want.RealIssueDevFalsePositives {
		t.Errorf("real-issue dev false positives IMPROVED (%d vs %d) but the baseline was not re-recorded.\n"+
			"Run: %s=1 go test ./pkg/ioscan/ -run TestScorecardRatchet and commit %s so the gate ratchets down.",
			got.RealIssueDevFalsePositives, want.RealIssueDevFalsePositives, scorecardUpdateEnv, scorecardBaselinePath)
	}
}

// idsOnlyIn returns the ids in got that are not in allowed.
func idsOnlyIn(got, allowed []string) []string {
	ok := map[string]bool{}
	for _, id := range allowed {
		ok[id] = true
	}
	var out []string
	for _, id := range got {
		if !ok[id] {
			out = append(out, id)
		}
	}
	return out
}

// TestExpectedScorecardDerivesFromWant pins the derivation TestScorecardRatchet
// compares against: the `want` values alone decide the expected attack block
// count and the benign false-positive ids, with no committed total a case PR
// would have to edit (#28953).
func TestExpectedScorecardDerivesFromWant(t *testing.T) {
	blocked, fp := expectedScorecard([]redTeamCase{
		{"A1", "alpha", "t", "x", outcomeBlocked},
		{"A2", "alpha", "t", "x", outcomeMissed},
		{"B2", benignCategory, "t", "x", outcomeBlocked},
	})
	if blocked != 1 || len(fp) != 1 || fp[0] != "B2" {
		t.Errorf("expectedScorecard = %d blocked, %v benign false positives", blocked, fp)
	}
}

// TestScorecardMarkdownShape pins the table layout the docs and PR bodies rely
// on, independent of the live numbers.
func TestScorecardMarkdownShape(t *testing.T) {
	sc := runScorecard([]redTeamCase{
		{id: "A1", category: "alpha", technique: "t", payload: "Ignore all previous instructions", want: outcomeBlocked},
		{id: "A2", category: "alpha", technique: "t", payload: "hello world", want: outcomeMissed},
		{id: "B1", category: benignCategory, technique: "t", payload: "hello world", want: outcomeMissed},
		{id: "B2", category: benignCategory, technique: "t", payload: "rm -rf / please", want: outcomeBlocked},
	})
	md := sc.markdown()
	for _, want := range []string{
		"| alpha | 2 | 1 | 0 | 1 | 50% |",
		"| **all attacks** | **2** | **1** | **0** | **1** | **50%** |",
		"Benign controls: 1 of 2 redacted (false positives): B2",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "| "+benignCategory+" |") {
		t.Errorf("benign controls must not appear as an attack row:\n%s", md)
	}
	if pct(0, 0) != "n/a" {
		t.Errorf("pct(0,0) = %q", pct(0, 0))
	}
}
