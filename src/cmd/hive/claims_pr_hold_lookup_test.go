package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
)

// The merge gate tells a pull request's own claim from someone else's by the
// pull request the ledger holds the claim for, so the lookup must carry it.
func TestLedgerClaimLookupNamesThePRHoldingTheClaim(t *testing.T) {
	ledger := testClaimsLedger(t)
	if _, err := ledger.Claim(ownerSessionRequest()); err != nil {
		t.Fatal(err)
	}
	lookup := ledgerClaimLookup(func() *claims.Ledger { return ledger })
	if c, ok := lookup("o/r", 5); !ok || c.PRNumber != 0 || c.PRRepo != "" {
		t.Fatalf("claim of a working relay = %+v (held=%v), want no pull request", c, ok)
	}
	if _, ok := ledger.HoldForPR(ownerSessionID, claims.Key("o/r", 5), "o/r", 9); !ok {
		t.Fatal("HoldForPR refused the live claim")
	}
	if c, ok := lookup("o/r", 5); !ok || c.PRNumber != 9 || c.PRRepo != "o/r" {
		t.Fatalf("PR-held claim names pull request %q #%d (held=%v), want \"o/r\" #9", c.PRRepo, c.PRNumber, ok)
	}
}
