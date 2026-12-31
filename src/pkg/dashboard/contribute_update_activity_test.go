package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
)

func TestUpdateActivityOnAuthenticatedSockets(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	h := s.contributeHub
	token, _ := registerWSUser(t, s, "relay-updates")
	join := func(reason, previous string) (*websocket.Conn, string) {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		readMsg(t, conn)
		if err := conn.WriteJSON(WSMessage{
			Type: "auth_response", RegistrationToken: token, CLIBackend: "copilot",
			ReconnectReason: reason, PreviousConnectionID: previous,
		}); err != nil {
			t.Fatal(err)
		}
		ok := readMsg(t, conn)
		if ok.Type != "auth_ok" || ok.ConnectionID == "" {
			t.Fatalf("authentication failed: %+v", ok)
		}
		return conn, ok.ConnectionID
	}
	waitFor := func(action, reason string) []ActivityEntry {
		t.Helper()
		testutil.Eventually(t, 5*time.Second, func() bool {
			rows := h.RecentActivity()
			return len(rows) > 0 && rows[len(rows)-1].Action == action && rows[len(rows)-1].Reason == reason
		}, "missing %s %s", action, reason)
		return h.RecentActivity()
	}
	leave := func(conn *websocket.Conn, text string) {
		t.Helper()
		if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, text)); err != nil {
			t.Fatal(err)
		}
	}

	conn, id := join("", "")
	waitFor("joined", "")
	leave(conn, "relay restarting for update")
	rows := waitFor("left", "relay_update")
	if len(rows) != 2 || rows[1].RelayKey != fleetRelayKey(id) {
		t.Fatalf("departure belongs to the wrong socket: %+v", rows)
	}
	conn, id = join("relay_update", id)
	rows = waitFor("joined", "relay_update")
	if len(rows) != 1 || rows[0].Replaces == "" || h.AbsorbedReconnects() != 1 {
		t.Fatalf("quick update should leave one arrival: %+v", rows)
	}
	leave(conn, "relay restarting for update")
	waitFor("left", "relay_update")
	// The updating relay never returns. Another socket on this account
	// must not conceal that departure or inherit its cause.
	other, otherID := join("unknown <script>", id)
	rows = waitFor("joined", "")
	if len(rows) != 3 || rows[1].Action != "left" || rows[1].Reason != "relay_update" {
		t.Fatalf("unrelated connection hid the departure: %+v", rows)
	}
	leave(other, "profile switch")
	waitFor("left", "")
	// A new hive can receive the upgrade receipt without having retained
	// the old process's activity ring.
	conn, _ = join("hive_upgrade", otherID)
	waitFor("joined", "hive_upgrade")
	if n := h.DrainForShutdown(); n != 1 {
		t.Fatalf("drained %d sockets, want one", n)
	}
	if got := awaitClose(conn, 5*time.Second); got.code != websocket.CloseServiceRestart || got.reason != wsDrainReason {
		t.Fatalf("wrong shutdown close: %+v", got)
	}
	waitFor("left", "hive_upgrade")
}

func TestUpdateActivityKeepsSlowDepartureAndBoundsRepeatedReturns(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	h, _ := covK2Hub(t)
	c := &ContributorConnection{profile: &ContributorProfile{GitHubUsername: "alice"}, connID: randomHex(8)}
	h.addPresence(c, "left", activityRelayUpdate, "")
	h.activityMu.Lock()
	h.activity[0].Timestamp = time.Now().Add(-2 * reconnectFlapWindow).UTC().Format(time.RFC3339)
	h.activityMu.Unlock()
	for i := 0; i < 20; i++ {
		if i > 0 {
			h.addPresence(c, "left", activityRelayUpdate, "")
		}
		previous := c.connID
		c.connID = randomHex(8)
		h.addPresence(c, "joined", activityRelayUpdate, previous)
	}
	rows := h.RecentActivity()
	if len(rows) != 2 || rows[0].Action != "left" || rows[1].Action != "joined" || rows[1].Reason != activityRelayUpdate {
		t.Fatalf("want the old departure and one current arrival, got %+v", rows)
	}
}

func TestUpdateActivityInterleavedHiveReconnects(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	h, _ := covK2Hub(t)
	h.addActivity("bob", "picked up", "contributor", "claude", "m", "", "", "org/repo#1")
	profile := &ContributorProfile{GitHubUsername: "alice"}
	var previous []string
	for i := 0; i < 10; i++ {
		id := randomHex(8)
		previous = append(previous, id)
		h.addPresence(&ContributorConnection{profile: profile, connID: id}, "left", activityHiveUpgrade, "")
	}
	for _, id := range previous {
		h.addPresence(&ContributorConnection{profile: profile, connID: randomHex(8)}, "joined", activityHiveUpgrade, id)
	}
	rows := h.RecentActivity()
	if len(rows) != 1+len(previous) || rows[0].Action != "picked up" {
		t.Fatalf("upgrade should leave one return per relay and retain work: %+v", rows)
	}
	for i, e := range rows[1:] {
		if e.Action != "joined" || e.Reason != activityHiveUpgrade || e.Replaces != fleetRelayKey(previous[i]) {
			t.Errorf("arrival %d: %+v", i, e)
		}
	}
}

func TestUpdateActivityWordingAndLiveReplacement(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	page := renderContributePage(t)
	for _, use := range []string{"feedPresence(e)||verbs[e.action]", "ccPresenceVerb(e)||verbs[e.action]", "body=who+' '+ccPresenceVerb(e)"} {
		if !strings.Contains(page, use) {
			t.Fatalf("missing presence wording in %q", use)
		}
	}
	script := "const assert=require('node:assert/strict'); var ccActivity=[],ccActivitySeen={},ccActivityCap=200;\n"
	for _, fn := range []string{"ccPresenceVerb", "ccActivityKey", "ccIngestActivity"} {
		script += jsFunc(t, page, fn) + "\n"
	}
	script += `
const left={username:'alice',action:'left',reason:'relay_update',relay_key:'a'};
const back={username:'alice',action:'joined',reason:'relay_update',relay_key:'b',replaces:'a'};
assert.equal(ccPresenceVerb(left),'left to update the relay');
assert.equal(ccPresenceVerb(back),'reconnected after a relay update');
assert.equal(ccPresenceVerb({action:'joined',reason:'hive_upgrade'}),'reconnected after the hive upgrade');
assert.equal(ccPresenceVerb({action:'left',reason:'<script>'}),'left the hive');
assert.equal(ccPresenceVerb({action:'joined'}),'entered the hive');
const other={...left,relay_key:'other'};
ccIngestActivity(left);
ccIngestActivity(other);
ccIngestActivity(back);
ccIngestActivity(back);
ccIngestActivity(left);
assert.deepEqual(ccActivity,[other,back]);
`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("presence rendering: %v\n%s", err, out)
	}
}
