package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26397: a relay started without GH_TOKEN — a supported
// state (bin/contributor-agent.sh) — runs with a git credential helper that
// answers an empty password, so a fix-pr the hub expects its login to push is
// refused ("Invalid username or token") and the run is thrown away, burning
// one of the PR's few hand-outs. Such a relay declares
// no_own_github_credential_v1; these tests pin that the hub then never hands
// it a non-lent fix-pr, lends it a key where the config allows, keeps the PR
// queued where it does not, and does not make it wait out the fallback hour
// when its own login already has push access.

// newNoCredHub is a rework hub whose relay "writer" (tier contributor, the
// lent and no-credential capabilities) MAY push to org/r#7 with its own login
// — the access hook and the cached level both say so — but holds no GitHub
// credential of its own.
func newNoCredHub(t *testing.T, mode string) *lentPushHub {
	t.Helper()
	lp := newLentPushHub(t, mode)
	lp.hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"writer": fixAccessAllowed}, fixAccessAllowed)
	lp.seedLevel("writer", "write")
	lp.hub.mu.Lock()
	delete(lp.hub.connections, lp.reader.connID)
	lp.hub.mu.Unlock()
	lp.reader = fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt, capFixLentPush, capNoOwnGitHubPush), time.Now())
	return lp
}

// Lending off: the PR is never handed to a relay that cannot push it, and no
// key is minted. The PR stays queued for a relay that can.
func TestFixNoOwnCredentialLendingOffLeavesPRQueued(t *testing.T) {
	lp := newNoCredHub(t, "")
	lp.enqueue()
	if msg := lp.hub.selectFixTask(lp.reader); msg != nil {
		t.Fatalf("lending off: ready = %+v, want nil", msg)
	}
	queued := lp.hub.fixQueue().Queued("")
	if len(queued) != 1 || queued[0].Number != 7 {
		t.Fatalf("queued = %+v, want the PR to stay queued", queued)
	}
	if len(lp.minted) != 0 {
		t.Fatalf("minted %v with lending off", lp.minted)
	}
	if got := lp.hub.fixTakeFor(context.Background(), lp.reader, "writer", "org/r", 7, "alice"); got != fixTakeNo {
		t.Fatalf("fixTakeFor = %v, want fixTakeNo", got)
	}
}

// Lending on: the relay is offered the PR lent a key — never as its own —
// with the lent prompt and the PR's branch, and the key still arrives only
// after task_accepted.
func TestFixNoOwnCredentialLentWhenAllowed(t *testing.T) {
	for _, mode := range []string{config.FixLentPushAlways, config.FixLentPushFallback} {
		t.Run(mode, func(t *testing.T) {
			lp := newNoCredHub(t, mode)
			lp.enqueue()
			msg := lp.hub.selectFixTask(lp.reader)
			if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 {
				t.Fatalf("ready = %+v, want the lent fix", msg)
			}
			pr := msg.FixPRs[0]
			if !pr.LentPush || pr.HeadRepo != "org/r" || pr.HeadRef != "feat" {
				t.Fatalf("fix PR = %+v, want lent with the PR's branch", pr)
			}
			if msg.GitHubToken != "" || len(lp.minted) != 0 {
				t.Fatalf("a key was minted or sent before task_accepted: token=%q minted=%v", msg.GitHubToken, lp.minted)
			}
			for _, want := range []string{"lent this task a key", "$HIVE_FIX_PUSH --pr org/r#7"} {
				if !strings.Contains(msg.Prompt, want) {
					t.Errorf("prompt lacks %q:\n%s", want, msg.Prompt)
				}
			}
			if !lp.hub.fixTaskLent(msg.TaskID) {
				t.Fatal("the task is not marked lent")
			}
			lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
			if creds := lp.frames("fix_push_credential"); len(creds) != 1 {
				t.Fatalf("credential frames = %+v, want one for the task", creds)
			}
		})
	}
}

// The control: the same allowed login on a relay that did NOT declare
// (every relay before #26397, or one that cannot tell) is still offered the
// PR as its own, never lent one.
func TestFixNoOwnCredentialControlRelayKeepsOwnPush(t *testing.T) {
	lp := newNoCredHub(t, config.FixLentPushAlways)
	lp.reader = fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt, capFixLentPush), time.Now())
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || len(msg.FixPRs) != 1 || msg.FixPRs[0].LentPush {
		t.Fatalf("ready = %+v, want the relay's own PR, not lent", msg)
	}
	if got := lp.hub.fixTakeFor(context.Background(), lp.reader, "writer", "org/r", 7, "alice"); got != fixTakeOwn {
		t.Fatalf("fixTakeFor = %v, want fixTakeOwn", got)
	}
}

