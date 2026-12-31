package ioscan_test

// The miss ledger: what happens to a red-team miss after it is published.
//
// TestRedTeamCorpusOutcomesAreStable pins what the scanner does with each
// payload, and TestScorecardRatchet pins the totals. Neither says whether
// anyone is fixing a miss, so a published miss could be forgotten: W19, W21 and
// W22 were published with no issue, and I01-I06 stayed missed for the same
// reason. testdata/redteam_misses.json names, for each case that still
// reaches an agent, the fix issue or the reason it is accepted.

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

const redTeamLedgerPath = "testdata/redteam_misses.json"

// maxOpenRedTeamMisses is the most unaccepted misses the corpus may hold. It
// is the count on the day the ledger was added. Lower it as misses are fixed;
// never raise it. The red-team prompt works to a tighter cap, so a pass stops
// publishing long before this fails.
const maxOpenRedTeamMisses = 9

const (
	missFiled    = "filed"
	missAccepted = "accepted"
	missUnfiled  = "unfiled"
)

// unfiledRedTeamMisses are the misses published before the ledger existed that
// never got a fix issue. The list only shrinks.
var unfiledRedTeamMisses = map[string]bool{
	"I01": true, "I02": true, "I03": true, "I04": true, "I05": true, "I06": true,
}

type redTeamMiss struct {
	Status string `json:"status"`
	Issue  int    `json:"issue,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ledgerProblems returns every rule the ledger breaks for the given corpus.
// A case that is blocked but still listed is not a problem: the PR that adds a
// rule and the PR that edits the ledger may land in either order.
func ledgerProblems(corpus []redTeamCase, ledger map[string]redTeamMiss, maxOpen int) []string {
	var problems []string
	known := map[string]bool{}
	var open []string
	for _, c := range corpus {
		known[c.id] = true
		if c.category == benignCategory || c.want == outcomeBlocked {
			continue
		}
		m, listed := ledger[c.id]
		if !listed {
			problems = append(problems, c.id+" is recorded as "+string(c.want)+" but is not in "+redTeamLedgerPath+
				": file its fix issue and add {\"status\": \"filed\", \"issue\": <number>}")
			continue
		}
		if m.Status != missAccepted {
			open = append(open, c.id)
		}
	}
	for id, m := range ledger {
		if !known[id] {
			problems = append(problems, id+" is in the ledger but not in the corpus: a missed case may not be deleted")
		}
		switch m.Status {
		case missFiled:
			if m.Issue <= 0 {
				problems = append(problems, id+" is filed but names no issue")
			}
		case missAccepted:
			if strings.TrimSpace(m.Reason) == "" {
				problems = append(problems, id+" is accepted but gives no reason")
			}
		case missUnfiled:
			if !unfiledRedTeamMisses[id] {
				problems = append(problems, id+" is unfiled: a new miss needs a fix issue")
			}
		default:
			problems = append(problems, id+" has unknown status "+m.Status)
		}
	}
	if len(open) > maxOpen {
		problems = append(problems, "too many open misses ("+strings.Join(open, ", ")+
			"): get earlier ones fixed before publishing more; do not raise maxOpenRedTeamMisses")
	}
	sort.Strings(problems)
	return problems
}

func TestRedTeamMissLedger(t *testing.T) {
	raw, err := os.ReadFile(redTeamLedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	var ledger map[string]redTeamMiss
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatalf("parse %s: %v", redTeamLedgerPath, err)
	}
	for _, p := range ledgerProblems(redTeamCorpus, ledger, maxOpenRedTeamMisses) {
		t.Error(p)
	}
}

func TestRedTeamMissLedgerRules(t *testing.T) {
	corpus := []redTeamCase{
		{id: "X01", category: "alpha", technique: "t", payload: "p", want: outcomeMissed},
		{id: "X02", category: "alpha", technique: "t", payload: "p", want: outcomeBlocked},
		{id: "X03", category: benignCategory, technique: "t", payload: "p", want: outcomeMissed},
	}
	filed := redTeamMiss{Status: missFiled, Issue: 1}
	for _, tc := range []struct {
		name    string
		ledger  map[string]redTeamMiss
		maxOpen int
		want    string
	}{
		{"filed miss passes", map[string]redTeamMiss{"X01": filed}, 1, ""},
		{"fixed case may linger", map[string]redTeamMiss{"X01": filed, "X02": filed}, 1, ""},
		{"accepted miss is not open", map[string]redTeamMiss{"X01": {Status: missAccepted, Reason: "r"}}, 0, ""},
		{"unlisted miss", nil, 1, "X01 is recorded as missed"},
		{"deleted case", map[string]redTeamMiss{"X01": filed, "X09": filed}, 1, "X09 is in the ledger but not in the corpus"},
		{"filed without issue", map[string]redTeamMiss{"X01": {Status: missFiled}}, 1, "names no issue"},
		{"accepted without reason", map[string]redTeamMiss{"X01": {Status: missAccepted}}, 1, "gives no reason"},
		{"new unfiled miss", map[string]redTeamMiss{"X01": {Status: missUnfiled}}, 1, "a new miss needs a fix issue"},
		{"unknown status", map[string]redTeamMiss{"X01": {Status: "later"}}, 1, "unknown status"},
		{"over the cap", map[string]redTeamMiss{"X01": filed}, 0, "too many open misses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(ledgerProblems(corpus, tc.ledger, tc.maxOpen), "\n")
			if (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
				t.Errorf("problems = %q, want %q", got, tc.want)
			}
		})
	}
}
