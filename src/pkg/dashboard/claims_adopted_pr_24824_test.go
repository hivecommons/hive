package dashboard

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// hivecommons/hive#24824: when the hive supersedes a contributor's PR, the
// contributor's claim pinned to that closed PR is released.
func TestClaims_AdoptedPRReleasesPRHeldClaim_24824(t *testing.T) {
	hub, _, l := claimsHub(t)
	const identity = "c-mallory#a"
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 24407, Holder: "mallory", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.HoldForPR(identity, claims.Key("myorg/repo1", 24407), "myorg/repo1", 24412); !ok {
		t.Fatal("could not put the claim into the PR-held shape")
	}
	// An adoption of an unrelated PR leaves the claim alone.
	hub.Abandoned(context.Background(), automerge.ContributorAbandon{Author: "mallory", Repo: "myorg/repo1", PR: 999, AdoptedIntoPR: 1000, Reason: automerge.AbandonReasonOperatorTakeover})
	if _, ok := l.Lookup("myorg/repo1", 24407); !ok {
		t.Fatal("claim released by an unrelated PR adoption")
	}
	hub.Abandoned(context.Background(), automerge.ContributorAbandon{Author: "mallory", Repo: "myorg/repo1", PR: 24412, AdoptedIntoPR: 24520, Reason: automerge.AbandonReasonOperatorTakeover})
	if _, ok := l.Lookup("myorg/repo1", 24407); ok {
		t.Fatal("claim still pinned to the adopted, closed PR")
	}
}
