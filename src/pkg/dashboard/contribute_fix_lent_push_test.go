package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// lentPushHub is a rework hub with lending set to mode, a reader relay
// ("reader", tier contributor, the lent capability) denied push on
// org/r#7, and cached facts and level for it. The mint hook hands out
// numbered keys; revoked keys are recorded.
type lentPushHub struct {
	hub     *ContributeWSHub
	srv     *Server
	store   *stagelabels.Store
	reader  *ContributorConnection
	sent    *[]WSMessage
	mu      sync.Mutex
	minted  []string
	revoked []string
	mintErr error
}

func newLentPushHub(t *testing.T, mode string) *lentPushHub {
	t.Helper()
	hub, srv, store := reworkHub(t)
	lp := &lentPushHub{hub: hub, srv: srv, store: store}
	srv.deps.Config.Hub.ContributeFixLentPush = mode
	// The reader is a contributor-tier relay; the default minimum is trusted,
	// so these tests lower it explicitly.
	srv.deps.Config.Hub.ContributeFixLentPushMinTier = "contributor"
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"reader": fixAccessDenied}, fixAccessAllowed)
	hub.fixPushMintHook = func(tier, repo string) (string, error) {
		lp.mu.Lock()
		defer lp.mu.Unlock()
		if lp.mintErr != nil {
			return "", lp.mintErr
		}
		tok := "ghs_lent_" + tier + "_" + string(rune('a'+len(lp.minted)))
		lp.minted = append(lp.minted, tok)
		return tok, nil
	}
	hub.fixPushRevokeHook = func(tok string) error {
		lp.mu.Lock()
		defer lp.mu.Unlock()
		lp.revoked = append(lp.revoked, tok)
		return nil
	}
	fixPRStates(hub, nil)
	lp.sent = captureFixDispatch(hub)
	noteRework(store, "org/r", 7, stagelabels.ReturnedToContributor, "alice")
	lp.seedFacts(fixPushFactsEntry{author: "alice", headRepo: "org/r", headRef: "feat", headSHA: "abc"})
	lp.seedLevel("reader", "read")
	lp.reader = fixConn(hub, "reader", fixCaps(capFixPRInterrupt, capFixLentPush), time.Now())
	return lp
}

func (lp *lentPushHub) seedFacts(f fixPushFactsEntry) {
	f.at = time.Now()
	lp.hub.fixPushFactsMu.Lock()
	if lp.hub.fixPushFacts == nil {
		lp.hub.fixPushFacts = map[string]fixPushFactsEntry{}
	}
	lp.hub.fixPushFacts[fixqueue.Key("org/r", 7)] = f
	lp.hub.fixPushFactsMu.Unlock()
}

func (lp *lentPushHub) seedLevel(login, level string) {
	lp.hub.fixPushLevelsMu.Lock()
	if lp.hub.fixPushLevels == nil {
		lp.hub.fixPushLevels = map[string]fixPushLevelEntry{}
	}
	lp.hub.fixPushLevels["org/r\x00"+strings.ToLower(login)] = fixPushLevelEntry{canPush: level == "write" || level == "admin", level: level, at: time.Now()}
	lp.hub.fixPushLevelsMu.Unlock()
}

func (lp *lentPushHub) enqueue() {
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})
}

func (lp *lentPushHub) revokedKeys() []string {
	lp.hub.fixPushRevokes.Wait()
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return append([]string(nil), lp.revoked...)
}

func (lp *lentPushHub) frames(typ string) []WSMessage {
	var out []WSMessage
	for _, m := range *lp.sent {
		if m.Type == typ {
			out = append(out, m)
		}
	}
	return out
}

// Off (the default): a relay that cannot push is never offered the PR, and
// no key is minted.
func TestFixLentPushOffOffersNothing(t *testing.T) {
	lp := newLentPushHub(t, "")
	lp.enqueue()
	if msg := lp.hub.selectFixTask(lp.reader); msg != nil {
		t.Fatalf("lending off: ready = %+v, want nil", msg)
	}
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, time.Now()); got != "off" {
		t.Fatalf("refusal = %q, want off", got)
	}
	if len(lp.minted) != 0 {
		t.Fatalf("minted %v with lending off", lp.minted)
	}
}

