package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #23648: opening /contribute/operations directly runs the deep-link
// activateTab() while the command-center script is still evaluating. When the
// Operations layout constants were assigned far below that call, var hoisting
// left OPS_LAYOUT_TEMPLATE undefined, opsLayoutNormalize threw, and the catch
// left every grip styled as draggable but without pointer handlers. This test
// RUNS the whole command-center script against a stub DOM whose location is the
// direct Operations route and checks that the layout initialized and every grip
// received its pointer handlers.
//
// Skips loudly when node is unavailable, like the other behavioural tests.
func TestOpsCardLayoutInitializesOnDirectOperationsLoad(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the direct /contribute/operations card-layout init was NOT executed by this run")
	}

	for _, route := range []struct{ name, pathname, search string }{
		{"path", "/contribute/operations", ""},
		{"query", "/contribute", "?tab=operations"},
	} {
		t.Run(route.name, func(t *testing.T) {
			script := strings.Join([]string{
				"var DEEPLINK_PATHNAME=" + jsQuote(route.pathname) + ",DEEPLINK_SEARCH=" + jsQuote(route.search) + ";",
				opsDeepLinkHarness,
				mainOpsScript(t),
				opsDeepLinkAssertions,
			}, "\n")
			path := filepath.Join(t.TempDir(), "ops-deeplink.js")
			if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, path).CombinedOutput()
			if err != nil {
				t.Fatalf("direct Operations load did not wire card drag handles:\n%s", strings.TrimSpace(string(out)))
			}
		})
	}
}

func jsQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// opsDeepLinkHarness is a permissive stub page: any DOM property or call the
// script makes outside the Operations layout path answers with an inert stub, so
// the whole block can evaluate in node. The parts the layout init reads are real:
// the direct-route location, the Operations tab button and panel, and a grip per
// card that records the listeners attached to it.
const opsDeepLinkHarness = `
var consoleErrors=[];
console.error=function(){consoleErrors.push(Array.prototype.map.call(arguments,String).join(' '));};
function inert(){
  return new Proxy(function(){},{
    get:function(t,k){
      if(k===Symbol.toPrimitive)return function(){return '';};
      if(k===Symbol.iterator)return function*(){};
      if(k==='then')return undefined;
      if(k==='length')return 0;
      if(k==='prototype')return t.prototype;
      return inert();
    },
    set:function(){return true;},
    apply:function(){return inert();},
    construct:function(){return inert();}
  });
}
function stubEl(props){
  return new Proxy(props||{},{
    get:function(t,k){return k in t?t[k]:inert();},
    set:function(t,k,v){t[k]=v;return true;}
  });
}
var OPS_CARD_IDS=['clankers','pipeline','mine','assignments','wall','models','work','runs','decisions','queue','rework','opp','triage'];
var grips=OPS_CARD_IDS.map(function(id){
  var listeners={};
  return stubEl({card:id,listeners:listeners,addEventListener:function(ev,fn){(listeners[ev]=listeners[ev]||[]).push(fn);}});
});
var opsPanel=stubEl({id:'tab-ops',querySelectorAll:function(sel){return sel==='[data-ops-grip]'?grips:[];}});
var opsButton=stubEl({id:'ptab-ops',getAttribute:function(a){return a==='data-panel'?'tab-ops':null;}});
var document=stubEl({
  getElementById:function(id){return id==='tab-ops'?opsPanel:id==='ptab-ops'?opsButton:null;},
  querySelector:function(){return null;},
  querySelectorAll:function(){return [];},
  addEventListener:function(){},
  createElement:function(){return stubEl({});}
});
var store={};
var localStorage={getItem:function(k){return k in store?store[k]:null;},setItem:function(k,v){store[k]=String(v);},removeItem:function(k){delete store[k];}};
var sessionStorage=localStorage;
var window=globalThis;
window.location={pathname:DEEPLINK_PATHNAME,search:DEEPLINK_SEARCH,hash:'',href:'https://hive.test'+DEEPLINK_PATHNAME+DEEPLINK_SEARCH,origin:'https://hive.test',host:'hive.test'};
window.history={pushState:function(){},replaceState:function(){}};
window.addEventListener=function(){};
window.matchMedia=function(){return {matches:false,addEventListener:function(){},addListener:function(){}};};
window.requestAnimationFrame=function(){};
window.fetch=function(){return new Promise(function(){});};
window.EventSource=function(){return inert();};
window.setInterval=function(){return 0;};
window.setTimeout=function(){return 0;};
`

const opsDeepLinkAssertions = `
var initErrors=consoleErrors.filter(function(m){return m.indexOf('initOpsCardLayout failed')>=0;});
if(initErrors.length){console.log('initOpsCardLayout threw on direct load: '+initErrors.join('; '));process.exit(1);}
var missing=grips.filter(function(g){return !g.listeners.pointerdown||!g.listeners.pointermove||!g.listeners.pointerup||!g.listeners.pointercancel;}).map(function(g){return g.card;});
if(missing.length){console.log('grips without pointer handlers after direct load: '+missing.join(','));process.exit(1);}
`
