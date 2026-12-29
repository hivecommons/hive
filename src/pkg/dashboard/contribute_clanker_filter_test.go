package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The contributor card on Operations can be filtered by person, status and
// text, and sorted. On a hive where one person runs dozens of relays, everyone
// else's cards were lost between them.
func TestClankerCardFilterAndSort(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := `
var clankerFilter = {q: '', who: '', status: '', sort: 'oldest', allWho: false};
var clankerLastList = [], CLANKER_WHO_MAX = 8;
function renderClankers() {}
` + jsFunc(t, body, "esc") + "\n" +
		clankerFilterJS(t, body) + `
const fleet = [
  {id: 'a1', github_username: 'Alice', role: 'scanner', model: 'glm-5-3', connected_at: '2026-12-26T10:00:00Z'},
  {id: 'b1', github_username: 'bob', model: 'claude-opus-5-5', connected_at: '2026-12-26T11:00:00Z', current_task: {repo: 'org/hive', number: 42, title: 'Fix the login page'}},
  {id: 'a2', github_username: 'Alice', role: 'architect', model: 'glm-5-3', connected_at: '2026-12-26T12:00:00Z', in_flight: [{repo: 'org/forager', number: 7, title: 'Repair CI'}]},
  {id: 'c1', contributor_id: 'c-9', connected_at: '2026-12-26T13:00:00Z', current_task: {repo: 'org/hive', number: 8, kind: 'review', title: 'x'}}
];
function show(name, patch) {
  clankerFilter = Object.assign({q: '', who: '', status: '', sort: 'oldest', allWho: false}, patch);
  console.log(name + ': ' + clankerView(fleet).map(c => c.id).join(','));
}
show('no filter', {});
show('person', {who: 'alice'});
show('working', {status: 'working'});
show('reviewing', {status: 'reviewing'});
show('idle', {status: 'idle'});
show('two words', {q: ' ALICE  architect '});
show('repo and number', {q: 'org/hive#42'});
show('title', {q: 'login'});
show('person and status', {who: 'alice', status: 'working'});
show('no match', {q: 'nobody'});
show('newest', {sort: 'newest'});
show('working first', {sort: 'status'});
show('name', {sort: 'name'});
clankerFilterToggle('status', 'idle');
console.log('toggle on: ' + clankerFilter.status);
clankerFilterToggle('status', 'idle');
console.log('toggle off: ' + clankerFilter.status);
console.log('fleet order kept: ' + fleet.map(c => c.id).join(','));
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card filter in node: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	want := []string{
		"no filter: a1,b1,a2,c1",
		"person: a1,a2",
		"working: b1,a2",
		"reviewing: c1",
		"idle: a1",
		"two words: a2",
		"repo and number: b1",
		"title: b1",
		"person and status: a2",
		"no match: ",
		"newest: c1,a2,b1,a1",
		"working first: b1,a2,c1,a1",
		"name: a1,a2,b1,c1",
		"toggle on: idle",
		"toggle off: ",
		"fleet order kept: a1,b1,a2,c1",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(got), len(want), out)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("card filter: got %q, want %q", got[i], want[i])
		}
	}
}

// The summary at the top of the card counts people, relays and busy relays, and
// lists each person as busy/open relays, most open relays first.
func TestClankerCardPeopleSummary(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := `
var clankerFilter = {q: '', who: '', status: '', sort: 'oldest', allWho: false}, CLANKER_WHO_MAX = 8;
` + jsFunc(t, body, "esc") + "\n" +
		clankerFilterJS(t, body) + `
function text(list) { return clankerWhoHTML(list).replace(/<\/(div|button)>/g, '|').replace(/<[^>]*>/g, '').replace(/\|+/g, '|'); }
const relay = (u, extra) => Object.assign({github_username: u}, extra);
console.log(text([relay('bob'), relay('Alice'), relay('Alice', {current_task: {repo: 'o/r', number: 1}})]));
console.log(text([relay('bob')]));
console.log(text([]));
const many = 'abcdefghij'.split('').map(u => relay(u));
console.log(text(many));
clankerFilter.who = 'j';
console.log(text(many));
clankerFilter.allWho = true;
console.log(text(many));
clankerFilter = {q: '', who: '', status: '', sort: 'oldest', allWho: false};
const mixed = [
  relay('Carol', {in_flight: [{}, {}]}),
  relay('bob', {current_task: {repo: 'o/r', number: 2, kind: 'review'}}),
  relay('Alice'),
  relay('Alice')
];
console.log(text(mixed));
console.log((clankerWhoHTML(mixed).match(/<b class="cc-who-zero">\d+<\/b>/g) || []).join(','));
const pair = clankerWhoHTML([relay('Alice'), relay('Alice', {in_flight: [{}]})]);
console.log((pair.match(/title="[^"]*"/) || [''])[0]);
console.log((pair.match(/aria-label="Alice[^"]*"/) || [''])[0]);
console.log(clankerWhoHTML([{contributor_id: '"><img src=x onerror=1>'}]).includes('<img src=x'));
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the people summary in node: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	want := []string{
		"2 people, 3 relays, 1 busy|Alice 1/2|bob 0/1|",
		"1 person, 1 relay, 0 busy|bob 0/1|",
		"",
		"10 people, 10 relays, 0 busy|a 0/1|b 0/1|c 0/1|d 0/1|e 0/1|f 0/1|g 0/1|h 0/1|+2 more|",
		"10 people, 10 relays, 0 busy|a 0/1|b 0/1|c 0/1|d 0/1|e 0/1|f 0/1|g 0/1|h 0/1|j 0/1|+1 more|",
		"10 people, 10 relays, 0 busy|a 0/1|b 0/1|c 0/1|d 0/1|e 0/1|f 0/1|g 0/1|h 0/1|i 0/1|j 0/1|Show fewer|",
		"3 people, 4 relays, 2 busy|Alice 0/2|bob 1/1|Carol 1/1|",
		`<b class="cc-who-zero">0</b>`,
		`title="Alice: 2 relays open, 1 busy"`,
		`aria-label="Alice: 2 relays open, 1 busy"`,
		"false",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(got), len(want), out)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("people summary: got %q, want %q", got[i], want[i])
		}
	}
}

// Busy counts change on the 4-second poll, so the buttons are rewritten under a
// keyboard user. The focused one keeps its focus.
func TestClankerCardRewriteKeepsFocus(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := `
var clankerFilter = {q: '', who: '', status: '', sort: 'oldest', allWho: false}, CLANKER_WHO_MAX = 1;
var clankerWhoLast = '', buttons = [];
var document = {activeElement: null};
function button(name, value) {
  return {name: name, value: value,
    hasAttribute: n => n === name, getAttribute: n => n === name ? value : null,
    setAttribute() {}, focus() { document.activeElement = this; }};
}
const who = {
  set innerHTML(h) {
    buttons = [...h.matchAll(/<button type="button" (data-who(?:-more)?)="([^"]*)"/g)].map(m => button(m[1], m[2]));
    document.activeElement = null;
  },
  contains: el => buttons.includes(el),
  querySelector: () => buttons.find(b => b.name === 'data-who-more'),
  querySelectorAll: () => buttons.filter(b => b.name === 'data-who')
};
document.getElementById = id => id === 'cc-who' ? who : null;
document.querySelectorAll = s => s === '#cc-who [data-who]' ? who.querySelectorAll() : [];
` + jsFunc(t, body, "esc") + "\n" +
		clankerFilterJS(t, body) + jsFunc(t, body, "clankerToolsSync") + `
const fleet = busy => [{github_username: 'Alice', in_flight: busy ? [{}] : []}, {github_username: 'Alice'}, {github_username: 'bob'}];
const focused = () => document.activeElement ? document.activeElement.name + '=' + document.activeElement.value : 'none';
clankerToolsSync(fleet(false));
for (const [i, b] of [0, 1].entries()) {
  buttons[b].focus();
  clankerToolsSync(fleet(i === 0));
  console.log(focused());
}
document.activeElement = null;
clankerToolsSync(fleet(true));
console.log(focused());
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card rewrite in node: %v\n%s", err, out)
	}
	want := "data-who=alice\ndata-who-more=1\nnone\n"
	if string(out) != want {
		t.Errorf("focus after a rewrite: got %q, want %q", out, want)
	}
}

// The controls are on the page, above the list, and wired to the filter.
func TestClankerCardFilterMarkup(t *testing.T) {
	body := opsPageBody(t)
	last := -1
	for _, want := range []string{
		`id="cc-who"`,
		`data-status="working" aria-pressed="false"`,
		`data-status="reviewing" aria-pressed="false"`,
		`data-status="idle" aria-pressed="false"`,
		`id="clanker-search"`,
		`id="clanker-sort"`,
		`id="clanker-shown"`,
		`id="clanker-list"`,
	} {
		at := strings.Index(body, want)
		if at < 0 {
			t.Errorf("contributor card is missing %s", want)
			continue
		}
		if at < last {
			t.Errorf("%s is out of order on the contributor card", want)
		}
		last = at
	}
	for _, want := range []string{
		"list=clankerView(list);",
		"clankerToolsSync(list);",
		"clankerLastList=(data&&data.clankers)||[];",
		"onEl('cc-who','click',",
		"onEl('cc-army','click',",
		"onEl('clanker-search','input',",
		"onEl('clanker-search-clear','click',",
		"onEl('clanker-sort','change',",
		"onEl('clanker-show-all','click',",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("contributor card filter is not wired: missing %s", want)
		}
	}
}

// clankerFilterJS returns the page's filter functions. The helper functions
// are optional so the stub, which has none of them, still runs.
func clankerFilterJS(t *testing.T, body string) string {
	t.Helper()
	var b strings.Builder
	for _, name := range []string{"clankerOwnerKey", "clankerStatus", "clankerHaystack"} {
		if src, ok := jsFuncOptional(body, name); ok {
			b.WriteString(src + "\n")
		}
	}
	for _, name := range []string{"clankerView", "clankerWhoHTML", "clankerFilterToggle"} {
		b.WriteString(jsFunc(t, body, name) + "\n")
	}
	return b.String()
}