// Always: the reader is offered the PR alone, with the lent prompt and the
// PR's branch, and no key rides in task_assign. The key arrives after
// task_accepted, is renewed by the heartbeat and revoked when the task
// completes.
func TestFixLentPushAlwaysLendsAndRevokes(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 {
		t.Fatalf("ready = %+v, want the lent fix", msg)
	}
	pr := msg.FixPRs[0]
	if !pr.LentPush || pr.HeadRepo != "org/r" || pr.HeadRef != "feat" || pr.HeadSHA != "abc" {
		t.Fatalf("fix PR = %+v, want lent with the PR's branch", pr)
	}
	if msg.GitHubToken != "" || len(lp.minted) != 0 {
		t.Fatalf("a key was minted or sent before task_accepted: token=%q minted=%v", msg.GitHubToken, lp.minted)
	}
	for _, want := range []string{"@alice opened it, not you", "lent this task a key", "$HIVE_FIX_PUSH --pr org/r#7", fixNeedsWorkflowsMarker + ":"} {
		if !strings.Contains(msg.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, msg.Prompt)
		}
	}
	if !lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("the task is not marked lent")
	}

	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	creds := lp.frames("fix_push_credential")
	if len(creds) != 1 || creds[0].TaskID != msg.TaskID || creds[0].Repo != "org/r" || creds[0].Number != 7 ||
		creds[0].GitHubToken != "ghs_lent_contributor_a" || creds[0].TokenExpiresAt == "" {
		t.Fatalf("credential frames = %+v, want one for the task", creds)
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	if len(lp.minted) != 1 {
		t.Fatalf("a second task_accepted minted again: %v", lp.minted)
	}

	// Not due yet: no renewal.
	lp.hub.maybeRefreshFixPushKeys(lp.reader)
	if len(lp.minted) != 1 {
		t.Fatalf("renewed before due: %v", lp.minted)
	}
	lp.hub.fixPushKeysMu.Lock()
	lp.hub.fixPushKeys[msg.TaskID].mintedAt = time.Now().Add(-wsTokenRefreshPeriod)
	lp.hub.fixPushKeysMu.Unlock()
	lp.hub.maybeRefreshFixPushKeys(lp.reader)
	if len(lp.minted) != 2 || len(lp.frames("fix_push_credential")) != 2 {
		t.Fatalf("renewal: minted %v, frames %d", lp.minted, len(lp.frames("fix_push_credential")))
	}

	lp.hub.completeFixTaskFrame(lp.reader, WSMessage{TaskID: msg.TaskID, LentPushResult: fixLentPushPushed})
	if got := lp.revokedKeys(); len(got) != 2 {
		t.Fatalf("revoked %v, want both keys", got)
	}
	if lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("the key entry outlived the task")
	}
}

// Own work first: a PR the relay can push with its own login is offered
// before one it would be lent a key for.
func TestFixLentPushOwnWorkFirst(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.hub.fixPushAccessHook = func(_ string, _ string, number int) fixAccess {
		if number == 7 {
			return fixAccessDenied
		}
		return fixAccessAllowed
	}
	lp.enqueue()
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 8, HeadSHA: "def", OpenedAt: time.Now()})
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 8 || msg.FixPRs[0].LentPush {
		t.Fatalf("ready = %+v, want the relay's own PR first", msg)
	}
}

