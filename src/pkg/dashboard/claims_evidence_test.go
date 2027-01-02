package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The no-evidence bound (hivecommons/hive#26491): a contributor claim whose
// holder is connected, working the item and renewing the lease on
// task_progress is released once no_evidence_release_s has passed with no
// pull request behind it — the 20-hour claim on an alert issue, renewed the
// whole time with no branch, no PR and no comment, is the measured failure.
// The release is asserted on the ledger itself and on the per-worker cooldown
// the issue asks for, not on a log line.

// evidenceHub seeds one claim taken at "at" on myorg/repo1#issue by the given
// holder, renewed to stay live at "now" (the renewal is what keeps a claim
// alive past its 15-minute TTL), plus a live connection of that holder whose
// current task is the issue.
func evidenceHub(t *testing.T, issue int, at, now time.Time) (*ContributeWSHub, *Server, *claims.Ledger, *ContributorConnection) {
	t.Helper()
	hub, s, l := claimsHub(t)
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		lastPong:    now,
		currentTask: &WSTaskAssign{TaskID: "t-ev", Repo: "myorg/repo1", Number: issue},
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = conn
	hub.mu.Unlock()
	// Taken at "at", renewed to stay live at "now": ClaimedAt stays put (a
	// renewal never moves it), ExpiresAt moves out — a claim kept alive by
	// its holder's presence, exactly the shape the rule bounds. The renewals
	// step along inside the 15-minute contributor TTL, the way the progress
	// pings that held the 20-hour claim did: one clock jump from "at" to
	// "now" would let the TTL lapse in between, and the claim at "now" would
	// be a fresh one with a fresh ClaimedAt instead of a renewal.
	reaperSeedClaim(t, l, &at, issue, identityOf(conn), "worker", "a")
	renew := func(when time.Time) {
		t.Helper()
		l.SetNow(func() time.Time { return when })
		res, err := l.Claim(claims.Request{
			Repo: "myorg/repo1", Issue: issue, Holder: "worker", HolderID: identityOf(conn),
			Kind: claims.KindContributor, Session: "a",
		})
		if err != nil || res.Outcome != claims.OutcomeRenewed {
			t.Fatalf("renew claim #%d at %v: outcome=%v err=%v", issue, when, res.Outcome, err)
		}
	}
	step := claims.DefaultContributorTTL / 2
	for when := at.Add(step); when.Before(now); when = when.Add(step) {
		renew(when)
	}
	renew(now)
	return hub, s, l, conn
}

func TestClaimEvidence_ReleasesPresenceKeptClaimWithNoWorkBehindIt(t *testing.T) {
	t0 := time.Now()
	window := config.DefaultClaimNoEvidenceRelease
	now := t0.Add(window + time.Minute)
	hub, _, l, conn := evidenceHub(t, 24491, t0, now)

	if n := hub.releaseEvidencelessClaims(now); n != 1 {
		t.Fatalf("no-evidence release released %d claims past the window, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24491); ok {
		t.Fatal("the presence-kept claim survived the no-evidence window")
	}
	// "The item is cooled down for that worker": the reclaim cooldown keeps
	// this holder off the issue while other contributors may take it at once.
	if !hub.inReclaimCooldownAt(identityOf(conn), claims.Key("myorg/repo1", 24491), now) {
		t.Fatal("the released issue is not in the reclaim cooldown for the holder")
	}
	// The task slot is cleared and the worker fenced: a claim released while
	// its relay still holds the task would hand the same item to two workers.
	conn.mu.Lock()
	stillHolding := conn.currentTask != nil
	conn.mu.Unlock()
	if stillHolding {
		t.Fatal("the holder's task survived the no-evidence release")
	}
}

// A claim inside the window is a working holder's ordinary quiet stretch.
func TestClaimEvidence_KeepsClaimInsideTheWindow(t *testing.T) {
	t0 := time.Now()
	window := config.DefaultClaimNoEvidenceRelease
	now := t0.Add(window - 10*time.Minute)
	hub, _, l, _ := evidenceHub(t, 24492, t0, now)

	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("no-evidence release released %d claims inside the window, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24492); !ok {
		t.Fatal("claim inside the no-evidence window was released")
	}
}

// A large item — size/l, size/xl or size/xxl on the assigned task — runs on
// governor.claims.no_evidence_release_large_s when the operator set one, so
// heads-down work is not taken back at the plain window
// (hivecommons/hive#28663 was, at exactly 30m, while its session was
// actively writing).
func TestClaimEvidence_LargeItemRunsOnItsOwnWindow(t *testing.T) {
	t0 := time.Now()
	plain := config.DefaultClaimNoEvidenceRelease
	large := time.Hour
	hub, s, l, conn := evidenceHub(t, 29473, t0, t0.Add(large+time.Minute))
	s.deps.Config.Governor.Claims.NoEvidenceReleaseLargeS = int(large / time.Second)
	conn.mu.Lock()
	conn.currentTask.Labels = []string{"size/xl"}
	conn.mu.Unlock()

	if n := hub.releaseEvidencelessClaims(t0.Add(plain + time.Minute)); n != 0 {
		t.Fatalf("a size/xl item was released at the plain window %s, want kept for %s", plain, large)
	}
	if _, ok := l.Lookup("myorg/repo1", 29473); !ok {
		t.Fatal("the size/xl item's claim did not survive the plain window")
	}
	if n := hub.releaseEvidencelessClaims(t0.Add(large + time.Minute)); n != 1 {
		t.Fatalf("no-evidence release released %d claims past the large window, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 29473); ok {
		t.Fatal("the size/xl item's claim survived its own window")
	}
}

// The large window needs both the override and the size: with no override
// configured a large item runs on the plain window like any other, and with
// one set an item that is not large still does.
func TestClaimEvidence_LargeWindowNeedsBothTheOverrideAndTheSize(t *testing.T) {
	t0 := time.Now()
	plain := config.DefaultClaimNoEvidenceRelease
	hub, _, l, conn := evidenceHub(t, 29473, t0, t0.Add(plain+time.Minute))
	conn.mu.Lock()
	conn.currentTask.Labels = []string{"size/xl"}
	conn.mu.Unlock()
	if n := hub.releaseEvidencelessClaims(t0.Add(plain + time.Minute)); n != 1 {
		t.Fatalf("an unset no_evidence_release_large_s changed the plain window: released %d, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 29473); ok {
		t.Fatal("the claim survived the plain window with no large override set")
	}

	hub2, s2, l2, conn2 := evidenceHub(t, 28663, t0, t0.Add(plain+time.Minute))
	s2.deps.Config.Governor.Claims.NoEvidenceReleaseLargeS = int(time.Hour / time.Second)
	conn2.mu.Lock()
	conn2.currentTask.Labels = []string{"size/s"}
	conn2.mu.Unlock()
	if n := hub2.releaseEvidencelessClaims(t0.Add(plain + time.Minute)); n != 1 {
		t.Fatalf("a size/s item was held by the large window: released %d, want 1", n)
	}
	if _, ok := l2.Lookup("myorg/repo1", 28663); ok {
		t.Fatal("a size/s item's claim survived the plain window")
	}
}

// An open pull request by the holder that covers the issue is work: the claim
// is kept however long it runs.
func TestClaimEvidence_KeepsClaimBehindAnOpenCoveringPR(t *testing.T) {
	t0 := time.Now()
	window := config.DefaultClaimNoEvidenceRelease
	now := t0.Add(3 * window)
	hub, s, l, _ := evidenceHub(t, 24493, t0, now)
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 24493 {
			return ghpkg.IssueClaim{Repo: repo, Issue: number, PRRepo: repo, PRNumber: 7,
				PRAuthor: "worker", ExternalAuthor: true}, true
		}
		return ghpkg.IssueClaim{}, false
	}

	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("no-evidence release released %d claims behind an open covering PR, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24493); !ok {
		t.Fatal("claim behind an open covering PR was released")
	}
}

// A paused task runs on the pause clock, not this rule: the holder froze its
// work deliberately and the pause machinery holds and releases it.
func TestClaimEvidence_KeepsPausedTaskClaim(t *testing.T) {
	t0 := time.Now()
	window := config.DefaultClaimNoEvidenceRelease
	now := t0.Add(2 * window)
	hub, _, l, conn := evidenceHub(t, 24494, t0, now)
	conn.mu.Lock()
	conn.pausedTaskID = "t-ev"
	conn.pausedAt = now
	conn.mu.Unlock()

	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("no-evidence release released %d paused-task claims, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24494); !ok {
		t.Fatal("a paused task's claim was released by the no-evidence rule")
	}
}

// A holder whose connection is not working the item is the liveness reaper's
// case, not this rule's: nothing here may cut the idle/absent graces short.
func TestClaimEvidence_KeepsClaimWhenHolderIsNotWorkingTheItem(t *testing.T) {
	t0 := time.Now()
	window := config.DefaultClaimNoEvidenceRelease
	now := t0.Add(2 * window)
	hub, _, l, conn := evidenceHub(t, 24495, t0, now)
	conn.mu.Lock()
	conn.currentTask = nil
	conn.mu.Unlock()

	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("no-evidence release released %d claims whose holder is off the item, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 24495); !ok {
		t.Fatal("a claim whose holder is not working the item was released by the no-evidence rule")
	}
}

// A negative no_evidence_release_s turns the rule off; a configured value
// replaces the default without a restart.
func TestClaimEvidence_ConfigGate(t *testing.T) {
	hub, s, _ := claimsHub(t)
	if got := hub.claimNoEvidenceWindow(); got != config.DefaultClaimNoEvidenceRelease {
		t.Fatalf("window with no config = %v, want the default %v", got, config.DefaultClaimNoEvidenceRelease)
	}
	s.deps.Config = &config.Config{Governor: config.GovernorConfig{Claims: config.ClaimsConfig{NoEvidenceReleaseS: -1}}}
	if got := hub.claimNoEvidenceWindow(); got != 0 {
		t.Fatalf("window with no_evidence_release_s: -1 = %v, want 0 (off)", got)
	}
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 {
		t.Fatalf("release with the rule off released %d claims, want 0", n)
	}
	s.deps.Config.Governor.Claims.NoEvidenceReleaseS = 3600
	if got := hub.claimNoEvidenceWindow(); got != time.Hour {
		t.Fatalf("window with no_evidence_release_s: 3600 = %v, want 1h", got)
	}
}

// A comment or commit by the holder restarts the window; someone else's does
// not, and a forge read that fails keeps the claim (hivecommons/hive#26654).
func TestClaimEvidence_HolderActivityOnTheIssue(t *testing.T) {
	window := config.DefaultClaimNoEvidenceRelease
	cases := map[string]struct {
		event, actor string
		err          error
		released     int
	}{
		"holder comment":         {event: "commented", actor: "worker"},
		"holder commit":          {event: "referenced", actor: "Worker"},
		"someone else's comment": {event: "commented", actor: "bystander", released: 1},
		"holder label change":    {event: "labeled", actor: "worker", released: 1},
		"forge read fails":       {err: errors.New("boom")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, _, _, _ := evidenceHub(t, 26654, t0, now)
			hub.itemActivity = func(context.Context, string, int, time.Time) ([]ghpkg.IssueEvent, error) {
				if tc.err != nil {
					return nil, tc.err
				}
				return []ghpkg.IssueEvent{{Event: tc.event, Actor: tc.actor, At: now.Add(-time.Minute)}}, nil
			}
			if n := hub.releaseEvidencelessClaims(now); n != tc.released {
				t.Fatalf("released %d claims, want %d", n, tc.released)
			}
		})
	}
}

// A relay pushes and opens task-lent pull requests with a token of the hive's
// App, so GitHub names the App as the author. Those artifacts are the holder's
// work (hivecommons/hive#26946, #29473); the hive's own comments are not.
func TestClaimEvidence_RelayCommitUnderTheHiveLogin(t *testing.T) {
	const bot = "hive-test[bot]"
	window := config.DefaultClaimNoEvidenceRelease
	for _, tc := range []struct {
		name, event, actor, sourceAuthor, sourceRepo string
		released                                     int
	}{
		{name: "a commit pushed with the hive's token", event: "referenced", actor: bot},
		{name: "a comment by the hive", event: "commented", actor: bot, released: 1},
		{name: "a task-lent pull request opened and referenced by the hive", event: "cross-referenced", actor: bot, sourceAuthor: bot},
		{name: "someone else's reference on the hive's pull request", event: "cross-referenced", actor: "bystander", sourceAuthor: bot, released: 1},
		{name: "a task-lent pull request in another repository", event: "cross-referenced", actor: bot, sourceAuthor: bot, sourceRepo: "myorg/other", released: 1},
		{name: "a commit by someone else", event: "referenced", actor: "bystander", released: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, s, _, _ := evidenceHub(t, 26868, t0, now)
			api := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(api.Close)
			s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
			s.deps.GHClient.SetAppBotLogin(bot)
			stubItemActivity(hub, ghpkg.IssueEvent{Event: tc.event, Actor: tc.actor, SourcePR: 7, SourceAuthor: tc.sourceAuthor, SourceRepo: tc.sourceRepo, At: now.Add(-20 * time.Minute)})
			if n := hub.releaseEvidencelessClaims(now); n != tc.released {
				t.Errorf("%s: released %d claims, want %d", tc.name, n, tc.released)
			}
		})
	}
}

func TestClaimEvidence_LiveSessionGrowthKeepsTheClaim(t *testing.T) {
	window := config.DefaultClaimNoEvidenceRelease
	for name, tc := range map[string]struct {
		changed time.Duration
		renewed time.Duration
		keep    bool
	}{
		"fresh heartbeat and transcript growth":       {changed: time.Minute, renewed: time.Minute, keep: true},
		"transcript growth without a fresh heartbeat": {changed: time.Minute, renewed: wsTaskTimeout + time.Minute},
		"heartbeat without transcript growth":         {changed: window + time.Minute, renewed: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + 10*time.Minute)
			hub, _, l, conn := evidenceHub(t, 29473, t0, now)
			conn.mu.Lock()
			conn.lastLeaseRenew = now.Add(-tc.renewed)
			conn.tmuxOutputTask = conn.currentTask.TaskID
			conn.tmuxOutput = []string{"working"}
			conn.tmuxOutputAt = now.Add(-tc.changed)
			conn.mu.Unlock()

			hub.releaseEvidencelessClaims(now)
			_, held := l.Lookup("myorg/repo1", 29473)
			if held != tc.keep {
				t.Fatalf("held = %v, want %v", held, tc.keep)
			}
		})
	}
}

