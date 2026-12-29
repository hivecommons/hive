package dashboard

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// The pull-request open permission (hivecommons/hive#26375): a relay worker's
// ask is answered from the hive claim — yes only while this worker's claim is
// live, and once per issue — and the recorded grant is what preemption reads
// to compare sessions instead of logins.

// prAskWorker builds a connected worker on repo#number with a live task.
func prAskWorker(login, session, taskID, repo string, number int) *ContributorConnection {
	return &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "contributor"},
		session:        session,
		currentTask:    &WSTaskAssign{TaskID: taskID, Kind: "issue", Repo: repo, Number: number},
		currentTaskGen: 3, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
}

func TestAskPROpenPermission_GrantedWhileClaimLive(t *testing.T) {
	hub, _ := covK2Hub(t)
	worker := prAskWorker("w1", "s1", "ct-1", "myorg/repo1", 7)
	allowed, reason := hub.askPROpenPermission(worker, "myorg/repo1", 7, time.Now())
	if !allowed || reason != "" {
		t.Fatalf("live task not granted: allowed=%v reason=%q", allowed, reason)
	}
	// The grant is recorded for the issue under the worker's session identity.
	grant := hub.prOpenGrantFor("myorg/repo1", 7)
	if grant == nil || grant.HolderID != identityOf(worker) {
		t.Fatalf("grant not recorded for the asking session: %+v", grant)
	}
}

func TestAskPROpenPermission_RefusedWithoutLiveTask(t *testing.T) {
	hub, _ := covK2Hub(t)
	// hivecommons/hive#26258: the claim ended ("lease expired") and the pull
	// request opened 17 minutes later. A connection the hub released holds no
	// task, so the ask is refused.
	worker := prAskWorker("w1", "s1", "ct-1", "myorg/repo1", 7)
	worker.currentTask = nil
	allowed, reason := hub.askPROpenPermission(worker, "myorg/repo1", 7, time.Now())
	if allowed || !strings.Contains(reason, "lapsed") {
		t.Fatalf("lapsed claim granted: allowed=%v reason=%q", allowed, reason)
	}
	// A task on another issue is not permission for this one either.
	other := prAskWorker("w2", "s1", "ct-2", "myorg/repo1", 8)
	allowed, reason = hub.askPROpenPermission(other, "myorg/repo1", 7, time.Now())
	if allowed || !strings.Contains(reason, "myorg/repo1#8") {
		t.Fatalf("mismatched task granted: allowed=%v reason=%q", allowed, reason)
	}
}

func TestAskPROpenPermission_RefusedWhenLedgerClaimNotHeld(t *testing.T) {
	hub, s, l := claimsHub(t)
	s.deps.Config.Governor.Claims.Enabled = true
	// Another worker's live claim on the issue.
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 7, Holder: "someoneelse",
		HolderID: "c-someoneelse", Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	worker := prAskWorker("w1", "s1", "ct-1", "myorg/repo1", 7)
	allowed, reason := hub.askPROpenPermission(worker, "myorg/repo1", 7, time.Now())
	if allowed || !strings.Contains(reason, "someoneelse") {
		t.Fatalf("another holder's claim granted: allowed=%v reason=%q", allowed, reason)
	}
	if grant := hub.prOpenGrantFor("myorg/repo1", 7); grant != nil {
		t.Fatalf("a refused ask recorded a grant: %+v", grant)
	}
	// With no claim in the ledger and the task still this worker's, the claim
	// is recorded for it again: finished work is not stranded on a lapse
	// (hivecommons/hive#27695).
	if _, _, err := l.Release("myorg/repo1", 7, "someoneelse", claims.KindContributor, "task failed"); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Lookup("myorg/repo1", 7); ok {
		t.Fatal("claim still live after release")
	}
	allowed, reason = hub.askPROpenPermission(worker, "myorg/repo1", 7, time.Now())
	if !allowed {
		t.Fatalf("the worker that still holds the task was refused: %q", reason)
	}
	if c, ok := l.Lookup("myorg/repo1", 7); !ok || c.Holder != "w1" {
		t.Fatalf("claim = %+v held = %v, want it back with w1", c, ok)
	}
}

