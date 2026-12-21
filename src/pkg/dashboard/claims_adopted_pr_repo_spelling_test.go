package dashboard

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// hivecommons/hive#25660: the claim records the covering PR's repo as
// configured ("repo1"), the adoption names it in full ("myorg/repo1"). The
// claim is released all the same.
func TestClaims_AdoptedPRReleasesClaimHeldUnderBareRepoName(t *testing.T) {
	hub, _, l := claimsHub(t)
	const identity = "c-mallory#a"
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 805, Holder: "mallory", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.HoldForPR(identity, claims.Key("myorg/repo1", 805), "repo1", 822); !ok {
		t.Fatal("could not put the claim into the PR-held shape")
	}
	// An adoption of the same PR number in another repo leaves the claim alone.
	hub.Abandoned(context.Background(), automerge.ContributorAbandon{Author: "mallory", Repo: "myorg/repo2", PR: 822, AdoptedIntoPR: 856, Reason: automerge.AbandonReasonOperatorTakeover})
	if _, ok := l.Lookup("myorg/repo1", 805); !ok {
		t.Fatal("claim released by an adoption in another repo")
	}
	hub.Abandoned(context.Background(), automerge.ContributorAbandon{Author: "mallory", Repo: "myorg/repo1", PR: 822, AdoptedIntoPR: 856, Reason: automerge.AbandonReasonOperatorTakeover})
	if _, ok := l.Lookup("myorg/repo1", 805); ok {
		t.Fatal("claim still held: the bare repo name did not match the adopted PR's full name")
	}
}
