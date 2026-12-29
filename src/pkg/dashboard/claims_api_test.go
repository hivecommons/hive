package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
)

// Issue claims (hivecommons/hive#8380): the dashboard seam between the
// worker-claim ledger and the relay. These pin (1) selectTask honouring a
// human's claim, (2) the auto-claim/auto-release that travels with a lease,
// (3) a takeover yanking ONLY the displaced session and handing it other
// work, and (4) the /api/claims routes' auth + outcome mapping.

func claimsHub(t *testing.T) (*ContributeWSHub, *Server, *claims.Ledger) {
	t.Helper()
	hub, s := covK2Hub(t)
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.IssueClaims = l
	s.contributeHub = hub
	s.InstallClaimHooks(claims.Hooks{})
	return hub, s, l
}

func TestClaims_SelectTaskSkipsHumanClaimedIssue(t *testing.T) {
	hub, s, l := claimsHub(t)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	setStatusIssues(s,
		intgIssue(1, "alice is on this", "someone", nil),
		intgIssue(2, "free", "someone", nil),
	)
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-worker"] = c
	hub.mu.Unlock()

	msg := hub.selectTask(c)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("expected #2 (the unclaimed one), got %+v", msg)
	}
	// The assignment auto-recorded a contributor claim on #2 …
	got, ok := l.Lookup("myorg/repo1", 2)
	if !ok || got.Kind != claims.KindContributor || got.Holder != "worker" || got.HolderID != "c-worker" {
		t.Fatalf("contributor claim not recorded: %+v ok=%v", got, ok)
	}
	// … and revoking the lease releases it again.
	hub.revokeLease("c-worker", msg.TaskID)
	if _, ok := l.Lookup("myorg/repo1", 2); ok {
		t.Fatal("claim survived lease revoke")
	}
	if _, ok := l.Lookup("myorg/repo1", 1); !ok {
		t.Fatal("alice's claim was disturbed by another identity's revoke")
	}
}

func TestClaims_SelectTaskSkipsAlreadyDoneIssue(t *testing.T) {
	hub, s, l := claimsHub(t)
	done := intgIssue(1, "already fixed", "someone", nil)
	done["labels"] = []any{ghpkg.AlreadyDoneLabel}
	free := intgIssue(2, "free", "someone", nil)
	free["labels"] = []any{"bug"}
	setStatusIssues(s, done, free)
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		lastPong: time.Now(),
	}

	msg := hub.selectTask(c)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("expected #2 (the not-already-done issue), got %+v", msg)
	}
	if _, ok := l.Lookup("myorg/repo1", 1); ok {
		t.Fatal("already-done issue was claimed")
	}
}

func TestClaims_TakeoverPreemptsOnlyTheDisplacedSession(t *testing.T) {
	hub, s, l := claimsHub(t)
	setStatusIssues(s,
		intgIssue(1, "held by clanker", "someone", nil),
		intgIssue(2, "other work", "someone", nil),
		intgIssue(3, "sibling's work", "someone", nil),
	)
	profile := &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"}
	held := &ContributorConnection{
		profile: profile, session: "a",
		currentTask:    &WSTaskAssign{TaskID: "t-1", Repo: "myorg/repo1", Number: 1},
		currentTaskGen: 7, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	sibling := &ContributorConnection{
		profile: profile, session: "b",
		currentTask:    &WSTaskAssign{TaskID: "t-3", Repo: "myorg/repo1", Number: 3},
		currentTaskGen: 9, lastLeaseRenew: time.Now(), lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = held
	hub.connections["conn-b"] = sibling
	hub.mu.Unlock()
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "worker", HolderID: identityOf(held), Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}

	res, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "alice", Kind: claims.KindHuman})
	if err != nil || res.Outcome != claims.OutcomeTakenOver {
		t.Fatalf("takeover outcome=%s err=%v", res.Outcome, err)
	}

	held.mu.Lock()
	cur, gen := held.currentTask, held.currentTaskGen
	held.mu.Unlock()
	if cur == nil || cur.Number == 1 {
		t.Fatalf("displaced session not moved off #1: %+v", cur)
	}
	if cur.Number != 2 {
		t.Fatalf("displaced session reassigned to #%d, want #2", cur.Number)
	}
	if gen == 7 {
		t.Fatal("assignment generation not bumped — stale completion would not be fenced")
	}
	sibling.mu.Lock()
	sib := sibling.currentTask
	sibling.mu.Unlock()
	if sib == nil || sib.Number != 3 {
		t.Fatalf("sibling session was disturbed: %+v", sib)
	}
	if now, _ := l.Lookup("myorg/repo1", 1); now.Holder != "alice" {
		t.Fatalf("ledger holder=%s want alice", now.Holder)
	}
}

