package github

import (
	"testing"
	"time"
)

// Several merged `Refs #N` pull requests on one issue are partial work done one
// after another. The claim the ledger keeps must be the latest merge, in
// whatever order a scan lists them: worker turns are counted from it.
func TestClaimLedgerKeepsTheLatestMergedReference(t *testing.T) {
	now := time.Now()
	for _, external := range []bool{false, true} {
		older := IssueClaim{Repo: "o/r", Issue: 7, PRNumber: 10, PRRepo: "o/r", Reference: true, MergedPR: true, ExternalAuthor: external, MergedAt: now.Add(-48 * time.Hour), ObservedAt: now}
		newer := older
		newer.PRNumber, newer.MergedAt = 11, now.Add(-time.Hour)
		for _, live := range [][]IssueClaim{{newer, older}, {older, newer}} {
			l := NewClaimLedger(t.TempDir()+"/l.json", testLogger())
			l.Reconcile(live, true)
			got, ok := l.Lookup("o/r", 7)
			if !ok || got.PRNumber != 11 {
				t.Errorf("external=%v, listed #%d then #%d: Lookup = #%d (ok=%v), want the latest merge #11", external, live[0].PRNumber, live[1].PRNumber, got.PRNumber, ok)
			}
		}
		// Record, the webhook's path, must not let an older merge replace it either.
		l := NewClaimLedger(t.TempDir()+"/l.json", testLogger())
		for _, c := range []IssueClaim{newer, older} {
			if err := l.Record(c); err != nil {
				t.Fatalf("record #%d: %v", c.PRNumber, err)
			}
		}
		if got, ok := l.Lookup("o/r", 7); !ok || got.PRNumber != 11 {
			t.Errorf("external=%v, recorded #11 then #10: Lookup = #%d (ok=%v), want the latest merge #11", external, got.PRNumber, ok)
		}
	}
}
