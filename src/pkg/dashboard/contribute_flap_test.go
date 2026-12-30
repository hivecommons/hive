package dashboard

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// hivecommons/hive#13579: a contributor relay handed #13579 dropped its
// socket a minute later, 18 times in 12 hours. The disconnect release booked
// a run-log row and a cooldown but never released the issue claim, and every
// resume renewed it, so the hive's own scanner/coder saw "live issue claim"
// for 15 hours. A disconnect release that survives the #7838 grace window
// must release the claim.
func TestContributorDisconnect_ReleasesIssueClaim(t *testing.T) {
	shortDisconnectGrace(t, 0)
	hub, s, l := claimsHub(t)
	drainGraceBookings(t, hub)
	setStatusIssues(s, intgIssue(7, "flappy", "someone", nil))
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "repires", ContributorID: "c-repires", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	msg := hub.selectTask(c)
	if msg == nil || msg.Number != 7 {
		t.Fatalf("assignment = %+v, want #7", msg)
	}
	if _, ok := l.Lookup("myorg/repo1", 7); !ok {
		t.Fatal("precondition: contributor claim recorded on assignment")
	}
	hub.setLeaseClaim("c-repires", msg.TaskID, ghpkg.IssueClaimMark{Identity: "repires", ExpiresAt: time.Now().Add(time.Hour)}, true)

	task := &WSTaskAssign{TaskID: msg.TaskID, Repo: "myorg/repo1", Number: 7, Key: "myorg/repo1#7"}
	c.mu.Lock()
	c.currentTask = nil
	c.mu.Unlock()
	hub.bookAbandonmentAfterGrace(c, task, time.Now().Add(-time.Minute))

	if got, ok := l.Lookup("myorg/repo1", 7); ok {
		t.Fatalf("disconnect release left the issue claim live: %+v", got)
	}
	// The lease itself stays resumable (#4260) but no longer mirrors a claim.
	hub.leaseMu.Lock()
	lease := hub.leases[leaseKey("c-repires", msg.TaskID)]
	hub.leaseMu.Unlock()
	if lease == nil {
		t.Fatal("lease should survive the disconnect release so a late resume can re-adopt it")
	}
	if lease.claimedBy != "" || !lease.claimExpiresAt.IsZero() || lease.claimPosted {
		t.Fatalf("lease still mirrors a released claim: by=%q until=%v posted=%v", lease.claimedBy, lease.claimExpiresAt, lease.claimPosted)
	}
}

// hivecommons/hive#28632: a worker restart drops each claim within minutes,
// and the claim is released on disconnect. Nobody worked on the issue, so
// the releases must not count toward the "workers left without a pull
// request" limit: after two of them the issue is back on offer (the second
// cycle re-assigns it), not parked for a person. The disconnect release
// frees the claim but deliberately leaves the lease re-adoptable, and #7773
// keeps an item that is still resumable off other contributors — so the
// second cycle waits for the dropped worker's lease to expire past
// leaseTTL (pruneExpiredLeases, the other vanish path #28632 frees) before
// the next worker is offered the issue.
func TestContributorDisconnect_ReleasesDoNotSpendTheIssueTurns(t *testing.T) {
	shortDisconnectGrace(t, 0)
	hub, s, l := claimsHub(t)
	drainGraceBookings(t, hub)
	simpleMode(s, true)
	hub.stageStore = stagelabels.NewStore("", nil)
	s.stageStore = hub.stageStore
	hub.stageStore.Observe(stagelabels.Key("myorg/repo1", 7), stagelabels.Actionable, "")
	setStatusIssues(s, intgIssue(7, "healthy", "someone", nil))
	const key = "myorg/repo1#7"
	now := time.Now()
	for i, id := range []string{"c-one", "c-two"} {
		if i > 0 {
			// Nobody resumed the first worker's lease: past leaseTTL the
			// prune drops it, and that expiry release books no turn either
			// (#28632's second vanish path).
			if dropped := hub.pruneExpiredLeases(now.Add(leaseTTL + time.Minute)); dropped != 1 {
				t.Fatalf("cycle %d: pruned %d expired leases, want the dropped worker's 1", i+1, dropped)
			}
		}
		c := &ContributorConnection{
			profile:  &ContributorProfile{GitHubUsername: id, ContributorID: id, TrustTier: "contributor"},
			lastPong: now,
		}
		msg := hub.selectTask(c)
		if msg == nil || msg.Number != 7 {
			t.Fatalf("assignment %d = %+v, want issue #7 back on offer", i+1, msg)
		}
		if _, ok := l.Lookup("myorg/repo1", 7); !ok {
			t.Fatalf("cycle %d: claim not recorded on assignment", i+1)
		}
		task := &WSTaskAssign{TaskID: msg.TaskID, Repo: "myorg/repo1", Number: 7, Key: key}
		c.mu.Lock()
		c.currentTask = nil
		c.mu.Unlock()
		hub.bookAbandonmentAfterGrace(c, task, now.Add(-time.Minute))
		if _, ok := l.Lookup("myorg/repo1", 7); ok {
			t.Fatalf("cycle %d: disconnect release left the claim live", i+1)
		}
	}
	if hub.simpleIssueSpent(key, now) {
		t.Fatal("two disconnect releases must not spend the issue's turns")
	}
	rec, _ := hub.stageStoreOrShared().Get(stagelabels.Key("myorg/repo1", 7))
	if got := rec.ReworkRequeue.Count; got != 0 {
		t.Fatalf("two disconnect releases booked %d turns, want 0", got)
	}
}

