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
function agentDrainPaused() { return false; }
function drainPauseMarkerHTML() { return ''; }
function agentHeldByMode() { return false; }
function agentSessionDown() { return false; }
function _agentNeedsLogin() { return false; }
function agentOffTitle() { return ''; }
` + jsFunc(t, html, "_sidebarRenderAgent") + `
const inHive = _sidebarRenderAgent({ name: 'scanner', enabled: true, state: 'running', busy: 'idle' });
const clanker = _sidebarRenderAgent({ name: 'reviewer', enabled: true, state: 'running', busy: 'idle' });
if (!inHive.includes('scanner')) throw new Error('in-hive agent row did not render its name: ' + inHive);
if (!clanker.includes('reviewer')) throw new Error('agent row did not render its name: ' + clanker);
if (inHive.includes('ClankeR')) throw new Error('an unmarked in-hive agent must not carry a ClankeR marker: ' + inHive);
if (clanker.includes('ClankeR')) throw new Error('an agent row must never carry the ClankeR marker; Clanker runs are connection-keyed rows: ' + clanker);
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

	// The section lists every in-hive agent it is given AND appends the
	// connection-keyed Clanker rows; neither kind is filtered out.
	body := jsFunc(t, html, "ocUpdateSidebarAgents")
	if !strings.Contains(body, "validAgents.map(n => _sidebarRenderAgent(agentMap[n]))") {
		t.Fatal("ocUpdateSidebarAgents no longer renders every valid agent through _sidebarRenderAgent")
	}
	for _, want := range []string{"_sidebarClankerAgents()", "oc-clanker-agent", `aria-label="Runs in a ClankeR"`, "data-clanker-agent"} {
		if !strings.Contains(body, want) {
			t.Fatalf("ocUpdateSidebarAgents missing the connection-keyed Clanker row piece %q", want)
		}
	}
	// The section's roster helper is the one reader of the connection-keyed
	// list, and it falls back to the status snapshot only when nothing
	// assigned the fast-path global.
	roster := jsFunc(t, html, "_sidebarClankerAgents")
	for _, want := range []string{"_lastClankerAgents", "clankerAgents"} {
		if !strings.Contains(roster, want) {
			t.Fatalf("_sidebarClankerAgents missing the connection-keyed Clanker list piece %q", want)
		}
	}
}

// Hive Doctors (#24939): a separate collapsible section after All agents,
// rowed by the person's login, marked with the same ClankeR badge, with an
// empty section that keeps its header and (0) count and renders no placeholder
// line, and a lazily fetched self-report identity panel.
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
	if !strings.Contains(html, `<span class="oc-tree-label">Hive Doctors <span id="oc-doctor-tree-count"`) {
		t.Fatal("the section title must read exactly Hive Doctors with a live count")
	}

	script := `
const window = { _lastDoctors: [] };
global.window = window;
const els = {};
function classList() { const s = new Set(); return { toggle(n, force) { const on = force === undefined ? !s.has(n) : !!force; if (on) s.add(n); else s.delete(n); return on; }, add(n) { s.add(n); }, contains(n) { return s.has(n); } }; }
function el(id) { return els[id] || (els[id] = { id: id, innerHTML: '', textContent: '', dataset: {}, hidden: false, classList: classList(), querySelectorAll() { return []; }, getAttribute() { return null; }, setAttribute() {} }); }
global.document = { getElementById(id) { return el(id); } };
global.localStorage = { getItem() { return null; }, setItem() {} };
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
const _doctorOpen = new Set();
async function ocShowDoctorDetail() {}
` + jsFunc(t, html, "_doctorKey") + "\n" + jsFunc(t, html, "_sidebarDoctors") + "\n" + jsFunc(t, html, "_doctorDetailHtml") + "\n" + jsFunc(t, html, "ocUpdateSidebarDoctors") + `
ocUpdateSidebarDoctors();
const empty = document.getElementById('oc-doctor-tree').innerHTML;
if (empty !== '') throw new Error('an empty doctors section must render no rows and no placeholder line: ' + empty);
if (document.getElementById('oc-doctor-tree-count').textContent !== '(0)') throw new Error('an empty doctors section must report a (0) count, not a sentence: ' + document.getElementById('oc-doctor-tree-count').textContent);
if (!document.getElementById('oc-doctor-tree-toggle').classList.contains('oc-doctor-idle')) throw new Error('an empty doctors section must mark its toggle idle');
window._lastDoctors = [{ login: 'alice', role: 'hive-doctor' }];
ocUpdateSidebarDoctors();
const filled = document.getElementById('oc-doctor-tree').innerHTML;
if (!filled.includes('alice')) throw new Error('doctor row must show the person login: ' + filled);
if (!filled.includes('aria-label="Runs in a ClankeR"')) throw new Error('doctor row needs the ClankeR marker: ' + filled);
if (!filled.includes('aria-expanded="false"') || !filled.includes('data-action="ocToggleDoctorDetail"')) throw new Error('doctor row must be a keyboard-reachable toggle: ' + filled);
if (filled.includes('data-agent-nav')) throw new Error('a doctor row must not masquerade as an agent row: ' + filled);
if (document.getElementById('oc-doctor-tree-count').textContent !== '(1)') throw new Error('the count must track the live roster: ' + document.getElementById('oc-doctor-tree-count').textContent);
// The last doctor disconnecting must clear the tree, not leave a stale row or
// flash an empty-state sentence back in.
window._lastDoctors = [];
ocUpdateSidebarDoctors();
if (document.getElementById('oc-doctor-tree').innerHTML !== '') throw new Error('a live update that empties the roster must clear the tree: ' + document.getElementById('oc-doctor-tree').innerHTML);
if (document.getElementById('oc-doctor-tree-count').textContent !== '(0)') throw new Error('the count must return to (0) when the roster empties');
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