// Every refusal rule, one at a time.
func TestFixLentPushRefusalRules(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		mode  string
		setup func(*lentPushHub)
		want  string
	}{
		{"lendable", config.FixLentPushAlways, nil, ""},
		{"no key", config.FixLentPushAlways, func(lp *lentPushHub) { lp.hub.fixPushMintHook = nil }, "no-key"},
		{"old relay", config.FixLentPushAlways, func(lp *lentPushHub) { lp.reader.capabilities = fixCaps(capFixPRInterrupt) }, "relay-too-old"},
		{"newcomer", config.FixLentPushAlways, func(lp *lentPushHub) { lp.reader.profile.TrustTier = "newcomer" }, "tier"},
		{"advisor", config.FixLentPushAlways, func(lp *lentPushHub) { lp.reader.profile.TrustTier = "advisor" }, "tier"},
		{"below min tier", config.FixLentPushAlways, func(lp *lentPushHub) { lp.srv.deps.Config.Hub.ContributeFixLentPushMinTier = "trusted" }, "tier"},
		{"contributor below the default min tier", config.FixLentPushAlways, func(lp *lentPushHub) { lp.srv.deps.Config.Hub.ContributeFixLentPushMinTier = "" }, "tier"},
		{"trusted at the default min tier", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.srv.deps.Config.Hub.ContributeFixLentPushMinTier = ""
			lp.reader.profile.TrustTier = "trusted"
		}, ""},
		{"merger above min", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.srv.deps.Config.Hub.ContributeFixLentPushMinTier = "trusted"
			lp.reader.profile.TrustTier = "merger"
		}, ""},
		{"no read access", config.FixLentPushAlways, func(lp *lentPushHub) { lp.seedLevel("reader", "none") }, "no-read-access"},
		{"fork deleted", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.seedFacts(fixPushFactsEntry{author: "alice", headSHA: "abc"})
		}, "fork-deleted"},
		{"fork without maintainer edits", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.seedFacts(fixPushFactsEntry{author: "alice", headRepo: "alice/r", headRef: "feat", headSHA: "abc"})
		}, "fork-no-maintainer-edits"},
		{"fork with maintainer edits", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.seedFacts(fixPushFactsEntry{author: "alice", headRepo: "alice/r", headRef: "feat", headSHA: "abc", maintainerCanModify: true})
		}, ""},
		{"refused at this head", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.store.SetLentPushRefusedHead(stagelabels.Key("org/r", 7), "abc")
		}, "refused-at-head"},
		{"refused at an older head", config.FixLentPushAlways, func(lp *lentPushHub) {
			lp.store.SetLentPushRefusedHead(stagelabels.Key("org/r", 7), "old")
		}, ""},
		{"fallback, a pusher may come", config.FixLentPushFallback, func(lp *lentPushHub) {
			fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt), now)
		}, "waiting-for-pusher"},
		{"fallback, nobody connected can push", config.FixLentPushFallback, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLentPushHub(t, tc.mode)
			if tc.setup != nil {
				tc.setup(lp)
			}
			if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, now); got != tc.want {
				t.Fatalf("refusal = %q, want %q", got, tc.want)
			}
		})
	}
}

// Fallback lends after the PR has waited an hour even while a relay that
// could push is connected.
func TestFixLentPushFallbackAfterWait(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushFallback)
	fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt), time.Now())
	rec, _ := lp.store.Get(stagelabels.Key("org/r", 7))
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, rec.EnteredAt.Add(fixLentPushWait)); got != "" {
		t.Fatalf("after the wait: refusal = %q, want lendable", got)
	}
}

// A refused lent push returns the PR without counting an attempt, books no
// push hold on the contributor, saves the head, and revokes the key.
func TestFixLentPushRefusedReturnsWithoutAttempt(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || !msg.FixPRs[0].LentPush {
		t.Fatalf("ready = %+v, want the lent fix", msg)
	}
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	lp.hub.failFixTask(lp.reader, WSMessage{Type: "task_failed", TaskID: msg.TaskID, Reason: fixPushRefusal,
		LentPushResult: fixLentPushRefused, LentPushDetail: strings.Repeat("x", 1000)})

	queued := lp.hub.fixQueue().Queued("")
	if len(queued) != 1 || queued[0].Number != 7 || queued[0].Attempts != 0 {
		t.Fatalf("queued = %+v, want the PR back with no attempt counted", queued)
	}
	if _, held := lp.hub.contributorRepoPushHeldLogin("reader", "org/r", time.Now()); held {
		t.Fatal("a refused lent push booked a push hold on the contributor")
	}
	if rec, _ := lp.store.Get(stagelabels.Key("org/r", 7)); rec.LentPushRefusedHead != "abc" {
		t.Fatalf("refused head = %q, want abc", rec.LentPushRefusedHead)
	}
	if got := lp.revokedKeys(); len(got) != 1 {
		t.Fatalf("revoked %v, want the task's key", got)
	}
	if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, time.Now()); got != "refused-at-head" {
		t.Fatalf("refusal after a refused push = %q, want refused-at-head", got)
	}
}