func TestClaims_APIRoutes(t *testing.T) {
	_, s, l := claimsHub(t)
	var fired []hooks.Payload
	s.deps.HookFire = func(_ context.Context, p hooks.Payload) {
		fired = append(fired, p)
	}
	do := func(method, path, body string, hdr map[string]string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	asAlice := map[string]string{"X-Hive-User": "alice"}
	asOwnerToken := map[string]string{"X-Hive-Role": "owner", ownerRoleVerifiedHeader: "true"}

	if code, _ := do(http.MethodPost, "/api/claims/o/r/5", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous claim code=%d want 401", code)
	}
	if code, _ := do(http.MethodPost, "/api/claims/o/r/zero", "", asAlice); code != http.StatusBadRequest {
		t.Fatalf("bad path code=%d want 400", code)
	}
	code, out := do(http.MethodPost, "/api/claims/o/r/5", `{"ttl_s":3600}`, asAlice)
	if code != http.StatusOK || out["outcome"] != "claimed" {
		t.Fatalf("claim: code=%d out=%v", code, out)
	}
	code, out = do(http.MethodGet, "/api/claims/o/r/5", "", nil)
	if code != http.StatusOK || out["held"] != true {
		t.Fatalf("get: code=%d out=%v", code, out)
	}
	// Same rank, different human → held (409) unless forced.
	code, out = do(http.MethodPost, "/api/claims/o/r/5", "", map[string]string{"X-Hive-User": "bob"})
	if code != http.StatusConflict || out["outcome"] != "held" {
		t.Fatalf("same-rank: code=%d out=%v", code, out)
	}
	code, out = do(http.MethodPost, "/api/claims/o/r/5", `{"force":true}`, map[string]string{"X-Hive-User": "bob"})
	if code != http.StatusOK || out["outcome"] != "taken_over" {
		t.Fatalf("forced: code=%d out=%v", code, out)
	}
	// alice cannot release bob's claim …
	if code, _ = do(http.MethodDelete, "/api/claims/o/r/5", "", asAlice); code != http.StatusConflict {
		t.Fatalf("stranger release code=%d want 409", code)
	}
	// … but an owner token with force can.
	code, out = do(http.MethodDelete, "/api/claims/o/r/5", `{"force":true}`, asOwnerToken)
	if code != http.StatusOK || out["released"] != true {
		t.Fatalf("owner release: code=%d out=%v", code, out)
	}
	if _, ok := l.Lookup("o/r", 5); ok {
		t.Fatal("claim survived owner release")
	}
	if len(fired) != 3 {
		t.Fatalf("claim hook events = %d, want 3", len(fired))
	}
	if fired[0].Transition != hooks.TransitionIssueClaimed || fired[1].Transition != hooks.TransitionIssueClaimed || fired[2].Transition != hooks.TransitionIssueReleased {
		t.Fatalf("claim hook transitions = %#v", fired)
	}
	if fired[0].Attrs["issue"] != "5" || fired[2].Repo != "o/r" {
		t.Fatalf("claim hook payloads = %#v", fired)
	}
	code, out = do(http.MethodGet, "/api/claims", "", nil)
	if code != http.StatusOK || out["enabled"] != true {
		t.Fatalf("list: code=%d out=%v", code, out)
	}

	// Feature off → routes answer honestly, never 500.
	s.deps.IssueClaims = nil
	if code, out := do(http.MethodGet, "/api/claims", "", nil); code != http.StatusOK || out["enabled"] != false {
		t.Fatalf("disabled list: code=%d out=%v", code, out)
	}
	if code, _ := do(http.MethodPost, "/api/claims/o/r/5", "", asAlice); code != http.StatusNotFound {
		t.Fatalf("disabled claim code=%d want 404", code)
	}
}

// A relay whose socket is down has no connection to yank, but its lease would
// otherwise let it RESUME the item it lost on reconnect (#4260 resumability).
// Takeover must revoke that lease too.
func TestClaims_TakeoverRevokesDisconnectedRelayLease(t *testing.T) {
	hub, _, l := claimsHub(t)
	const identity = "c-worker#a"
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "worker", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if hub.lookupLease(identity, "t-1", "myorg/repo1", 1, 3, time.Now()) == nil {
		t.Fatal("precondition: lease not recorded")
	}

	res, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "alice", Kind: claims.KindHuman})
	if err != nil || res.Outcome != claims.OutcomeTakenOver {
		t.Fatalf("takeover outcome=%s err=%v", res.Outcome, err)
	}
	if hub.lookupLease(identity, "t-1", "myorg/repo1", 1, 3, time.Now()) != nil {
		t.Fatal("disconnected relay's lease survived the takeover — it could resume #1")
	}
	if now, _ := l.Lookup("myorg/repo1", 1); now.Holder != "alice" {
		t.Fatalf("ledger holder=%s want alice", now.Holder)
	}
}

