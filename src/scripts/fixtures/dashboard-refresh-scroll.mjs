// Invented Activity monitor data that is different on every refresh, for
// dashboard-refresh-scroll.mjs. Seeded, so a failure repeats.
const STAGES = [['Open', 0], ['Actionable', 10], ['Claimed', 20], ['PR in progress', 70], ['CI', 50], ['Review', 50], ['Merge queue', 80]];
const ISSUE_STAGES = 3; // the first three are an issue's
const REPOS = ['acme/api', 'acme/web', 'acme/docs'];
const ROWS = 140;
const SEED = 7;
const DAY_MS = 86400000;
const ASKS = 'The reviewer wants your sign-off.';
const ASKS_LONG = 'The reviewer wants your sign-off, and says so at some length on this one row of the list.';
const HEALTH_MORE = ' (security 6, outside contributor 1, choice 2, merge is yours 2, only you can do 3, still parked 14) · Waiting on something else 3 · Stuck 0 · and one more part, so that the line wraps on a laptop';

function random(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6D2B79F5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export function refreshBoard() {
  const r = random(SEED), pick = n => Math.floor(r() * n);
  const started = Date.now();
  let next = 1000;
  const stageFor = kind => STAGES[kind === 'pr' ? ISSUE_STAGES + pick(STAGES.length - ISSUE_STAGES) : pick(ISSUE_STAGES)];
  const ask = (item, on, why) => {
    Object.assign(item.simple, { needs_decision: on, approve: on ? 'decide:approve' : undefined, why: on ? why : '' });
    item.simple.outcome.state = on ? 'asks' : 'moving';
  };
  const setStage = (item, [stage, number]) => {
    Object.assign(item, { stage: number });
    Object.assign(item.simple, { stage, fact: stage === 'CI' || stage === 'Review' ? pick(5) + '/5' : '' });
  };
  const make = () => {
    const number = next++, kind = r() < 0.55 ? 'pr' : 'issue';
    const at = new Date(started - Math.floor(r() * 20 * DAY_MS)).toISOString();
    const item = {
      repo: REPOS[pick(REPOS.length)], number, kind, title: 'Synthetic item ' + number + ' with a longer title'.repeat(pick(4)),
      url: 'https://example.invalid/' + number, author: 'octocat', author_kind: 'clanker', labels: ['size/s'], modifiers: [],
      created_at: at, updated_at: at, stage_since: at, simple: { outcome: { line: 'Synthetic line ' + number } },
    };
    if (kind === 'pr') Object.assign(item, { head: 'head-' + number, base_ref: 'main' });
    setStage(item, stageFor(kind));
    ask(item, r() < 0.18, ASKS);
    return item;
  };
  const items = Array.from({ length: ROWS }, make);
  const keyOf = item => `${item.repo}/${item.kind}#${item.number}`;
  const board = {
    long: false, only: 0, starting: false, down: false,
    // The rows the last change touched itself.
    changed: new Set(),
    add(n) { for (let i = 0; i < n; i++) items.splice(pick(items.length), 0, make()); },
    remove(n) { for (let i = 0; i < n; i++) items.splice(pick(items.length), 1); },
    move(n) { for (let i = 0; i < n; i++) { const item = items[pick(items.length)]; board.changed.add(keyOf(item)); setStage(item, stageFor(item.kind)); } },
    resize() { for (const item of items) if (r() < 0.25) { board.changed.add(keyOf(item)); ask(item, !item.simple.needs_decision, ASKS_LONG); } },
    payload() {
      if (board.starting) return { status: 'initializing' };
      const shown = board.only ? items.slice(0, Math.max(0, board.only)) : items;
      return {
        generated_at: new Date().toISOString(), source: 'live', cache_ttl_s: 30, hive_id: 'fixture', stages: [], items: shown, settings: { view: 'simple' },
        open_issues: shown.filter(i => i.kind === 'issue').length, open_prs: shown.filter(i => i.kind === 'pr').length,
        health: { line: `Moving ${shown.length} · Waiting for you ${shown.length % 9}${board.long ? HEALTH_MORE : ''}` },
      };
    },
  };
  return board;
}

// A status frame with that many agents, which the left menu lists.
export function statusFrame(seq, agents) {
  const now = new Date().toISOString();
  return {
    timestamp: now, statusSeq: seq, statusInstance: 'fixture', hiveId: 'fixture', repos: [], governor: { mode: 'busy' },
    agents: Array.from({ length: agents }, (_, i) => ({ name: 'agent-' + i, displayName: 'agent ' + i, state: 'running', enabled: true, mode: 'scanner', cli: 'copilot', model: 'model', lastActivity: now, liveSummary: 'line\n'.repeat(1 + (i % 4)) })),
  };
}