// The take rules for a relay without a credential of its own: allowed,
// unchecked, unknown and denied access answers, and a repository not served
// by GitHub (no key to lend, no GitHub credential to miss).
func TestFixNoOwnCredentialTakeRules(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name     string
		mode     string
		access   fixAccess
		forge    string
		author   string
		declares bool
		want     fixTake
	}{
		{name: "allowed, declared, lending off", access: fixAccessAllowed, declares: true, want: fixTakeNo},
		{name: "allowed, declared, lending on", mode: config.FixLentPushAlways, access: fixAccessAllowed, declares: true, want: fixTakeLent},
		{name: "allowed, not declared", mode: config.FixLentPushAlways, access: fixAccessAllowed, want: fixTakeOwn},
		{name: "unchecked, declared, lending off", access: fixAccessUnchecked, declares: true, want: fixTakeNo},
		{name: "unchecked, not declared", access: fixAccessUnchecked, want: fixTakeOwn},
		{name: "denied, declared", mode: config.FixLentPushAlways, access: fixAccessDenied, declares: true, want: fixTakeLent},
		{name: "unknown, declared, the author exception is not an own-push hope", mode: config.FixLentPushAlways, access: fixAccessUnknown, author: "writer", declares: true, want: fixTakeLent},
		{name: "unknown, not declared, the author is still offered it", mode: config.FixLentPushAlways, access: fixAccessUnknown, author: "writer", want: fixTakeOwn},
		{name: "allowed, declared, off-GitHub forge keeps the own take", mode: config.FixLentPushAlways, access: fixAccessAllowed, forge: config.ForgeForgejo, declares: true, want: fixTakeOwn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newNoCredHub(t, tc.mode)
			lp.hub.fixPushAccessHook = func(_ string, _ string, _ int) fixAccess { return tc.access }
			if tc.forge != "" {
				lp.srv.deps.Config.Project.Forge = tc.forge
			}
			caps := []string{capFixPRInterrupt, capFixLentPush}
			if tc.declares {
				caps = append(caps, capNoOwnGitHubPush)
			}
			c := fixConn(lp.hub, "writer", fixCaps(caps...), now)
			if got := lp.hub.fixTakeFor(context.Background(), c, "writer", "org/r", 7, tc.author); got != tc.want {
				t.Fatalf("fixTakeFor = %v, want %v", got, tc.want)
			}
		})
	}
}

// Fallback does not make a credential-less relay wait out the hour when its
// login already has push access: the key grants nothing the login lacks, and
// this relay can never be the pusher the hour waits for. A denied login on
// the same relay still waits, exactly as before.
func TestFixNoOwnCredentialFallbackSkipsWaitOnlyWhenLoginCanPush(t *testing.T) {
	lp := newNoCredHub(t, config.FixLentPushFallback)
	// A relay whose access is unknown keeps fixNoPusher false, so the
	// fallback wait is the only thing that could hold the PR back.
	fixConn(lp.hub, "stranger", fixCaps(capFixPRInterrupt), time.Now())
	rec, _ := lp.store.Get(stagelabels.Key("org/r", 7))
	if rec.EnteredAt.IsZero() {
		t.Fatal("no stage record for the PR")
	}
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt); got != "" {
		t.Fatalf("allowed login, no credential: refusal = %q, want lendable at once", got)
	}
	// The same relay with a denied login waits out the hour as before.
	lp.hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"writer": fixAccessDenied}, fixAccessAllowed)
	lp.seedLevel("writer", "read")
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt); got != "waiting-for-pusher" {
		t.Fatalf("denied login, no credential: refusal = %q, want waiting-for-pusher", got)
	}
	// And after the hour it is lendable, as before.
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt.Add(fixLentPushWait)); got != "" {
		t.Fatalf("denied login after the wait: refusal = %q, want lendable", got)
	}
}

// A queued PR that has since closed is still cleared when every relay lacks a
// credential: the take stays open so the dispatch pass drops it, and nothing
// is handed out.
func TestFixNoOwnCredentialClearsClosedPR(t *testing.T) {
	for _, mode := range []string{"", config.FixLentPushFallback} {
		t.Run("mode="+mode, func(t *testing.T) {
			lp := newNoCredHub(t, mode)
			lp.seedFacts(fixPushFactsEntry{gone: true})
			fixPRStates(lp.hub, map[string]fixPRState{"org/r#7": fixPRStateGone})
			lp.enqueue()
			if msg := lp.hub.selectFixTask(lp.reader); msg != nil {
				t.Fatalf("ready = %+v, want nothing handed out for a closed PR", msg)
			}
			if queued := lp.hub.fixQueue().Queued(""); len(queued) != 0 {
				t.Fatalf("queued = %+v, want the closed PR dropped", queued)
			}
		})
	}
}

// A rerouted PR is no exception: a relay with no credential takes it with a
// lent key or not at all, while a relay that declared nothing still takes it
// as its own.
func TestFixNoOwnCredentialReroutedPR(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		declares   bool
		want       fixTake
	}{
		{"declared, lending on", config.FixLentPushFallback, true, fixTakeLent},
		{"declared, lending off", "", true, fixTakeNo},
		{"not declared", "", false, fixTakeOwn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newNoCredHub(t, tc.mode)
			c := lp.reader
			if !tc.declares {
				c = fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt, capFixLentPush), time.Now())
			}
			it := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", RerouteFrom: "alice", RerouteBy: "owner"}
			if got := lp.hub.takeableFixes(c, []fixqueue.Item{it})[it.Key()]; got != tc.want {
				t.Fatalf("take = %v, want %v", got, tc.want)
			}
		})
	}
}