// The contributor claim is renewed together with the lease so a long task does
// not silently lose its claim after the 30m claim TTL.
func TestClaims_RenewLeaseRenewsClaim(t *testing.T) {
	hub, _, l := claimsHub(t)
	const identity = "c-worker#a"
	base := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	now := base
	l.SetNow(func() time.Time { return now })
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, now); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "worker", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	first, _ := l.Lookup("myorg/repo1", 1)
	now = now.Add(10 * time.Minute)
	if err := hub.renewLease(identity, "t-1", now); err != nil {
		t.Fatal(err)
	}
	after, ok := l.Lookup("myorg/repo1", 1)
	if !ok || !after.ExpiresAt.After(first.ExpiresAt) || after.HolderID != identity {
		t.Fatalf("claim not renewed with lease: before=%v after=%+v", first.ExpiresAt, after)
	}
}

// A lease that ends while the holder's own open PR covers the issue keeps the
// claim as a PR-held claim for the same principal; once that PR stops
// covering the issue the sweep releases it (hivecommons/hive#17300).
func TestClaims_LeaseRevokeKeepsClaimCoveredByHoldersPR(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-karibhou#a"
	covering := ghpkg.IssueClaim{Repo: "myorg/repo1", Issue: 1, PRRepo: "myorg/repo1", PRNumber: 5,
		PRURL: "https://github.com/myorg/repo1/pull/5", PRAuthor: "Karibhou", ExternalAuthor: true, Closing: true}
	open := true
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 1 && open {
			return covering, true
		}
		return ghpkg.IssueClaim{}, false
	}
	issueOpen := true
	s.deps.IssueStateLabels = func(repo string, number int) ([]string, bool, bool) {
		if repo == "myorg/repo1" && number == 1 {
			return []string{"stage/020-claimed"}, issueOpen, true
		}
		return nil, false, false
	}
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "karibhou", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}

	hub.revokeLease(identity, "t-1")
	c, ok := l.Lookup("myorg/repo1", 1)
	if !ok || c.HolderID != identity || c.Holder != "karibhou" || !c.PRStarted || c.PRRepo != "myorg/repo1" || c.PRNumber != 5 {
		t.Fatalf("claim after revoke = %+v ok=%v, want PR-held claim by the same contributor", c, ok)
	}
	if hub.sweepPRHeldClaims() != 0 {
		t.Fatal("sweep released a claim whose PR still covers the issue")
	}
	if _, ok := l.Lookup("myorg/repo1", 1); !ok {
		t.Fatal("PR-held claim lost while the PR is open")
	}

	open = false
	// #24247: the PR closing without merging is not the work ending, so the
	// claim stays until the issue closes or every covering PR has merged.
	if n := hub.sweepPRHeldClaims(); n != 0 {
		t.Fatalf("sweep released %d claims on a closed-unmerged PR, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 1); !ok {
		t.Fatal("PR-held claim dropped by a PR that closed unmerged")
	}
	merged := covering
	merged.MergedPR, merged.PRState = true, ghpkg.PRStateMerged
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 1 {
			return merged, true
		}
		return ghpkg.IssueClaim{}, false
	}
	if n := hub.sweepPRHeldClaims(); n != 1 {
		t.Fatalf("sweep released %d claims once every covering PR merged, want 1", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 1); ok {
		t.Fatal("PR-held claim survived every covering PR merging")
	}
}

