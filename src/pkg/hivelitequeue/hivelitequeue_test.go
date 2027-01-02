package hivelitequeue

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

var now = time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

func pooled(n int, labels ...string) Issue {
	return Issue{Repo: "tuna-os/school", Number: n, Title: "t", URL: "u",
		Labels: append([]string{ActionableLabel, StageActionableLabel}, labels...), UpdatedAt: now.Add(-time.Hour)}
}

func TestOfferableRules(t *testing.T) {
	live := issueclaim.CommentBody("hanthor", now.Add(-5*time.Minute), now.Add(25*time.Minute))
	// A hive worker's marker carries issueclaim.DefaultTTL (4h); 31 minutes
	// in, it is still live even though a hive-lite lease would have lapsed.
	hiveWorker := issueclaim.CommentBody("hive/school-worker", now.Add(-31*time.Minute), now.Add(-31*time.Minute+issueclaim.DefaultTTL))
	expired := issueclaim.CommentBody("hanthor", now.Add(-2*time.Hour), now.Add(-time.Hour))
	liveMCP := ContributorClaimMarkerFor("hanthor/muse", now.Add(10*time.Minute))
	staleMCP := ContributorClaimMarkerFor("hanthor/muse", now.Add(-10*time.Minute))

	withBodies := func(is Issue, bodies ...string) Issue { is.Bodies = bodies; return is }
	assigned := pooled(9)
	assigned.Assignees = []string{"kellyaa"}

	q := Offerable([]Issue{
		pooled(1),
		pooled(2, "hold"),
		pooled(3, "do-not-merge/work-in-progress"),
		pooled(4, "needs-human"),
		pooled(5, StageNeedsHumanLabel),
		pooled(6, StageClaimedLabel),
		pooled(7, "hive/claimed-by-human"),
		pooled(8, "stage/030-pr-in-progress"),
		assigned,
		withBodies(pooled(10), live),
		withBodies(pooled(11), expired),
		withBodies(pooled(12), liveMCP),
		withBodies(pooled(13), staleMCP),
		{Repo: "tuna-os/school", Number: 14, Labels: []string{StageActionableLabel}},
		{Repo: "tuna-os/school", Number: 15, Labels: []string{ActionableLabel}},
		pooled(16, "hive-pause/hosted-oke-11"),
		withBodies(pooled(17), hiveWorker),
		pooled(18, "threshold-tuning"),
		pooled(19, "hive/hosted-available-oke-11-placeHOLDer-r05x"),
		pooled(20, "On-Hold"),
		// The stage/090 park under both its spellings: the current
		// ready-for-human-merge label and the retired needs-human one the
		// stage reconciler renames in place (the drift hivecommons/hive#28716
		// fixed — the current spelling used to fall through to stage-advanced).
		pooled(21, "stage/090-ready-for-human-merge"),
		pooled(22, "stage/090-needs-human"),
		// The full hive's blocked park: the label a blocked verdict's relay
		// applies while the issue keeps its actionable label
		// (hivecommons/hive#29523), and the park outranking an advanced
		// stage on the same issue.
		pooled(23, "blocked"),
		pooled(24, "blocked", "stage/030-pr-in-progress"),
	}, now)

	var got []int
	for _, task := range q.Tasks {
		got = append(got, task.Number)
	}
	if want := []int{1, 11, 13, 15, 18, 19}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %v, want %v", got, want)
	}

	reasons := map[int]Exclusion{}
	for _, e := range q.Exclusions {
		reasons[e.Number] = e
	}
	wantReason := map[int]string{
		2: ExcludeHold, 3: ExcludeHold, 16: ExcludeHold, 20: ExcludeHold,
		4: ExcludeNeedsHuman, 5: ExcludeNeedsHuman, 21: ExcludeNeedsHuman, 22: ExcludeNeedsHuman,
		23: ExcludeBlocked, 24: ExcludeBlocked,
		6: ExcludeClaimedLabel, 7: ExcludeClaimedLabel,
		8: ExcludeStage, 9: ExcludeClaimed, 10: ExcludeClaimed, 12: ExcludeClaimed, 17: ExcludeClaimed,
		14: ExcludeNotPooled,
	}
	for n, r := range wantReason {
		if reasons[n].Reason != r {
			t.Errorf("#%d excluded as %q (%q), want %q", n, reasons[n].Reason, reasons[n].Detail, r)
		}
	}
	if reasons[10].Detail != "hanthor" || reasons[12].Detail != "hanthor/muse" || reasons[9].Detail != "kellyaa" || reasons[17].Detail != "hive/school-worker" {
		t.Errorf("claim holders: #9=%q #10=%q #12=%q #17=%q", reasons[9].Detail, reasons[10].Detail, reasons[12].Detail, reasons[17].Detail)
	}
	if len(q.Drift) != 2 || q.Drift[0].Number != 14 || q.Drift[0].Missing != ActionableLabel ||
		q.Drift[1].Number != 15 || q.Drift[1].Missing != StageActionableLabel {
		t.Errorf("drift = %+v", q.Drift)
	}
}

