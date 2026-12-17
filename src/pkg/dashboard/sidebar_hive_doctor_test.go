package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSidebarHiveDoctorsGroupAfterAgents pins the Hive Doctors section's
// place in the sidebar (hivecommons/hive#24939): a collapsible group after
// the hive agents group, hidden until a doctor relay connects.
func TestSidebarHiveDoctorsGroupAfterAgents(t *testing.T) {
	groups := parseSidebarGroups(t, indexHTML(t))
	var order []string
	for _, g := range groups {
		if g.label != "Filters" {
			order = append(order, g.label)
		}
	}
	agentsAt, doctorsAt, resourcesAt := -1, -1, -1
	for i, label := range order {
		switch label {
		case "Agents":
			agentsAt = i
		case "Hive Doctors":
			doctorsAt = i
		case "Resources":
			resourcesAt = i
		}
	}
	if doctorsAt < 0 {
		t.Fatal("sidebar has no Hive Doctors group")
	}
	if agentsAt < 0 || doctorsAt < agentsAt {
		t.Fatalf("Hive Doctors (%d) must come after the Agents group (%d)", doctorsAt, agentsAt)
	}
	if resourcesAt >= 0 && doctorsAt > resourcesAt {
		t.Fatalf("Hive Doctors (%d) must come before Resources (%d)", doctorsAt, resourcesAt)
	}

	html := indexHTML(t)
	for _, want := range []string{
		`id="hive-doctor-nav-group"`,
		`id="hive-doctor-tree"`,
		`data-action="ocToggleHiveDoctorTree"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing Hive Doctors wiring %q", want)
		}
	}
	// Hidden by default: the section appears only when a doctor connects.
	group := sidebarGroupByLabel(t, groups, "Hive Doctors")
	if !strings.Contains(group.body, `id="hive-doctor-nav-group" hidden`) {
		t.Error("the Hive Doctors group must start hidden (no doctors connected)")
	}
}

// TestSidebarHiveDoctorsRender runs the doctor row renderer under node and
// checks the row shows the runner's user id as the agent identity, carries
// the hover table (the same self-report fields), and escapes untrusted
// values.
func TestSidebarHiveDoctorsRender(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — Hive Doctors rows were NOT executed by this run")
	}
	html := indexHTML(t)
	script := strings.Join([]string{
		"const window = { _lastStatus: null };",
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "_hiveDoctorTableHtml"),
		jsFunc(t, html, "_hiveDoctorRenderRow"),
	}, "\n") + `
const assert = require('assert');
const snapshot = [
  { field: 'Hive', value: 'hive-42' },
  { field: 'Version', value: 'v6.300.0' },
  { field: 'Commit', value: 'beefcafe' },
  { field: 'Health', value: 'failing: agents' },
  { field: 'Provider quota', value: 'ok' },
  { field: 'Relay state', value: '1 online' },
  { field: 'Queue depth', value: 'scanner=3' },
  { field: 'CI state', value: 'no recent failures' },
];

// Idle doctor: listed by the user id running the Clanker, with the hover
// table carrying every self-report field.
let row = _hiveDoctorRenderRow({ login: 'docalice', cli_backend: 'claude', model: 'claude-opus-5-5' }, snapshot);
assert.ok(row.includes('>docalice</span>'), row);
assert.ok(row.includes('data-action="ocShowHiveDoctorDetail"'), 'click opens the detail table');
assert.ok(row.includes('config-info'), 'hover uses the shared tooltip portal');
for (const f of snapshot) {
  assert.ok(row.includes('>' + f.field + '</th>'), 'hover table missing field ' + f.field);
  assert.ok(row.includes('<td>' + f.value + '</td>'), 'hover table missing value ' + f.value);
}

// A diagnosing doctor shows the working state.
row = _hiveDoctorRenderRow({ login: 'docalice', current_task: 'doc-health-123' }, snapshot);
assert.ok(row.includes('running'), row);
assert.ok(row.includes('🔎'), 'a diagnosing doctor is marked');

// Untrusted values are escaped.
row = _hiveDoctorRenderRow({ login: '<b>evil</b>' }, [{ field: 'Hive', value: '<script>x</script>' }]);
assert.ok(!row.includes('<b>evil</b>'), row);
assert.ok(!row.includes('<script>'), row);
`
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node Hive Doctors fixture failed: %v\n%s", err, out)
	}
}

// TestSidebarHiveDoctorsRefreshWiring pins that every status refresh repaints
// the doctor section, the same as the agent tree.
func TestSidebarHiveDoctorsRefreshWiring(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, "ocUpdateSidebarAgents();\n      ocUpdateHiveDoctors();") {
		t.Error("the status refresh must repaint the Hive Doctors section beside the agent tree")
	}
	for _, name := range []string{"ocUpdateHiveDoctors", "ocToggleHiveDoctorTree", "ocShowHiveDoctorDetail"} {
		if !strings.Contains(html, "function "+name+"(") {
			t.Errorf("index.html is missing the %s handler", name)
		}
	}
}