// Without a covering PR by the holder — none at all, or one by somebody
// else — a revoked lease still releases the claim.
func TestClaims_LeaseRevokeWithoutHoldersPRReleasesClaim(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-worker#a"
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if repo == "myorg/repo1" && number == 2 {
			return ghpkg.IssueClaim{Repo: repo, Issue: number, PRNumber: 8, PRAuthor: "someone-else", ExternalAuthor: true}, true
		}
		return ghpkg.IssueClaim{}, false
	}
	for n, task := range map[int]string{1: "t-1", 2: "t-2"} {
		if err := hub.recordLease(identity, task, "myorg/repo1", n, "contributor", 3, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: n, Holder: "worker", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
			t.Fatal(err)
		}
		hub.revokeLease(identity, task)
		if c, ok := l.Lookup("myorg/repo1", n); ok {
			t.Fatalf("issue %d: claim survived an abandon with no covering PR by its holder: %+v", n, c)
		}
	}
}

// A PR-less task_complete releases the claim with a completion reason, not
// "lease revoked", while a real revocation keeps "lease revoked"
// (hivecommons/hive#22741). A no_work_needed verdict is the exception: it is a
// guess, so the claim is kept (hivecommons/hive#24247, #24200).
func TestClaims_CompletionReleaseIsNotRecordedAsRevocation(t *testing.T) {
	hub, s, l := claimsHub(t)
	s.deps.IssueClaimed = func(string, int) (ghpkg.IssueClaim, bool) { return ghpkg.IssueClaim{}, false }
	var reasons []string
	s.InstallClaimHooks(claims.Hooks{OnReleased: func(_ claims.Claim, reason string) {
		reasons = append(reasons, reason)
	}})
	const identity = "c-worker#a"
	claim := func(n int, task string) {
		t.Helper()
		if err := hub.recordLease(identity, task, "myorg/repo1", n, "contributor", 3, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: n, Holder: "worker", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
			t.Fatal(err)
		}
	}

	claim(1, "t-1")
	hub.releaseImplementStageUnverified(identity, "t-1", completionReleaseReason(normalizeCompletionVerdict("no_work_needed", false, false, "")))
	claim(2, "t-2")
	hub.releaseImplementStageUnverified(identity, "t-2", completionReleaseReason(normalizeCompletionVerdict("", false, false, "")))
	claim(3, "t-3")
	hub.revokeLease(identity, "t-3")

	want := []string{"task completed without a PR", "lease revoked"}
	if strings.Join(reasons, "|") != strings.Join(want, "|") {
		t.Fatalf("release reasons = %q, want %q", reasons, want)
	}
	// #24200: the no_work_needed guess left #1's claim standing.
	if c, ok := l.Lookup("myorg/repo1", 1); !ok || c.Holder != "worker" {
		t.Fatalf("no_work_needed completion released the claim: %+v ok=%v", c, ok)
	}
	for n := 2; n <= 3; n++ {
		if c, ok := l.Lookup("myorg/repo1", n); ok {
			t.Fatalf("issue %d: claim survived its release: %+v", n, c)
		}
	}
	got := claims.ReleaseComment(claims.Claim{Holder: "worker", Kind: claims.KindContributor}, reasons[0])
	if strings.Contains(got, "lease revoked") || !strings.Contains(got, "released (task completed without a PR)") {
		t.Fatalf("completion release comment = %q, want a task-completed reason", got)
	}
}

func TestCompletionReleaseReason(t *testing.T) {
	for verdict, want := range map[string]string{
		"":                            "task completed without a PR",
		completionVerdictIdle:         "task completed without a PR",
		completionVerdictNoWorkNeeded: "task completed: no_work_needed",
		completionVerdictBlocked:      "task completed: blocked",
		completionVerdictWrongBase:    "task completed: wrong_base",
	} {
		if got := completionReleaseReason(verdict); got != want {
			t.Errorf("completionReleaseReason(%q) = %q, want %q", verdict, got, want)
		}
	}
}