// The keep-alive is the relay's report about itself — the pane snapshot and
// the heartbeat both come from the contributor-operated relay — so it is
// bounded: past taskSessionActivityLimit the no-evidence rule proceeds
// exactly as if the pane had gone quiet, and only a sign on the item keeps
// the claim.
func TestClaimEvidence_SessionActivityKeepAliveIsBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		age     time.Duration
		release bool
	}{
		"growth inside the limit": {age: taskSessionActivityLimit - time.Minute},
		"growth past the limit":   {age: taskSessionActivityLimit + time.Minute, release: true},
	} {
		t.Run(name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(tc.age)
			hub, _, l, conn := evidenceHub(t, 29473, t0, now)
			conn.mu.Lock()
			conn.lastLeaseRenew = now
			conn.tmuxOutputTask = conn.currentTask.TaskID
			conn.tmuxOutput = []string{"working"}
			conn.tmuxOutputAt = now.Add(-time.Minute)
			conn.mu.Unlock()

			hub.releaseEvidencelessClaims(now)
			_, held := l.Lookup("myorg/repo1", 29473)
			if held == tc.release {
				t.Fatalf("held = %v, want %v", held, !tc.release)
			}
		})
	}
}

func TestClaimEvidence_SessionActivityTracksPaneGrowth(t *testing.T) {
	conn := &ContributorConnection{}
	first := time.Now().Add(-time.Minute)
	conn.rememberTmuxOutputLocked("task-1", []string{"working"}, first)
	if !conn.tmuxOutputAt.Equal(first) {
		t.Fatalf("first output at = %v, want %v", conn.tmuxOutputAt, first)
	}
	conn.rememberTmuxOutputLocked("task-1", []string{"working"}, first.Add(10*time.Second))
	if !conn.tmuxOutputAt.Equal(first) {
		t.Fatal("an identical pane advanced session activity")
	}
	later := first.Add(time.Minute)
	conn.rememberTmuxOutputLocked("task-1", []string{"working", "tool result"}, later)
	if !conn.tmuxOutputAt.Equal(later) {
		t.Fatalf("changed output at = %v, want %v", conn.tmuxOutputAt, later)
	}
}