func TestParseContributorClaim(t *testing.T) {
	exp := now.Add(30 * time.Minute)
	body := "🔒 claimed\n" + ContributorClaimMarkerFor("hanthor/muse", exp)
	agent, got, ok := ParseContributorClaim(body)
	if !ok || agent != "hanthor/muse" || !got.Equal(exp) {
		t.Fatalf("parse = %q %v %v", agent, got, ok)
	}
	for _, bad := range []string{
		"<!-- contributor-claim: -->",
		"<!-- contributor-claim: hanthor/muse -->",
		"<!-- contributor-claim: han thor:2026-12-18T20:00:00Z -->",
		"<!-- contributor-claim: hanthor/muse:yesterday -->",
		"<!-- contributor-claim: hanthor/muse:2026-12-18T20:00:00Z",
		// Identities the writer (contributorqueue) would never accept: the
		// reader shares its parser, so it does not count them as live
		// either (hivecommons/hive#29271).
		"<!-- contributor-claim: hanthor:2026-12-18T20:00:00Z -->",
		"<!-- contributor-claim: han/thor/muse:2026-12-18T20:00:00Z -->",
	} {
		if _, _, ok := ParseContributorClaim(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// fakeLite is a contributor relay handler reduced to what the client drives:
// one contributor, one pool, leases in a map. hive-lite's handler is not in
// this repository, so the fake encodes the contract this client assumes of
// it: ready leases the first unleased item, task_accepted resumes a lease
// or revokes an unknown one, and every end frame frees the item. With
// hubStyle set it behaves like the full hive's pkg/dashboard/contribute_ws.go
// instead: task_accepted for a task the connection does not hold is ignored
// and only task_progress resumes a lease.
type fakeLite struct {
	token string
	pool  []Ref

	mu       sync.Mutex
	leases   map[string]Ref // task id -> item
	ended    map[string]string
	frames   []frame
	noToken  bool
	hubStyle bool
	nextID   int
	declines int
}

func newFakeLite(pool ...Ref) *fakeLite {
	return &fakeLite{token: "reg-token", pool: pool, leases: map[string]Ref{}, ended: map[string]string{}}
}

func (f *fakeLite) leased(r Ref) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leasedLocked(r)
}

func (f *fakeLite) leasedLocked(r Ref) bool {
	for _, l := range f.leases {
		if l == r {
			return true
		}
	}
	return false
}

func (f *fakeLite) serve(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	send := func(m frame) { _ = conn.WriteJSON(m) }
	send(frame{Type: frameAuthChallenge, Seq: 1, Nonce: "n"})
	var cur *frame
	authed := false
	for {
		var m frame
		if conn.ReadJSON(&m) != nil {
			return
		}
		if !authed && m.Type != frameAuthResponse {
			continue
		}
		f.mu.Lock()
		f.frames = append(f.frames, m)
		f.mu.Unlock()
		switch m.Type {
		case frameAuthResponse:
			if m.RegistrationToken != f.token {
				send(frame{Type: frameAuthFailed, Reason: "Invalid registration token"})
				return
			}
			authed = true
			send(frame{Type: frameAuthOK, ContributorID: "c1", TrustTier: "contributor", HiveName: "school"})
		case framePing:
			send(frame{Type: framePong})
		case frameReady:
			if cur != nil {
				continue
			}
			f.mu.Lock()
			var task *frame
			for _, item := range f.pool {
				if f.leasedLocked(item) {
					continue
				}
				f.nextID++
				id := "hl_" + strconv.Itoa(f.nextID)
				f.leases[id] = item
				task = &frame{Type: frameTaskAssign, TaskID: id, TaskGen: 1, Kind: "issue", Repo: item.Repo, Number: item.Number,
					Title: "title " + strconv.Itoa(item.Number), URL: "https://github.com/" + item.Repo + "/issues/" + strconv.Itoa(item.Number),
					Labels: []string{ActionableLabel}, Prompt: "fork, branch, git commit -s"}
				break
			}
			f.mu.Unlock()
			if task == nil {
				send(frame{Type: frameTaskUnavailable, Reason: "no_matching_work"})
				continue
			}
			cur = task
			send(*task)
		case frameTaskAccepted:
			if cur == nil || cur.TaskID != m.TaskID {
				if f.hubStyle {
					// The hub delivers a credential only for the task the
					// connection already holds; a bare task_accepted is noise.
					continue
				}
				f.mu.Lock()
				item, ok := f.leases[m.TaskID]
				f.mu.Unlock()
				if !ok {
					send(frame{Type: frameTaskRevoke, TaskID: m.TaskID, Reason: "no such task on this hive"})
					continue
				}
				cur = &frame{Type: frameTaskAssign, TaskID: m.TaskID, TaskGen: 1, Repo: item.Repo, Number: item.Number}
			}
			if !f.noToken {
				send(frame{Type: frameTokenRefresh, GitHubToken: "ghs_task", TokenExpiresAt: now.Add(55 * time.Minute).Format(time.RFC3339)})
			}
		case frameTaskProgress:
			// progress_at = now. Both handlers resume a held lease here.
			if cur == nil || cur.TaskID != m.TaskID {
				f.mu.Lock()
				item, ok := f.leases[m.TaskID]
				f.mu.Unlock()
				if !ok {
					send(frame{Type: frameTaskRevoke, TaskID: m.TaskID, Reason: "no such task on this hive"})
					continue
				}
				cur = &frame{Type: frameTaskAssign, TaskID: m.TaskID, TaskGen: 1, Repo: item.Repo, Number: item.Number}
			}
		case frameTaskDeclined, frameTaskFailed, frameTaskComplete:
			if cur != nil && cur.TaskID == m.TaskID {
				state := map[string]string{frameTaskDeclined: "declined", frameTaskFailed: "failed", frameTaskComplete: "done"}[m.Type]
				f.mu.Lock()
				delete(f.leases, m.TaskID)
				f.ended[m.TaskID] = state
				if m.Type == frameTaskDeclined {
					f.declines++
				}
				f.mu.Unlock()
				cur = nil
			}
		}
	}
}

func startFake(t *testing.T, f *fakeLite) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return &Client{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/contribute/ws", RegistrationToken: f.token,
		Agent: Agent{CLIBackend: "copilot", Model: "m", ReasoningEffort: "medium"}, Timeout: 5 * time.Second}
}

func (f *fakeLite) state(taskID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ended[taskID]
}

func (f *fakeLite) declined() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.declines
}