// The primary #17300 path: the relay opened its PR with its own token and
// reports task_complete before any scan saw it, so the duplicate-PR ledger is
// empty at revoke time. The verified completion PR is recorded first and the
// claim is held for it, not released with the lease.
func TestClaims_CompletionPRHoldsClaimBeforeScanSeesIt(t *testing.T) {
	hub, s, l := claimsHub(t)
	const identity = "c-karibhou#a"
	ledger := map[string]ghpkg.IssueClaim{}
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		c, ok := ledger[repo+"#"+strconv.Itoa(number)]
		return c, ok
	}
	s.deps.RecordIssueClaim = func(c ghpkg.IssueClaim) error {
		ledger[c.Repo+"#"+strconv.Itoa(c.Issue)] = c
		return nil
	}
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "karibhou", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.deps.IssueClaimed("myorg/repo1", 1); ok {
		t.Fatal("precondition: scan ledger must not know the PR yet")
	}

	task := &WSTaskAssign{TaskID: "t-1", Kind: "issue", Repo: "myorg/repo1", Number: 1}
	hub.recordCompletionPRClaim(task, "https://github.com/myorg/repo1/pull/9", "Karibhou", ghpkg.PRVerification{Verified: true})
	hub.revokeLease(identity, "t-1")

	c, ok := l.Lookup("myorg/repo1", 1)
	if !ok || c.HolderID != identity || !c.PRStarted || c.PRRepo != "myorg/repo1" || c.PRNumber != 9 {
		t.Fatalf("claim after completion = %+v ok=%v, want held for the verified PR #9", c, ok)
	}
	if hub.sweepPRHeldClaims() != 0 {
		t.Fatal("sweep released a claim held for the verified completion PR")
	}

	// An unverified or merged completion PR records nothing, so the claim
	// goes with the lease as before.
	for i, pr := range []ghpkg.PRVerification{{}, {Verified: true, Merged: true}} {
		n := 2 + i
		task := &WSTaskAssign{TaskID: "t-x", Kind: "issue", Repo: "myorg/repo1", Number: n}
		if err := hub.recordLease(identity, "t-x", "myorg/repo1", n, "contributor", 3, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: n, Holder: "karibhou", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
			t.Fatal(err)
		}
		hub.recordCompletionPRClaim(task, "https://github.com/myorg/repo1/pull/10", "Karibhou", pr)
		hub.revokeLease(identity, "t-x")
		if c, ok := l.Lookup("myorg/repo1", n); ok {
			t.Fatalf("issue %d: claim kept for an unverified/merged completion PR: %+v", n, c)
		}
	}
}

// errRateLimited stands in for the GitHub label read failing under a rate
// limit, as the admission check reports it (hivecommons/hive#22701).
var errRateLimited = errors.New("checking issue claim labels: 403 API rate limit of 7200 still exceeded")

// A label read that fails for longer than the contributor TTL while the lease
// keeps renewing must not let the claim lapse, and the claim renews through
// the full check again once GitHub answers (hivecommons/hive#22701).
func TestClaims_RenewLeaseKeepsClaimThroughGitHubErrors(t *testing.T) {
	hub, _, l := claimsHub(t)
	const identity = "c-worker#a"
	now := time.Date(2026, 12, 9, 19, 30, 0, 0, time.UTC)
	l.SetNow(func() time.Time { return now })
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, now); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "worker", HolderID: identity, Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	failing := true
	checks := 0
	l.SetAdmissionCheck(func(claims.Request) (string, error) {
		checks++
		if failing {
			return "", errRateLimited
		}
		return "", nil
	})
	// Renew every 2 minutes for 40 minutes, past the 30m contributor TTL.
	for i := 0; i < 20; i++ {
		now = now.Add(2 * time.Minute)
		if err := hub.renewLease(identity, "t-1", now); err != nil {
			t.Fatal(err)
		}
		if n := l.Expire(); n != 0 {
			t.Fatalf("step %d: release tick dropped %d claims while the lease renews", i, n)
		}
	}
	c, ok := l.Lookup("myorg/repo1", 1)
	if !ok || c.HolderID != identity || c.Kind != claims.KindContributor {
		t.Fatalf("claim lapsed during the GitHub outage: %+v (live %v)", c, ok)
	}
	if checks == 0 {
		t.Fatal("renewal stopped trying the admission check during the outage")
	}

	failing = false
	before := checks
	now = now.Add(2 * time.Minute)
	if err := hub.renewLease(identity, "t-1", now); err != nil {
		t.Fatal(err)
	}
	after, ok := l.Lookup("myorg/repo1", 1)
	if !ok || after.ExpiresAt != now.Add(claims.DefaultContributorTTL) || checks != before+1 {
		t.Fatalf("claim not renewed through the admission check after recovery: %+v (live %v), checks %d->%d", after, ok, before, checks)
	}
}

