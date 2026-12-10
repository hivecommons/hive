package dashboard

import (
	"os"
	"strings"
	"testing"
)

// cssBlocks returns every @media block whose header line is exactly header,
// with the braces matched. The generated page carries several (max-width:
// 480px) blocks (the usage gauges and the activity monitor header), so a test
// that cares about "below the breakpoint" must look inside all of them rather
// than assume source order.
func cssBlocks(css, header string) []string {
	var out []string
	for start := 0; ; {
		i := strings.Index(css[start:], header)
		if i < 0 {
			return out
		}
		i += start + len(header)
		// The opening brace follows the header on the same line.
		open := strings.Index(css[i:], "{")
		if open < 0 {
			return out
		}
		depth := 0
		for j := i + open; j < len(css); j++ {
			switch css[j] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					out = append(out, css[i+open+1:j])
					start = j + 1
					goto next
				}
			}
		}
		return out
	next:
	}
}

func inAnyBlock(blocks []string, want string) bool {
	for _, block := range blocks {
		if strings.Contains(block, want) {
			return true
		}
	}
	return false
}

// #22815: below 480px the pop out, full screen and display buttons fold into
// one "…" disclosure so every header control fits a 320-414px viewport. The
// wrapper and menu are display:contents above the breakpoint, so the desktop
// header keeps its three inline glyph buttons.
func TestStageTrackerMobileHeaderToolsMarkup(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`<span class="ham-header-tools" data-ham-tools-open="false">`,
		`titleHtml: '<span class="dash-card-title-label">📍 Hive activity monitor</span>'`,
		`title: cfg.title, titleHtml: cfg.titleHtml, summaryHtml: cfg.summary`,
		`id="activity-monitor-tools" data-action="toggleStageTrackerTools" data-stop="1" aria-expanded="false" aria-controls="activity-monitor-tools-menu"`,
		`<span class="ham-tools-menu" id="activity-monitor-tools-menu" role="group" aria-label="Activity monitor tools">`,
		`<span class="ham-tool-glyph">⧉</span><span class="ham-tool-label">Pop out</span>`,
		`<span class="ham-tool-glyph">⛶</span><span class="ham-tool-label">Full screen</span>`,
		`<span class="ham-tool-glyph">📺</span><span class="ham-tool-label">Display</span>`,
		`id="activity-monitor-popout"`,
		`id="activity-monitor-fullscreen"`,
		`id="activity-monitor-display"`,
		// The handlers the disclosure and the renderers need.
		`function toggleStageTrackerTools()`,
		`function stageTrackerToolsSet(open)`,
		`function stageTrackerToolsPlace()`,
		`function stageTrackerToolsMenu()`,
		`function stageTrackerToolsClose()`,
		`function stageTrackerSetToolText(btn, glyphText, labelText)`,
		// The phone gate leads with the delegate verb (#22815).
		`function stageTrackerHumanGateSplit(offered, visibleCount, delegateOnly)`,
		`const STAGE_TRACKER_GATE_DELEGATE_ONLY_REASONS = ['review', 'decision'];`,
		`const STAGE_TRACKER_GATE_PHONE_QUERY = '(max-width: 640px)';`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	// The renderers must not wipe the label spans the phone menu reads.
	if strings.Contains(html, `btn.textContent = label.text;`) {
		t.Error("a header tool renderer still overwrites its button textContent, dropping the phone menu label")
	}
}

