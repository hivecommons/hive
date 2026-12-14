package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestVersionPanelRestartHiveButton(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the Restart hive button was NOT executed by this run")
	}
	html := indexHTML(t)
	script := `
const assert = require('node:assert/strict');
function escapeHtml(s){ return String(s == null ? '' : s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;'); }
` + jsFunc(t, html, "versionRestartHTML") + `
assert.equal(versionRestartHTML({supported:true}, 'read-write').button, '');
const on = versionRestartHTML({supported:true, result:{result:'ok: restarted hive.service'}}, 'owner');
assert.match(on.button, /data-action="restartHive"/);
assert.match(on.button, />Restart hive</);
assert.match(on.note, /ok: restarted hive\.service/);
const off = versionRestartHTML({supported:false, reason:'bridge <missing>', command:'docker compose restart hive'}, 'owner');
assert.match(off.button, / disabled /);
assert.doesNotMatch(off.button, /data-action/);
assert.match(off.note, /bridge &lt;missing&gt;/);
assert.match(off.note, /docker compose restart hive/);
assert.match(versionRestartHTML({supported:true, pending:true}, 'owner').button, / disabled /);
`
	path := filepath.Join(t.TempDir(), "restart.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("node check failed: %v\n%s", err, out)
	}
}