// disconnectReleaseLevels records the level of every "task released on
// disconnect" log line.
type disconnectReleaseLevels struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (r *disconnectReleaseLevels) Enabled(context.Context, slog.Level) bool { return true }
func (r *disconnectReleaseLevels) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *disconnectReleaseLevels) WithGroup(string) slog.Handler            { return r }
func (r *disconnectReleaseLevels) Handle(_ context.Context, rec slog.Record) error {
	if rec.Message == "[contribute-ws] task released on disconnect" {
		r.mu.Lock()
		r.levels = append(r.levels, rec.Level)
		r.mu.Unlock()
	}
	return nil
}

// A disconnect release that survives the grace window is the relay failing
// to come back, not a hub fault (#4260), and the booking is recorded in the
// activity feed, audit log and run log. It must log below Warn: at Warn the
// fleet self-report feed filed it as unclassified_error_repeated whenever
// one contributor flapped (10 releases in 10m, #23496), even though #19357
// had already kept resumed flaps out of the warning. The booking itself is
// unchanged.
func TestContributorDisconnect_ReleaseLogsBelowWarn(t *testing.T) {
	runLog := shortDisconnectGrace(t, 0)
	hub, s, _ := claimsHub(t)
	drainGraceBookings(t, hub)
	setStatusIssues(s, intgIssue(7, "flappy", "someone", nil))
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "repires", ContributorID: "c-repires", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	msg := hub.selectTask(c)
	if msg == nil || msg.Number != 7 {
		t.Fatalf("assignment = %+v, want #7", msg)
	}
	task := &WSTaskAssign{TaskID: msg.TaskID, Repo: "myorg/repo1", Number: 7, Key: "myorg/repo1#7"}

	levels := &disconnectReleaseLevels{}
	hub.logger = slog.New(levels)
	hub.bookAbandonmentAfterGrace(c, task, time.Now().Add(-time.Minute))

	levels.mu.Lock()
	got := append([]slog.Level(nil), levels.levels...)
	levels.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("disconnect release logged %d time(s) at %v, want exactly once", len(got), got)
	}
	if got[0] >= slog.LevelWarn {
		t.Fatalf("disconnect release logged at %v, want below Warn so the self-report feed does not file it", got[0])
	}
	if n := abandonedRowsFor(t, runLog, task.TaskID); n != 1 {
		t.Fatalf("abandoned run rows = %d, want 1: the booking must survive the demotion", n)
	}
}

// A disconnect release withdrawn inside the grace window (the relay came
// back on a live connection) must NOT release the claim or count a drop.
func TestContributorDisconnect_WithdrawnReleaseKeepsClaim(t *testing.T) {
	shortDisconnectGrace(t, 0)
	hub, s, l := claimsHub(t)
	drainGraceBookings(t, hub)
	setStatusIssues(s, intgIssue(7, "flappy", "someone", nil))
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "repires", ContributorID: "c-repires", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	msg := hub.selectTask(c)
	if msg == nil {
		t.Fatal("no assignment")
	}
	task := &WSTaskAssign{TaskID: msg.TaskID, Repo: "myorg/repo1", Number: 7, Key: "myorg/repo1#7"}
	// The same identity re-adopted the task on a second, live socket.
	again := &ContributorConnection{profile: c.profile, lastPong: time.Now(), currentTask: task}
	hub.mu.Lock()
	hub.connections["conn-again"] = again
	hub.mu.Unlock()

	hub.bookAbandonmentAfterGrace(c, task, time.Now().Add(-time.Minute))
	if _, ok := l.Lookup("myorg/repo1", 7); !ok {
		t.Fatal("withdrawn disconnect release must keep the claim")
	}
	if _, ok := hub.contributorCoolOffAt("myorg/repo1#7", time.Now()); ok {
		t.Fatal("withdrawn release counted toward the flap cool-off")
	}
}