// A lent worker that finds its fix needs a workflow file ends the lending for
// that head: the PR goes back with no attempt and no turn counted, and only a
// relay that can push workflow files with its own login is offered it
// (hivecommons/hive#28151).
func TestFixLentPushNeedsWorkflowFiles(t *testing.T) {
	const reason = fixNeedsWorkflowsMarker + ": .github/workflows/ci.yml must pin the Go version"
	key := stagelabels.Key("org/r", 7)
	for _, tc := range []struct {
		name string
		end  func(lp *lentPushHub, taskID string)
		want string
	}{
		{"blocked verdict", func(lp *lentPushHub, id string) {
			lp.hub.completeFixTaskFrame(lp.reader, WSMessage{Type: "task_complete", TaskID: id, VerdictReason: reason, VerdictBlocked: true})
		}, "needs-workflow-files"},
		{"failure line", func(lp *lentPushHub, id string) {
			lp.hub.failFixTask(lp.reader, WSMessage{Type: "task_failed", TaskID: id, Reason: reason})
		}, "needs-workflow-files"},
		{"push command refusal", func(lp *lentPushHub, id string) {
			lp.hub.failFixTask(lp.reader, WSMessage{Type: "task_failed", TaskID: id, Reason: "the push was refused",
				LentPushResult: fixLentPushRefused, LentPushDetail: fixLentPushWorkflowFiles})
		}, "refused-at-head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLentPushHub(t, config.FixLentPushAlways)
			lp.enqueue()
			msg := lp.hub.selectFixTask(lp.reader)
			if msg == nil || !msg.FixPRs[0].LentPush {
				t.Fatalf("ready = %+v, want the lent fix", msg)
			}
			lp.store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: "abc", Count: 2, At: time.Now()})
			lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
			tc.end(lp, msg.TaskID)

			queued := lp.hub.fixQueue().Queued("")
			if len(queued) != 1 || queued[0].Number != 7 || queued[0].Attempts != 0 {
				t.Fatalf("queued = %+v, want the PR back with no attempt counted", queued)
			}
			if rec, _ := lp.store.Get(key); rec.ReworkRequeue.Count != 1 {
				t.Fatalf("turns = %d, want the lent turn given back", rec.ReworkRequeue.Count)
			}
			if _, found := lp.srv.clankerLaneClaims().noWorkAtHead("org/r", 7, "abc"); found {
				t.Fatal("the head was recorded as needing no push")
			}
			if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, time.Now()); got != tc.want {
				t.Fatalf("refusal = %q, want %q", got, tc.want)
			}
			writer := fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt), time.Now())
			if got := lp.hub.takeableFixesCtx(context.Background(), writer, queued)[queued[0].Key()]; got != fixTakeOwn {
				t.Fatalf("writer take = %v, want its own login", got)
			}
			canUpdate := false
			writer.capabilities.CanUpdateWorkflows = &canUpdate
			if got := lp.hub.takeableFixesCtx(context.Background(), writer, queued); len(got) != 0 {
				t.Fatalf("takeable = %v, want nothing for a token without the workflow scope", got)
			}
			if _, needs := lp.hub.fixNeedsWorkflows("org/r", 7, "def"); needs {
				t.Fatal("a new head still reads as needing a workflow file")
			}
		})
	}
}

// Only a reason that begins with the marker is a report: one that quotes it
// later, as the lent instruction does, is not.
func TestFixLentWorkflowsReportNeedsLeadingMarker(t *testing.T) {
	quoted := "the task says to use `" + fixNeedsWorkflowsMarker + ": <file>`, which does not apply"
	if _, ok := fixLentWorkflowsReport(WSMessage{VerdictReason: quoted}); ok {
		t.Fatalf("%q read as a report", quoted)
	}
	backquoted := "`" + fixNeedsWorkflowsMarker + ":` .github/workflows/ci.yml"
	note, ok := fixLentWorkflowsReport(WSMessage{Reason: backquoted})
	if !ok || note != ".github/workflows/ci.yml" {
		t.Fatalf("report of %q = %q, %v; want the file", backquoted, note, ok)
	}
}

