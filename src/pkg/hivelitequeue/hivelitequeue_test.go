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
	}, now)

	var got []int
	for _, task := range q.Tasks {
		got = append(got, task.Number)
	}
	if want := []int{1, 11, 13, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %v, want %v", got, want)
	}

	reasons := map[int]Exclusion{}
	for _, e := range q.Exclusions {
		reasons[e.Number] = e
	}
	wantReason := map[int]string{
		2: ExcludeHold, 3: ExcludeHold, 16: ExcludeHold,
		4: ExcludeNeedsHuman, 5: ExcludeNeedsHuman,
		6: ExcludeClaimedLabel, 7: ExcludeClaimedLabel,
		8: ExcludeStage, 9: ExcludeClaimed, 10: ExcludeClaimed, 12: ExcludeClaimed,
		14: ExcludeNotPooled,
	}
	for n, r := range wantReason {
		if reasons[n].Reason != r {
			t.Errorf("#%d excluded as %q (%q), want %q", n, reasons[n].Reason, reasons[n].Detail, r)
		}
	}
	if reasons[10].Detail != "hanthor" || reasons[12].Detail != "hanthor/muse" || reasons[9].Detail != "kellyaa" {
		t.Errorf("claim holders: #9=%q #10=%q #12=%q", reasons[9].Detail, reasons[10].Detail, reasons[12].Detail)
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
	} {
		if _, _, ok := ParseContributorClaim(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// fakeLite is hive-lite's relay handler reduced to what the client drives:
// one contributor, one pool, leases in a map. It mirrors lite/contribute_ws.go
// frame for frame: ready leases the first unleased item, task_accepted resumes
// a lease or revokes an unknown one, and every end frame frees the item.
type fakeLite struct {
	token string
	pool  []Ref

	mu       sync.Mutex
	leases   map[string]Ref // task id -> item
	ended    map[string]string
	frames   []frame
	noToken  bool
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
			// progress_at = now; nothing to send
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
	if err := c.Heartbeat(ctx, lease, "still on it"); err != nil {
		t.Fatal(err)
	}
	if p := lite.sent(frameTaskProgress); len(p) != 1 || p[0].TaskID != lease.TaskID {
		t.Fatalf("task_progress = %+v", p)
	}
	if !lite.leased(a) {
		t.Fatal("heartbeat lost the lease")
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
	// Every resume re-authenticated and re-accepted before its frame.
	if acc := lite.sent(frameTaskAccepted); len(acc) != 3 {
		t.Fatalf("task_accepted sent %d times, want 3 (claim, heartbeat, submit)", len(acc))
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

func TestSubmitRejectsNonHTTPSURL(t *testing.T) {
	c := &Client{URL: "ws://127.0.0.1:1/x", RegistrationToken: "t"}
	if err := c.Submit(context.Background(), &Lease{TaskID: "hl_1"}, "git@github.com:o/r.git", ""); err == nil {
		t.Fatal("accepted a non-https pr_url")
	}
	if err := c.Heartbeat(context.Background(), nil, ""); err == nil {
		t.Fatal("heartbeat without a lease succeeded")
	}
}
