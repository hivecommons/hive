// The presence indicator on the Activity Monitor's waiting-on pill
// (hivecommons/hive#15051): a row waiting on a person draws who it waits on —
// the chevrons' person glyph for a human, the robot head for a contributor's
// hive with a state dot beside it: online (dot), offline (square) or not
// registered (hollow ring) — and the title says what the hive does next
// (wait / adopt at …). The helpers are lifted
// out of index.html so this runs against the shipped source; the fixtures
// are the live /api/stage-tracker shape with the new `presence` field.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const src = [
  pick(/function agentNowAgo\(ms\) \{[\s\S]*?\n    \}\n/, 'agentNowAgo'),
  pick(/function stageTrackerAdoptionTip\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptionTip'),
  pick(/function stageTrackerAdoptOffered\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptOffered'),
  pick(/const STAGE_TRACKER_ADOPT_LABEL = [^\n]*\n/, 'STAGE_TRACKER_ADOPT_LABEL'),
  pick(/function stageTrackerTakeoverAdoptNowOffered\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerTakeoverAdoptNowOffered'),
  pick(/function stageTrackerAdoptNowOffered\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptNowOffered'),
  pick(/const STAGE_TRACKER_ADOPTION_QUEUED_CHIP = [^\n]*\n/, 'STAGE_TRACKER_ADOPTION_QUEUED_CHIP'),
  pick(/function stageTrackerAdoptionQueued\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptionQueued'),
  pick(/function stageTrackerAdoptionChipText\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptionChipText'),
  pick(/function stageTrackerAdoptionChipHtml\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerAdoptionChipHtml'),
  pick(/const STAGE_TRACKER_ICONS = \{[\s\S]*?\n    \};\n/, 'STAGE_TRACKER_ICONS'),
  pick(/function stageTrackerIcon\(key, cls, label\) \{[\s\S]*?\n    \}\n/, 'stageTrackerIcon'),
  pick(/const STAGE_TRACKER_PRESENCE_STATES = \[[^\n]*\];/, 'STAGE_TRACKER_PRESENCE_STATES'),
  pick(/const STAGE_TRACKER_PRESENCE_WORDS = \{[^\n]*\};/, 'STAGE_TRACKER_PRESENCE_WORDS'),
  pick(/function stageTrackerPresenceOf\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceOf'),
  pick(/function stageTrackerPresenceGone\(p, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceGone'),
  pick(/function stageTrackerPresenceAdoptAt\(p, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceAdoptAt'),
  pick(/function stageTrackerPresenceTip\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceTip'),
  pick(/function stageTrackerPresenceAria\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceAria'),
  pick(/function stageTrackerPresenceDotHtml\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceDotHtml'),
  pick(/function stageTrackerPresenceInPillHtml\(item, text\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceInPillHtml'),
  pick(/function stageTrackerPresenceChipText\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceChipText'),
  pick(/function stageTrackerPresenceChipHtml\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerPresenceChipHtml'),
  pick(/const STAGE_TRACKER_REWORK_WORDS = [^\n]*\n/, 'STAGE_TRACKER_REWORK_WORDS'),
  pick(/function stageTrackerReworkOf\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReworkOf'),
  pick(/function stageTrackerReworkWord\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReworkWord'),
  pick(/const STAGE_TRACKER_REWORK_OWED_BY_HIVE = [^\n]*\n/, 'STAGE_TRACKER_REWORK_OWED_BY_HIVE'),
  pick(/function stageTrackerReReviewOwedByHive\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReReviewOwedByHive'),
  pick(/function stageTrackerReReviewWord\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReReviewWord'),
  pick(/function stageTrackerHiveReviewerChipText\(item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerHiveReviewerChipText'),
  pick(/function stageTrackerReworkSuffix\(text, item\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReworkSuffix'),
  pick(/function stageTrackerReworkTip\(item, nowMs\) \{[\s\S]*?\n    \}\n/, 'stageTrackerReworkTip'),
].join('\n');

// The clock the tooltips are rendered against, and the stubs the lifted
// helpers lean on (HTML escaping, the display-time-zone clock).
const NOW = Date.parse('2026-10-28T14:32:00Z');
const stubs = `
  const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  const agentNowClockTime = (ms) => new Date(ms).toISOString().slice(11, 16) + ' UTC';
  const stageTrackerDecisionOf = () => null;
  Date.now = () => ${NOW};
`;
const api = new Function(stubs + src + `; return { of: stageTrackerPresenceOf, tip: stageTrackerPresenceTip, aria: stageTrackerPresenceAria, dot: stageTrackerPresenceDotHtml,
  inPill: stageTrackerPresenceInPillHtml, chipText: stageTrackerPresenceChipText, chip: stageTrackerPresenceChipHtml, adoptionChip: stageTrackerAdoptionChipHtml, adoptionChipText: stageTrackerAdoptionChipText, reworkTip: stageTrackerReworkTip, icons: STAGE_TRACKER_ICONS };`)();
// Collapse an inline SVG's body so the surrounding markup can be matched exactly.
const flat = (h) => h.replace(/<svg ([^>]*)>[\s\S]*?<\/svg>/g, '<svg $1></svg>');

const iso = ms => new Date(ms).toISOString();
const MIN = 60000, HOUR = 60 * MIN;

// hivecommons/hive#14989 as the tracker emits it with @Danathar's clanker connected.
const online14989 = { repo: 'hivecommons/hive', number: 14989, kind: 'pr', stage: 71, author: 'Danathar', author_kind: 'clanker',
  presence: { login: 'Danathar', state: 'online', kind: 'clanker', since: iso(NOW - 3 * HOUR), last_seen: iso(NOW - 2 * MIN), next: 'wait' } };
// hivecommons/hive#14524 at 072, nudged, @hanthor's clanker gone 26h, adoption due in 38m.
const offline14524 = { repo: 'hivecommons/hive', number: 14524, kind: 'pr', stage: 72, author: 'hanthor', author_kind: 'clanker',
  adoption: { author: 'hanthor', due: false, since: iso(NOW - 26 * HOUR), nudges: 2, author_online: false, author_registered: true, policy: 'adopt', text: 'waiting on @hanthor (offline 26h, 2 nudges)' },
  presence: { login: 'hanthor', state: 'offline', kind: 'clanker', since: iso(NOW - 26 * HOUR), last_seen: iso(NOW - 26 * HOUR), next: 'adopt', adopt_at: iso(NOW + 38 * MIN) } };
// A human's PR at 071: nobody's clanker to wait for.
const human = { repo: 'hivecommons/hive', number: 15000, kind: 'pr', stage: 71, author: 'zoe', author_kind: 'human',
  presence: { login: 'zoe', state: 'unknown', kind: 'human', since: iso(NOW - 40 * MIN), next: 'wait' } };

test('online clanker: robot head + filled dot, "hive is waiting for them", last seen in words', () => {
  assert.strictEqual(api.tip(online14989, NOW), "Waiting on @Danathar's clanker (online, last seen 2 min ago) — hive is waiting for them");
  const dot = api.dot(online14989, NOW);
  assert.match(dot, /class="ham-presence ham-presence-online ham-presence-clanker"/);
  assert.ok(dot.includes(api.icons.clanker), 'draws the robot head');
  assert.match(flat(dot), /<svg class="ham-ico ham-presence-ico"[^>]*aria-hidden="true"><\/svg><i class="ham-presence-dot"><\/i><\/span>$/);
  assert.match(dot, /role="img"/);
  assert.match(dot, /aria-label="@Danathar: clanker online — hive is waiting for them"/);
  assert.match(dot, /data-ham-presence="online"/);
  // The online grace still projects an adopt-at: the tooltip says so after the wait.
  const graced = Object.assign({}, online14989, { presence: Object.assign({}, online14989.presence, { adopt_at: iso(NOW + 2 * HOUR) }) });
  assert.strictEqual(api.tip(graced, NOW), "Waiting on @Danathar's clanker (online, last seen 2 min ago) — hive is waiting for them; adopts at 16:32 UTC (in 2h) if nothing moves");
});

test('offline clanker: filled square, offline span, adopt-at clock with countdown', () => {
  assert.strictEqual(api.tip(offline14524, NOW), "Waiting on @hanthor's clanker (offline 26h) — hive will adopt at 15:10 UTC (in 38m)");
  assert.match(api.dot(offline14524, NOW), /ham-presence-offline/);
  assert.match(api.dot(offline14524, NOW), /aria-label="@hanthor: clanker offline — hive will adopt at 15:10 UTC \(in 38m\)"/);
  // Past due.
  const due = Object.assign({}, offline14524, { presence: Object.assign({}, offline14524.presence, { adopt_at: iso(NOW - MIN) }) });
  assert.strictEqual(api.tip(due, NOW), "Waiting on @hanthor's clanker (offline 26h) — hive will adopt due now");
  // Held (maintainer_policy ask): no adopt_at, next=wait — the dot does not promise an adoption the text denies.
  const held = Object.assign({}, offline14524, { presence: Object.assign({}, offline14524.presence, { next: 'wait', adopt_at: '' }) });
  assert.strictEqual(api.tip(held, NOW), "Waiting on @hanthor's clanker (offline 26h) — hive is waiting for them");
  // Long absences read in days.
  const days = Object.assign({}, offline14524, { presence: Object.assign({}, offline14524.presence, { since: iso(NOW - 80 * HOUR), last_seen: iso(NOW - 80 * HOUR) }) });
  assert.match(api.tip(days, NOW), /offline 3d\) — /);
});

test('human: the person glyph and the handle only — no dot, no "(human · no clanker)" qualifier', () => {
  assert.strictEqual(api.tip(human, NOW), 'Waiting on @zoe (human) — human availability is unknown; waiting for a human reply');
  const dot = api.dot(human, NOW);
  assert.match(dot, /class="ham-presence ham-presence-unknown ham-presence-human"/);
  assert.ok(dot.includes(api.icons.human), 'draws the chevrons\' person glyph');
  assert.ok(!dot.includes(api.icons.clanker), 'never the robot head');
  assert.ok(!dot.includes('ham-presence-dot'), 'a human carries no state dot');
  assert.match(dot, /aria-label="@zoe: human — human availability is unknown; waiting for a human reply"/);
  assert.strictEqual(api.chipText(human), 'waiting on @zoe to push', "a person's own PR says what the hive waits for");
  const chip = api.chip(human);
  assert.match(chip, /^<span class="ham-badge ham-badge-waiting" title="Waiting on @zoe \(human\) — human availability is unknown; waiting for a human reply" aria-label="Waiting on @zoe \(human\) — human availability is unknown; waiting for a human reply">/);
  assert.match(flat(chip), /waiting on <span class="ham-presence ham-presence-unknown ham-presence-human"[^>]*><svg [^>]*><\/svg><\/span>@zoe to push<\/span>$/);
  assert.ok(!chip.includes('no clanker'));
  // An unregistered clanker (another hive's PR) is unknown too — robot head + hollow ring — and adoption's clock runs.
  const foreign = { presence: { login: 'bot-x', state: 'unknown', kind: 'clanker', since: iso(NOW - 10 * MIN), next: 'adopt', adopt_at: iso(NOW + 5 * MIN) } };
  assert.strictEqual(api.tip(foreign, NOW), "Waiting on @bot-x's clanker (not registered here) — hive will adopt at 14:37 UTC (in 5m)");
  assert.match(flat(api.dot(foreign, NOW)), /class="ham-presence ham-presence-unknown ham-presence-clanker"[^>]*><svg [^>]*><\/svg><i class="ham-presence-dot"><\/i><\/span>$/);
});

test('the indicator sits inside the adoption pill just before the @login and its line joins the tooltip', () => {
  const chip = api.adoptionChip(offline14524);
  assert.match(chip, /^<span class="ham-badge ham-badge-adoption" title="waiting on @hanthor \(offline 26h, 2 nudges\) · Waiting on @hanthor's clanker \(offline 26h\) — hive will adopt at 15:10 UTC \(in 38m\)"/);
  assert.match(chip, /aria-label="Adoption — waiting on @hanthor \(offline 26h, 2 nudges\) · Waiting on @hanthor's clanker \(offline 26h\)/);
  assert.match(flat(chip), />waiting on <span class="ham-presence ham-presence-offline ham-presence-clanker"[^>]*><svg [^>]*><\/svg><i class="ham-presence-dot"><\/i><\/span>@hanthor<\/span>$/);
  // A 071 row has no adoption line: the muted waiting pill carries the dot instead, never both.
  assert.strictEqual(api.chip(offline14524), '', 'no second pill beside the adoption one');
  assert.match(flat(api.chip(online14989)), /^<span class="ham-badge ham-badge-waiting" [^>]*>waiting on <span class="ham-presence ham-presence-online ham-presence-clanker"[^>]*><svg [^>]*><\/svg><i class="ham-presence-dot"><\/i><\/span>@Danathar<\/span>$/);
  // Text naming nobody gets the indicator in front.
  assert.match(flat(api.inPill(online14989, 'adopt?')), /^<span class="ham-presence ham-presence-online ham-presence-clanker"[^>]*><svg [^>]*><\/svg><i class="ham-presence-dot"><\/i><\/span>adopt\?$/);
});

test('rows without presence, or with a malformed one, render as before', () => {
  assert.strictEqual(api.of({ kind: 'pr' }), null);
  assert.strictEqual(api.of({ presence: {} }), null);
  assert.strictEqual(api.of({ presence: { state: 'online' } }), null, 'a login is required');
  assert.strictEqual(api.of(null), null);
  assert.strictEqual(api.tip({ kind: 'pr' }, NOW), '');
  assert.strictEqual(api.dot({}, NOW), '');
  assert.strictEqual(api.chip({ kind: 'pr', stage: 71 }), '');
  assert.strictEqual(api.inPill({}, 'waiting on @x'), 'waiting on @x');
  // Unknown words fall back safely.
  const odd = api.of({ presence: { login: 'q', state: 'asleep', kind: 'robot', next: 'later' } });
  assert.deepStrictEqual([odd.state, odd.kind, odd.next], ['unknown', 'human', 'wait']);
  // The adoption pill without presence is unchanged.
  const bare = { kind: 'pr', adoption: { author: 'hanthor', text: 'waiting on @hanthor (online, 1 nudge)' } };
  assert.strictEqual(api.adoptionChip(bare), '<span class="ham-badge ham-badge-adoption" title="waiting on @hanthor (online, 1 nudge)" aria-label="Adoption — waiting on @hanthor (online, 1 nudge)">waiting on @hanthor</span>');
});

test('human presence stays unknown even if old payload carries agent heartbeat, offline age or adopt-at', () => {
  for (const state of ['online', 'offline']) {
    for (const author_kind of ['human', 'clanker']) {
      const item = { ...human, author_kind, adoption: author_kind === 'clanker' ? { blocked_by: 'author-is-person' } : null,
        presence: { ...human.presence, state, kind: 'clanker',
          last_seen: iso(NOW - HOUR), next: 'adopt', adopt_at: iso(NOW + MIN) } };
      const p = api.of(item);
      assert.deepStrictEqual([p.state, p.kind, p.last_seen, p.next, p.adopt_at], ['unknown', 'human', '', 'wait', '']);
      assert.ok(p.since, 'known wait timestamp is action history, not availability');
      assert.match(api.tip(item, NOW), /human availability is unknown/);
      assert.doesNotMatch(api.tip(item, NOW), /online|offline|last seen|adopt/);
      assert.doesNotMatch(api.dot(item, NOW), /ham-presence-online|ham-presence-offline|ham-presence-dot/);
    }
  }
});

test('style ratchet: the indicator uses classes and tokens, no inline styles; reduced motion stills the breathe', () => {
  assert.ok(!/ham-presence[^\n]*style="/.test(html), 'no inline style on the indicator');
  assert.match(html, /\.ham-presence-online \{[^\n]*var\(--cue-decision\)/);
  assert.match(html, /\.ham-presence-offline \{[^\n]*var\(--status-error\)/);
  assert.match(html, /\.ham-presence-unknown \.ham-presence-dot \{[^\n]*border: var\(--line-width\) solid var\(--text-faint\)[^\n]*background: transparent/);
  assert.match(html, /@media \(prefers-reduced-motion: reduce\) \{ \.ham-presence-online \.ham-presence-dot \{ animation: none; \} \}/);
});

// hivecommons/hive#16615: @thatguywob (a clanker) pushed d88928e after the
// ask; every check on it is green and no findings stand against it. The
// re-review is the HIVE reviewer's to deliver — the pill must not say the
// hive waits on the clanker.
const head16615 = 'd88928e16f21ab6e653e5d06f137926bc0db1c0d';
const pushed16615 = { repo: 'hivecommons/hive', number: 16615, kind: 'pr', stage: 72, head: head16615, author: 'thatguywob', author_kind: 'clanker',
  adoption: { author: 'thatguywob', due: false, since: iso(NOW - 4 * MIN), nudges: 1, author_online: false, author_registered: true, policy: 'adopt', text: 'waiting on @thatguywob (offline 4m, 1 nudge)' },
  presence: { login: 'thatguywob', state: 'offline', kind: 'clanker', since: iso(NOW - 4 * MIN), last_seen: iso(NOW - 10 * MIN), next: 'adopt', adopt_at: iso(NOW + 11 * MIN) },
  rework: { state: 'pushed', actor: 'thatguywob', requested_at: iso(NOW - 4 * MIN), since: iso(NOW - 3 * MIN), evidence: 'commit', head: head16615, owed_by: 'hive-reviewer' },
  ci_activity: { head: head16615, state: 'passing', caption: 'CI green' },
  review_activity: { head: head16615, state: 'unknown', perspectives_done: 0, perspectives_total: 5 } };

test('#16615: a pushed, green head waits on the hive reviewer, not the clanker that pushed it', () => {
  assert.strictEqual(api.adoptionChipText(pushed16615), 'waiting on 🐝 hive reviewer · re-review of d88928e');
  assert.strictEqual(api.chipText(pushed16615), 'waiting on 🐝 hive reviewer · re-review of d88928e');
  const chip = api.adoptionChip(pushed16615);
  assert.match(chip, />waiting on 🐝 hive reviewer · re-review of d88928e</, 'pill text as rendered');
  assert.doesNotMatch(chip, /ham-presence-dot|@thatguywob · re-review/, 'no author presence glyph, no author attribution on the pill');
  assert.match(api.reworkTip(pushed16615, NOW), /@thatguywob pushed a new head .* · hive reviewer owes the re-review of d88928e$/);
  // Older servers without owed_by: the same answer from the activities.
  const legacy = { ...pushed16615, rework: { ...pushed16615.rework, owed_by: undefined } };
  assert.strictEqual(api.adoptionChipText(legacy), 'waiting on 🐝 hive reviewer · re-review of d88928e');
});

test('#16615: the author keeps the pill only when the pushed head asks them for something', () => {
  const owes = (extra) => api.adoptionChipText({ ...pushed16615, rework: { ...pushed16615.rework, owed_by: undefined }, ...extra });
  assert.strictEqual(owes({ ci_activity: { head: head16615, state: 'failing' } }), 'waiting on @thatguywob · re-review pending', 'red CI on the pushed head is theirs to fix');
  assert.strictEqual(owes({ review_activity: { head: head16615, state: 'changes_requested' } }), 'waiting on @thatguywob · re-review pending', 'findings on the pushed head are theirs');
  assert.strictEqual(owes({ reason: 'conflicting' }), 'waiting on @thatguywob · re-review pending', 'a conflict nobody rebases is theirs');
  assert.strictEqual(owes({ reason: 'conflicting', rebase: { attempt: 1, max: 2 } }), 'waiting on 🐝 hive reviewer · re-review of d88928e', 'the hive rebasing it is the hive\'s move');
  assert.strictEqual(api.adoptionChipText({ ...pushed16615, rework: { ...pushed16615.rework, owed_by: 'author' } }), 'waiting on @thatguywob · re-review pending', 'the server\'s word wins over the activities');
  assert.strictEqual(api.adoptionChipText({ ...pushed16615, rework: { ...pushed16615.rework, owed_by: undefined, state: 'acknowledged' } }), 'waiting on @thatguywob · acknowledged', 'before the push the author owes the rework');
  const authorChip = api.adoptionChip({ ...pushed16615, rework: { ...pushed16615.rework, owed_by: undefined }, ci_activity: { head: head16615, state: 'failing' } });
  assert.match(authorChip, /ham-presence-dot/, 'the author pill keeps its presence glyph');
});