// The #29473 session-status piggyback — a working task_state whose transcript
// write keeps advancing — keeps a claim the same way #29480's pane growth
// does: it is in-flight session activity, so the no-evidence take-back clock
// is satisfied while it holds.
func TestClaimEvidence_HeadlessStatusPiggybackKeepsTheClaim(t *testing.T) {
	window := config.DefaultClaimNoEvidenceRelease
	for name, tc := range map[string]struct {
		state    string
		writeAgo time.Duration
		keep     bool
	}{
		"a working session whose transcript just advanced": {state: sessionStateWorking, writeAgo: 2 * time.Minute, keep: true},
		"a session that reports no state":                  {writeAgo: 2 * time.Minute},
		"a blocked session still writing its transcript":   {state: "blocked", writeAgo: 2 * time.Minute},
		"a working session whose transcript went quiet":    {state: sessionStateWorking, writeAgo: window + 5*time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + 10*time.Minute)
			hub, _, l, conn := evidenceHub(t, 29473, t0, now)
			conn.mu.Lock()
			conn.lastLeaseRenew = now
			// One earlier heartbeat seeded the baseline, so the write under
			// test is one that advanced past a value the hub already saw.
			conn.rememberSessionStatusLocked(conn.currentTask.TaskID, sessionStateWorking, 1000, now.Add(-tc.writeAgo-time.Minute))
			conn.rememberSessionStatusLocked(conn.currentTask.TaskID, tc.state, 2000, now.Add(-tc.writeAgo))
			conn.mu.Unlock()

			hub.releaseEvidencelessClaims(now)
			_, held := l.Lookup("myorg/repo1", 29473)
			if held != tc.keep {
				t.Fatalf("held = %v, want %v", held, tc.keep)
			}
		})
	}
}

