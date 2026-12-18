// Skin Coach auto-tune (RFC #22969 S-46, issue #23049): the tuned-document
// builder turns a proposal plus the local signals into a complete skin
// document for Skin Studio, and only the explicit Studio handoff moves it
// anywhere. Exercised without a browser the same way skin_engine.test.js
// loads its subject; the coach file itself must never gain a fetch call.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadCoach(globals) {
  const storage = {
    _s: {},
    getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
    setItem(k, v) { this._s[k] = String(v); },
    removeItem(k) { delete this._s[k]; },
  };
  const windowBox = { matchMedia: () => ({ matches: false }), innerWidth: 1440, _lastStatus: null };
  const defaults = {
    window: windowBox,
    document: {
      querySelectorAll: () => [],
      getElementById: () => null,
      addEventListener: () => {},
    },
    localStorage: storage,
    setTimeout, clearTimeout,
    // The experience layer names the hive; the coach guards on it, so the
    // shim stands in for js/experience.js when asserting storage keys. It
    // closes over windowBox because the vm's global window is not visible
    // to module-scope functions.
    hiveExperienceHiveID: () => (windowBox._lastStatus && windowBox._lastStatus.hiveId) || '',
  };
  const ctx = vm.createContext(Object.assign(defaults, globals || {}));
  vm.runInContext(read('skin-coach.js'), ctx);
  ctx.storage = storage;
  return ctx;
}

const phoneCostSignals = () => ({
  sections: { 'cost-panel': { opens: 11 }, governor: { opens: 4 } },
  devices: { phone: 12, desktop: 2 },
  densityChanges: 4
});

test('propose reads signals only and stays deterministic', () => {
  const ctx = loadCoach();
  const p = ctx.hiveSkinCoachPropose({}, phoneCostSignals());
  assert.equal(p.focus, 'cost');
  assert.equal(p.where, 'phone');
  assert.equal(p.vibe, 'compact');
  assert.equal(p.density, 'compact');
  assert.equal(p.tier, 'beginner', 'two sections used means essentials');
  assert.ok(p.reasons.some((r) => r.indexOf('cost and models') >= 0), p.reasons.join(' | '));
  assert.ok(p.reasons.some((r) => r.indexOf('11') >= 0), 'the reason names the count');
});

test('tuned document puts top sections first and collapses untouched ones', () => {
  const ctx = loadCoach();
  const doc = ctx.hiveSkinCoachTunedDocument(ctx.hiveSkinCoachPropose({}, phoneCostSignals()), phoneCostSignals());
  assert.ok(doc, 'a proposal plus signals must produce a document');
  assert.equal(doc.apiVersion, 'skins.hivecommons.dev/v1');
  assert.equal(doc.kind, 'Skin');
  assert.equal(doc.spec.theme.base, 'contributor-minimal', 'the compact vibe theme');
  assert.equal(doc.spec.feel.density, 'compact');
  const base = doc.spec.layouts.spoke.base;
  assert.equal(base.order[0], 'cost-panel');
  assert.equal(base.order[1], 'governor');
  assert.ok(base.order.indexOf('overview-section') >= 0, 'every known section stays on the list');
  // Untouched sections collapse, never hide, and the overview never collapses.
  assert.ok(base.collapse.indexOf('pr-throughput-section') >= 0);
  assert.ok(base.collapse.indexOf('faq-section') >= 0);
  assert.equal(base.collapse.indexOf('overview-section'), -1);
  assert.equal(base.hide, undefined, 'a coach tune never hides anything');
  // A phone-heavy viewer gets a short phone layout.
  const phone = doc.spec.layouts.spoke.phone;
  assert.ok(phone, 'phone-heavy viewers get a phone layout');
  assert.equal(phone.only, true);
  assert.ok(phone.order.length <= 4);
  assert.equal(phone.order[0], 'cost-panel');
  // The id is under the viewer's own prefix, ready for the Studio to save.
  assert.equal(doc.metadata.id, 'local/coach-tune');
});

test('tuned document stays quiet without signals', () => {
  const ctx = loadCoach();
  const doc = ctx.hiveSkinCoachTunedDocument(ctx.hiveSkinCoachPropose({ focus: 'watch', where: 'laptop', amount: 'balanced', vibe: 'dark' }, {}), {});
  assert.ok(doc);
  // deepStrictEqual compares prototypes, and the document comes from the
  // coach's vm realm; compare the JSON instead (see skin_engine.test.js).
  assert.equal(JSON.stringify(doc.spec.layouts.spoke.base.collapse), '[]', 'nothing collapses without usage data');
  assert.equal(doc.spec.layouts.spoke.phone, undefined, 'no phone layout without device data');
});

test('tuned document needs a proposal and writes nothing', () => {
  const ctx = loadCoach();
  assert.equal(ctx.hiveSkinCoachTunedDocument(null, {}), null);
  const before = JSON.stringify(ctx.storage._s);
  ctx.hiveSkinCoachTunedDocument(ctx.hiveSkinCoachPropose({}, phoneCostSignals()), phoneCostSignals());
  assert.equal(JSON.stringify(ctx.storage._s), before, 'building a document is pure: no localStorage writes');
  assert.equal(ctx.window.__hiveSkinStudioPendingDraft, undefined, 'no handoff without the explicit action');
});

test('the Studio handoff is explicit and keeps signals local', () => {
  let imported = null;
  let opened = null;
  const ctx = loadCoach({
    openConfigDialog: (type, agent, tab) => { opened = tab; },
  });
  ctx.window.hiveSkinStudioImportDraft = (doc, meta) => { imported = { doc, meta }; };
  ctx.hiveSkinCoachSetProposal(ctx.hiveSkinCoachPropose({}, phoneCostSignals()));
  const doc = ctx.hiveSkinCoachPreviewInStudio();
  assert.ok(doc, 'the handoff returns the document it handed over');
  assert.equal(imported.meta.source, 'coach');
  assert.equal(imported.doc.metadata.id, doc.metadata.id);
  assert.equal(opened, 'Appearance', 'the coach opens the Settings tab the Studio lives in');
  // The fallback path stashes the draft for the Studio's mount when the
  // Studio is not loaded yet.
  const late = loadCoach({ openConfigDialog: () => {} });
  late.hiveSkinCoachSetProposal(late.hiveSkinCoachPropose({}, phoneCostSignals()));
  late.hiveSkinCoachPreviewInStudio();
  assert.equal(late.window.__hiveSkinStudioPendingDraft.metadata.id, 'local/coach-tune');
});

test('apply still goes through the confirming writer only', () => {
  const ctx = loadCoach();
  ctx.window._lastStatus = { hiveId: 'hive-abc123' };
  const p = ctx.hiveSkinCoachPropose({}, phoneCostSignals());
  const applied = ctx.hiveSkinCoachApplyProposal(p);
  assert.equal(applied.skin, 'hive/contributor-minimal');
  assert.equal(ctx.storage.getItem('hive.skin.selected.hive-abc123'), 'hive/contributor-minimal');
  assert.equal(ctx.storage.getItem('hive.experience.density.hive-abc123'), 'compact');
});