// A lease nobody resumed (pruned past leaseTTL) takes its claim with it.
func TestPruneExpiredLeases_ReleasesIssueClaim(t *testing.T) {
	hub, s, l := claimsHub(t)
	setStatusIssues(s, intgIssue(7, "flappy", "someone", nil))
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "repires", ContributorID: "c-repires", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	msg := hub.selectTask(c)
	if msg == nil {
		t.Fatal("no assignment")
	}
	if _, ok := l.Lookup("myorg/repo1", 7); !ok {
		t.Fatal("precondition: claim recorded")
	}
	if dropped := hub.pruneExpiredLeases(time.Now().Add(leaseTTL + time.Minute)); dropped != 1 {
		t.Fatalf("pruned %d leases, want 1", dropped)
	}
	if got, ok := l.Lookup("myorg/repo1", 7); ok {
		t.Fatalf("pruned lease left its claim live: %+v", got)
	}
}

// The flap tracker: N drops inside the window trip a cool-off exactly once;
// the cool-off reads with an injected clock and lapses on schedule; config
// knobs are honoured (negative threshold = off).
func TestContributorFlap_CoolOffTripsAndLapses(t *testing.T) {
	hub, s := covK2Hub(t)
	if s.deps == nil || s.deps.Config == nil {
		t.Skip("hub has no config to tune")
	}
	base := time.Date(2026, 10, 23, 4, 0, 0, 0, time.UTC)
	key := contributorFlapKey("c-repires", "myorg/repo1#13579")

	if _, tripped := hub.noteContributorDrop(key, base); tripped {
		t.Fatal("one drop must not trip")
	}
	if _, tripped := hub.noteContributorDrop(key, base.Add(20*time.Minute)); tripped {
		t.Fatal("two drops must not trip")
	}
	co, tripped := hub.noteContributorDrop(key, base.Add(40*time.Minute))
	if !tripped {
		t.Fatal("third drop inside 2h must trip the cool-off")
	}
	if co.Drops != 3 || co.Window != config.DefaultContributorFlapWindow || !co.Until.Equal(base.Add(40*time.Minute+config.DefaultContributorFlapCooloff)) {
		t.Fatalf("cool-off = %+v", co)
	}
	if got := co.Reason(); got != "contributor cool-off: 3 drops in 2h0m0s" {
		t.Fatalf("reason = %q", got)
	}
	if _, tripped := hub.noteContributorDrop(key, base.Add(41*time.Minute)); tripped {
		t.Fatal("a drop inside an active cool-off must not re-trip (one INFO per trip)")
	}
	if got, ok := hub.contributorCoolOffAt(key, base.Add(5*time.Hour)); !ok || got.Drops != 3 {
		t.Fatalf("cool-off should be active at +5h: %+v ok=%v", got, ok)
	}
	if _, ok := hub.contributorCoolOffAt(contributorFlapKey("c-repires", "myorg/repo1#1"), base.Add(time.Hour)); ok {
		t.Fatal("cool-off leaked to another issue")
	}
	if _, ok := hub.contributorCoolOffAt(contributorFlapKey("c-other", "myorg/repo1#13579"), base.Add(time.Hour)); ok {
		t.Fatal("cool-off leaked to another contributor")
	}
	// The governor's issue-wide view finds the per-contributor record.
	if got, ok := hub.anyContributorCoolOffAt("myorg/repo1#13579", base.Add(time.Hour)); !ok || got.Drops != 3 {
		t.Fatalf("issue-wide lookup missed the contributor's cool-off: %+v ok=%v", got, ok)
	}
	if _, ok := hub.anyContributorCoolOffAt("myorg/repo1#1", base.Add(time.Hour)); ok {
		t.Fatal("issue-wide lookup leaked to another issue")
	}
	if _, ok := hub.contributorCoolOffAt(key, base.Add(40*time.Minute+config.DefaultContributorFlapCooloff+time.Second)); ok {
		t.Fatal("cool-off should have lapsed")
	}
	reason, ok := s.ContributorCoolOffReason("myorg/repo1", 13579)
	if ok || reason != "" {
		t.Fatalf("lapsed cool-off still reported to the governor: %q", reason)
	}

	// Drops older than the window do not count.
	key2 := contributorFlapKey("c-repires", "myorg/repo1#2")
	hub.noteContributorDrop(key2, base)
	hub.noteContributorDrop(key2, base.Add(time.Hour))
	if _, tripped := hub.noteContributorDrop(key2, base.Add(2*time.Hour+time.Minute)); tripped {
		t.Fatal("the first drop aged out of the window; two drops must not trip")
	}

	// Config: threshold 2, 30 min window, 10 min cool-off.
	s.deps.Config.Governor.Claims.ContributorFlapThreshold = 2
	s.deps.Config.Governor.Claims.ContributorFlapWindowS = 1800
	s.deps.Config.Governor.Claims.ContributorFlapCooloffS = 600
	key3 := contributorFlapKey("c-repires", "myorg/repo1#3")
	hub.noteContributorDrop(key3, base)
	co, tripped = hub.noteContributorDrop(key3, base.Add(time.Minute))
	if !tripped || co.Drops != 2 || !co.Until.Equal(base.Add(11*time.Minute)) {
		t.Fatalf("configured threshold/cool-off not honoured: %+v tripped=%v", co, tripped)
	}
	if !strings.Contains(co.Reason(), "2 drops in 30m") {
		t.Fatalf("reason = %q", co.Reason())
	}
	// Negative threshold turns the tracker off.
	s.deps.Config.Governor.Claims.ContributorFlapThreshold = -1
	key4 := contributorFlapKey("c-repires", "myorg/repo1#4")
	for i := 0; i < 5; i++ {
		if _, tripped := hub.noteContributorDrop(key4, base.Add(time.Duration(i)*time.Minute)); tripped {
			t.Fatal("tracker should be off")
		}
	}
}

