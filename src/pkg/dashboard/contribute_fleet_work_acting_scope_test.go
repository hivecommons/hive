package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A contributor's Fleet work rows say which hive agent role its relay is
// acting as. A relay doing ordinary contributor work has no role.
func TestFleetWorkContributorRowsCarryRole(t *testing.T) {
	hub, srv, store := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	captureFixDispatch(hub)
	now := time.Now()
	c := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, now)

	store.Observe(stagelabels.Key("org/r", 100), stagelabels.Claimed, "")
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: "t-issue", Kind: "issue", Repo: "org/r", Number: 100, Title: "add thing"}
	c.taskAssignedAt = now.Add(-time.Minute)
	c.mu.Unlock()
	spawnFixFor(t, hub, store, "bob", 7)

	rowsFor := func(role string) (FleetWorkItem, FleetWorkItem) {
		t.Helper()
		c.mu.Lock()
		c.role = role
		c.mu.Unlock()
		snap := hub.FleetSnapshot()
		primary := fleetWorkRowsFor(snap, "org/r", 100)
		fix := fleetWorkRowsFor(snap, "org/r", 7)
		if len(primary) != 1 || len(fix) != 1 {
			t.Fatalf("want one primary and one repair row, got %+v", snap.Work)
		}
		return primary[0], fix[0]
	}

	primary, fix := rowsFor("scanner")
	if primary.Role != "scanner" {
		t.Fatalf("primary row role = %q, want %q", primary.Role, "scanner")
	}
	if fix.Role != "scanner" {
		t.Fatalf("repair row role = %q, want %q", fix.Role, "scanner")
	}
	if primary.Who != FleetWhoContributor || fix.Who != FleetWhoContributor {
		t.Fatalf("a contributor acting as a hive agent is still a contributor row: who = %q and %q", primary.Who, fix.Who)
	}

	primary, fix = rowsFor("")
	if primary.Role != "" || fix.Role != "" {
		t.Fatalf("ordinary contributor rows carry a role: %q and %q", primary.Role, fix.Role)
	}
}

// The Fleet work card splits contributor rows by that role: Acting as agent
// keeps the rows with a role, Contributor keeps the rows without one.
func TestFleetWorkActingScope(t *testing.T) {
	body := opsPageBody(t)
	if !strings.Contains(body, `class="ops-scope" data-scope="acting"`) || !strings.Contains(body, `>Acting as agent <span class="ops-chip-count"></span></button>`) {
		t.Fatalf("Fleet work has no Acting as agent scope chip")
	}
	for _, want := range []string{
		`class="ops-scope active" data-scope="all"`,
		`class="ops-scope" data-scope="hive"`,
		`class="ops-scope" data-scope="contributor"`,
		`class="ops-scope" data-scope="mine"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("operations page lost the scope chip %q", want)
		}
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	script := `
const assert = require('node:assert/strict');
var currentFilter = 'all', currentScope = 'all', ccMeUsername = 'alice', workSearch = '';
var lastWork = [], ccActivity = [], OPS_CACHE_WORK_KEY = 'work';
var els = {'work-count': {textContent: ''}, 'work-list': {innerHTML: '', querySelectorAll: function () { return []; }}};
var document = {getElementById: function (id) { return els[id]; }};
function ccOpsCacheWrite() {}
function esc(s) { return String(s == null ? '' : s); }
function rel() { return '5m ago'; }
function ccPersonName(u) { return u; }
function ccIssueLinkHTML(item, label) { return label; }
function ccSignInCTA() { return ''; }
function workRepairLabel() { return 'fixing PR'; }
function workHiveRowHTML(w) { return '<div class="work-item">hive ' + w.task_id + '</div>'; }
` + jsFunc(t, body, "workMatchesFilter") + "\n" +
		jsFunc(t, body, "workInFilter") + "\n" +
		jsFunc(t, body, "workIsRework") + "\n" +
		jsFunc(t, body, "workMatchesScope") + "\n" +
		jsFunc(t, body, "workInScope") + "\n" +
		jsFunc(t, body, "workMatchesSearch") + "\n" +
		jsFunc(t, body, "statusPill") + "\n" +
		jsFunc(t, body, "ccCompletedWorkItems") + "\n" +
		jsFunc(t, body, "renderWork") + `
const rows = [
  {task_id: 'c1', status: 'in-progress', who: 'contributor', github_username: 'alice', repo: 'o/r', number: 1, title: 'plain task'},
  {task_id: 'a1', status: 'in-progress', who: 'contributor', github_username: 'bob', role: 'scanner', repo: 'o/r', number: 2, title: 'role task'},
  {task_id: 'h1', status: 'in-progress', who: 'hive', agent_name: 'reviewer-1', agent_role: 'reviewer', activity: 'reviewing', repo: 'o/r', number: 3}
];
function ids() { return rows.filter(workMatchesFilter).filter(workMatchesScope).map(function (r) { return r.task_id; }).join(','); }
assert.equal(ids(), 'c1,a1,h1', 'Everyone shows every row');
currentScope = 'acting';
assert.equal(ids(), 'a1', 'Acting as agent shows only contributor rows that carry a role');
currentScope = 'contributor';
assert.equal(ids(), 'c1', 'Contributor hides a contributor acting as a hive agent');
assert.equal(workMatchesScope({task_id: 'old', status: 'in-progress'}), true, 'Contributor keeps a row from an older hub without who or role');
assert.equal(workMatchesScope({task_id: 'blank', who: 'contributor', role: '  '}), true, 'a blank role is ordinary contributor work');
currentScope = 'acting';
assert.equal(workMatchesScope({task_id: 'old', status: 'in-progress'}), false, 'Acting as agent drops a row without a role');
currentScope = 'hive';
assert.equal(ids(), 'h1', 'Hive is unchanged');
currentScope = 'mine';
ccMeUsername = 'bob';
assert.equal(ids(), 'a1', 'Mine matches my own row whatever its role');

currentScope = 'all';
renderWork(rows);
var html = els['work-list'].innerHTML;
assert.equal(html.split('class="work-item"').length - 1, 3, 'Everyone renders all three rows');
assert.match(html, />acting as scanner<\/span>/, 'the row of a contributor acting as a hive agent names the role');
assert.equal(html.split('>acting as ').length - 1, 1, 'only that row carries the label');
assert.match(html, />Contributor<\/span>/, 'it still says Contributor');

currentScope = 'acting';
renderWork(rows);
assert.equal(els['work-count'].textContent, '1 item', 'Acting as agent counts one row');
renderWork([rows[0], rows[2]]);
assert.match(els['work-list'].innerHTML, /No contributor acting as a hive agent has work in flight right now\./, 'empty Acting as agent explains itself');

ccActivity = [
  {action: 'completed', username: 'bob', role: 'scanner', task: 'o/r#2', timestamp: 't1'},
  {action: 'completed', username: 'alice', task: 'o/r#1', timestamp: 't2'}
];
function done() { return ccCompletedWorkItems(30).filter(workMatchesScope).map(function (r) { return r.github_username; }).join(','); }
currentScope = 'all';
assert.equal(done(), 'alice,bob', 'Done lists both completions');
currentScope = 'acting';
assert.equal(done(), 'bob', 'Done under Acting as agent keeps the completion that carries a role');
currentScope = 'contributor';
assert.equal(done(), 'alice', 'Done under Contributor keeps the completion without a role');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("fleet work acting scope: %v\n%s", err, out)
	}
}