func TestAskPROpenPermission_OncePerIssue(t *testing.T) {
	hub, _ := covK2Hub(t)
	first := prAskWorker("w1", "s1", "ct-1", "myorg/repo1", 7)
	if allowed, reason := hub.askPROpenPermission(first, "myorg/repo1", 7, time.Now()); !allowed {
		t.Fatalf("first ask refused: %q", reason)
	}
	// A second session of the SAME login — the case the login comparison
	// could not tell apart — is refused: the issue's permission is spent.
	second := prAskWorker("w1", "s2", "ct-2", "myorg/repo1", 7)
	allowed, reason := hub.askPROpenPermission(second, "myorg/repo1", 7, time.Now())
	if allowed || !strings.Contains(reason, "another session") {
		t.Fatalf("second session granted: allowed=%v reason=%q", allowed, reason)
	}
	// The session the grant was given to may ask again (a retried create).
	if allowed, reason := hub.askPROpenPermission(first, "myorg/repo1", 7, time.Now()); !allowed {
		t.Fatalf("the granted session's re-ask refused: %q", reason)
	}
	// A grant does not hold the issue forever: past the claim TTL the
	// permission is gone and the next claim earns a fresh ask.
	hub.prOpenGrantMu.Lock()
	grant := hub.prOpenGrants["myorg/repo1#7"]
	grant.ExpiresAt = time.Now().Add(-time.Minute)
	hub.prOpenGrants["myorg/repo1#7"] = grant
	hub.prOpenGrantMu.Unlock()
	if allowed, reason := hub.askPROpenPermission(second, "myorg/repo1", 7, time.Now()); !allowed {
		t.Fatalf("expired grant still refuses: %q", reason)
	}
}