// The cool-off is scoped to the contributor that dropped the issue (#13763):
// that contributor is not offered it — under any session label — others
// still are, and the issue-wide governor accessor still reports the cool-off
// so the dropper's live claim goes advisory for hive agents.
func TestContributorFlap_SelectTaskWithholdsCooledOffIssue(t *testing.T) {
	hub, s, _ := claimsHub(t)
	setStatusIssues(s,
		intgIssue(1, "flappy", "someone", nil),
		intgIssue(2, "free", "someone", nil),
		intgIssue(3, "free-too", "someone", nil),
	)
	now := time.Now()
	flappy := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "flappy", ContributorID: "c-flappy", TrustTier: "contributor"},
		session:  "a",
		lastPong: now,
	}
	for i := 0; i < config.DefaultContributorFlapThreshold; i++ {
		hub.noteContributorDrop(contributorFlapKey(contributorFlapIdentity(flappy), "myorg/repo1#1"), now)
	}
	if _, ok := hub.inContributorCoolOff(contributorFlapKey("c-flappy", "myorg/repo1#1")); !ok {
		t.Fatal("the dropping contributor should be in cool-off under its bare ContributorID")
	}
	if reason, ok := s.ContributorCoolOffReason("myorg/repo1", 1); !ok || !strings.HasPrefix(reason, "contributor cool-off: ") {
		t.Fatalf("the governor accessor should report the contributor's cool-off, got %q ok=%v", reason, ok)
	}
	if msg := hub.selectTask(flappy); msg == nil || msg.Number != 2 {
		t.Fatalf("the cooled-off contributor should be offered #2 only, got %+v", msg)
	}
	// Rotating the client-chosen session label must not mint a fresh key:
	// #2 is now leased to the first session, so the rotated one gets #3,
	// never the cooled-off #1.
	rotated := &ContributorConnection{profile: flappy.profile, session: "b", lastPong: now}
	if msg := hub.selectTask(rotated); msg == nil || msg.Number != 3 {
		t.Fatalf("a rotated session label should still be withheld #1, got %+v", msg)
	}
	if contributorFlapIdentity(rotated) != "c-flappy" || contributorFlapIdentity(&ContributorConnection{profile: &ContributorProfile{GitHubUsername: "noid"}, session: "x"}) != "noid" {
		t.Fatal("flap identity must be the bare ContributorID, or username without one")
	}
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "arteeh", ContributorID: "c-arteeh", TrustTier: "contributor"},
		lastPong: now,
	}
	msg := hub.selectTask(c)
	if msg == nil || msg.Number != 1 {
		t.Fatalf("a contributor that did not drop #1 should still be offered it, got %+v", msg)
	}
}

