package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// inboxTestWait bounds every wait in these tests. It is far below the
// production heartbeat timeout, so "answered within inboxTestWait" also means
// "answered long before the heartbeat loop would have closed the socket".
const inboxTestWait = 10 * time.Second

// inboxRelay registers user and returns an authenticated relay socket.
func inboxRelay(t *testing.T, s *Server, ts *httptest.Server, user string) *websocket.Conn {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"`+user+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil || reg["registration_token"] == "" {
		t.Fatalf("register %s: %v %s", user, err, w.Body.String())
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial %s: %v", user, err)
	}
	t.Cleanup(func() { conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude"}); err != nil {
		t.Fatalf("auth %s: %v", user, err)
	}
	if got := readMsg(t, conn); got.Type != "auth_ok" {
		t.Fatalf("auth %s: got %s (%s), want auth_ok", user, got.Type, got.Reason)
	}
	return conn
}

// inboxReadUntil reads frames until one of type want arrives, failing after
// inboxTestWait. Frames of other types (pings, notices) are skipped.
func inboxReadUntil(t *testing.T, conn *websocket.Conn, want string) WSMessage {
	t.Helper()
	deadline := time.Now().Add(inboxTestWait)
	for {
		conn.SetReadDeadline(deadline)
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
		var msg WSMessage
		if json.Unmarshal(raw, &msg) == nil && msg.Type == want {
			return msg
		}
	}
}

func inboxOnlyConnection(t *testing.T, hub *ContributeWSHub) *ContributorConnection {
	t.Helper()
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	if len(hub.connections) != 1 {
		t.Fatalf("connections = %d, want 1", len(hub.connections))
	}
	for _, c := range hub.connections {
		return c
	}
	return nil
}

// A selection that takes as long as it likes must not delay liveness: while
// the relay's ready is still being selected, its ping is answered and its
// pong is recorded. Before the fix both waited for selection to return, and
// the heartbeat loop closed the connection for a missed pong.
func TestWSSlowSelectionDoesNotDelayPong(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	entered := make(chan struct{})
	release := make(chan struct{})
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		close(entered)
		<-release
		return hub.taskUnavailable(taskUnavailableQueueEmpty)
	}
	conn := inboxRelay(t, s, ts, "slow-select")
	c := inboxOnlyConnection(t, hub)

	if err := conn.WriteJSON(WSMessage{Type: "ready"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(inboxTestWait):
		t.Fatal("selection never started")
	}

	// Selection is now blocked. The ping must still be answered...
	const pingSeq = 4242
	if err := conn.WriteJSON(WSMessage{Type: "ping", Seq: pingSeq}); err != nil {
		t.Fatal(err)
	}
	if pong := inboxReadUntil(t, conn, "pong"); pong.Seq != pingSeq {
		t.Fatalf("pong seq = %d, want %d", pong.Seq, pingSeq)
	}
	// ...and the relay's own pong must be recorded.
	stale := time.Now().Add(-time.Hour)
	c.mu.Lock()
	c.lastPong = stale
	c.mu.Unlock()
	if err := conn.WriteJSON(WSMessage{Type: "pong"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.lastPong.After(stale)
	}, "the pong sent during a slow selection to be recorded")

	close(release)
	if got := inboxReadUntil(t, conn, "task_unavailable"); got.Reason != taskUnavailableQueueEmpty {
		t.Fatalf("answer = %+v, want queue_empty", got)
	}
}