// With no connected relay that can push a workflow file, the simple workflow
// asks with that reason instead of keeping the PR queued; a connected pusher
// or a person's decision ends the question.
func TestFixLentPushWorkflowFilesQuestion(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	// The server reads a person's decision from the hub's store, as in
	// production, where both use the shared one.
	lp.srv.stageStore = lp.store
	simpleMode(lp.srv, true)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || !msg.FixPRs[0].LentPush {
		t.Fatalf("ready = %+v, want the lent fix", msg)
	}
	lp.hub.completeFixTaskFrame(lp.reader, WSMessage{Type: "task_complete", TaskID: msg.TaskID,
		VerdictReason: fixNeedsWorkflowsMarker + ": .github/workflows/ci.yml", VerdictBlocked: true})
	if queued := lp.hub.fixQueue().Queued(""); len(queued) != 0 {
		t.Fatalf("queued = %+v, want the unpushable fix off the queue", queued)
	}
	it := StageTrackerItem{Kind: "pr", Repo: "org/r", Number: 7, Head: "abc", Author: "alice",
		Stage: stagelabels.ReturnedToContributor.Number(), Reason: "check-failing:build"}
	got := lp.srv.simplePRFindingText(it, lp.srv.clankerLaneClaims())
	if !strings.Contains(got, "changes a workflow file") || !strings.Contains(got, ".github/workflows/ci.yml") {
		t.Fatalf("finding = %q, want the workflow reason and the file", got)
	}
	writer := fixConn(lp.hub, "writer", fixCaps(capFixPRInterrupt), time.Now())
	if got := lp.srv.simpleWorkflowsFinding(it); got != "" {
		t.Fatalf("finding with a pusher connected = %q, want none", got)
	}
	canUpdate := false
	writer.capabilities.CanUpdateWorkflows = &canUpdate
	lp.store.NoteDirection(stagelabels.Key("org/r", 7), time.Now().Add(time.Second), false)
	if got := lp.srv.simpleWorkflowsFinding(it); got != "" {
		t.Fatalf("finding after a decision = %q, want none", got)
	}
}

// A failed mint withdraws the task: the relay is told to stop and the PR
// goes back without an attempt counted.
func TestFixLentPushMintFailureWithdraws(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil {
		t.Fatal("want the lent fix")
	}
	lp.mintErr = errors.New("app down")
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	revokes := lp.frames("task_revoke")
	if len(revokes) != 1 || revokes[0].TaskID != msg.TaskID || revokes[0].Reason != fixLentPushMintFailed {
		t.Fatalf("task_revoke frames = %+v", revokes)
	}
	if lp.hub.fixTaskOnConnection(lp.reader, msg.TaskID) || lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("the withdrawn task is still held")
	}
	if queued := lp.hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Attempts != 0 {
		t.Fatalf("queued = %+v, want the PR back with no attempt", queued)
	}
}

// A key whose dispatch is no longer in flight is ended by the sweep; a
// socket drop alone does not end it.
func TestFixLentPushSweepEndsStaleKeys(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	lp.enqueue()
	msg := lp.hub.selectFixTask(lp.reader)
	lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
	lp.hub.endStaleFixPushKeys(lp.hub.fixQueue())
	if !lp.hub.fixTaskLent(msg.TaskID) {
		t.Fatal("an in-flight task's key was ended")
	}
	lp.hub.fixQueue().Release("reader", msg.TaskID)
	lp.hub.endStaleFixPushKeys(lp.hub.fixQueue())
	if lp.hub.fixTaskLent(msg.TaskID) || len(lp.revokedKeys()) != 1 {
		t.Fatal("a released task's key was not ended and revoked")
	}
}

// The two keys round-trip through the Hub settings and bad values are
// refused.
func TestHubSettingsFixLentPush(t *testing.T) {
	s, deps := apiServer(t)
	settings, _ := hubSettingsFromGet(t, s)
	if settings["contribute_fix_lent_push"] != "off" || settings["contribute_fix_lent_push_min_tier"] != "trusted" {
		t.Fatalf("defaults = %v / %v", settings["contribute_fix_lent_push"], settings["contribute_fix_lent_push_min_tier"])
	}
	if rec := doPut(s, governorHubPath, map[string]any{"contribute_fix_lent_push": " Fallback ", "contribute_fix_lent_push_min_tier": "trusted"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if h := deps.Config.Hub; h.ContributeFixLentPush != "fallback" || h.ContributeFixLentPushMinTier != "trusted" {
		t.Fatalf("stored %q / %q", h.ContributeFixLentPush, h.ContributeFixLentPushMinTier)
	}
	for _, bad := range []map[string]any{
		{"contribute_fix_lent_push": "sometimes"},
		{"contribute_fix_lent_push_min_tier": "newcomer"},
		{"contribute_fix_lent_push_min_tier": "advisor"},
	} {
		if rec := doPut(s, governorHubPath, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if deps.Config.Hub.ContributeFixLentPush != "fallback" {
		t.Fatal("a rejected PUT changed the mode")
	}
}
