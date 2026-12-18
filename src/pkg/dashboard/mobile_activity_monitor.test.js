// Phone/tablet Activity Monitor invariants (#mobile): every row kind draws
// the phone form, the painted verb carries an ellipsizable inner label, and
// the desktop lead pill's markup is wrapped only inside the phone bar.
// Browser-free: the shipped functions run in a vm with the same stubs the
// other renderer harnesses use.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
// Balanced-brace extraction of one top-level function declaration.
function fn(source, name) {
  const start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name);
  let i = source.indexOf('{', start), depth = 0;
  for (; i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}
const esc = value => String(value).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));

function load(overrides) {
  const rowSource = read('tracker-row-render');
  const phoneSource = read('tracker-row-phone');
  const base = {
    esc, Date, Number, Object, Array, String, Math, JSON,
    Boolean, RegExp, Set, Map, Promise, Error, parseInt, parseFloat, isFinite, isNaN, encodeURIComponent, decodeURIComponent, Symbol, Infinity, NaN, undefined,
    document: { getElementById: () => null, querySelector: () => null, addEventListener() {}, readyState: 'complete' },
    window: {},
    STAGE_TRACKER_PATH: [0, 10, 20, 30, 50, 80],
    STAGE_TRACKER_TERMINAL: 110,
    STAGE_TRACKER_LINKED_GLYPH: '<span class="ham-linked-ico">↳</span>',
    STAGE_TRACKER_SOFT_LINK_TIP: 'soft link',
    STAGE_TRACKER_PHONE_HIVE_HAS_IT: 'Hive has it',
    STAGE_TRACKER_PHONE_CLAIM_PREFIX: 'claimed by',
    STAGE_TRACKER_PHONE_CLAIM_MINUTE_MS: 60000,
    STAGE_TRACKER_PHONE_CLAIM_HOUR_MIN: 60,
    STAGE_TRACKER_PHONE_CLAIM_DAY_HOURS: 24,
    stageTrackerPhoneLayout: () => true,
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerCueClasses: () => '',
    stageTrackerTitleHtml: title => '<span class="ham-title">' + esc(title) + '</span>',
    stageTrackerRepoChipHtml: () => '<button class="ham-repo-chip">hive</button>',
    stageTrackerBasePillHtml: () => '',
    stageTrackerIcon: (kind, cls) => '<svg class="' + (cls || '') + '"></svg>',
    stageTrackerRefOf: it => 'o/r#' + it.number,
    stageTrackerTooltip: () => 'tip',
    stageTrackerLinkedSorted: () => [],
    stageTrackerLinkedRiding: () => null,
    stageTrackerPRIssueSlot: () => ({ number: 1, url: '#', title: '' }),
    stageTrackerRowToolsHtml: () => '<span class="ham-row-tools"><button class="ham-sel"></button><button class="ham-kebab">⋯</button></span>',
    stageTrackerHeadColsHtml: (prs, lead, tools, key, title) => lead + tools + title,
    stageTrackerChipsHtml: () => '',
    stageTrackerLeadButtonHtml: () => '',
    stageTrackerSinceHtml: () => '<span class="ham-since">2m</span>',
    stageTrackerStripItems: () => '',
    stageTrackerPillHtml: () => '',
    stageTrackerMoveAttrs: () => '',
    stageTrackerRowPRKeys: () => '',
    stageTrackerTrainKey: () => '',
    stageTrackerPreparationMark: () => {},
    stageTrackerWorkflowOf: () => null,
    stageTrackerHumanContextHtml: () => '',
    stageTrackerNoteTakenCtx: (ctx) => ctx,
    hamNotesCtx: () => ({}),
    stageTrackerHumanGateHtml: () => '',
    stageTrackerCurrentStageHtml: () => '',
    stageTrackerPreparationCommentHtml: () => '',
    stageTrackerExecutionHtml: () => '',
    stageTrackerReviewNotesHtml: () => '',
    stageTrackerNotesPanelHtml: () => '',
    stageTrackerTrainRowClass: () => ' ham-train ham-train-k3',
    stageTrackerPreparationRowClass: () => ' ham-preparation-member',
    stageTrackerActedBadgeHtml: () => '',
    stageTrackerProducerBadgeHtml: () => '',
    stageTrackerGateWaitingHtml: () => '',
    stageTrackerNotesButtonHtml: () => '',
    stageTrackerPreparationNodeHtml: () => '',
    stageTrackerSplitTitleTag: text => ({ tag: '', text }),
  };
  Object.assign(base, overrides || {});
  // Any helper the row renderer reaches but this test does not care about
  // resolves to a no-op instead of a ReferenceError, so the harness stays
  // pinned to behaviour rather than to the renderer's full surface.
  const global = new Proxy(base, {
    has: () => true,
    get: (target, key) => {
      if (key in target) return target[key];
      if (typeof key !== 'string') return undefined;
      if (/^[A-Z][A-Z0-9_]*$/.test(key)) return '';
      return () => '';
    },
    set: (target, key, value) => { target[key] = value; return true; },
  });
  const ctx = vm.createContext(global);
  vm.runInContext([fn(phoneSource, 'stageTrackerPhoneActionsHtml'), fn(phoneSource, 'stageTrackerPhoneActionLabels'), fn(phoneSource, 'stageTrackerPhoneRowHtml'), fn(rowSource, 'stageTrackerRowHtml')].join('\n'), ctx);
  return ctx;
}

