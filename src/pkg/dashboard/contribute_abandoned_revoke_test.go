package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github/automerge"
)

func TestRemoveContributorAbandonKeepsRehomedRecords(t *testing.T) {
	p := &ContributorProfile{}
	applyContributorAbandon(p, ContributorAbandonRecord{Repo: "acme/widget", PR: 7})
	applyContributorAbandon(p, ContributorAbandonRecord{Repo: "acme/widget", PR: 8, AdoptedIntoPR: 90})
	if !removeContributorAbandon(p, "Acme/Widget", 7) {
		t.Fatal("in-place record not removed")
	}
	if removeContributorAbandon(p, "acme/widget", 8) {
		t.Fatal("re-homed record removed")
	}
	if p.Abandoned != 1 || len(p.AbandonedPRs) != 1 || p.AbandonedPRs[0].PR != 8 {
		t.Fatalf("profile = %+v", p)
	}
}

// The revocation must reach the disk copy: the save-time merge is append-only,
// so a plain save of the trimmed profile would put the record straight back.
func TestRevokeContributorAbandonPersists(t *testing.T) {
	abandonFixture(t)
	for _, pr := range []int{7, 8} {
		if _, err := recordContributorAbandon(automerge.ContributorAbandon{Author: "mallory", Repo: "acme/widget", PR: pr, Reason: automerge.AbandonReasonOffline}); err != nil {
			t.Fatalf("record %d: %v", pr, err)
		}
	}
	if err := revokeContributorAbandon(automerge.ContributorAbandon{Author: "mallory", Repo: "acme/widget", PR: 7}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	p, err := loadContributorProfile("Mallory")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if p.Abandoned != 1 || len(p.AbandonedPRs) != 1 || p.AbandonedPRs[0].PR != 8 {
		t.Fatalf("after revoke: abandoned=%d records=%+v", p.Abandoned, p.AbandonedPRs)
	}
	// A record that is not there is a no-op, not an error.
	if err := revokeContributorAbandon(automerge.ContributorAbandon{Author: "mallory", Repo: "acme/widget", PR: 7}); err != nil {
		t.Fatalf("second revoke: %v", err)
	}
}
