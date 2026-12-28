package dashboard

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// lentAtOnceRelay connects login on a relay that holds no GitHub credential of
// its own while the login may push: fallback mode lends it a key with no wait.
func lentAtOnceRelay(lp *lentPushHub, login string) *ContributorConnection {
	lp.seedLevel(login, "write")
	return fixConn(lp.hub, login, fixCaps(capFixPRInterrupt, capFixLentPush, capNoOwnGitHubPush), time.Now())
}

// The fallback hour protects nobody while another connected relay is lent the
// key at once, so it does not hold the reader back.
func TestFixLentPushNoWaitWhenAnotherRelayIsLentAtOnce(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushFallback)
	lentAtOnceRelay(lp, "writer")
	rec, _ := lp.store.Get(stagelabels.Key("org/r", 7))
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt); got != "" {
		t.Fatalf("refusal = %q, want the reader lendable at once, as the writer is", got)
	}
}

// The hour still stands when the other relay could push with its own
// credential, or could not be lent a key itself.
func TestFixLentPushStillWaitsForARealPusher(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps []string
		tier string
	}{
		{"it holds its own credential", []string{capFixPRInterrupt, capFixLentPush}, "contributor"},
		{"it cannot use a lent key", []string{capFixPRInterrupt, capNoOwnGitHubPush}, "contributor"},
		{"its tier is below the minimum", []string{capFixPRInterrupt, capFixLentPush, capNoOwnGitHubPush}, "newcomer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLentPushHub(t, config.FixLentPushFallback)
			other := lentAtOnceRelay(lp, "writer")
			other.capabilities = fixCaps(tc.caps...)
			other.profile.TrustTier = tc.tier
			rec, _ := lp.store.Get(stagelabels.Key("org/r", 7))
			if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt); got != "waiting-for-pusher" {
				t.Fatalf("refusal = %q, want waiting-for-pusher", got)
			}
		})
	}
}

// A returned pull request neither login can push to on its own is kept for the
// idle relay on the preferred model, which is then lent the key.
func TestModelPreferenceReworkReachesARelayThatNeedsALentKey(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushFallback)
	lp.srv.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	preferred := lp.reader
	preferred.model = preferredModelForTest
	unlisted := lentAtOnceRelay(lp, "writer")
	unlisted.role, unlisted.model = rotationTestRole, unlistedModelForTest
	lp.srv.contributorRotationStore().Ask(rotationAsk{Worker: relayRotationWorker(preferred), Login: "reader", Model: preferredModelForTest}, time.Now())
	lp.enqueue()

	if msg := lp.hub.selectFixOnlyTask(unlisted); msg == nil || msg.Type != "task_unavailable" {
		t.Fatal("the unlisted model was handed the rework, want it kept for the preferred model, which can be lent the key too")
	}
	msg := lp.hub.selectFixOnlyTask(preferred)
	wantHandedIssue(t, "the preferred model", msg, 7)
	if len(msg.FixPRs) != 1 || !msg.FixPRs[0].LentPush {
		t.Fatalf("fix PRs = %+v, want #7 with a lent key", msg.FixPRs)
	}
}

// The hand-out's log line says who else could not be lent the key, and why.
func TestFixLentPushHandOutLogsWhoWasNotLent(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.seedLevel("newbie", "read")
	fixConn(lp.hub, "newbie", fixCaps(capFixPRInterrupt, capFixLentPush), time.Now()).profile.TrustTier = "newcomer"
	lp.seedLevel("owner", "write")
	fixConn(lp.hub, "owner", fixCaps(capFixPRInterrupt), time.Now())
	var logs bytes.Buffer
	lp.hub.logger = slog.New(slog.NewTextHandler(&logs, nil))
	lp.enqueue()
	if msg := lp.hub.selectFixTask(lp.reader); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("ready = %+v, want the lent fix", msg)
	}
	if !strings.Contains(logs.String(), `not_lent="newbie: tier"`) {
		t.Fatal(`the hand-out was logged without not_lent="newbie: tier"`)
	}
}
