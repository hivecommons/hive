package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/crux#210 (hivecommons/hive#25730): parked at 085 for
// author-permission-missing, while one of its three commits is signed by
// neither its own author nor the PR author. The lane refuses the head as
// contributor-lane:no_dco, so the delegated decider must list the sign-off.
func TestDelegatedDCOMissingReadsMismatchedSignoffForHead(t *testing.T) {
	const head = "5d02d34735a857625cb0a54681abfb1eccb75d23"
	rec := stagelabels.Record{
		DCOHead:              head,
		DCOTotal:             3,
		DCOUnsigned:          0,
		DCOSignoffHead:       head,
		DCOSquashUnsafeOther: 2,
		DCOMismatchedSignoff: 1,
	}
	if !delegatedDCOMissing("author-permission-missing", rec, true, head) {
		t.Fatalf("delegatedDCOMissing(author-permission-missing, crux#210 record) = false, want true: a commit signed by neither its author nor the PR author owes a sign-off")
	}
	unsigned := stagelabels.Record{DCOHead: head, DCOTotal: 2, DCOUnsigned: 1}
	if !delegatedDCOMissing("review-gate:awaiting-review-approval", unsigned, true, head) {
		t.Fatalf("delegatedDCOMissing(unsigned commit on head) = false, want true")
	}
}

func TestDelegatedDCOMissingIgnoresOtherHeadsAndSquashOnlySplits(t *testing.T) {
	const head = "5d02d34735a857625cb0a54681abfb1eccb75d23"
	if !delegatedDCOMissing("contributor-lane:no_dco", stagelabels.Record{}, false, head) {
		t.Fatalf("reason naming dco must still count with no record")
	}
	if delegatedDCOMissing("author-permission-missing", stagelabels.Record{}, false, head) {
		t.Fatalf("no record and no dco reason must not count")
	}
	older := stagelabels.Record{DCOHead: "0000000", DCOTotal: 3, DCOUnsigned: 1, DCOSignoffHead: "0000000", DCOMismatchedSignoff: 1}
	if delegatedDCOMissing("author-permission-missing", older, true, head) {
		t.Fatalf("a cached check for another head must not count")
	}
	squashOnly := stagelabels.Record{DCOHead: head, DCOTotal: 3, DCOSignoffHead: head, DCOSquashUnsafeOther: 2}
	if delegatedDCOMissing("author-permission-missing", squashOnly, true, head) {
		t.Fatalf("commits signed by their own authors are merge-commit material, not a missing sign-off")
	}
	if delegatedDCOMissing("author-permission-missing", squashOnly, true, "") {
		t.Fatalf("an empty head must not count")
	}
}