// A live lease whose claim is missing (it lapsed while GitHub was
// unreachable) is re-recorded on its next renewal (hivecommons/hive#22701).
func TestClaims_RenewLeaseReRecordsMissingClaim(t *testing.T) {
	hub, _, l := claimsHub(t)
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		currentTask: &WSTaskAssign{TaskID: "t-1", Repo: "myorg/repo1", Number: 1},
		lastPong:    time.Now(), lastLeaseRenew: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = conn
	hub.mu.Unlock()
	identity := identityOf(conn)
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Lookup("myorg/repo1", 1); ok {
		t.Fatal("precondition: claim already present")
	}
	if err := hub.renewLease(identity, "t-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	c, ok := l.Lookup("myorg/repo1", 1)
	if !ok || c.HolderID != identity || c.Kind != claims.KindContributor || c.Holder != "worker" {
		t.Fatalf("missing claim not re-recorded for the live lease: %+v (live %v)", c, ok)
	}
}

func TestClaims_MissingClaimRecoveryLogsOutcome(t *testing.T) {
	const repo = "myorg/repo1"
	const issue = 1
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker"},
		session:     "a",
		currentTask: &WSTaskAssign{Repo: repo, Number: issue},
	}
	var logs bytes.Buffer
	hub := &ContributeWSHub{
		server:      &Server{deps: &Dependencies{IssueClaims: l}},
		connections: map[string]*ContributorConnection{"conn-a": conn},
		logger:      slog.New(slog.NewTextHandler(&logs, nil)),
	}
	l.SetAdmissionCheck(func(claims.Request) (string, error) { return "", errRateLimited })
	hub.renewClaimForLease(identityOf(conn), repo, issue)
	// An unreadable forge no longer loses the claim (hivecommons/hive#28202).
	if got := logs.String(); !strings.Contains(got, `level=WARN msg="[claims] contributor claim recorded without admission check"`) ||
		strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "claim restored") {
		t.Fatalf("unchecked recovery should warn once and restore the claim, got %s", got)
	}
	if _, ok, err := l.Release(repo, issue, "worker", claims.KindContributor, "task failed"); !ok || err != nil {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}

	logs.Reset()
	l.SetAdmissionCheck(nil)
	hub.renewClaimForLease(identityOf(conn), repo, issue)
	if got := logs.String(); !strings.Contains(got, `level=INFO msg="[claims] contributor claim restored for live lease"`) ||
		strings.Contains(got, "level=WARN") {
		t.Fatalf("successful recovery should emit an INFO log, got %s", got)
	}
}