// The piggyback is recorded conservatively: only a working state, only a
// transcript write that ADVANCES for the same task past a value the hub
// already saw — the first write a task reports only seeds the baseline,
// because its mtime can predate the claim — and the hub's own clock stamps
// it: the relay's last_write_unix value is never trusted as a time, only as
// proof the transcript grew.
func TestClaimEvidence_SessionStatusRecording(t *testing.T) {
	conn := &ContributorConnection{}
	at := time.Now().Add(-2 * time.Minute)
	conn.rememberSessionStatusLocked("task-1", sessionStateWorking, 1000, at)
	if !conn.headlessWriteAt.IsZero() || conn.headlessWriteUnix != 1000 {
		t.Fatalf("first write recorded as (%v, %d), want it to seed the baseline only (zero, 1000)", conn.headlessWriteAt, conn.headlessWriteUnix)
	}
	// A write that does not advance does not move the timestamp.
	conn.rememberSessionStatusLocked("task-1", sessionStateWorking, 1000, at.Add(time.Minute))
	if !conn.headlessWriteAt.IsZero() {
		t.Fatal("a non-advancing transcript write moved session activity")
	}
	// The relay's clock running backwards is not trusted: only the fact that
	// the write advanced moves the hub-side timestamp.
	later := at.Add(30 * time.Second)
	conn.rememberSessionStatusLocked("task-1", sessionStateWorking, 3000, later)
	if !conn.headlessWriteAt.Equal(later) || conn.headlessWriteUnix != 3000 {
		t.Fatalf("advancing write recorded as (%v, %d), want (%v, 3000)", conn.headlessWriteAt, conn.headlessWriteUnix, later)
	}
	// A new task resets the tracking, so one task's transcript cannot vouch
	// for the next assignment: its first write seeds a fresh baseline without
	// stamping.
	conn.rememberSessionStatusLocked("task-2", sessionStateWorking, 4000, later.Add(time.Minute))
	if conn.headlessWriteTask != "task-2" || !conn.headlessWriteAt.IsZero() || conn.headlessWriteUnix != 4000 {
		t.Fatalf("task switch recorded as (%q, %v, %d)", conn.headlessWriteTask, conn.headlessWriteAt, conn.headlessWriteUnix)
	}
}

