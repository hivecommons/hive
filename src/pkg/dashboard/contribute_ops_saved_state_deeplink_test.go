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
//
// The restored-open panels must also LOAD. The three load*IfOpen calls read vars
// (effectiveModelsSample, the window and seq counters) that are assigned a few
// thousand lines below the deep-link activateTab call, so they are deferred to a
// microtask that runs once the script has finished evaluating. Running them at
// the deep-link point instead made effSampleQuery throw on the unassigned
// sample, built requests with window=undefined, and let the later
// contributorOutcomesSeq=0 assignment discard the in-flight response (NaN seq),
// leaving the panels stuck on their Loading placeholder (#27159). The async
// assertions run from a macrotask, after every microtask has drained.
func TestOpsSavedStateIsReadOnDirectOperationsLoad(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - the direct /contribute/operations saved state was NOT checked by this run")
	}
	script := strings.Join([]string{
		"var DEEPLINK_PATHNAME='/contribute/operations',DEEPLINK_SEARCH='';",
		// Node's real timer, captured before the harness stubs window.setTimeout
		// (window is globalThis): the deferred loaders and their fetches are
		// microtasks, and the assertions must run only after they have all run.
		"var REAL_SET_TIMEOUT=setTimeout;",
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

// opsSavedStateHarness adds the log rail, its toggle and the three collapsible
// panels to the stub page, records every storage key that is read, and seeds the
// log collapsed and all three panels SAVED OPEN (a collapsed-by-default panel
// stores an explicit '0' when opened, #10919). Every fetch is answered with an
// empty but valid payload (a read viewer's role for /api/role — see the fetch
// stub) and its URL recorded, so the assertions can check that the
// restored-open panels actually load.
const opsSavedStateHarness = `
var readKeys=[],railClasses=[],fetchURLs=[];
localStorage.getItem=function(k){k=String(k);readKeys.push(k);return k in store?store[k]:null;};
store['hive.ops.devlog.collapsed']='1';
store['hive-section-collapsed-effective-models-card']='0';
store['hive-section-collapsed-eval-head-to-head-card']='0';
store['hive-section-collapsed-contributor-outcomes-card']='0';
function sectionStub(){return stubEl({querySelector:function(){return null;}});}
var savedStateEls={
  'ops-rail':stubEl({classList:{toggle:function(c,on){if(on)railClasses.push(c);},contains:function(){return false;}}}),
  'ops-rail-toggle':stubEl({}),
  'effective-models-card':sectionStub(),
  'eval-head-to-head-card':sectionStub(),
  'contributor-outcomes-card':sectionStub(),
  'effective-models-ranked':stubEl({}),
  'eval-head-to-head-rows':stubEl({}),
  'contributor-outcomes-rows':stubEl({})
};
var stubGetElementById=document.getElementById;
document.getElementById=function(id){return savedStateEls[id]||stubGetElementById(id);};
var savedStateSections=['effective-models-card','eval-head-to-head-card','contributor-outcomes-card'];
document.querySelectorAll=function(sel){return sel==='[data-ops-section]'?savedStateSections.map(function(id){return stubEl({getAttribute:function(a){return a==='data-ops-section'?id:null;}});}):[];};
// /api/role must answer a READ viewer, not the empty payload every other
// endpoint gets: initAdmin defaults the role to 'owner' when the response
// carries none, and an owner load walks the admin controls this stub page
// does not carry — document.getElementById('ops-admin') is null there and the
// async function's rejection killed the node process. A read viewer is the
// realistic direct-load that never enters that block (initAdmin returns before
// touching any admin element), and the saved-state restore under test is
// role-independent.
window.fetch=function(url){
  fetchURLs.push(String(url));
  var body=String(url).indexOf('/api/role')===0?{role:'read'}:{};
  return Promise.resolve({json:function(){return Promise.resolve(body);}});
};
`

const opsSavedStateAssertions = `
function fail(msg){console.log(msg);process.exit(1);}
var want=['hive.ops.devlog.collapsed','hive-section-collapsed-effective-models-card','hive-section-collapsed-eval-head-to-head-card','hive-section-collapsed-contributor-outcomes-card'];
var missing=want.filter(function(k){return readKeys.indexOf(k)<0;});
if(missing.length){fail('saved state never read: '+missing.join(', '));}
if(railClasses.indexOf('collapsed')<0){fail('the saved collapsed log was not collapsed');}
// Everything below depends on the deferred panel loaders and their fetch
// promises, so it runs from a macrotask: by then every microtask the script
// scheduled has drained and each restored panel has either rendered or failed.
REAL_SET_TIMEOUT(function(){
  var loadErrors=consoleErrors.filter(function(m){return m.indexOf('loadEffectiveModels failed')>=0||m.indexOf('loadEvalHeadToHead failed')>=0||m.indexOf('loadContributorOutcomes failed')>=0;});
  if(loadErrors.length){fail('a restored panel loader threw: '+loadErrors.join('; '));}
  var endpoints=['/api/contribute/effective-models','/api/contribute/eval-head-to-head','/api/contribute/contributor-outcomes'];
  endpoints.forEach(function(ep){
    var reqs=fetchURLs.filter(function(u){return u.indexOf(ep)===0;});
    if(!reqs.length){fail('a panel restored open never loaded: no request to '+ep);}
    var bad=reqs.filter(function(u){return u.indexOf('undefined')>=0;});
    if(bad.length){fail('a panel request was built from unassigned state (contains undefined): '+bad.join(', '));}
  });
  var panels=[['effective-models-ranked','effective models'],['eval-head-to-head-rows','head-to-head evaluation results'],['contributor-outcomes-rows','contributor PR outcomes']];
  panels.forEach(function(p){
    var html=String(savedStateEls[p[0]].innerHTML||'');
    if(!html){fail('the restored '+p[1]+' panel was never rendered');}
    if(html.indexOf('Loading')>=0){fail('the restored '+p[1]+' panel is stuck on its Loading placeholder');}
  });
  process.exit(0);
},0);
`
