// Scenarios for the ACMM level-change confirm dialog and its pack preflight
// (webstatic/acmm_preflight_test.go, #20526). They reuse the Settings search
// harness: the real applyACMMPack / hiveConfirm / dialog code is pulled out of
// the shipped index.html and run against its DOM shim with a stubbed fetch.
//
// Usage: node acmm_preflight_scenarios.js <index.html> <scenario>
'use strict';
const h = require('./settings_search_harness.js');

const CLASSIFIER = {
  id: 'ioscan-classifier',
  reason: 'L5 needs a model endpoint for the input classifier. Without one, kicks that carry untrusted text are withheld. <b>x</b>',
  settings: 'Settings → Security → Input Defense',
  anchor: '#settings/ioscan.classifier.backend',
};
const REVIEWER = {
  id: 'trajectory-reviewer',
  reason: 'Trajectory Review is on but has no reviewer endpoint.',
  settings: 'Settings → Features → Trajectory Review',
  anchor: '#settings/governor.trajectory.endpoint',
};

// setup wires the stubs every scenario needs and returns the recorded calls.
function setup(preflight, level) {
  level = level || 5;
  const calls = [];
  const toasts = [];
  h.document.body.insertAdjacentHTML('beforeend', '<div id="acmm-overlay" class="acmm-overlay"><div id="acmm-apply-error"></div></div>');
  h.define('_acmmPacks', [{ level: 5, name: 'Semi-Autonomous', agentCount: 4 }, { level: 6, name: 'Fully Autonomous', agentCount: 5 }]);
  h.define('showACMMLoading', () => {});
  h.define('hideACMMLoading', () => {});
  h.define('noteStatusMutation', () => {});
  h.define('_inceptionAuthHeaders', () => ({ 'Content-Type': 'application/json' }));
  h.define('showToast', (msg, kind) => { toasts.push({ msg: String(msg), kind: kind || '' }); });
  h.define('fetch', (url, opts) => {
    const method = (opts && opts.method) || 'GET';
    calls.push({ method, url: String(url), body: opts && opts.body ? String(opts.body) : '' });
    let status = 200;
    let body = {};
    if (/\/preflight$/.test(url)) {
      if (preflight === null) status = 500;
      else body = preflight;
    } else if (/\/apply$/.test(url)) {
      body = { level, created: [], skipped: [] };
    } else if (url === '/api/config/governor/security') {
      body = { ioscanClassifierFailMode: 'open' };
    }
    return Promise.resolve({ ok: status < 400, status, json: async () => body });
  });
  return { calls, toasts };
}

async function settle() {
  for (let i = 0; i < 5; i++) await h.flush();
}

function dialog() {
  const overlay = h.document.querySelector('.hive-dialog-overlay');
  if (!overlay) return null;
  return {
    overlay,
    title: (overlay.querySelector('.hive-dialog-title') || { textContent: '' }).textContent,
    body: (overlay.querySelector('.hive-dialog-body') || { textContent: '' }).textContent,
    buttons: overlay.querySelectorAll('.hive-dialog-buttons button').map(b => b.textContent.trim()),
    items: overlay.querySelectorAll('.acmm-preflight-unmet li').map(li => li.textContent.trim()),
    setNow: overlay.querySelectorAll('.acmm-pf-set').map(b => b.getAttribute('data-anchor')),
    injected: overlay.querySelectorAll('.acmm-preflight-unmet b').length,
  };
}

function summary(d, rec, extra) {
  const out = Object.assign({
    open: !!d,
    title: d ? d.title : '',
    body: d ? d.body : '',
    buttons: d ? d.buttons : [],
    items: d ? d.items : [],
    setNow: d ? d.setNow : [],
    injected: d ? d.injected : 0,
  }, extra || {});
  out.calls = rec.calls;
  out.toasts = rec.toasts;
  out.hash = h.resolveName('location').hash;
  out.dialogClosed = !h.document.querySelector('.hive-dialog-overlay');
  return out;
}

// clickAndRun opens the dialog, records it, clicks selector and lets the
// apply finish.
async function clickAndRun(preflight, selector, level) {
  const rec = setup(preflight, level);
  const done = h.call('applyACMMPack', level || 5);
  await settle();
  const d = dialog();
  const btn = d && d.overlay.querySelector(selector);
  if (btn) btn.click();
  await done;
  await settle();
  return summary(d, rec, { clicked: !!btn });
}

module.exports = {
  ready: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', requires: ['ioscan-classifier'], ready: true, unmet: [] }, '.primary'),
  readyWithNotes: () => clickAndRun({ level: 5, ready: true, unmet: [], notes: ['scanner tier lacks workflows'] }, '.primary'),
  unmetWithNotes: () => clickAndRun({ level: 5, ready: false, unmet: [REVIEWER], notes: ['scanner tier lacks workflows'] }, '.acmm-pf-apply'),
  preflightFails: () => clickAndRun(null, '.primary'),
  unmetFailOpen: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', ready: false, unmet: [CLASSIFIER, REVIEWER] }, '.acmm-pf-failopen'),
  unmetApplyAnyway: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', ready: false, unmet: [CLASSIFIER] }, '.acmm-pf-apply'),
  unmetSetNow: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', ready: false, unmet: [CLASSIFIER, REVIEWER] }, '.acmm-pf-set'),
  unmetCancel: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', ready: false, unmet: [CLASSIFIER] }, '.cancel'),
  level6Unmet: () => clickAndRun({ level: 6, name: 'Fully Autonomous', ready: false, unmet: [CLASSIFIER, REVIEWER] }, '.acmm-pf-apply', 6),
  reviewerOnly: () => clickAndRun({ level: 5, name: 'Semi-Autonomous', ready: false, unmet: [REVIEWER] }, '.acmm-pf-apply'),
};

if (require.main === module) {
  const name = process.argv[3];
  if (!module.exports[name]) { console.error('unknown scenario ' + name); process.exit(2); }
  Promise.resolve(module.exports[name]()).then(out => {
    console.log(JSON.stringify(out));
  }, err => {
    console.error(err && err.stack || String(err));
    console.error('missing identifiers: ' + h.report.missing().join(', '));
    process.exit(1);
  });
}
