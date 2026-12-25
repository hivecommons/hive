package dashboard

import (
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A task that ends with only a draft pull request has not delivered the work.
// The completion record must carry the never-merge fact, so the claim goes
// with the lease and the issue can be offered again.
func TestClaims_DraftCompletionPRDoesNotHoldClaim(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-karibhou#a"
	ledger := map[string]ghpkg.IssueClaim{}
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		c, ok := ledger[repo+"#"+strconv.Itoa(number)]
		return c, ok
	}
	s.deps.RecordIssueClaim = func(c ghpkg.IssueClaim) error {
		ledger[c.Repo+"#"+strconv.Itoa(c.Issue)] = c
		return nil
	}
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "karibhou", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}

	task := &WSTaskAssign{TaskID: "t-1", Kind: "issue", Repo: "myorg/repo1", Number: 1}
	hub.recordCompletionPRClaim(task, "https://github.com/myorg/repo1/pull/9", "Karibhou", ghpkg.PRVerification{Verified: true, NeverMerges: true})
	hub.revokeLease(identity, "t-1")

	rec, ok := ledger["myorg/repo1#1"]
	if !ok || rec.PRNumber != 9 {
		t.Fatalf("the draft completion pull request was not recorded: ok=%v pr=%d", ok, rec.PRNumber)
	}
	if !rec.NeverMerges {
		t.Error("recorded completion claim has NeverMerges=false for a draft pull request, want true")
	}
	if _, held := l.Lookup("myorg/repo1", 1); held {
		t.Error("claim on myorg/repo1#1 is still held after a draft completion pull request, want it released with the lease")
	}
}
