package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The claim-time correlation gate (hivecommons/hive#22416) reads member
// availability from the issue-claim ledger.
func TestIssueClaimBundle_LedgerDecidesWhatIsFormable(t *testing.T) {
	const file = "src/pkg/dashboard/contribute_effective_models.go"
	cfg := &config.Config{Project: config.ProjectConfig{Org: "o", Repos: []string{"o/r"}}}
	s := scheduler.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a := &github.ActionableResult{}
	a.Issues.Items = []github.Issue{
		{Repo: "o/r", Number: 100, Title: "family root"},
		{Repo: "o/r", Number: 101, Title: "threshold", Body: "edits " + file + "\n\n" + github.ParentMarker(100)},
		{Repo: "o/r", Number: 102, Title: "rows", Body: "edits " + file + "\n\n" + github.ParentMarker(100)},
	}
	s.SetLastActionable(a)

	run := func(l *claims.Ledger, number int) (github.ClaimBundle, bool) {
		s.SetPRLeaseLookup(claimsPRLeaseLookup(l, "o"))
		gate := issueClaimBundle(func() *scheduler.Scheduler { return s }, func() *claims.Ledger { return l }, "o")
		return gate(context.Background(), "r", number, "architect")
	}

	if got, ok := run(testClaimsLedger(t), 102); !ok || got.Root != 100 || len(got.Children) != 2 {
		t.Fatalf("free family: gate = %+v, %v; want the bundle on root #100", got, ok)
	}

	listed := testClaimsLedger(t)
	listed.MarkListed("o/r", 101, "fixer")
	if got, ok := run(listed, 102); ok {
		t.Fatalf("sibling listed to another lane: gate = %+v; want the single claim", got)
	}

	renewal := testClaimsLedger(t)
	_, _ = renewal.Claim(claims.Request{Repo: "o/r", Issue: 102, Holder: "architect", HolderID: "architect", Kind: claims.KindAgent})
	if got, ok := run(renewal, 102); ok {
		t.Fatalf("target already claimed: gate = %+v; work under way is never re-shaped", got)
	}

	rootHeld := testClaimsLedger(t)
	_, _ = rootHeld.Claim(claims.Request{Repo: "o/r", Issue: 100, Holder: "fixer", HolderID: "fixer", Kind: claims.KindAgent})
	if got, ok := run(rootHeld, 102); !ok || got.HeldFor == "" {
		t.Fatalf("root claimed by fixer: gate = %+v, %v; want the child refused as held for fixer's bundle", got, ok)
	}

	ownRoot := testClaimsLedger(t)
	_, _ = ownRoot.Claim(claims.Request{Repo: "o/r", Issue: 100, Holder: "architect", HolderID: "architect", Kind: claims.KindAgent})
	if got, ok := run(ownRoot, 102); ok {
		t.Fatalf("bundle holder claiming its own child: gate = %+v; want the claim as asked", got)
	}
}
