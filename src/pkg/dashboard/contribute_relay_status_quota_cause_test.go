package dashboard

import "testing"

// relay-status.json says why it has no quota percentage, so a client can tell a
// signed-out AI tool from a reading that is on its way and from one that cannot
// be read.
//
// The test takes the relay's real readContributorQuotaReading, relayQuotaStatus
// and quotaWindowAppliesToModel out of bin/contributor-relay.js and runs them
// under node on a reading file it controls.

const quotaCauseStubs = `
let BACKEND = 'agy';
let MODEL = 'gemini-3-pro';
let QUOTA_GUARD_MODE = 'ask';
let file = null;
let marker = false;
let stale = false;
let relayQuotaStatusCache = null;
const RELAY_QUOTA_STATUS_CACHE_MS = 5000;
const QUOTA_READING_JSON = '';
const QUOTA_READING_FILE = '';
const QUOTA_POOL_DIR = '';
const quotaBackendSupported = true;
const fs = { existsSync: () => file !== null, readFileSync: () => file };
const quotaDefaultPublishedReadingFile = () => 'reading.json';
const quotaDefaultPublisherMarkerFile = () => 'publisher.json';
const quotaPublisherMarkerFresh = () => marker;
const warnQuotaGuardAwaitingPublisherOnce = () => {};
const warnQuotaGuardDeadPublisherReadingOnce = () => {};
const contributorQuotaReadingWithFreshness = (reading) => stale ? { ...reading, state: 'stale' } : reading;
const quotaWindowScope = require('./lib/quota-window-scope.js');
const quotaWindowReserve = () => 20;
`

const quotaCauseCases = `
const gemini = { id: 'gemini-weekly', kind: 'weekly', pct_remaining: 55 };
const reading = (fields) => JSON.stringify({ limits: [], ...fields });
// [name, changed settings, state, cause, left_percent]
const cases = [
  ['a good reading', { file: reading({ state: 'available', limits: [gemini] }) }, 'available', null, 55],
  ['an older reading kept after a rate limit', { file: reading({ state: 'available', cause: 'rate_limited', limits: [gemini] }) }, 'available', null, 55],
  ['signed out', { file: reading({ state: 'unknown', cause: 'no_credentials' }) }, 'unknown', 'no_credentials', null],
  ['the probe ran out of time', { file: reading({ state: 'unknown', cause: 'timeout' }) }, 'unknown', 'timeout', null],
  ['no reading yet', {}, 'unknown', 'awaiting_first_reading', null],
  ['a half-written reading', { file: '{' }, 'unknown', 'unreadable', null],
  ['a cause that is not a word', { file: reading({ state: 'unknown', cause: 'Visit https://example.com' }) }, 'unknown', 'unreadable', null],
  ['a stale reading', { file: reading({ state: 'available', limits: [gemini] }), stale: true }, 'stale', 'stale', null],
  ['only the other model family has windows', { file: reading({ state: 'available', limits: [gemini] }), MODEL: 'claude-opus-5-5' }, 'available', 'no_window_for_model', null],
  ['a window without a percentage', { file: reading({ state: 'available', limits: [{ id: 'gemini-weekly', kind: 'weekly' }] }) }, 'available', 'unreadable', null],
  ['an API-key login', { file: reading({ state: 'available', cause: 'api_key_login', auth_mode: 'api_key' }) }, 'available', 'api_key_login', null],
  ['no publisher on this machine', { marker: false }, 'unprovisioned', 'no_reading_source', null],
  ['the quota guard is off', { QUOTA_GUARD_MODE: 'off' }, 'unprovisioned', 'guard_off', null],
];
let wrong = 0;
for (const [name, set, state, cause, left] of cases) {
  file = set.file ?? null;
  marker = set.marker ?? true;
  stale = set.stale ?? false;
  MODEL = set.MODEL ?? 'gemini-3-pro';
  QUOTA_GUARD_MODE = set.QUOTA_GUARD_MODE ?? 'ask';
  relayQuotaStatusCache = null;
  const got = relayQuotaStatus();
  if (got.state === state && got.cause === cause && got.left_percent === left) continue;
  wrong++;
  console.log(name + ': state=' + got.state + ' cause=' + got.cause + ' left_percent=' + got.left_percent + ', want state=' + state + ' cause=' + cause + ' left_percent=' + left);
}
process.exit(wrong ? 1 : 0);
`

func TestRelayStatusSaysWhyThereIsNoQuotaPercent(t *testing.T) {
	quotaScopeRunRelayJS(t,
		[]string{"quotaWindowAppliesToModel", "readContributorQuotaReading", "relayQuotaStatus"},
		quotaCauseStubs, quotaCauseCases,
		"the quota in relay-status.json does not say why it has no percentage")
}
