package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpsSavedStateIsReadOnDirectOperationsLoad: opening /contribute/operations
// directly starts the tab while the script is still evaluating, so the storage
// keys of the log and of the collapsible panels must be assigned before that
// call. A key assigned later is read as "undefined" and the saved state is lost.
func TestOpsSavedStateIsReadOnDirectOperationsLoad(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - the direct /contribute/operations saved state was NOT checked by this run")
	}
	script := strings.Join([]string{
		"var DEEPLINK_PATHNAME='/contribute/operations',DEEPLINK_SEARCH='';",
		opsDeepLinkHarness,
		opsSavedStateHarness,
		mainOpsScript(t),
		opsSavedStateAssertions,
	}, "\n")
	path := filepath.Join(t.TempDir(), "ops-saved-state.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("a direct Operations load ignores saved state: %s", strings.TrimSpace(string(out)))
	}
}

// opsSavedStateHarness adds the log rail, its toggle and one collapsible panel to
// the stub page, and records every storage key that is read.
const opsSavedStateHarness = `
var readKeys=[],railClasses=[];
localStorage.getItem=function(k){k=String(k);readKeys.push(k);return k in store?store[k]:null;};
store['hive.ops.devlog.collapsed']='1';
var savedStateEls={
  'ops-rail':stubEl({classList:{toggle:function(c,on){if(on)railClasses.push(c);},contains:function(){return false;}}}),
  'ops-rail-toggle':stubEl({}),
  'eval-head-to-head-card':stubEl({querySelector:function(){return null;}})
};
var stubGetElementById=document.getElementById;
document.getElementById=function(id){return savedStateEls[id]||stubGetElementById(id);};
document.querySelectorAll=function(sel){return sel==='[data-ops-section]'?[stubEl({getAttribute:function(){return 'eval-head-to-head-card';}})]:[];};
`

const opsSavedStateAssertions = `
var want=['hive.ops.devlog.collapsed','hive-section-collapsed-eval-head-to-head-card'];
var missing=want.filter(function(k){return readKeys.indexOf(k)<0;});
if(missing.length){console.log('saved state never read: '+missing.join(', '));process.exit(1);}
if(railClasses.indexOf('collapsed')<0){console.log('the saved collapsed log was not collapsed');process.exit(1);}
process.exit(0);
`