// Preemption compares sessions, not logins (hivecommons/hive#26375): once the
// hive has granted one session of a login the pull-request open for an issue,
// a covering PR spares exactly that session and releases a second session of
// the same login still working the issue.
func TestPreemptIssueCoveredByPR_ComparesSessionsNotLogins(t *testing.T) {
	hub, s := covK2Hub(t)
	setStatusIssues(s, intgIssue(7, "dup prone", "someone", nil), intgIssue(2, "other work", "someone", nil))
	profile := &ContributorProfile{GitHubUsername: "onelogin", ContributorID: "c-onelogin", TrustTier: "contributor"}
	granted := &ContributorConnection{
		profile: profile, session: "a",
		currentTask:    &WSTaskAssign{TaskID: "ct-7a", Repo: "myorg/repo1", Number: 7},
		currentTaskGen: 7, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	second := &ContributorConnection{
		profile: profile, session: "b",
		currentTask:    &WSTaskAssign{TaskID: "ct-7b", Repo: "myorg/repo1", Number: 7},
		currentTaskGen: 9, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = granted
	hub.connections["conn-b"] = second
	hub.mu.Unlock()

	// The granted session asked for and received the open permission.
	if allowed, reason := hub.askPROpenPermission(granted, "myorg/repo1", 7, time.Now()); !allowed {
		t.Fatalf("ask refused: %q", reason)
	}
	// Its pull request arrives through the webhook: the granted session is
	// spared, the same-login second session is released.
	if n := hub.PreemptIssueCoveredByPR("myorg/repo1", 7, 90, "onelogin"); n != 1 {
		t.Fatalf("released %d sessions, want 1 (the same-login second session)", n)
	}
	granted.mu.Lock()
	cur := granted.currentTask
	granted.mu.Unlock()
	if cur == nil || cur.Number != 7 {
		t.Fatalf("the granted session was disturbed: %+v", cur)
	}
	second.mu.Lock()
	cur2 := second.currentTask
	second.mu.Unlock()
	if cur2 != nil && cur2.Number == 7 {
		t.Fatalf("the same-login second session was spared: %+v", cur2)
	}

	// Without a grant (a person's own PR, a relay that never asked), the
	// author's login remains the only evidence and still spares the author.
	hub2, s2 := covK2Hub(t)
	setStatusIssues(s2, intgIssue(8, "person's own", "someone", nil))
	person := &ContributorConnection{
		profile: &ContributorProfile{GitHubUsername: "person", ContributorID: "c-person", TrustTier: "contributor"}, session: "a",
		currentTask:    &WSTaskAssign{TaskID: "ct-8", Repo: "myorg/repo1", Number: 8},
		currentTaskGen: 7, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	hub2.mu.Lock()
	hub2.connections["conn-p"] = person
	hub2.mu.Unlock()
	if n := hub2.PreemptIssueCoveredByPR("myorg/repo1", 8, 91, "PERSON"); n != 0 {
		t.Fatalf("login fallback disturbed the author's own task: released %d", n)
	}
}

// A grant does not outlive its holder's claim (review on hivecommons/hive
// #26388): a worker that asked and then died without opening its pull request
// must not refuse every later worker until the TTL expires. When the ranked
// ledger names a NEW holder the live claimant, its ask supersedes the stale
// grant; a second session of the same login — which the ledger's bare-login
// match cannot tell from the holder — still meets the spent grant.
func TestAskPROpenPermission_NewClaimHolderSupersedesStaleGrant(t *testing.T) {
	hub, s, l := claimsHub(t)
	s.deps.Config.Governor.Claims.Enabled = true
	first := prAskWorker("w1", "s1", "ct-1", "myorg/repo1", 7)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 7, Holder: "w1", HolderID: identityOf(first), Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	if allowed, reason := hub.askPROpenPermission(first, "myorg/repo1", 7, time.Now()); !allowed {
		t.Fatalf("first ask refused: %q", reason)
	}
	// The first worker dies without opening its pull request: its claim is
	// released and the issue is re-claimed by another worker.
	if _, _, err := l.Release("myorg/repo1", 7, "w1", claims.KindContributor, "task failed"); err != nil {
		t.Fatal(err)
	}
	second := prAskWorker("w2", "s2", "ct-2", "myorg/repo1", 7)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 7, Holder: "w2", HolderID: identityOf(second), Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	allowed, reason := hub.askPROpenPermission(second, "myorg/repo1", 7, time.Now())
	if !allowed {
		t.Fatalf("the new claim holder must supersede the stale grant: %q", reason)
	}
	if grant := hub.prOpenGrantFor("myorg/repo1", 7); grant == nil || grant.HolderID != identityOf(second) {
		t.Fatalf("the grant must now name the new holder: %+v", grant)
	}
	// A second session of the SAME login does not supersede: the ledger
	// holds the claim under that login and the bare login cannot tell the
	// granted session from a second one, so the once-per-issue rule stands.
	twin := prAskWorker("w2", "s3", "ct-3", "myorg/repo1", 7)
	allowed, reason = hub.askPROpenPermission(twin, "myorg/repo1", 7, time.Now())
	if allowed || !strings.Contains(reason, "another session") {
		t.Fatalf("a second session of the same login superseded the grant: allowed=%v reason=%q", allowed, reason)
	}
}

// hivecommons/hive#28202: a task handed over by the old process after a restart
// has no claim in the new process's ledger. When the admission check cannot
// read the forge, the claim is still recorded and the pull request allowed; a
// claim released on purpose stays refused.
func TestAskPROpenPermission_UnreadableForgeKeepsHandedOverClaim(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	hub, s, l := claimsHub(t)
	s.deps.Config.Governor.Claims.Enabled = true
	l.SetAdmissionCheck(func(claims.Request) (string, error) {
		return "", errors.New("github pacing: slot would miss request deadline")
	})
	worker := prAskWorker("w1", "s1", "ct-1", repo, number)

	allowed, reason := hub.askPROpenPermission(worker, repo, number, time.Now())
	if !allowed || reason != "" {
		t.Fatalf("handed-over worker refused: allowed=%v reason=%q", allowed, reason)
	}
	if c, ok := l.Lookup(repo, number); !ok || c.HolderID != identityOf(worker) {
		t.Fatalf("claim not recorded for the worker: %+v ok=%v", c, ok)
	}
}

func TestAskPROpenPermission_UnreadableForgeKeepsReleasedClaimEnded(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	hub, s, l := claimsHub(t)
	s.deps.Config.Governor.Claims.Enabled = true
	l.SetAdmissionCheck(func(claims.Request) (string, error) { return "", errors.New("github down") })
	worker := prAskWorker("w1", "s1", "ct-1", repo, number)
	hub.noteContributorClaimReleased(claims.Claim{Repo: repo, Issue: number, Kind: claims.KindContributor, HolderID: identityOf(worker)}, "stop, wrong fix")

	allowed, reason := hub.askPROpenPermission(worker, repo, number, time.Now())
	if allowed {
		t.Fatal("a claim released on purpose was granted again")
	}
	if _, ok := l.Lookup(repo, number); ok {
		t.Fatal("a released claim was recorded again")
	}
	// The refusal names the failed check and does not promise a retry: it
	// reaches the agent through the wrapper's pr_open_claim_refused deny,
	// which forbids retrying (hivecommons/hive#28202).
	if !strings.Contains(reason, "could not check the claim") || strings.Contains(reason, "ask again") {
		t.Fatalf("the unreadable-claim refusal should name the failed check without promising a retry: %q", reason)
	}
}

func TestAskPROpenPermission_FailedRecordIsNotALapsedClaim(t *testing.T) {
	const repo, number = "myorg/repo1", 7
	hub, s, l := claimsHub(t)
	s.deps.Config.Governor.Claims.Enabled = true
	l.SetAdmissionCheck(func(claims.Request) (string, error) { return "", errors.New("github down") })
	worker := prAskWorker("w1", "s1", "ct-1", repo, number)
	worker.profile = nil // the record itself cannot be made
	allowed, reason := hub.askPROpenPermission(worker, repo, number, time.Now())
	if allowed || strings.Contains(reason, "lapsed") {
		t.Fatalf("a failed check was reported as a lapse: allowed=%v reason=%q", allowed, reason)
	}
}