// A fleet asking at once: selection is serialised and slow, yet every relay's
// ping is answered while it waits and every relay gets its answer. The fleet
// is sized just under the hub's connection cap.
func TestWSFleetAskingAtOnceStaysLiveAndIsAnswered(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	const fleetHeadroom = 10
	fleet := int(hub.maxWSConnections()) - fleetHeadroom
	var selecting sync.Mutex
	var selections atomic.Int64
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		selecting.Lock()
		defer selecting.Unlock()
		selections.Add(1)
		return hub.taskUnavailable(taskUnavailableQueueEmpty)
	}
	conns := make([]*websocket.Conn, fleet)
	for i := range conns {
		conns[i] = inboxRelay(t, s, ts, fmt.Sprintf("fleet-%d", i))
	}
	// Hold selection so the whole fleet is queued behind it when it pings.
	selecting.Lock()
	for _, conn := range conns {
		if err := conn.WriteJSON(WSMessage{Type: "ready"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, conn := range conns {
		if err := conn.WriteJSON(WSMessage{Type: "ping", Seq: i + 1}); err != nil {
			t.Fatal(err)
		}
		if pong := inboxReadUntil(t, conn, "pong"); pong.Seq != i+1 {
			t.Fatalf("relay %d: pong seq = %d while queued for selection", i, pong.Seq)
		}
	}
	if n := selections.Load(); n != 0 {
		t.Fatalf("%d selections ran while selection was held; the pongs above prove nothing", n)
	}
	selecting.Unlock()
	for i, conn := range conns {
		if got := inboxReadUntil(t, conn, "task_unavailable"); got.Reason != taskUnavailableQueueEmpty {
			t.Fatalf("relay %d: answer = %+v, want queue_empty", i, got)
		}
	}
	if n := selections.Load(); n != int64(fleet) {
		t.Fatalf("selections = %d, want one per relay (%d)", n, fleet)
	}
	hub.mu.RLock()
	live := len(hub.connections)
	hub.mu.RUnlock()
	if live != fleet {
		t.Fatalf("live connections = %d, want all %d still connected", live, fleet)
	}
}

// A relay that re-asks while its first request is still being selected has
// at most one request waiting: the repeats collapse into one, so three extra
// readies cost one extra selection, not three.
func TestWSPendingReadyIsCoalesced(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var selections atomic.Int64
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		if selections.Add(1) == 1 {
			entered <- struct{}{}
			<-release
		}
		return hub.taskUnavailable(taskUnavailableQueueEmpty)
	}
	conn := inboxRelay(t, s, ts, "coalesce")
	conn.WriteJSON(WSMessage{Type: "ready"})
	select {
	case <-entered:
	case <-time.After(inboxTestWait):
		t.Fatal("selection never started")
	}
	const repeats = 3
	for i := 0; i < repeats; i++ {
		conn.WriteJSON(WSMessage{Type: "ready"})
	}
	// A ping answered after the repeats proves the read loop has read them.
	conn.WriteJSON(WSMessage{Type: "ping", Seq: 1})
	inboxReadUntil(t, conn, "pong")
	close(release)
	inboxReadUntil(t, conn, "task_unavailable")
	inboxReadUntil(t, conn, "task_unavailable")
	// One more round trip: every queued frame has been handled by now.
	conn.WriteJSON(WSMessage{Type: "ping", Seq: 2})
	inboxReadUntil(t, conn, "pong")
	if n := selections.Load(); n != 2 {
		t.Fatalf("selections = %d, want 2 (the one in flight and one for all %d repeats)", n, repeats)
	}
}

// When the socket closes, a ready that has not started is dropped, the
// connection is marked so a waiting selection gives up, and teardown waits
// for the handler already running.
func TestWSClosedConnectionCancelsPendingSelection(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var selections atomic.Int64
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		selections.Add(1)
		entered <- struct{}{}
		<-release
		return hub.taskUnavailable(taskUnavailableQueueEmpty)
	}
	conn := inboxRelay(t, s, ts, "closer")
	c := inboxOnlyConnection(t, hub)
	conn.WriteJSON(WSMessage{Type: "ready"})
	select {
	case <-entered:
	case <-time.After(inboxTestWait):
		t.Fatal("selection never started")
	}
	conn.WriteJSON(WSMessage{Type: "ready"}) // waits behind the first
	conn.WriteJSON(WSMessage{Type: "ping", Seq: 1})
	inboxReadUntil(t, conn, "pong")
	conn.Close()

	waitFor(t, c.selectionCancelled.Load, "closing the socket to cancel the connection's selection")
	// The connection stays registered until the running handler returns:
	// teardown must not run under a handler.
	if !hub.connectionRegistered(c) {
		t.Fatal("connection was torn down while its handler was still running")
	}
	close(release)
	hub.handlers.Wait()
	if n := selections.Load(); n != 1 {
		t.Fatalf("selections = %d, want 1: the pending ready of a closed connection must be dropped", n)
	}
	if hub.connectionRegistered(c) {
		t.Fatal("connection still registered after teardown")
	}
	// A cancelled connection is never selected for: neither queue is read.
	if msg := hub.selectTask(c); msg != nil {
		t.Fatalf("selectTask on a cancelled connection = %+v, want nil", msg)
	}
	c.capabilities = fixCaps(capFixPRInterrupt)
	if msg := hub.selectFixTask(c); msg != nil {
		t.Fatalf("selectFixTask on a cancelled connection = %+v, want nil", msg)
	}
}

// A pushed fix (a nudge, a completion refill) is not booked to a connection
// whose read loop has exited either: the push target loop skips a cancelled
// connection just as the pull paths give up on one, so the fix stays queued
// for a relay that still reads its socket instead of waiting out a lease TTL.
func TestPushedFixSkipsCancelledConnection(t *testing.T) {
	hub, _ := covK2Hub(t)
	var offered []*ContributorConnection
	hub.fixDispatched = func(c *ContributorConnection, _ WSMessage) { offered = append(offered, c) }
	now := time.Now()
	// The cancelled relay is the freshest: without the skip it wins the
	// target choice on lastPong.
	dead := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	dead.selectionCancelled.Store(true)
	live := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now.Add(-time.Second))
	enqueueFixSlotTestItem(hub, 1)

	if msg := hub.dispatchFixes([]*ContributorConnection{dead}, false); msg != nil {
		t.Fatalf("pushed fix booked to a cancelled connection: %+v", msg)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 {
		t.Fatalf("queued = %d items, want the fix still queued for a live relay", len(queued))
	}
	if msg := hub.dispatchFixes([]*ContributorConnection{dead, live}, false); msg == nil {
		t.Fatal("the live relay was not offered the fix")
	}
	if len(offered) != 1 || offered[0] != live {
		t.Fatalf("fix offered to %+v, want the live relay only", offered)
	}
}

