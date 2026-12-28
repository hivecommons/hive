package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestContributorCardMenuSurvivesFleetPoll runs the shipped page functions in
// node: a menu (Tier, Acting as, + grant) opened on a contributor card must not
// be removed by the 4-second fleet poll, and the cards must catch up afterwards.
func TestContributorCardMenuSurvivesFleetPoll(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	body := opsPageBody(t)
	for _, wire := range []string{
		"onEl('clanker-list','pointerdown',ccMenuTouch);",
		"onEl('clanker-list','keydown',ccMenuTouch);",
		"onEl('clanker-list','change',ccMenuDone);",
	} {
		if !strings.Contains(body, wire) {
			t.Errorf("the contribute page does not have %q", wire)
		}
	}
	// The shipped focusout listener, run below as the page wires it.
	focusout := ""
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "onEl('clanker-list','focusout',") {
			focusout += line + "\n"
		}
	}
	var menu strings.Builder
	for _, name := range []string{"ccMenuTouch", "ccMenuDone", "ccMenuActive"} {
		if strings.Contains(body, "function "+name+"(") {
			menu.WriteString(jsFunc(t, body, name) + "\n")
		}
	}
	script := `
let now = 1000000, draws = 0;
Date.now = () => now;
var ccDeferredClankers = null, ccMenuTouchedAt = 0;
const fleet = {querySelector() { return null; }, set innerHTML(v) { draws++; }};
const document = {getElementById(id) { return id === 'clanker-list' ? fleet : null; }};
function ccUpdateArmy() {}
function ccRenderInterestRoster() {}
function ccPaneSelectionActive() { return false; }
function ccPaneScrollsRead() { return {}; }
function ccPaneScrollsRestore() {}
const focusoutFns = [];
function onEl(id, ev, fn) { focusoutFns.push(fn); }
` + menu.String() + focusout + jsFunc(t, body, "renderClankers") + `
const leave = tag => focusoutFns.forEach(fn => fn({target: {tagName: tag}}));
const touch = tag => { if (typeof ccMenuTouch === 'function') ccMenuTouch({target: {tagName: tag}}); };
const done = () => { if (typeof ccMenuDone === 'function') ccMenuDone(); };
function check(ok, text) { if (!ok) { console.log(text); process.exitCode = 1; } }
renderClankers([]);
check(draws === 1, 'the cards are not drawn when no menu is open');
touch('BUTTON');
renderClankers([]);
check(draws === 2, 'a click that is not on a menu holds the cards back');
touch('SELECT');
draws = 0;
now += 4000; renderClankers([]);
now += 4000; renderClankers([]);
check(draws === 0, 'the fleet poll removed an open menu');
done(); renderClankers([]);
check(draws === 1, 'the cards are not drawn after a choice');
touch('SELECT');
draws = 0;
now += 31000; renderClankers([]);
check(draws === 1, 'a menu left alone holds the cards back for more than 30 seconds');
touch('SELECT');
draws = 0;
leave('BUTTON'); renderClankers([]);
check(draws === 0, 'focus leaving another control on the card ends the wait for an open menu');
// A filter, search or sort click moves focus off the menu, then redraws the cards.
// Tab does the same: its keydown restarts the wait before the focus moves.
leave('SELECT'); renderClankers([]);
check(draws === 1, 'the cards ignore a filter after the viewer left a menu without choosing');
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Errorf("contributor card menu: %v\n%s", err, out)
	}
}

// TestOperationsPollKeepsOneTimer runs the shipped opsPoll in node: every admin
// action calls it once more, and that must not leave a second refresh loop.
func TestOperationsPollKeepsOneTimer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `
const timers = new Set();
let nextID = 0;
function setTimeout() { timers.add(++nextID); return nextID; }
function clearTimeout(id) { timers.delete(id); }
var opsPollTimer, adminEnabled = false, clankerLastList;
var ccCooldownCount, ccInFlightCount, ccHeldCount, ccUmbrellaCount, ccHumanOnlyCount;
const document = {getElementById() { return {classList: {contains() { return true; }}}; }};
function fetch() { return Promise.resolve({json: () => Promise.resolve({})}); }
function syncGrantableAgentRoles() {}
function syncAssignableAgentRoles() {}
function safeRender() {}
function ccMetricsPoll() {}
function ccLoadMine() {}
function ccLoadAssignments() {}
` + jsFunc(t, opsPageBody(t), "opsPoll") + `
(async () => {
  await opsPoll();
  await opsPoll();
  await opsPoll();
  if (timers.size !== 1) { console.log('refresh loops after 2 extra calls: ' + timers.size + ', want 1'); process.exitCode = 1; }
})();
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Errorf("operations poll: %v\n%s", err, out)
	}
}