// A person releasing the contributor's claim through DELETE /api/claims is a
// decision, not a lapse: the next progress renewal must not re-record it,
// while a claim that lapsed by TTL still is (hivecommons/hive#22701).
func TestClaims_RenewLeaseKeepsManualReleaseReleased(t *testing.T) {
	hub, _, l := claimsHub(t)
	conn := &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		session:     "a",
		currentTask: &WSTaskAssign{TaskID: "t-1", Repo: "myorg/repo1", Number: 1},
		lastPong:    time.Now(), lastLeaseRenew: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-a"] = conn
	hub.mu.Unlock()
	identity := identityOf(conn)
	if err := hub.recordLease(identity, "t-1", "myorg/repo1", 1, "contributor", 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.claimIssueForContributor(conn, "myorg/repo1", 1); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := l.Release("myorg/repo1", 1, "maintainer", claims.KindHuman, "released by maintainer"); !ok || err != nil {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	if err := hub.renewLease(identity, "t-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if c, ok := l.Lookup("myorg/repo1", 1); ok {
		t.Fatalf("renewal re-recorded a claim a person released: %+v", c)
	}

	// A fresh grant clears the mark, so a later lapse is re-recorded again.
	if _, err := hub.claimIssueForContributor(conn, "myorg/repo1", 1); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(claims.DefaultContributorTTL + time.Minute)
	l.SetNow(func() time.Time { return later })
	if n := l.Expire(); n != 1 {
		t.Fatalf("expected the claim to lapse, expired %d", n)
	}
	if err := hub.renewLease(identity, "t-1", later); err != nil {
		t.Fatal(err)
	}
	if c, ok := l.Lookup("myorg/repo1", 1); !ok || c.HolderID != identity {
		t.Fatalf("lapsed claim not re-recorded: %+v (live %v)", c, ok)
	}
}

// expiredClaimNames names each released claim for the release tick's log.
func TestClaims_ExpiredClaimNames(t *testing.T) {
	got := expiredClaimNames([]claims.Claim{{Repo: "projectbluefin/media-writer", Issue: 367, Holder: "Danathar", Kind: claims.KindContributor}})
	if len(got) != 1 || got[0] != "projectbluefin/media-writer#367 (Danathar, contributor)" {
		t.Fatalf("expiredClaimNames = %v", got)
	}
}

// relayClaimConn registers a live contributor connection for the
// hivecommons/hive#22749 tests.
func relayClaimConn(hub *ContributeWSHub) *ContributorConnection {
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-worker"] = c
	hub.mu.Unlock()
	return c
}

// A relay assignment and a hive agent's claim must exclude each other through
// the ledger, also while the GitHub reads behind claim admission fail
// (hivecommons/hive#22749). The agent's claim gate reads only the ledger, so
// an assignment whose contributor claim was not recorded must not ship: that
// is how the scanner and a relay both took projectbluefin/actions#831.
func TestClaims_RelayAssignmentAndAgentClaimExcludeEachOther(t *testing.T) {
	const repo, issue = "myorg/repo1", 1
	failGitHubFor := func(l *claims.Ledger, kinds ...claims.Kind) {
		l.SetAdmissionCheck(func(req claims.Request) (string, error) {
			for _, k := range kinds {
				if req.Kind == k {
					return "", errRateLimited
				}
			}
			return "", nil
		})
	}

	t.Run("relay claim unrecorded: no assignment, the agent may claim", func(t *testing.T) {
		hub, s, l := claimsHub(t)
		setStatusIssues(s, intgIssue(issue, "only issue", "someone", nil))
		failGitHubFor(l, claims.KindContributor)
		c := relayClaimConn(hub)

		if msg := hub.selectTask(c); msg != nil && msg.Type == "task_assign" {
			t.Fatalf("relay assigned #%d with no ledger claim behind it: %+v", msg.Number, msg)
		}
		c.mu.Lock()
		task := c.currentTask
		c.mu.Unlock()
		if task != nil {
			t.Fatalf("rolled-back assignment left currentTask set: %+v", task)
		}
		if keys := hub.leasedIssueKeys("", time.Now()); len(keys) != 0 {
			t.Fatalf("rolled-back assignment left a lease: %v", keys)
		}
		if _, ok := l.Lookup(repo, issue); ok {
			t.Fatal("rolled-back assignment left a claim")
		}
		if _, started, err := l.ClaimOnStartOrList(repo, issue, "scanner", false); err != nil || !started {
			t.Fatalf("agent refused an issue no relay holds: started=%v err=%v", started, err)
		}
	})

	t.Run("relay assigned: a later agent claim is refused while GitHub fails", func(t *testing.T) {
		hub, s, l := claimsHub(t)
		setStatusIssues(s, intgIssue(issue, "only issue", "someone", nil))
		c := relayClaimConn(hub)

		msg := hub.selectTask(c)
		if msg == nil || msg.Type != "task_assign" || msg.Number != issue {
			t.Fatalf("expected #%d assigned, got %+v", issue, msg)
		}
		failGitHubFor(l, claims.KindAgent, claims.KindContributor)
		res, started, err := l.ClaimOnStartOrList(repo, issue, "scanner", false)
		if err != nil || started || res.Outcome.Changed() {
			t.Fatalf("agent claim admitted on an issue a relay task holds: started=%v outcome=%s err=%v", started, res.Outcome, err)
		}
		if got, ok := l.Lookup(repo, issue); !ok || got.HolderID != "c-worker" || got.Kind != claims.KindContributor {
			t.Fatalf("relay's claim disturbed by the refused agent claim: %+v ok=%v", got, ok)
		}
	})

	t.Run("agent claim attempt while GitHub fails: the relay takes it and the agent's retry is refused", func(t *testing.T) {
		hub, s, l := claimsHub(t)
		setStatusIssues(s, intgIssue(issue, "only issue", "someone", nil))
		failGitHubFor(l, claims.KindAgent)
		if _, started, err := l.ClaimOnStartOrList(repo, issue, "scanner", false); err == nil || started {
			t.Fatalf("agent claim should fail on the GitHub error: started=%v err=%v", started, err)
		}
		c := relayClaimConn(hub)

		if msg := hub.selectTask(c); msg == nil || msg.Type != "task_assign" || msg.Number != issue {
			t.Fatal("an issue nobody claimed was withheld from the relay")
		}
		if _, started, _ := l.ClaimOnStartOrList(repo, issue, "scanner", false); started {
			t.Fatal("the agent's retry claimed an issue the relay holds")
		}
	})
}

// An entry past expires_at is never reported as held and withholds nothing —
// the invariant #25133 was read as violating. The list and the held set judge
// liveness against the clock at read time, so an issue whose claim lapsed is
// free to every producer even before the expiry tick has pruned the entry.
func TestClaimsAPI_ExpiredClaimIsNotListedAndDoesNotWithhold(t *testing.T) {
	_, s, l := claimsHub(t)
	clock := time.Date(2026, 12, 19, 13, 10, 0, 0, time.UTC)
	l.SetNow(func() time.Time { return clock })
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: 25133, Holder: "Danathar", HolderID: "c-danathar#claude",
		Kind: claims.KindContributor, Session: "claude",
	})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("seed claim: outcome=%v err=%v", res.Outcome, err)
	}
	listed := func() []any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/claims", nil)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, req)
		var out struct {
			Enabled bool  `json:"enabled"`
			Claims  []any `json:"claims"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode /api/claims: %v", err)
		}
		if !out.Enabled {
			t.Fatal("/api/claims reports claims disabled")
		}
		return out.Claims
	}

	if got := len(listed()); got != 1 {
		t.Fatalf("/api/claims lists %d live claims, want 1", got)
	}
	if !l.HeldKeys("")[claims.Key("myorg/repo1", 25133)] {
		t.Fatal("a live claim does not withhold its issue")
	}

	// Past expires_at, with NO ledger mutation: only the clock moved.
	clock = res.Claim.ExpiresAt.Add(time.Second)
	if got := listed(); len(got) != 0 {
		t.Fatalf("/api/claims still lists an expired claim: %v", got)
	}
	if l.HeldKeys("")[claims.Key("myorg/repo1", 25133)] {
		t.Fatal("an expired claim still withholds its issue from selection")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/claims/myorg/repo1/25133", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var one struct {
		Held bool `json:"held"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &one); err != nil {
		t.Fatalf("decode /api/claims/{repo}/{issue}: %v", err)
	}
	if one.Held {
		t.Fatal("the per-issue claim route still reports an expired claim as held")
	}
}