// A handler that panics off the read goroutine closes its own connection and
// leaves the hive, and every other connection, running.
func TestWSHandlerPanicClosesOnlyThatConnection(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	var calls atomic.Int64
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return hub.taskUnavailable(taskUnavailableQueueEmpty)
	}
	bad := inboxRelay(t, s, ts, "panics")
	bad.WriteJSON(WSMessage{Type: "ready"})
	bad.SetReadDeadline(time.Now().Add(inboxTestWait))
	for {
		if _, _, err := bad.ReadMessage(); err != nil {
			break
		}
	}
	good := inboxRelay(t, s, ts, "survives")
	good.WriteJSON(WSMessage{Type: "ready"})
	if got := inboxReadUntil(t, good, "task_unavailable"); got.Reason != taskUnavailableQueueEmpty {
		t.Fatalf("answer after another connection's panic = %+v", got)
	}
}

// producerHub is a hub whose config has a producer role with no work lane
// (redteam), permitted and granted to alice, and a fix waiting in the queue.
func producerHub(t *testing.T, redteam config.AgentConfig) (*ContributeWSHub, *ContributorConnection) {
	t.Helper()
	hub, s := covK2Hub(t)
	if s.deps.Config == nil {
		s.deps.Config = &config.Config{}
	}
	if s.deps.Config.Agents == nil {
		s.deps.Config.Agents = map[string]config.AgentConfig{}
	}
	s.deps.Config.Agents["redteam"] = redteam
	s.deps.Config.Hub.ClankerAgentRoles = []string{"redteam"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "redteam"}}
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)})
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.profile.TrustTier = "trusted"
	c.role = "redteam"
	c.clankerAgent = true
	return hub, c
}