func (f *fakeLite) sent(typ string) []frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []frame
	for _, fr := range f.frames {
		if fr.Type == typ {
			out = append(out, fr)
		}
	}
	return out
}

func TestClaimTakesTheOfferAndHoldsTheLease(t *testing.T) {
	a, b := Ref{"tuna-os/school", 41}, Ref{"tuna-os/school", 42}
	lite := newFakeLite(a, b)
	c := startFake(t, lite)

	lease, err := c.Claim(context.Background(), Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if lease.Ref != a || lease.TaskID == "" || lease.Spoke != "school" || lease.TrustTier != "contributor" ||
		lease.GitHubToken != "ghs_task" || lease.Prompt == "" || lease.Title != "title 41" {
		t.Fatalf("lease = %+v", lease)
	}
	if !lite.leased(a) {
		t.Fatal("hive-lite does not hold the lease: its worker could take the item")
	}
	auth := lite.sent(frameAuthResponse)
	if len(auth) != 1 || auth[0].CLIBackend != "copilot" || auth[0].Model != "m" {
		t.Errorf("auth_response = %+v", auth)
	}

	// A second claim for the same item is answered with the next item: the
	// lease in hive-lite's store is what prevents the double-claim.
	_, err = c.Claim(context.Background(), a)
	var notOffered *ErrNotOffered
	if !errors.As(err, &notOffered) || notOffered.Offered != b || notOffered.Wanted != a {
		t.Fatalf("second claim err = %v", err)
	}
	if lite.leased(b) || lite.declined() != 1 {
		t.Fatalf("declined offer still leased=%v declines=%d", lite.leased(b), lite.declined())
	}
	if !lite.leased(a) {
		t.Fatal("first lease lost")
	}
}

func TestClaimWantedItemIsOffered(t *testing.T) {
	a := Ref{"tuna-os/reef", 7}
	lite := newFakeLite(a)
	c := startFake(t, lite)
	lease, err := c.Claim(context.Background(), Ref{Repo: "Tuna-OS/reef", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	if lease.Ref != a {
		t.Fatalf("lease = %+v", lease.Ref)
	}
	if _, err := c.Claim(context.Background(), Ref{}); !errors.As(err, new(*ErrNoWork)) {
		t.Fatalf("empty pool err = %v", err)
	}
}

func TestClaimRefusedToken(t *testing.T) {
	lite := newFakeLite(Ref{"tuna-os/school", 1})
	c := startFake(t, lite)
	c.RegistrationToken = "wrong"
	var authErr *ErrAuth
	if _, err := c.Claim(context.Background(), Ref{}); !errors.As(err, &authErr) {
		t.Fatalf("err = %v", err)
	}
	if lite.leased(Ref{"tuna-os/school", 1}) {
		t.Fatal("refused contributor got a lease")
	}
}

func TestHeartbeatSubmitReleaseResumeTheLease(t *testing.T) {
	a := Ref{"tuna-os/school", 41}
	lite := newFakeLite(a, Ref{"tuna-os/school", 42}, Ref{"tuna-os/school", 43})
	lite.noToken = true
	c := startFake(t, lite)
	ctx := context.Background()

	lease, err := c.Claim(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if lease.GitHubToken != "" {
		t.Fatalf("token minted for a tier that gets none: %q", lease.GitHubToken)
	}
	claimedUntil := lease.ExpiresAt
	if claimedUntil.IsZero() || time.Until(claimedUntil) > ClaimTTL {
		t.Fatalf("claim expiry = %v", claimedUntil)
	}
	// Backdate the deadline so the heartbeat's refresh is observable without
	// waiting on the wall clock (both Claim and Heartbeat stamp now+ClaimTTL).
	stale := claimedUntil.Add(-time.Minute)
	lease.ExpiresAt = stale
	if err := c.Heartbeat(ctx, lease, "still on it"); err != nil {
		t.Fatal(err)
	}
	if p := lite.sent(frameTaskProgress); len(p) != 1 || p[0].TaskID != lease.TaskID || p[0].Message != "still on it" {
		t.Fatalf("task_progress = %+v", p)
	}
	if !lite.leased(a) {
		t.Fatal("heartbeat lost the lease")
	}
	if !lease.ExpiresAt.After(stale) {
		t.Fatalf("heartbeat left ExpiresAt at the stale deadline %v", lease.ExpiresAt)
	}

	if err := c.Submit(ctx, lease, "https://github.com/tuna-os/school/pull/99", "did the thing"); err != nil {
		t.Fatal(err)
	}
	done := lite.sent(frameTaskComplete)
	if len(done) != 1 || done[0].PRURL != "https://github.com/tuna-os/school/pull/99" || done[0].Verdict != VerdictComplete || done[0].TaskID != lease.TaskID {
		t.Fatalf("task_complete = %+v", done)
	}
	if lite.state(lease.TaskID) != "done" || lite.leased(a) {
		t.Fatalf("after submit: state=%q leased=%v", lite.state(lease.TaskID), lite.leased(a))
	}
	// Every resume re-authenticated and re-accepted before its frame, and
	// an end frame is preceded by a task_progress so a handler that only
	// resumes on progress still holds the task when the end frame lands.
	if acc := lite.sent(frameTaskAccepted); len(acc) != 3 {
		t.Fatalf("task_accepted sent %d times, want 3 (claim, heartbeat, submit)", len(acc))
	}
	if p := lite.sent(frameTaskProgress); len(p) != 2 || p[1].TaskID != lease.TaskID {
		t.Fatalf("task_progress sent %d times, want 2 (heartbeat, submit resume)", len(p))
	}

	// The lease is gone: a late heartbeat is told so.
	var lost *ErrLeaseLost
	if err := c.Heartbeat(ctx, lease, ""); !errors.As(err, &lost) || lost.TaskID != lease.TaskID {
		t.Fatalf("heartbeat on ended lease err = %v", err)
	}

	// Release without a PR frees the item without counting a failure.
	l2, err := c.Claim(ctx, Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Release(ctx, l2, "picked the wrong one", false); err != nil {
		t.Fatal(err)
	}
	if lite.state(l2.TaskID) != "declined" || lite.leased(l2.Ref) {
		t.Fatalf("after release: %q", lite.state(l2.TaskID))
	}
	l3, err := c.Claim(ctx, Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Release(ctx, l3, "already fixed by #40", true); err != nil {
		t.Fatal(err)
	}
	nw := lite.sent(frameTaskComplete)
	if len(nw) != 2 || nw[1].Verdict != VerdictNoWorkNeeded || nw[1].VerdictReason != "already fixed by #40" || nw[1].PRURL != "" {
		t.Fatalf("no_work_needed frame = %+v", nw)
	}
	l4, err := c.Claim(ctx, Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Fail(ctx, l4, "infra", "runner lost"); err != nil {
		t.Fatal(err)
	}
	if fr := lite.sent(frameTaskFailed); len(fr) != 1 || fr[0].FailureKind != "infra" || lite.state(l4.TaskID) != "failed" {
		t.Fatalf("task_failed = %+v state=%q", fr, lite.state(l4.TaskID))
	}
}

// TestResumeUnderHubStyleHandler drives the full hive's handler shape: a
// bare task_accepted from a fresh connection is ignored and only
// task_progress resumes, so Submit must still end the lease there.
func TestResumeUnderHubStyleHandler(t *testing.T) {
	a := Ref{"tuna-os/school", 41}
	lite := newFakeLite(a)
	lite.hubStyle = true
	c := startFake(t, lite)
	ctx := context.Background()
	lease, err := c.Claim(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Submit(ctx, lease, "https://github.com/tuna-os/school/pull/99", "did the thing"); err != nil {
		t.Fatal(err)
	}
	if lite.state(lease.TaskID) != "done" || lite.leased(a) {
		t.Fatalf("after submit: state=%q leased=%v", lite.state(lease.TaskID), lite.leased(a))
	}
}

func TestEndpointMustBeSecureOffLoopback(t *testing.T) {
	for _, u := range []string{"wss://school.tunaos.org/api/contribute/ws", "ws://localhost:8080/x", "ws://127.0.0.1:8080/x", "ws://[::1]:8080/x"} {
		if err := checkEndpoint(u); err != nil {
			t.Errorf("checkEndpoint(%q) = %v", u, err)
		}
	}
	for _, u := range []string{"ws://school.tunaos.org/api/contribute/ws", "ws://10.0.0.5/x", "https://school.tunaos.org/x", "::bad"} {
		if err := checkEndpoint(u); err == nil {
			t.Errorf("checkEndpoint(%q) accepted", u)
		}
	}
	c := &Client{URL: "ws://school.tunaos.org/api/contribute/ws", RegistrationToken: "t"}
	if _, err := c.Claim(context.Background(), Ref{}); err == nil || !strings.Contains(err.Error(), "wss://") {
		t.Fatalf("clear-text claim err = %v", err)
	}
}

func TestSubmitRejectsNonHTTPSURL(t *testing.T) {
	c := &Client{URL: "ws://127.0.0.1:1/x", RegistrationToken: "t"}
	if err := c.Submit(context.Background(), &Lease{TaskID: "hl_1"}, "git@github.com:o/r.git", ""); err == nil {
		t.Fatal("accepted a non-https pr_url")
	}
	if err := c.Heartbeat(context.Background(), nil, ""); err == nil {
		t.Fatal("heartbeat without a lease succeeded")
	}
}

func TestErrorsAndRefRender(t *testing.T) {
	a, b := Ref{"tuna-os/school", 41}, Ref{"tuna-os/school", 42}
	cases := map[error]string{
		&ErrNoWork{Reason: "no_matching_work"}:           "no work to lease: no_matching_work",
		&ErrNotOffered{Wanted: a, Offered: b}:            "offered tuna-os/school#42, not tuna-os/school#41",
		&ErrAuth{Reason: "Invalid registration token"}:   "refused the registration token: Invalid registration token",
		&ErrLeaseLost{TaskID: "hl_1", Reason: "expired"}: "no longer holds lease hl_1: expired",
	}
	for err, want := range cases {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%T.Error() = %q, want it to contain %q", err, err.Error(), want)
		}
	}
	if a.String() != "tuna-os/school#41" || !(Ref{}).IsZero() || a.IsZero() || (Ref{Number: 1}).IsZero() {
		t.Errorf("Ref render/zero: %q %v %v", a.String(), (Ref{}).IsZero(), a.IsZero())
	}
}

func TestConnectRequiresURLAndToken(t *testing.T) {
	for _, c := range []*Client{{}, {URL: "ws://127.0.0.1:1/x"}, {RegistrationToken: "t"}} {
		if _, err := c.Claim(context.Background(), Ref{}); err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("Claim with %+v err = %v, want a required-field error", c, err)
		}
	}
}

func TestDialFailuresNameTheEndpoint(t *testing.T) {
	// A plain HTTP 404 is a failed handshake with a response: the status is
	// in the error so an operator sees the endpoint is not the relay.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	t.Cleanup(srv.Close)
	c := &Client{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/contribute/ws", RegistrationToken: "t", Timeout: 2 * time.Second}
	_, err := c.Claim(context.Background(), Ref{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), c.URL) {
		t.Fatalf("404 dial err = %v", err)
	}
	// A refused connection has no response.
	c = &Client{URL: "ws://127.0.0.1:1/x", RegistrationToken: "t", Timeout: 2 * time.Second}
	err = c.Heartbeat(context.Background(), &Lease{TaskID: "hl_1"}, "")
	if err == nil || !strings.Contains(err.Error(), "dial ws://127.0.0.1:1/x") || strings.Contains(err.Error(), "HTTP") {
		t.Fatalf("refused dial err = %v", err)
	}
}

// scripted is a relay endpoint that completes the auth handshake and then
// hands the connection to script, so a test can send exactly the frames it
// wants the client to meet. authOK false fails the handshake instead.
func scripted(t *testing.T, script func(conn *websocket.Conn)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteJSON(frame{Type: frameAuthChallenge, Seq: 1, Nonce: "n"})
		var m frame
		if conn.ReadJSON(&m) != nil || m.Type != frameAuthResponse {
			return
		}
		_ = conn.WriteJSON(frame{Type: frameAuthOK, ContributorID: "c1", TrustTier: "contributor", HiveName: "school"})
		script(conn)
	}))
	t.Cleanup(srv.Close)
	return &Client{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/contribute/ws", RegistrationToken: "t", Timeout: 5 * time.Second}
}

// readType reads frames until one of type typ arrives or the connection ends.
func readType(conn *websocket.Conn, typ string) (frame, bool) {
	for {
		var m frame
		if conn.ReadJSON(&m) != nil {
			return frame{}, false
		}
		if m.Type == typ {
			return m, true
		}
	}
}

func TestReadOneAnswersPingsSkipsTokensAndRefusesStrays(t *testing.T) {
	var gotPong atomic.Bool
	c := scripted(t, func(conn *websocket.Conn) {
		if _, ok := readType(conn, frameReady); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: framePing})
		if _, ok := readType(conn, framePong); ok {
			gotPong.Store(true)
		}
		_ = conn.WriteJSON(frame{Type: frameTokenRefresh, GitHubToken: "early"})
		_ = conn.WriteJSON(frame{Type: "task_cancel"})
		readType(conn, "never")
	})
	_, err := c.Claim(context.Background(), Ref{})
	if !errors.Is(err, ErrProtocol) || !strings.Contains(err.Error(), "task_cancel while waiting for task_assign|task_unavailable") {
		t.Fatalf("stray frame err = %v", err)
	}
	if !gotPong.Load() {
		t.Fatal("client did not answer the ping before the stray frame")
	}
}

func TestReadOneSurfacesRevokeAndLateAuthFailure(t *testing.T) {
	c := scripted(t, func(conn *websocket.Conn) {
		if _, ok := readType(conn, frameReady); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: frameTaskRevoke, TaskID: "hl_9", Reason: "lease expired"})
		readType(conn, "never")
	})
	var lost *ErrLeaseLost
	if _, err := c.Claim(context.Background(), Ref{}); !errors.As(err, &lost) || lost.TaskID != "hl_9" || lost.Reason != "lease expired" {
		t.Fatalf("revoke while waiting err = %v", err)
	}

	c = scripted(t, func(conn *websocket.Conn) {
		if _, ok := readType(conn, frameReady); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: frameAuthFailed, Reason: "token revoked"})
		readType(conn, "never")
	})
	var auth *ErrAuth
	if _, err := c.Claim(context.Background(), Ref{}); !errors.As(err, &auth) || auth.Reason != "token revoked" {
		t.Fatalf("late auth_failed err = %v", err)
	}
}

