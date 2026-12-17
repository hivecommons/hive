package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The left menu's hive agents section must show BOTH kinds of agent and mark
// only the Clanker-run ones, with an accessible name rather than colour
// alone. An unmarked row means the agent runs in the hive, which is the
// default the server reports (FrontendAgent.Runner is empty there).
func TestSidebarMarksClankerRunAgents(t *testing.T) {
	html := indexHTML(t)
	script := `
const window = { _lastAgents: [], _configuredAgents: [], _hiveRole: 'owner', _drainState: { engaged: false } };
global.window = window;
var _ocSelectedAgent = null;
var AGENT_DESCRIPTIONS = {};
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
function modeEmoji() { return ''; }
function statusAttr(s) { return s; }
function statusBadgeHTML() { return ''; }
function queueEffectBadgeHTML() { return ''; }
function agentQueueEffect() { return 'none'; }
function agentHeldByMode() { return false; }
function agentSessionDown() { return false; }
function _agentNeedsLogin() { return false; }
function agentOffTitle() { return ''; }
` + jsFunc(t, html, "_sidebarRenderAgent") + `
const inHive = _sidebarRenderAgent({ name: 'scanner', enabled: true, state: 'running', busy: 'idle' });
const clanker = _sidebarRenderAgent({ name: 'reviewer', enabled: true, state: 'running', busy: 'idle', runner: 'clanker' });
if (!inHive.includes('scanner')) throw new Error('in-hive agent row did not render its name: ' + inHive);
if (!clanker.includes('reviewer')) throw new Error('clanker agent row did not render its name: ' + clanker);
if (inHive.includes('ClankeR')) throw new Error('an unmarked in-hive agent must not carry a ClankeR marker: ' + inHive);
if (!clanker.includes('aria-label="Runs in a ClankeR"')) throw new Error('clanker row is missing the accessible runner name: ' + clanker);
if (!clanker.includes('>ClankeR<')) throw new Error('clanker row needs a visible label, not colour alone: ' + clanker);
`
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("node not on PATH — the sidebar runner fixture was NOT executed by this run; the structure checks below still ran")
	} else {
		cmd := exec.Command(node, "-e", script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node sidebar runner fixture failed: %v\n%s", err, out)
		}
	}

	// The section lists every agent it is given; nothing filters on runner, so
	// a Clanker-run agent and an in-hive agent land in the same list.
	body := jsFunc(t, html, "ocUpdateSidebarAgents")
	if strings.Contains(body, "runner") {
		t.Fatal("ocUpdateSidebarAgents must not filter or special-case on runner; both kinds belong in the one list")
	}
	if !strings.Contains(body, "validAgents.map(n => _sidebarRenderAgent(agentMap[n]))") {
		t.Fatal("ocUpdateSidebarAgents no longer renders every valid agent through _sidebarRenderAgent")
	}
}

// Hive Doctors (#24939): a separate collapsible section after All agents,
// rowed by the person's login, marked with the same ClankeR badge, with an
// honest empty state and a lazily fetched self-report identity panel.
func TestSidebarHiveDoctorsSection(t *testing.T) {
	html := indexHTML(t)
	// Placement: after the All agents tree body, before Resources.
	agentsAt := strings.Index(html, `id="oc-agent-tree-body"`)
	doctorAt := strings.Index(html, `id="oc-doctor-tree-toggle"`)
	resourcesAt := strings.Index(html, `id="resources-nav-group"`)
	if agentsAt < 0 || doctorAt < 0 || resourcesAt < 0 {
		t.Fatal("sidebar is missing the All agents body, the Hive Doctors toggle or the Resources group")
	}
	if !(agentsAt < doctorAt && doctorAt < resourcesAt) {
		t.Fatalf("Hive Doctors must sit after All agents and before Resources (agents=%d doctors=%d resources=%d)", agentsAt, doctorAt, resourcesAt)
	}
	if !strings.Contains(html, `<div class="oc-nav-label">Hive Doctors</div>`) {
		t.Fatal("the section title must read exactly Hive Doctors")
	}
	if !strings.Contains(html, `id="oc-doctor-tree-count"`) {
		t.Fatal("the doctors section needs a live count")
	}

	script := `
const window = { _lastDoctors: [] };
global.window = window;
const els = {};
function el(id) { return els[id] || (els[id] = { id: id, innerHTML: '', textContent: '', dataset: {}, hidden: false, classList: { toggle() {}, add() {}, contains() { return false; } }, querySelectorAll() { return []; }, getAttribute() { return null; }, setAttribute() {} }); }
global.document = { getElementById(id) { return el(id); } };
global.localStorage = { getItem() { return null; }, setItem() {} };
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
const _doctorOpen = new Set();
async function ocShowDoctorDetail() {}
` + jsFunc(t, html, "_doctorKey") + "\n" + jsFunc(t, html, "_doctorDetailHtml") + "\n" + jsFunc(t, html, "ocUpdateSidebarDoctors") + `
ocUpdateSidebarDoctors();
const empty = document.getElementById('oc-doctor-tree').innerHTML;
if (!empty.includes('none connected')) throw new Error('empty doctors section must say none connected: ' + empty);
window._lastDoctors = [{ login: 'alice', role: 'hive-doctor' }];
ocUpdateSidebarDoctors();
const filled = document.getElementById('oc-doctor-tree').innerHTML;
if (!filled.includes('alice')) throw new Error('doctor row must show the person login: ' + filled);
if (!filled.includes('aria-label="Runs in a ClankeR"')) throw new Error('doctor row needs the ClankeR marker: ' + filled);
if (!filled.includes('aria-expanded="false"') || !filled.includes('data-action="ocToggleDoctorDetail"')) throw new Error('doctor row must be a keyboard-reachable toggle: ' + filled);
if (filled.includes('data-agent-nav')) throw new Error('a doctor row must not masquerade as an agent row: ' + filled);
const detail = _doctorDetailHtml([{ label: 'hive', value: 'hosted-x' }, { label: 'spoke', value: '—' }]);
if (!detail.includes('<dt>hive</dt>') || !detail.includes('<dd>hosted-x</dd>')) throw new Error('identity detail must render label/value rows: ' + detail);
`
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("node not on PATH — the Hive Doctors fixture was NOT executed by this run; the structure checks below still ran")
	} else {
		cmd := exec.Command(node, "-e", script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node Hive Doctors fixture failed: %v\n%s", err, out)
		}
	}

	body := jsFunc(t, html, "ocShowDoctorDetail")
	if !strings.Contains(body, "/api/doctors/identity") && !strings.Contains(jsFunc(t, html, "_doctorIdentityRowsOnce"), "/api/doctors/identity") {
		t.Fatal("the identity panel must fetch /api/doctors/identity lazily")
	}
}