// The ledger's own expiry reason is the one release that posts no forge
// release marker; the lease reasons are spelled as constants so the hook and
// the hub agree.
func TestClaimReleaseReasons(t *testing.T) {
	if claims.ReasonExpired != "expired" {
		t.Fatalf("ReasonExpired = %q", claims.ReasonExpired)
	}
	if claimReleaseReasonDisconnect == claims.ReasonExpired || claims.ReasonLeaseExpired == claims.ReasonExpired {
		t.Fatal("lease release reasons must not collide with the ledger expiry reason")
	}
}

// flapResumeSetup assigns one issue to a fresh relay, drops the socket and
// reconnects under the same registration, returning the new connection and
// the original assignment so the caller can send the resume task_progress.
func flapResumeSetup(t *testing.T, number int) (*Server, *websocket.Conn, WSMessage, string) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	s.deps = &Dependencies{GHAppAuth: newSucceedingAppAuth(t, "ghs_flap_resume")}
	s.contributeHub.server = s
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.IssueClaims = l
	seedOneIssue(s, number, "Flappy relay work")

	conn, reg := registerAndAuth(t, s, ts, "flap-resume-user")
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 1})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" || assign.Number != number {
		t.Fatalf("expected task_assign for #%d, got type=%s number=%d", number, assign.Type, assign.Number)
	}
	identity := onlyLeaseIdentity(t, s.contributeHub)
	conn.Close()
	waitForFailureCooldown(t, s.contributeHub, "myorg/repo1", number)

	conn2, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("reconnect dial: %v", err)
	}
	t.Cleanup(func() { conn2.Close() })
	readMsg(t, conn2) // auth_challenge
	conn2.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude"})
	readMsg(t, conn2) // auth_ok
	return s, conn2, assign, identity
}