func TestReadOneReportsAClosedConnection(t *testing.T) {
	// The relay hangs up before auth_challenge.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	c := &Client{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/x", RegistrationToken: "t", Timeout: 2 * time.Second}
	if _, err := c.Claim(context.Background(), Ref{}); err == nil || !strings.Contains(err.Error(), "waiting for auth_challenge") {
		t.Fatalf("closed before challenge err = %v", err)
	}
	// The relay hangs up after the task is accepted, before the pong.
	c = scripted(t, func(conn *websocket.Conn) {
		if _, ok := readType(conn, frameReady); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: frameTaskAssign, TaskID: "hl_1", TaskGen: 1, Repo: "tuna-os/school", Number: 1})
		readType(conn, framePing)
	})
	if _, err := c.Claim(context.Background(), Ref{}); err == nil || !strings.Contains(err.Error(), "waiting for pong") {
		t.Fatalf("closed before pong err = %v", err)
	}
}

func TestBarrierRecordsTokenAndAnswersPings(t *testing.T) {
	var gotPong atomic.Bool
	c := scripted(t, func(conn *websocket.Conn) {
		if _, ok := readType(conn, frameReady); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: frameTaskAssign, TaskID: "hl_1", TaskGen: 1, Repo: "tuna-os/school", Number: 1})
		if _, ok := readType(conn, framePing); !ok {
			return
		}
		_ = conn.WriteJSON(frame{Type: framePing})
		if _, ok := readType(conn, framePong); ok {
			gotPong.Store(true)
		}
		// An empty token is ignored; a token with an unparsable expiry is
		// kept with a zero expiry rather than dropped.
		_ = conn.WriteJSON(frame{Type: frameTokenRefresh, GitHubToken: ""})
		_ = conn.WriteJSON(frame{Type: frameTokenRefresh, GitHubToken: "ghs_a", TokenExpiresAt: "soon"})
		_ = conn.WriteJSON(frame{Type: frameTokenRefresh, GitHubToken: "ghs_b", TokenExpiresAt: now.Add(time.Hour).Format(time.RFC3339)})
		_ = conn.WriteJSON(frame{Type: framePong})
		readType(conn, "never")
	})
	// A caller deadline is honoured in place of Timeout.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(5*time.Second))
	defer cancel()
	lease, err := c.Claim(ctx, Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if !gotPong.Load() {
		t.Fatal("client did not answer the ping inside the barrier")
	}
	if lease.GitHubToken != "ghs_b" || !lease.TokenExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("lease token = %q expires %v", lease.GitHubToken, lease.TokenExpiresAt)
	}
}

func TestDefaultTimeoutAppliesWithoutOne(t *testing.T) {
	lite := newFakeLite(Ref{"tuna-os/school", 1})
	c := startFake(t, lite)
	c.Timeout = 0
	if _, err := c.Claim(context.Background(), Ref{}); err != nil {
		t.Fatal(err)
	}
}
