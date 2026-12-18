package dashboard

import (
	"os"
	"strings"
	"testing"
)

// TestStageTrackerPhoneActivityCSS pins the approved phone row's geometry
// (hivecommons/hive#22814): a 26px painted action bar with a transparent
// 44px tap slop, the slop kept inside the action row's own gap so it never
// steals the stage pill above it (#22816), one kebab beside the action,
// the two-line expandable title, the claim chip's stale tint and the
// Compact / Comfortable density pair. Desktop rules are untouched.
func TestStageTrackerPhoneActivityCSS(t *testing.T) {
	html := indexHTML(t)
	tokens, err := os.ReadFile("static/tokens.css")
	if err != nil {
		t.Fatalf("reading tokens.css: %v", err)
	}
	tokenCSS := string(tokens)
	for _, want := range []string{
		"--ham-phone-action-h: 26px;",
		"--ham-phone-action-h-comfortable: 34px;",
		"--ham-phone-pill-scale: 0.8;",
		"--ham-phone-row-gap: calc(var(--sp-6) * var(--ham-phone-pill-scale));",
		"--ham-phone-tap-target: 44px;",
		"--ham-phone-state-action-gap: calc(var(--ham-phone-tap-target) - var(--ham-phone-action-h) + var(--sp-1));",
		"--ham-phone-text-floor: 11px;",
		"--ham-phone-chip-fs: max(var(--ham-phone-text-floor), calc(var(--fs-sm) * var(--ham-phone-pill-scale)));",
		"--ham-phone-warn-bg:",
	} {
		if !strings.Contains(tokenCSS, want) {
			t.Errorf("tokens.css is missing the phone row token %q", want)
		}
	}
	// Every rule below sits inside the phone/tablet tier that carries the
	// phone row: <=640px, coarse <=820px (a 768px tablet) and the landscape
	// phone tier (an 844x390 phone), so all three draw the same row.
	marker := ".ham-row.ham-row-phone { display: flex; flex-direction: column;"
	start := strings.Index(html, marker)
	if start < 0 {
		t.Fatal("static/index.html has no .ham-row-phone rule")
	}
	blockStart := strings.LastIndex(html[:start], "@media (max-width: 640px), ((pointer: coarse) and (max-width: 820px)), ((max-width: 1024px) and (max-height: 500px) and (orientation: landscape) and (pointer: coarse)) {")
	if blockStart < 0 {
		t.Fatal(".ham-row-phone must sit inside the phone/tablet tier block")
	}
	block := html[blockStart:]
	for _, want := range []string{
		".ham-row.ham-row-phone { display: flex; flex-direction: column;",
		".ham-phone-title-text { appearance: none; -webkit-appearance: none; display: -webkit-box;",
		"-webkit-line-clamp: var(--ham-phone-title-clamp);",
		".ham-phone-title-text.ham-title-expanded { display: block;",
		".ham-phone-state .ham-pill { position: relative; z-index: 2;",
		".ham-phone-state .ham-pill::before { content: \"\"; position: absolute; left: 0; right: 0; top: calc((var(--ham-phone-action-h) - var(--tap-target-touch)) / 2);",
		".ham-phone-person { display: inline-flex;",
		"background: var(--ham-phone-soft-bg);",
		".ham-phone-claim.ham-claim-stale { border-color: var(--ham-phone-warn-line); background: var(--ham-phone-warn-bg);",
		".ham-phone-actions { display: flex; align-items: center; gap: var(--ham-phone-action-gap); margin-top: var(--ham-phone-state-action-gap);",
		".ham-phone-actions .ham-row-tools .ham-sel { display: none; }",
		".ham-select-mode .ham-phone-actions .ham-row-tools .ham-sel { display: inline-flex; }",
		".ham-fresh { display: flex;",
		".ham-density { display: inline-flex;",
		"#activity-monitor-section[data-ham-density=\"comfortable\"] { --ham-phone-action-h: var(--ham-phone-action-h-comfortable);",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("phone row CSS block is missing %q", want)
		}
	}
	// The verb paints at the approved 26px and a transparent ::before grows
	// the target to 44px; the button no longer clips that slop, and a long
	// label ellipsizes inside the inner span.
	btn := "#activity-monitor-section .ham-phone-actions .ham-lead-act { position: relative; flex: 1 1 0; min-width: 0; height: var(--ham-phone-action-h); min-height: var(--ham-phone-action-h); max-height: var(--ham-phone-action-h); justify-content: center; border-radius: var(--r-lg); padding: 0 var(--sp-3); font-size: var(--ham-phone-act-fs); font-weight: var(--fw-semibold); white-space: nowrap; overflow: visible; }"
	if !strings.Contains(block, btn) {
		t.Errorf("phone action button must paint at 26px without clipping, got:\n%s", block)
	}
	label := "#activity-monitor-section .ham-phone-actions .ham-lead-act .ham-act-label { display: block; min-width: 0; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }"
	if !strings.Contains(block, label) {
		t.Errorf("phone action must ellipsize its label inside the button, got:\n%s", block)
	}
	slop := ".ham-phone-actions .ham-lead-act::before { content: \"\"; position: absolute; left: 0; right: 0; top: calc((var(--ham-phone-action-h) - var(--tap-target-touch)) / 2); bottom: calc((var(--ham-phone-action-h) - var(--tap-target-touch)) / 2); }"
	if !strings.Contains(block, slop) {
		t.Errorf("phone action tap slop must be the 44px vertical overlay, got:\n%s", block)
	}
	// Desktop row layout is unchanged.
	if !strings.Contains(html, ".ham-row { display: grid; grid-template-columns: minmax(0, 1fr);") {
		t.Error("desktop .ham-row grid rule changed; the phone redesign must stay inside its own query")
	}
	// The header stays reachable: the card header already wraps its tools
	// below 480px (#22815), and the three view tools plus Add (drawer) remain
	// in the page.
	for _, want := range []string{
		"#activity-monitor-section .dash-card-title { flex: 1 1 0; flex-wrap: nowrap; align-items: center; row-gap: 0; min-width: 0; }",
		`id="activity-monitor-popout"`,
		`id="activity-monitor-fullscreen"`,
		`id="activity-monitor-display"`,
		`id="agents-add-btn"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("phone header reachability is missing %q", want)
		}
	}
}

// TestStageTrackerPhoneActivityRowJS runs the phone row renderer: a claimed
// row carries the holder and the claim age from the payload's claim ledger
// and tints stale only once the lease passed; the kebab menu keeps every
// reason-bound verb with its reason and adds bulk selection; the density
// preference round-trips through localStorage; freshness is read from the
// payload's generated_at.
func TestStageTrackerPhoneActivityRowJS(t *testing.T) {
	html := indexHTML(t)
	extra := strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_ROW_QUERY"),
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_HIVE_HAS_IT"),
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_CLAIM_PREFIX"),
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_CLAIM_MINUTE_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN"),
		jsConstLine(t, html, "STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS"),
		jsConstLine(t, html, "STAGE_TRACKER_DENSITY_KEY"),
		jsConstLine(t, html, "STAGE_TRACKER_DENSITY_COMPACT"),
		jsConstLine(t, html, "STAGE_TRACKER_DENSITY_COMFORTABLE"),
		jsConstLine(t, html, "STAGE_TRACKER_REPO_TINTS"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_ACTIONS"),
		jsConstLine(t, html, "STAGE_TRACKER_WHY_WRITE"),
		jsConstLine(t, html, "STAGE_TRACKER_WHY_ROLE"),
		jsFunc(t, html, "stageTrackerRepoTint"),
		jsFunc(t, html, "stageTrackerRepoShort"),
		jsFunc(t, html, "stageTrackerIsPrimary"),
		jsFunc(t, html, "stageTrackerRepoChipHtml"),
		jsFunc(t, html, "stageTrackerPillHtml"),
		jsFunc(t, html, "stageTrackerActionAllowed"),
		jsFunc(t, html, "stageTrackerPhoneLayout"),
		jsFunc(t, html, "stageTrackerClaimAge"),
		jsFunc(t, html, "stageTrackerClaimantName"),
		jsFunc(t, html, "stageTrackerClaimantExpired"),
		jsFunc(t, html, "stageTrackerDensity"),
		jsFunc(t, html, "stageTrackerApplyDensity"),
		jsFunc(t, html, "stageTrackerSetDensity"),
		jsFunc(t, html, "hamDensitySet"),
		jsFunc(t, html, "hamDensityToggle"),
		jsFunc(t, html, "stageTrackerPhoneActionsHtml"),
		jsFunc(t, html, "stageTrackerPhoneActionLabels"),
		jsFunc(t, html, "stageTrackerPhoneRowHtml"),
		jsFunc(t, html, "stageTrackerPhoneMenuExtras"),
		jsFunc(t, html, "hamTitleToggle"),
		jsFunc(t, html, "stageTrackerFreshAgeText"),
		jsFunc(t, html, "stageTrackerFreshHtml"),
	}, "\n") + `
window.matchMedia = () => ({ matches: true, addEventListener() {} });
const claimSince = new Date(now - 100 * 60000).toISOString();
const claimExpires = new Date(now - 40 * 60000).toISOString();
const claimed = { repo: 'hivecommons/hive', number: 22835, kind: 'issue', title: 'Shorten the session replay header and keep the mode chip visible', url: 'https://x/22835', stage: 20, stage_since: new Date(now - 12 * 60000).toISOString(), caption: 'Implementing', author: 'architect-7', author_kind: 'hive', claimant: { kind: 'hive-agent', agent: 'architect-7', since: claimSince, expires_at: claimExpires, source: 'claim-ledger' } };
let row = stageTrackerRowHtml(claimed, stages, ctx);
assert.ok(row.includes('class="ham-row ham-row-phone'), 'phone layout is rendered at <=480: ' + row.slice(0, 120));
assert.ok(row.includes('ham-phone-claim ham-claim-stale'), 'an expired ledger claim wears the warning tint: ' + row);
assert.ok(text(row).includes('claimed by architect-7 1h 40m'), 'the claim chip names the holder and the claim age: ' + text(row));
assert.ok(row.includes('data-action="hamTitleToggle"') && row.includes('aria-expanded="false"'), 'the title expands in place: ' + row);
assert.ok(text(row).includes('Hive has it'), 'a hive-held row offers the disabled Hive has it state: ' + text(row));
assert.ok(!row.includes('role="checkbox" aria-checked="false" aria-label="Select hivecommons/hive#22835') || row.includes('ham-row-tools'), 'one kebab lives beside the action');

// A live lease never paints stale.
const live = Object.assign({}, claimed, { number: 22836, claimant: Object.assign({}, claimed.claimant, { expires_at: new Date(now + 30 * 60000).toISOString() }) });
row = stageTrackerRowHtml(live, stages, ctx);
assert.ok(!row.includes('ham-claim-stale'), 'a live claim is not tinted stale: ' + row);

// Gate row: primary verb + Let hive decide inline, every verb in the kebab
// menu with its reason, plus Select multiple rows.
const gate = { repo: 'hivecommons/hive', number: 22813, kind: 'pr', title: 'Add planning engine selector to Governor Settings', url: 'https://x/22813', stage: 85, stage_since: new Date(now - 3 * 3600000).toISOString(), head: 'h1', author: 'alice', author_kind: 'human', review_activity: { state: 'human_decision', head: 'h1', blocker: 'Is this the right default?' }, decision_needed: { question: 'Which default should ship?', options: [{ action: 'decide:delegate', enabled: true }, { action: 'decide:approve', enabled: true }] } };
row = stageTrackerRowHtml(gate, stages, ctx);
assert.ok(row.includes('aria-label="needs a person"'), 'a gated row carries the person pill: ' + row);
assert.ok(row.includes('data-ham-act="decide:approve"') && row.includes('data-ham-act="decide:delegate"'), 'the action row pairs the primary verb with Let hive decide: ' + row);
assert.ok(!row.includes('data-ham-act="gate:request-changes"'), 'the third verb stays out of the two-button action row: ' + row);
const extras = stageTrackerPhoneMenuExtras(gate, { user: false, canHold: false }, [{ id: 'hold', label: 'Hold', enabled: false, why: 'Sign in with write access to this repo' }]);
const gateItems = extras.filter(x => x.gate);
assert.ok(gateItems.length >= 4, 'the kebab keeps every reason-bound verb: ' + JSON.stringify(extras));
for (const v of gateItems) assert.ok(v.hint && v.hint.length, 'a disabled gate verb keeps its visible reason: ' + JSON.stringify(v));
assert.ok(extras.some(x => x.id === 'select-multiple' && x.label === 'Select multiple rows'), 'bulk selection is a menu item: ' + JSON.stringify(extras));
assert.ok(extras.filter(x => x.id === 'select-multiple').length === 1 && extras[extras.length - 1].id === 'hold', 'existing actions follow the phone extras');

// Density persists per device and applies to the section.
const densitySection = { dataset: {} };
const compactChip = { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; } };
const comfortableChip = { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; } };
global.document = { getElementById(id) { return id === 'activity-monitor-section' ? densitySection : (id === 'activity-monitor-density-compact' ? compactChip : (id === 'activity-monitor-density-comfortable' ? comfortableChip : null)); } };
global.localStorage = { store: {}, getItem(k) { return k in this.store ? this.store[k] : null; }, setItem(k, v) { this.store[k] = String(v); } };
stageTrackerApplyDensity();
assert.strictEqual(stageTrackerDensity(), 'compact', 'compact is the default');
assert.strictEqual(compactChip.attrs['aria-pressed'], 'true');
assert.strictEqual(stageTrackerSetDensity('comfortable'), 'comfortable');
assert.strictEqual(stageTrackerDensity(), 'comfortable', 'the preference round-trips');
assert.strictEqual(densitySection.dataset.hamDensity, 'comfortable', 'the section carries the density');
assert.strictEqual(compactChip.attrs['aria-pressed'], 'false');
assert.strictEqual(comfortableChip.attrs['aria-pressed'], 'true');
assert.strictEqual(hamDensityToggle(), 'compact', 'the toggle returns to compact');

