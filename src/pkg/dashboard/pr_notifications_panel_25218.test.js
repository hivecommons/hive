// Settings → Notifications → Operator PR notices (#25218): the request
// bodies the panel sends, the form row read-back, the audit-detail parser and
// the role-gated rendering. The module is loaded on its own with the browser
// globals it uses injected, so no index.html or DOM shim is involved.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-pr-notifications.js'), 'utf8');
const GOVERNOR = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-governor.js'), 'utf8');
const esc = s => String(s === undefined || s === null ? '' : s)
  .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const rank = { read: 1, 'read-write': 2, merger: 3, owner: 4 };
const win = { _hiveRole: 'owner' };

function load() {
  const names = [
    'renderPRNotificationsPanel', 'prnEventsBody', 'prnPrefsBody', 'prnDraftFromPrefs',
    'prnNormalizeDraft', 'prnCollectEvent', 'prnCollectEvents', 'prnParseAuditDetail',
    'prnNoticeRows', 'prnOwnerBlockHtml', 'prnMineBlockHtml', 'prnWatchedBlockHtml',
    'prnRecentBlockHtml', 'prnEventRowsHtml', 'prnList', 'prnOptionalNumber', 'prnRoleAtLeast'
  ];
  return new Function('window', 'dashboardRoleAtLeast', 'esc', 'settingHelpMark', 'formatDashboardDateTime',
    SRC + '\nreturn {' + names.join(',') + '};')(
    win,
    (role, tier) => (rank[role] || 0) >= (rank[tier] || 0),
    esc,
    (page, anchor, label) => '?' + label,
    v => String(v)
  );
}

// A row that answers exactly the selectors prnCollectEvent uses.
function fakeRow(eventName, spec) {
  const one = (spec && spec.one) || {};
  const many = (spec && spec.many) || {};
  const fieldOf = sel => {
    const m = /data-prn-field="([^"]+)"/.exec(sel);
    return m ? m[1] : '';
  };
  return {
    getAttribute: k => (k === 'data-event' ? eventName : null),
    querySelector: sel => one[fieldOf(sel)] || null,
    querySelectorAll: sel => many[fieldOf(sel)] || []
  };
}

function input(value, checked, dataValue) {
  return { value: value, checked: !!checked, getAttribute: k => (k === 'data-value' ? dataValue : null) };
}

test('owner body sends numbers, drops empty boxes and dedupes channels', () => {
  const api = load();
  const body = api.prnEventsBody({
    enabled: true,
    settleWindowSeconds: '90',
    burstThreshold: '',
    burstPeriodSeconds: '-1',
    allowedChannels: ['slack', 'ntfy', 'slack', '']
  });
  assert.deepStrictEqual(body, {
    enabled: true,
    settleWindowSeconds: 90,
    burstPeriodSeconds: -1,
    allowedChannels: ['slack', 'ntfy']
  });
  assert.ok(!('burstThreshold' in body), 'an empty box leaves the stored value alone');
  assert.deepStrictEqual(api.prnEventsBody({ enabled: 0, allowedChannels: [] }), { enabled: false, allowedChannels: [] });
});

test('prefs body round-trips the payload the server just answered', () => {
  const api = load();
  const payload = {
    user: 'ops',
    events: {
      merged: {
        enabled: true, digest: true,
        channels: [{ kind: 'ntfy', name: '' }, { kind: 'email_digest', name: '' }],
        repos: ['acme/hive'], stages: ['needs-decision'], authors: ['alice'], authorKinds: ['person', 'hive']
      },
      stalled: { enabled: false, digest: false, channels: [], repos: [], stages: [], authors: [], authorKinds: [] }
    },
    options: { events: [], channels: [], allowedChannels: ['ntfy', 'slack'], stages: [], authorKinds: [], repos: [] }
  };
  const body = api.prnPrefsBody(api.prnDraftFromPrefs(payload));
  assert.deepStrictEqual(body.events.merged, {
    enabled: true,
    digest: true,
    channels: [{ kind: 'ntfy' }, { kind: 'email_digest' }],
    repos: ['acme/hive'],
    stages: ['needs-decision'],
    authors: ['alice'],
    authorKinds: ['person', 'hive']
  });
  // Every event the vocabulary knows is present, so a save cannot drop one.
  assert.deepStrictEqual(Object.keys(body.events).sort(), [
    'closed', 'merged', 'needs_decision', 'ready_for_human_merge', 'sent_back', 'stalled'
  ]);
  assert.deepStrictEqual(body.events.stalled, {
    enabled: false, digest: false, channels: [], repos: [], stages: [], authors: [], authorKinds: []
  });
});

test('an event row reads back its checks and comma/newline filter fields', () => {
  const api = load();
  const row = fakeRow('merged', {
    one: {
      enabled: input('on', true),
      digest: input('on', false),
      repos: input('acme/hive, acme/docs\nacme/site'),
      stages: input('needs-decision, needs-decision'),
      authors: input(' alice , bob ')
    },
    many: {
      channel: [
        input('ntfy', true, 'ntfy'),
        input('slack', true, 'slack'),
        input('discord', false, 'discord')
      ],
      'author-kind': [input('person', false, 'person'), input('hive', true, 'hive')]
    }
  });
  assert.deepStrictEqual(api.prnCollectEvent(row), {
    enabled: true,
    digest: false,
    channels: ['ntfy', 'slack'],
    repos: ['acme/hive', 'acme/docs', 'acme/site'],
    stages: ['needs-decision'],
    authors: ['alice', 'bob'],
    authorKinds: ['hive']
  });
  // Copy-to-all reads every row keyed by its data-event.
  const rows = [row, fakeRow('closed', { one: { enabled: input('on', false) } })];
  const drafts = api.prnCollectEvents(rows);
  assert.deepStrictEqual(Object.keys(drafts), ['merged', 'closed']);
  assert.strictEqual(drafts.closed.enabled, false);
});