// A relay that dropped the issue into its own cool-off is refused the resume:
// the lease is revoked and the relay is told why (#13579, #13767).
func TestContributorFlap_ResumeRefusedInCoolOff(t *testing.T) {
	s, conn2, assign, identity := flapResumeSetup(t, 13767)
	hub := s.contributeHub
	hub.leaseMu.Lock()
	lease := hub.leases[leaseKey(identity, assign.TaskID)]
	hub.leaseMu.Unlock()
	if lease == nil {
		t.Fatal("precondition: lease survives the disconnect")
	}
	now := time.Now()
	for i := 0; i < config.DefaultContributorFlapThreshold; i++ {
		hub.noteContributorDrop(contributorFlapKey(identity, lease.key), now)
	}

	conn2.WriteJSON(WSMessage{Type: "task_accepted", Seq: 3, TaskID: assign.TaskID})
	conn2.WriteJSON(WSMessage{
		Type: "task_progress", Seq: 4, TaskID: assign.TaskID, TaskGen: assign.TaskGen,
		Repo: assign.Repo, Number: assign.Number, Kind: "issue", Title: assign.Title,
		Status: "working",
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		m := readMsg(t, conn2)
		if m.Type == "task_revoke" {
			if !strings.HasPrefix(m.Reason, "contributor cool-off: ") {
				t.Fatalf("revoke reason = %q, want the cool-off clause", m.Reason)
			}
			break
		}
		if m.Type == "task_assign" || time.Now().After(deadline) {
			t.Fatalf("expected task_revoke for the cooled-off resume, got %+v", m)
		}
	}
	if hub.lookupLease(identity, assign.TaskID, assign.Repo, assign.Number, assign.TaskGen, time.Now()) != nil {
		t.Fatal("the refused resume left the lease live")
	}
	if hubHoldsTask(hub, assign.TaskID) {
		t.Fatal("the refused resume left the task held on the connection")
	}
}

// A resume after a disconnect release re-asserts the issue claim the release
// dropped (#13579, #13767).
func TestContributorFlap_ResumeReassertsIssueClaim(t *testing.T) {
	s, conn2, assign, identity := flapResumeSetup(t, 13768)
	hub := s.contributeHub
	l := s.deps.IssueClaims
	hub.releaseClaimForLease(identity, "myorg/repo1#13768", claimReleaseReasonDisconnect)
	if got, ok := l.Lookup("myorg/repo1", 13768); ok {
		t.Fatalf("precondition: released claim still live: %+v", got)
	}

	conn2.WriteJSON(WSMessage{Type: "task_accepted", Seq: 3, TaskID: assign.TaskID})
	conn2.WriteJSON(WSMessage{
		Type: "task_progress", Seq: 4, TaskID: assign.TaskID, TaskGen: assign.TaskGen,
		Repo: assign.Repo, Number: assign.Number, Kind: "issue", Title: assign.Title,
		Status: "working",
	})

	waitFor(t, func() bool {
		_, ok := l.Lookup("myorg/repo1", 13768)
		return ok
	}, "resume to re-assert the issue claim released on disconnect")
	if got, _ := l.Lookup("myorg/repo1", 13768); got.HolderID != identity {
		t.Fatalf("re-asserted claim held by %q, want %q", got.HolderID, identity)
	}
}

// hivecommons/hive#28632: a disconnect release that survives the grace
// window releases the claim but books no worker turn — the relay went away,
// it did not run and report it could not finish. A relay that drops, resumes
// its lease and drops again therefore spends none of the issue's turn
// budget, and the issue stays on offer instead of counting flaps towards
// Needs decision.
func TestAFlapThatResumesIsNoTurn(t *testing.T) {
	shortDisconnectGrace(t, 0)
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	deps := testDeps(t)
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	deps.IssueClaims = l
	deps.GHAppAuth = newSucceedingAppAuth(t, "ghs_flap_no_turn")
	s.deps = deps
	s.contributeHub.server = s
	simpleMode(s, true)
	hub := s.contributeHub
	drainGraceBookings(t, hub)
	hub.stageStore = stagelabels.NewStore("", nil)
	s.stageStore = hub.stageStore
	const issue = 13769
	hub.stageStore.Observe(stagelabels.Key("myorg/repo1", issue), stagelabels.Claimed, "")
	seedOneIssue(s, issue, "Flap, resume, flap again")
	turns := func() int {
		rec, _ := hub.stageStoreOrShared().Get(stagelabels.Key("myorg/repo1", issue))
		return rec.ReworkRequeue.Count
	}
	released := func() bool {
		_, ok := l.Lookup("myorg/repo1", issue)
		return !ok
	}

	conn, reg := registerAndAuth(t, s, ts, "flap-no-turn-user")
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 1})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" || assign.Number != issue {
		t.Fatalf("expected task_assign for #%d, got type=%s number=%d", issue, assign.Type, assign.Number)
	}
	// While the claim is live the status lists the issue as claimed, off the
	// actionable list (hivecommons/hive#26985) — the shape a flap drops in.
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1", Full: "myorg/repo1",
		NonActionableIssues: []any{ghpkg.RepoWorkIssue{Repo: "repo1", Number: issue, Bucket: repoWorkBucketClaimed}},
	}}}
	s.statusMu.Unlock()

	// Drop one: the socket closes, and with no grace window the release is
	// booked at once — and books no turn.
	conn.Close()
	waitFor(t, released, "the first drop to release the claim")
	if got := turns(); got != 0 {
		t.Fatalf("the first drop booked %d turns, want 0", got)
	}

	// The relay redials under the same registration and resumes its lease,
	// exactly as contributor-relay.js does after a 1006.
	conn2, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("reconnect dial: %v", err)
	}
	t.Cleanup(func() { conn2.Close() })
	readMsg(t, conn2) // auth_challenge
	conn2.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude"})
	readMsg(t, conn2) // auth_ok
	conn2.WriteJSON(WSMessage{Type: "task_accepted", Seq: 3, TaskID: assign.TaskID})
	conn2.WriteJSON(WSMessage{
		Type: "task_progress", Seq: 4, TaskID: assign.TaskID, TaskGen: assign.TaskGen,
		Repo: assign.Repo, Number: assign.Number, Kind: "issue", Title: assign.Title,
		Status: "working",
	})
	waitFor(t, func() bool {
		_, ok := l.Lookup("myorg/repo1", issue)
		return ok
	}, "the resume to re-assert the claim")
	if got := turns(); got != 0 {
		t.Fatalf("the resume booked %d turns, want 0", got)
	}

	// Drop two: the same relay, on the same lease, drops again.
	conn2.Close()
	waitFor(t, released, "the second drop to release the claim again")
	if got := turns(); got != 0 {
		t.Fatalf("a relay that dropped, resumed and dropped again counted %d turns, want 0", got)
	}
	if hub.simpleIssueSpent(worksource.Ref{Repo: "myorg/repo1", Number: issue}.Key(), time.Now()) {
		t.Fatal("a flap that resumes must not spend the issue's turns")
	}
}