const prepItem = { kind: 'issue', repo: 'hivecommons/hive', number: 25131, title: 'Relay test: re-stamp the session', url: 'https://x/25131', stage: 40, stage_since: new Date(0).toISOString() };

test('a preparation-train member row draws the phone form, not desktop markup', () => {
  const ctx = load();
  const row = ctx.stageTrackerRowHtml(prepItem, [], { nowMs: 1, repoChips: {} });
  assert.match(row, /class="ham-row ham-row-phone/, 'train/connector rows must not fall back to the desktop grid: ' + row.slice(0, 200));
  assert.match(row, /ham-preparation-member/, 'the preparation classes still ride the phone row');
  assert.match(row, /ham-phone-actions/, 'the phone action row is present');
  assert.doesNotMatch(row, /class="ham-row-head"/, 'the desktop head must not be drawn on a phone');
});

test('gate verbs and fallback pills carry an inner label so the 44px slop is never clipped', () => {
  const ctx = load({
    stageTrackerHumanGateReasons: () => [{ id: 'r' }],
    stageTrackerHumanGateVerbs: () => [{ id: 'decide:approve', label: 'Approve' }],
    stageTrackerGateAccepts: () => true,
    stageTrackerHumanGateVerbState: () => ({ enabled: true, why: '' }),
  });
  const gated = ctx.stageTrackerPhoneActionsHtml({ repo: 'o/r', kind: 'pr', number: 1 }, {}, 1, [], '');
  assert.match(gated, /class="ham-lead-act ham-act-primary"[^>]*><span class="ham-act-label">Approve<\/span><\/button>/);
  const plain = load({ stageTrackerHumanGateReasons: () => [] });
  const fallback = plain.stageTrackerPhoneActionsHtml({ repo: 'o/r', kind: 'pr', number: 1 }, {}, 1, [], '<button type="button" class="ham-lead-act ham-act-primary" data-ham-act="merge">Merge now ▸</button>');
  assert.match(fallback, /<span class="ham-act-label">Merge now ▸<\/span><\/button>/, 'the desktop pill label moves into an inner span on a phone');
  assert.equal(plain.stageTrackerPhoneActionLabels('<button class="ham-lead-act"><span class="ham-act-label">X</span></button>'), '<button class="ham-lead-act"><span class="ham-act-label">X</span></button>', 'wrapping is idempotent');
});

test('the phone row hides the bulk checkbox but selection mode reveals it', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/tracker.css'), 'utf8');
  assert.match(css, /#activity-monitor-section \.ham-row \.ham-sel, #activity-monitor-section \.ham-sub \.ham-sel \{ display: none; \}/);
  assert.match(css, /#activity-monitor-panel\.ham-select-mode[^}]*\.ham-sel \{ display: inline-flex; \}/);
});