test('role gating: the owner block only carries controls for an owner', () => {
  const api = load();
  const pe = {
    enabled: true, settleWindowSeconds: 300, burstThreshold: 5, burstPeriodSeconds: 120,
    allowedChannels: ['ntfy'], knownChannels: ['ntfy', 'slack', 'discord', 'push', 'email_digest']
  };
  const owner = api.prnOwnerBlockHtml(pe, true);
  assert.ok(owner.includes('id="prn-owner-enabled"'));
  assert.ok(owner.includes('data-action="prnSaveOwner"'));
  assert.ok(owner.includes('data-prn-field="owner-channel" data-value="ntfy" checked'));
  const reader = api.prnOwnerBlockHtml(pe, false);
  assert.ok(!reader.includes('prnSaveOwner'), 'non-owner gets no save action');
  assert.ok(!reader.includes('data-prn-field="owner-channel"'), 'non-owner gets no channel controls');
  assert.match(reader, /Only the hive owner/);
});

test('role gating: my notifications, watches and recent notices follow the tier', () => {
  const api = load();
  const prefs = {
    events: { merged: { enabled: true, digest: false, channels: [{ kind: 'ntfy' }], repos: [], stages: [], authors: [], authorKinds: [] } },
    options: { allowedChannels: ['ntfy', 'slack'], channels: ['ntfy', 'slack', 'discord'], stages: ['needs-decision'], authorKinds: ['person'], repos: ['acme/hive'] }
  };
  win._hiveRole = 'read-write';
  const mine = api.prnMineBlockHtml(prefs, true);
  assert.ok(mine.includes('data-action="prnSavePrefs"'));
  assert.ok(mine.includes('data-action="prnCopyEvent" data-arg0="merged"'));
  assert.ok(mine.includes('No filters = only PRs I watch.'));
  assert.ok(mine.includes('data-value="slack"'), 'offers an allowed channel');
  assert.ok(!mine.includes('data-value="discord"'), 'never offers a channel the owner disallowed');
  const mineRead = api.prnMineBlockHtml(prefs, false);
  assert.ok(!mineRead.includes('prnSavePrefs') && !mineRead.includes('prnCopyEvent'));
  assert.match(mineRead, /Read-write role required/);

  const watchedWrite = api.prnWatchedBlockHtml(['acme/hive#42'], true);
  assert.ok(watchedWrite.includes('data-action="prnUnwatch" data-arg0="acme/hive#42"'));
  assert.ok(!api.prnWatchedBlockHtml(['acme/hive#42'], false).includes('prnUnwatch'));

  assert.match(api.prnRecentBlockHtml([], false), /Read-write role required/);
  win._hiveRole = 'read';
  const shell = api.renderPRNotificationsPanel();
  assert.ok(!shell.includes('prnSavePrefs') && !shell.includes('prnSaveOwner'));
  assert.match(shell, /Read-write role required to choose your own PR notifications/);
  win._hiveRole = 'owner';
  assert.ok(api.renderPRNotificationsPanel().includes('id="prn-owner-block"'));
});

test('watch rows escape a hostile repository key', () => {
  const api = load();
  const html = api.prnWatchedBlockHtml(['<img src=x onerror=alert(1)>#1'], true);
  assert.ok(!html.includes('<img'));
  assert.ok(html.includes('&lt;img'));
});

test('audit detail parsing keeps a comma inside the free-text detail', () => {
  const api = load();
  const detail = 'channel=ntfy, detail=sent to 2 people, then timed out, event=merged, number=42, reason=scope, repo=acme/hive, transition=merged, user=ops';
  assert.deepStrictEqual(api.prnParseAuditDetail(detail), {
    channel: 'ntfy',
    detail: 'sent to 2 people, then timed out',
    event: 'merged',
    number: '42',
    reason: 'scope',
    repo: 'acme/hive',
    transition: 'merged',
    user: 'ops'
  });
});

test('recent notices show sent versus suppressed and why', () => {
  const api = load();
  const rows = api.prnNoticeRows([
    { ts: '2026-12-18T10:00:00Z', action: 'notify_pr_sent', detail: 'channel=ntfy, event=merged, number=42, repo=acme/hive, user=ops' },
    { ts: '2026-12-18T09:00:00Z', action: 'notify_pr_suppressed', detail: 'channel=slack, event=stalled, number=7, reason=settle, repo=acme/hive, user=ops' },
    { ts: '2026-12-18T08:00:00Z', action: 'config_pr_prefs', detail: 'section=notifications.pr_prefs' }
  ]);
  assert.strictEqual(rows.length, 2, 'non-notice audit rows are not listed');
  assert.strictEqual(rows[0].sent, true);
  assert.strictEqual(rows[0].pr, 'acme/hive#42');
  assert.strictEqual(rows[1].sent, false);
  assert.strictEqual(rows[1].reason, 'settle');
  const html = api.prnRecentBlockHtml([
    { ts: '2026-12-18T09:00:00Z', action: 'notify_pr_suppressed', detail: 'reason=settle, repo=acme/hive, number=7' }
  ], true);
  assert.match(html, /suppressed · settle/);
});

test('the built dashboard script carries the panel and the governor appends it', () => {
  assert.ok(GOVERNOR.includes('${renderPRNotificationsPanel()}'), 'renderGovNotifications must append the panel');
  const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(html.includes('function renderPRNotificationsPanel()'), 'generated index.html is stale');
  assert.ok(html.includes('No filters = only PRs I watch.'));
});
