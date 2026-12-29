package dashboard

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// A preferred relay whose claim is refused at commit scans again on the same
// ready. Until that second scan starts it is still idle, so the item kept for
// it must stay kept: other relays scan in between.
func TestModelPreferenceKeptBetweenRefusedClaimAndRescan(t *testing.T) {
	s, hub := modelPreferenceHive(t, true)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ledger.SetAdmissionCheck(func(req claims.Request) (string, error) {
		if req.Issue == 1 {
			return "owner grace: test", nil
		}
		return "", nil
	})
	s.deps.IssueClaims = ledger
	unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
	preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)

	// Bob's relay is idle, so #2 is kept for it.
	hub.selectTask(preferred)
	rotationSetIssues(s, 2)
	wantKeptForPreferredModel(t, "setup: the unlisted model", hub.selectTask(unlisted))

	// Bob's relay picks #1 first, and the claim on #1 is refused at commit.
	rotationSetIssues(s, 1)
	turn := hub.rotationRelayBegin(preferred)
	pass := &selectPassState{}
	if msg := hub.selectTaskPass(preferred, pass); msg != nil || !pass.retry {
		t.Fatalf("setup: the first scan answered %+v (retry %t), want a refused claim and a second scan", msg, pass.retry)
	}

	// Alice's relay scans before bob's second scan.
	rotationSetIssues(s, 2)
	msg := hub.selectTask(unlisted)
	if msg != nil && msg.Type == "task_assign" {
		t.Fatalf("the unlisted model was handed #%d between the preferred relay's refused claim and its second scan", msg.Number)
	}
	wantKeptForPreferredModel(t, "the unlisted model", msg)

	pass.retry = false
	second := hub.rotationRelaySettle(preferred, turn, hub.selectTaskPass(preferred, pass), time.Now())
	wantHandedIssue(t, "the preferred model", second, 2)
}
