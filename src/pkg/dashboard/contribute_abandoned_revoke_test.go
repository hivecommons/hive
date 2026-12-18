package dashboard

import "testing"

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