// The title expands and clamps again in place.
const titleSet = new Set();
const titleBtn = { attrs: {}, classList: { contains(c) { return titleSet.has(c); }, add(c) { titleSet.add(c); }, remove(c) { titleSet.delete(c); } }, setAttribute(k, v) { this.attrs[k] = v; } };
hamTitleToggle({ preventDefault() {}, stopPropagation() {} }, titleBtn);
assert.ok(titleBtn.classList.contains('ham-title-expanded') && titleBtn.attrs['aria-expanded'] === 'true', 'tap expands the title');
hamTitleToggle({ preventDefault() {}, stopPropagation() {} }, titleBtn);
assert.ok(!titleBtn.classList.contains('ham-title-expanded') && titleBtn.attrs['aria-expanded'] === 'false', 'a second tap clamps it again');

// Freshness reads the payload's generated_at, not a timer.
const fresh = stageTrackerFreshHtml({ generated_at: new Date(now - 12000).toISOString() }, now);
assert.ok(fresh.includes('ham-fresh') && fresh.includes('updated 12s ago') && fresh.includes('pull to refresh'), 'freshness line: ' + fresh);
assert.ok(fresh.includes('ham-density') && fresh.includes('activity-monitor-density-compact') && fresh.includes('activity-monitor-density-comfortable'), 'freshness line carries the density toggles: ' + fresh);
console.log('phone activity row ok');
`
	runStageTrackerRowActionsScript(t, stageTrackerRowsPreludeJS(t, html)+"\n"+stageTrackerRowsFixtureJS+"\n"+extra)
}
