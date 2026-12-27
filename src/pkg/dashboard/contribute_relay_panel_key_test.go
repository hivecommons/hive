package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// One person can run many relays. Opening any of the four remembered panels on
// one of their cards must not open it on every other card of theirs at the next
// fleet poll.
func TestOpsPanelOpensOnOneRelayOnly(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := paneDOM + `
function ccPaneSelectionActive() { return false; }
function ccPaneScrollsRead() { return {}; }
function ccPaneScrollsRestore() {}
function ccConsoleLinks() { return 'console'; }
function ccOperatorMessageStatus() { return ''; }
function clankerActingAsControl() { return ''; }
function clankerAgentRoleGrantControl() { return ''; }
` + jsFunc(t, body, "esc") + "\n" +
		jsSnippet(t, body, "var ccOpenPanes={};", "\n") +
		jsFunc(t, body, "clankerFailureLine") + "\n" +
		jsFunc(t, body, "clankerPaneBlock") + "\n" +
		jsSnippet(t, body, "onEl('clanker-list','toggle',", "},true);") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "clankerBodySections") + "\n" +
		jsFunc(t, body, "clankerCardHTML") + "\n" +
		jsFunc(t, body, "renderClankers") + `
adminEnabled = true; // the menu and the console link in the relay details are admin-only
const relay = key => Object.assign(card(key)[0], {relay_key: key, contributor_id: 'c1', last_failure: {reason: 'no disk'}});
const two = () => [relay('k1'), relay('k2')];
const panels = cls => [...fleet.html.matchAll(/<details class="([^"]*)" data-pane="([^"]*)"( open)?>/g)]
  .filter(m => m[1].split(' ').includes(cls)).map(m => ({key: m[2], open: !!m[3]}));
for (const cls of ['clanker-pane', 'clanker-relay', 'clanker-fail', 'clanker-menu']) {
  ccOpenPanes = {};
  renderClankers(two());
  const first = panels(cls)[0];
  assert.ok(first, 'no ' + cls + ' rendered');
  handlers['clanker-list:toggle']({target: {open: true, getAttribute() { return first.key; },
    classList: {contains(c) { return c === cls; }}}});
  renderClankers(two());
  console.log(cls + ': ' + panels(cls).map(p => p.open ? 'open' : 'closed').join(','));
}
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("rendering two relays in node: %v\n%s", err, out)
	}
	want := "clanker-pane: open,closed\nclanker-relay: open,closed\nclanker-fail: open,closed\nclanker-menu: open,closed"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Each relay row carries its own key, and the key is not the connection ID.
func TestFleetRelayKeyIsPerConnection(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	fixConn(hub, "alice", nil, now)
	fixConn(hub, "alice", nil, now.Add(-time.Second))

	raw, err := json.Marshal(hub.FleetSnapshot())
	if err != nil {
		t.Fatalf("encoding the fleet: %v", err)
	}
	var snap struct {
		Clankers []map[string]any `json:"clankers"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("decoding the fleet: %v", err)
	}
	if len(snap.Clankers) != 2 {
		t.Fatalf("got %d relays, want 2", len(snap.Clankers))
	}
	a, _ := snap.Clankers[0]["relay_key"].(string)
	b, _ := snap.Clankers[1]["relay_key"].(string)
	if a == "" || b == "" || a == b {
		t.Fatalf("relay keys %q and %q, want two different non-empty keys", a, b)
	}
	if strings.Contains(string(raw), "conn-alice-") {
		t.Fatal("the fleet snapshot contains a raw connection ID")
	}
}