// The PR-to-claim join (hivecommons/hive#29473): a pull request opened under
// the hive's own login with the task-lent credential counts as the claim's
// work while the holder works the item through an assigned task, so shipped
// is visible at PR-open regardless of the bot authorship — the same
// attribution the completion path makes (recordCompletionPRClaim), made at
// the moment the ledger first sees the PR. An older bot PR, a stranger's PR
// and a claim with no live task behind it are not adopted.
func TestClaimEvidence_TaskLentBotPRCountsAsClaimWork(t *testing.T) {
	const bot = "hive-test[bot]"
	window := config.DefaultClaimNoEvidenceRelease
	for _, tc := range []struct {
		name      string
		author    string
		openedAgo time.Duration
		liveTask  bool
		released  int
	}{
		{name: "a task-lent PR opened after the claim", author: bot, openedAgo: window - 5*time.Minute, liveTask: true},
		{name: "a task-lent PR older than the claim", author: bot, openedAgo: window + time.Hour, liveTask: true, released: 1},
		{name: "a stranger's PR opened after the claim", author: "bystander", openedAgo: window - 5*time.Minute, liveTask: true, released: 1},
		// No live task behind the claim: the liveness reaper owns that case,
		// so the no-evidence rule leaves it alone whatever the ledger says.
		{name: "a task-lent PR with no live task behind the claim", author: bot, openedAgo: window - 5*time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			now := t0.Add(window + time.Minute)
			hub, s, l, _ := evidenceHub(t, 29473, t0, now)
			api := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(api.Close)
			s.deps.GHClient = ghpkg.NewClientForTest(api.URL, "myorg", []string{"repo1"}, s.logger)
			s.deps.GHClient.SetAppBotLogin(bot)
			s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
				return ghpkg.IssueClaim{Repo: "myorg/repo1", Issue: 29473, PRNumber: 7, PRRepo: "myorg/repo1",
					PRURL: "https://github.com/myorg/repo1/pull/7", PRAuthor: tc.author, PRState: ghpkg.PRStateOpen,
					PROpenedAt: now.Add(-tc.openedAgo), ObservedAt: now, FirstObservedAt: now.Add(-tc.openedAgo)}, true
			}
			stubItemActivity(hub) // no comment, commit or cross-reference: only the join can keep the claim
			if !tc.liveTask {
				hub.mu.Lock()
				delete(hub.connections, "conn-a")
				hub.mu.Unlock()
			}
			if n := hub.releaseEvidencelessClaims(now); n != tc.released {
				t.Errorf("%s: released %d claims, want %d", tc.name, n, tc.released)
			}
			if _, held := l.Lookup("myorg/repo1", 29473); held != (tc.released == 0) {
				t.Errorf("%s: claim held = %v, want %v", tc.name, held, tc.released == 0)
			}
		})
	}
}