// The phone breakpoint carries the disclosure and the title shrink; above it
// the wrapper stays display:contents; the fixed usage gauges leave the header
// alone; the filter strip reclaims the odometer word and fades for more.
func TestStageTrackerMobileHeaderCSS(t *testing.T) {
	html := indexHTML(t)
	narrow := cssBlocks(html, "@media (max-width: 480px)")
	if len(narrow) == 0 {
		t.Fatal("index.html has no @media (max-width: 480px) block")
	}
	for _, want := range []string{
		`#activity-monitor-section .ham-header-tools { display: inline-flex; align-items: center; position: relative; }`,
		`#activity-monitor-section .ham-tools-toggle { display: inline-flex; }`,
		`body .ham-tools-menu[data-ham-tools-open="true"] { display: flex; }`,
		`.ham-tools-menu .ham-tool-label { display: inline; }`,
		`.ham-tools-menu .ham-tool-glyph { display: none; }`,
		`body .ham-tools-menu {`,
		`position: fixed; z-index: calc(var(--z-sticky) + 30);`,
		`#activity-monitor-section .ham-merged-count .ham-merged-word { display: none; }`,
		`mask-image: linear-gradient(to right, currentColor 0, currentColor calc(100% - var(--sp-6)), transparent 100%)`,
		`.usage-mini { display: none; }`,
	} {
		if !inAnyBlock(narrow, want) {
			t.Errorf("no @media (max-width: 480px) block carries %q", want)
		}
	}
	for _, want := range []string{
		// Desktop keeps its inline three: both wrappers dissolve.
		`.ham-header-tools, .ham-tools-menu { display: contents; }`,
		`.ham-tools-toggle, .ham-tool-label { display: none; }`,
		// The title shrinks and ellipsizes; the count keeps its box.
		`#activity-monitor-section .dash-card-title-text { display: inline-flex; align-items: center; gap: var(--sp-2); flex: 0 1 auto; min-width: 0; overflow: hidden; }`,
		`#activity-monitor-section .dash-card-title-label { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }`,
		`#activity-monitor-section .dash-card-title .ham-header-count { flex: 0 0 auto; }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
}

// #22816: the gate's Decide hit box used to reach down over the step pill
// because the segments stayed one line high and their ::before grew by
// 100% + --sp-1 - --tap-target (computed bottom -27.6px). The segments are
// now a full tap target tall and the ::before stops at the segment's own
// bottom, so the pill's center cannot resolve to a gate action.
func TestStageTrackerMobileGateHitArea(t *testing.T) {
	html := indexHTML(t)
	if strings.Contains(html, "bottom: calc(100% + var(--sp-1) - var(--tap-target))") {
		t.Error("a gate segment ::before still extends below its control and can cover the step pill")
	}
	for _, want := range []string{
		`#activity-monitor-section .ham-human-gate > .ham-gate-act, #activity-monitor-section .ham-human-gate .ham-gate-more, #activity-monitor-section .ham-human-gate > button.ham-gate-status { position: relative; z-index: 1; display: inline-flex; align-items: center; justify-content: center; min-width: var(--tap-target); min-height: var(--tap-target); height: auto; padding-block: 0; line-height: inherit; }`,
		`#activity-monitor-section .ham-human-gate > .ham-gate-act::before, #activity-monitor-section .ham-human-gate .ham-gate-more::before, #activity-monitor-section .ham-human-gate > button.ham-gate-status::before { content: ""; position: absolute; left: 0; right: 0; top: calc(-1 * var(--sp-1)); bottom: 0; }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks the phone gate hit-area rule %q", want)
		}
	}
	// The browser probe asserts the real geometry (elementFromPoint at every
	// pill center). It is reporting-only in CI, so pin the assertion here too:
	// a deleted probe is a silent loss of the acceptance check.
	probe, err := os.ReadFile("webstatic/testdata/tracker-header-geometry.js")
	if err != nil {
		t.Fatalf("reading tracker-header-geometry probe: %v", err)
	}
	for _, want := range []string{
		`document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2)`,
		`'phone: step pill center hits the pill, not a gate action: '`,
		`'phone: header control center hits the control: '`,
		`'phone: the header tools disclosure opens its menu'`,
		`'phone: menu control center hits the control: '`,
	} {
		if !strings.Contains(string(probe), want) {
			t.Errorf("tracker-header-geometry probe lost %q", want)
		}
	}
}

// The phone gate split and the disclosure handlers execute under node: the
// delegate verb alone rides inline for a review/decision gate on the phone
// tier, the desktop split is unchanged, and the disclosure flips its state
// (and Escape/outside click close it) without a browser.
func TestStageTrackerMobileHeaderJavaScript(t *testing.T) {
	html := indexHTML(t)
	script := []string{
		`var _stageTrackerToolsHome = null;`,
		jsConstLine(t, html, "STAGE_TRACKER_TOOLS_MENU_GAP_PX"),
		jsFunc(t, html, "stageTrackerHumanGateSplit"),
		jsFunc(t, html, "stageTrackerToolsHost"),
		jsFunc(t, html, "stageTrackerToolsMenu"),
		jsFunc(t, html, "stageTrackerToolsOpen"),
		jsFunc(t, html, "stageTrackerToolsPlace"),
		jsFunc(t, html, "stageTrackerToolsSet"),
		jsFunc(t, html, "toggleStageTrackerTools"),
		jsFunc(t, html, "stageTrackerToolsClose"),
		`
const assert = require('node:assert/strict');
const offered = [{ id: 'gate:decide', label: 'Decide…' }, { id: 'decide:approve', label: 'Approve' }, { id: 'decide:delegate', label: 'Let hive decide' }];
let split = stageTrackerHumanGateSplit(offered, 1, true);
assert.deepEqual(split.shown.map(v => v.id), ['decide:delegate'], 'phone review/decision gate must lead with Let hive decide');
assert.deepEqual(split.more.map(v => v.id), ['gate:decide', 'decide:approve'], 'the other verbs fold behind …');
split = stageTrackerHumanGateSplit(offered, 1, false);
assert.deepEqual(split.shown.map(v => v.id), ['gate:decide'], 'a sentinel/hold gate keeps its first verb inline');
assert.equal(split.more.length, 2);
split = stageTrackerHumanGateSplit(offered, 3, true);
assert.equal(split.shown.length, 3, 'the strip tier keeps three inline verbs');
assert.equal(split.more.length, 0);
assert.deepEqual(stageTrackerHumanGateSplit([], 1, true), { shown: [], more: [] });

// A minimal disclosure DOM: the wrapper, its toggle, the menu and the body
// the menu moves to while open (the portal that escapes the header's paint
// context). The fake mirrors the DOM methods the handlers call.
const attrs = (el) => el._attrs;
function mkEl(initial) {
  return {
    _attrs: Object.assign({}, initial || {}), style: {}, children: [], parentNode: null, isConnected: true,
    setAttribute(k, v) { this._attrs[k] = String(v); },
    getAttribute(k) { return this._attrs[k] === undefined ? null : this._attrs[k]; },
    removeAttribute(k) { delete this._attrs[k]; },
    appendChild(c) { c.parentNode = this; this.children.push(c); return c; },
    insertBefore(c, ref) { c.parentNode = this; const i = this.children.indexOf(ref); this.children.splice(i < 0 ? this.children.length : i, 0, c); return c; },
    querySelector(sel) { return sel === '.ham-tools-toggle' ? toggle : null; },
    contains() { return true; },
    getBoundingClientRect() { return { bottom: 100, top: 50, left: 0, right: 120, width: 120, height: 50 }; },
  };
}
const host = mkEl({ 'data-ham-tools-open': 'false' });
const toggle = mkEl({ 'data-action': 'toggleStageTrackerTools' });
toggle.closest = (sel) => (sel === '.ham-header-tools' ? host : null);
host.appendChild(toggle);
const menu = mkEl({});
host.appendChild(menu);
const body = mkEl({});
Object.defineProperty(toggle, 'nextSibling', { get() { const i = host.children.indexOf(toggle); return host.children[i + 1] || null; } });
global.document = { body, getElementById(id) { return id === 'activity-monitor-tools' ? toggle : (id === 'activity-monitor-tools-menu' ? menu : null); } };
global.window = { innerWidth: 390 };
assert.equal(stageTrackerToolsOpen(), false);
toggleStageTrackerTools();
assert.equal(stageTrackerToolsOpen(), true, 'tap opens the phone tool menu');
assert.equal(attrs(host)['data-ham-tools-open'], 'true');
assert.equal(attrs(toggle)['aria-expanded'], 'true', 'the disclosure reports its state');
assert.equal(attrs(menu)['data-ham-tools-open'], 'true', 'the menu carries its open state for the portal CSS');
assert.equal(menu.parentNode, body, 'the open menu is portalled to the body so the sticky bar cannot paint over it');
assert.equal(menu.style.top, '104px', 'the menu anchors just under the toggle (--sp-1 gap)');
toggleStageTrackerTools();
assert.equal(stageTrackerToolsOpen(), false, 'a second tap closes it');
assert.equal(attrs(toggle)['aria-expanded'], 'false');
assert.equal(attrs(menu)['data-ham-tools-open'], undefined, 'the portal open state clears');
assert.equal(menu.parentNode, host, 'the closed menu returns to the header');
toggleStageTrackerTools();
stageTrackerToolsClose();
assert.equal(stageTrackerToolsOpen(), false, 'closing from outside the toggle clears the state');
`,
	}
	runStageTrackerRowActionsScript(t, strings.Join(script, "\n"))
}