// TestClaims_APIReworkFields pins the wire shape of the rework-call fields on
// GET /api/claims and GET /api/claims/{repo}/{n}: absent with no open call,
// present with one.
func TestClaims_APIReworkFields(t *testing.T) {
	hub, s, l := claimsHub(t)
	if _, err := l.Claim(claims.Request{Repo: "o/r", Issue: 7, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	get := func(path string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s code=%d", path, w.Code)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := get("/api/claims")
	for _, k := range []string{"rework_offers", "rework_unclaimed_total"} {
		if _, ok := out[k]; ok {
			t.Fatalf("%s present with no open call: %v", k, out)
		}
	}
	if _, ok := get("/api/claims/o/r/7")["rework_offer"]; ok {
		t.Fatal("rework_offer present with no open call")
	}

	now := time.Now()
	hub.reworkMu.Lock()
	hub.reworkOffers = map[string]*reworkOfferState{claims.Key("o/r", 7): {
		Holder: "alice", Kind: claims.KindHuman, Blocker: "o/r#9|abc|ci", PRKey: "o/r#9",
		Head: "abc", Reason: "ci", OfferedAt: now, ExpiresAt: now.Add(time.Minute),
	}}
	hub.reworkMu.Unlock()

	offers, _ := get("/api/claims")["rework_offers"].([]any)
	if len(offers) != 1 {
		t.Fatalf("rework_offers = %v, want one row", offers)
	}
	row, _ := offers[0].(map[string]any)
	if row["repo"] != "o/r" || row["holder"] != "alice" || row["pr"] != "o/r#9" || row["kind"] != "human" {
		t.Fatalf("rework_offers row = %v", row)
	}
	if _, ok := get("/api/claims/o/r/7")["rework_offer"].(map[string]any); !ok {
		t.Fatal("rework_offer missing on single-claim GET with an open call")
	}
}