// A relay holding a producer role with no work lane is told at once that
// nothing is due, without waiting for the selection lock, and is not handed
// the fix at the head of the queue by any route.
func TestProducerRoleWithoutLaneIsAnsweredAtOnceAndGetsNoFix(t *testing.T) {
	hub, c := producerHub(t, config.AgentConfig{Enabled: true})

	// Selection is "busy": the answer must not need the lock.
	hub.selectMu.Lock()
	answered := make(chan *WSMessage, 1)
	go func() { answered <- hub.selectTask(c) }()
	var msg *WSMessage
	select {
	case msg = <-answered:
	case <-time.After(inboxTestWait):
		hub.selectMu.Unlock()
		t.Fatal("a producer role with no lane waited for the selection lock")
	}
	hub.selectMu.Unlock()
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableRoleNoLane || !strings.Contains(msg.Message, "nothing due") {
		t.Fatalf("selectTask = %+v, want task_unavailable %s saying nothing is due", msg, taskUnavailableRoleNoLane)
	}
	if got := hub.selectFixOnlyTask(c); got == nil || got.Reason != taskUnavailableRoleNoLane {
		t.Fatalf("fix-only ready = %+v, want %s", got, taskUnavailableRoleNoLane)
	}
	if got := hub.selectFixTask(c); got != nil {
		t.Fatalf("selectFixTask handed a producer the fix: %+v", got)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 5 {
		t.Fatalf("queued = %+v, want the fix still queued for a consumer", queued)
	}
	// The same fix goes to a relay with no producer role.
	consumer := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	if got := hub.selectFixTask(consumer); got == nil || got.Kind != taskKindFixPR || len(got.FixPRs) != 1 || got.FixPRs[0].Number != 5 {
		t.Fatalf("consumer relay = %+v, want the fix", got)
	}
}

// The class is the operator's to set: the same role classed `resolves` is no
// longer a producer, so it keeps taking fix work.
func TestRoleExplicitlyClassedResolvesStillTakesFixWork(t *testing.T) {
	hub, c := producerHub(t, config.AgentConfig{Enabled: true, QueueEffect: config.QueueEffectResolves})
	if hub.producerWithoutLane(c) {
		t.Fatal("a role classed resolves must not be treated as a producer")
	}
	if hub.producerNothingDueGate(c) != nil {
		t.Fatal("a role classed resolves must not be answered nothing-due")
	}
	got := hub.selectFixOnlyTask(c)
	if got == nil || got.Kind != taskKindFixPR || len(got.FixPRs) != 1 || got.FixPRs[0].Number != 5 {
		t.Fatalf("fix-only ready = %+v, want the fix", got)
	}
}

// The rule applies only where it says: a relay with no role, a producer role
// that has a lane, an unconfigured role and a hub without config all take the
// ordinary path, and a refused role claim keeps its own refusal.
func TestProducerWithoutLaneRuleBoundaries(t *testing.T) {
	hub, c := producerHub(t, config.AgentConfig{Enabled: true})
	cfg := hub.server.deps.Config
	cfg.Agents["guide"] = config.AgentConfig{Enabled: true} // produces, issue lane
	cases := []struct {
		name string
		role string
		want bool
	}{
		{"producer without lane", "redteam", true},
		{"no role", "", false},
		{"producer with an issue lane", "guide", false},
		{"unconfigured role", "nobody", false},
	}
	for _, tc := range cases {
		c.role = tc.role
		if got := hub.producerWithoutLane(c); got != tc.want {
			t.Fatalf("%s: producerWithoutLane = %v, want %v", tc.name, got, tc.want)
		}
	}
	c.role = "redteam"
	if (&ContributeWSHub{}).producerWithoutLane(c) {
		t.Fatal("a hub with no config must not apply the rule")
	}
	var none *ContributeWSHub
	if none.producerWithoutLane(c) || hub.producerWithoutLane(nil) {
		t.Fatal("nil hub or connection must not apply the rule")
	}
	// Grant removed: the gate steps aside so selection reports the refusal.
	cfg.Hub.ClankerAgentGrants = nil
	if msg := hub.producerNothingDueGate(c); msg != nil {
		t.Fatalf("a refused role claim was answered nothing-due: %+v", msg)
	}
	if msg := hub.selectTask(c); msg == nil || msg.Reason != taskUnavailableRoleNotPermitted {
		t.Fatalf("selectTask for a refused role claim = %+v, want %s", msg, taskUnavailableRoleNotPermitted)
	}
}

// The disproof read is made once for every relay that scans the same
// candidate, not once per relay, and is made again after the memo expires.
func TestVerdictDisproofReadIsSharedAcrossSelections(t *testing.T) {
	hub, _ := covK2Hub(t)
	var reads atomic.Int64
	answer := true
	hub.verdictDisproofRead = func(string, int, ghpkg.IssueClaim) bool {
		reads.Add(1)
		return answer
	}
	claim := ghpkg.IssueClaim{PRRepo: "org/r", PRNumber: 9}
	const relays = 40
	for i := 0; i < relays; i++ {
		if !hub.recordedVerdictDisproved("Org/R", 7, claim) {
			t.Fatal("memo changed the answer")
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("forge reads = %d for %d selections, want 1", n, relays)
	}
	// Another claim on the same issue, and another issue, are read separately.
	answer = false
	if hub.recordedVerdictDisproved("org/r", 7, ghpkg.IssueClaim{PRRepo: "org/r", PRNumber: 10}) {
		t.Fatal("a different claim reused the first claim's answer")
	}
	if hub.recordedVerdictDisproved("org/r", 8, claim) {
		t.Fatal("a different issue reused the first issue's answer")
	}
	if n := reads.Load(); n != 3 {
		t.Fatalf("forge reads = %d, want 3", n)
	}
	// The same pull request with a different first observation is another
	// claim, not the one already answered.
	later := claim
	later.FirstObservedAt = time.Now()
	if hub.recordedVerdictDisproved("org/r", 7, later) {
		t.Fatal("a claim observed anew reused the earlier claim's answer")
	}
	reads.Add(-1)
	// Expiry: an entry older than the TTL is read again, and the new answer wins.
	key := verdictDisproofKey("org/r", 7, claim)
	hub.verdictDisproofs.put(key, true, time.Now().Add(-verdictDisproofMemoTTL))
	if hub.recordedVerdictDisproved("org/r", 7, claim) {
		t.Fatal("an expired answer was reused")
	}
	if n := reads.Load(); n != 4 {
		t.Fatalf("forge reads after expiry = %d, want 4", n)
	}
	// Bound: the memo is emptied rather than grown past its limit.
	for i := 0; i < verdictDisproofMemoMax+1; i++ {
		hub.verdictDisproofs.put(fmt.Sprintf("k%d", i), false, time.Now())
	}
	if n := len(hub.verdictDisproofs.entries); n > verdictDisproofMemoMax {
		t.Fatalf("memo holds %d entries, want at most %d", n, verdictDisproofMemoMax)
	}
	// No reader and no client: the recorded claim stands.
	if (&ContributeWSHub{}).recordedVerdictDisproved("org/r", 7, claim) {
		t.Fatal("a hub with no forge client disproved a claim")
	}
}
