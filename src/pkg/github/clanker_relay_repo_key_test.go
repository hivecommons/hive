package github

import (
	"testing"
	"time"
)

// TestClanker_RelayLedgerIsAskedWithTheOwnerQualifiedRepo: the relay ledger
// stores a PR under "owner/name" (it reads that from the PR's URL), while a
// hive lists its repositories by bare name and the poll passes that bare
// name to the policy. The policy must qualify the name before it asks the
// ledger, or a relay PR is closed as soon as its author's live claim ends
// (hivecommons/hive#26564).
func TestClanker_RelayLedgerIsAskedWithTheOwnerQualifiedRepo(t *testing.T) {
	pr := clankerStrangerPR(18)
	h := newClankerPRHarness(t, pr)
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), clankerUnapproved(), entries)
	// No live claim (SetRelayContributor is never called). The ledger knows
	// the PR only under the owner-qualified name, as the real ledger does.
	var asked []string
	c.SetRelayPR(func(repo string, number int, login string) bool {
		asked = append(asked, repo)
		return repo == "o/r" && number == 18
	})

	// The bare configured name and the full name must both reach the
	// ledger as "o/r".
	_ = c.isRelayPR("r", 18, "stranger")
	_ = c.isRelayPR("o/r", 18, "stranger")
	if len(asked) != 2 || asked[0] != "o/r" || asked[1] != "o/r" {
		t.Fatalf("relay ledger asked with repos %q, want [\"o/r\" \"o/r\"]", asked)
	}

	// The poll's path: the repository arrives by its bare name, and the
	// relay PR is left alone.
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if h.isClosed(18) || h.hasLabel(18, "clanker-requested") || h.commentCount(18) != 0 || len(h.calls) != 0 {
		t.Fatalf("a relay PR must be untouched: closed=%v label=%v comments=%d calls=%v",
			h.isClosed(18), h.hasLabel(18, "clanker-requested"), h.commentCount(18), h.calls)
	}
}
