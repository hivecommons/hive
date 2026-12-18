'use strict';

// Per-relay budget declaration (hivecommons/hive#25051 H20, design:
// docs/rfc-24999-local-model-and-budget.md). `hivectl hives relay edit
// --budget-kind/--monthly-cap` projects HIVE_CONTRIBUTOR_BUDGET_KIND and
// HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD into the relay's environment. The
// relay has no price table, so hivectl writes the month's estimated spend to
// budget-state.json beside the relay status file and the relay only compares.

const fs = require('fs');
const path = require('path');

const BUDGET_KIND_SUBSCRIPTION = 'subscription';
const BUDGET_KIND_PAY_PER_USE = 'pay_per_use';
const BUDGET_KIND_LOCAL = 'local';
const BUDGET_KINDS = [BUDGET_KIND_SUBSCRIPTION, BUDGET_KIND_PAY_PER_USE, BUDGET_KIND_LOCAL];
const BUDGET_HOLD_REASON = 'budget_hold';
const BUDGET_STATE_FILE = 'budget-state.json';

function parseBudget(env = process.env) {
  const rawKind = (env.HIVE_CONTRIBUTOR_BUDGET_KIND || '').trim().toLowerCase();
  const kind = BUDGET_KINDS.includes(rawKind) ? rawKind : BUDGET_KIND_SUBSCRIPTION;
  const cap = Number(env.HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD);
  const monthlyCapUsd = kind === BUDGET_KIND_PAY_PER_USE && Number.isFinite(cap) && cap > 0 ? cap : 0;
  return { kind, monthlyCapUsd };
}

// A pay_per_use or local relay has no subscription window to read, so a missing
// reading is not a reason to hold. A real reading still decides.
function budgetAdmitsUnprovisioned(budget) {
  return budget.kind === BUDGET_KIND_PAY_PER_USE || budget.kind === BUDGET_KIND_LOCAL;
}

function monthKey(date) {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}`;
}

// budgetCapReached is true when a cap is set and the current month's spend,
// as hivectl last recorded it, has reached it. A missing, unreadable or
// other-month state is no spend: the hold lifts at the start of a new month.
function budgetCapReached(budget, configDir, now = new Date()) {
  if (!(budget.monthlyCapUsd > 0)) return false;
  let state;
  try {
    state = JSON.parse(fs.readFileSync(path.join(configDir, BUDGET_STATE_FILE), 'utf8'));
  } catch (_) {
    return false;
  }
  if (!state || state.month !== monthKey(now)) return false;
  const spend = Number(state.spend_usd);
  return Number.isFinite(spend) && spend >= budget.monthlyCapUsd;
}

module.exports = {
  BUDGET_HOLD_REASON, BUDGET_KINDS, BUDGET_STATE_FILE,
  parseBudget, budgetAdmitsUnprovisioned, budgetCapReached,
};
