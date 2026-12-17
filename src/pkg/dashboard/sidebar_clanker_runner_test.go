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
