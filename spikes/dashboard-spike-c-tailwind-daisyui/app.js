const STAGE_LABELS = {
  0: 'On hold',
  15: 'Triage',
  20: 'Actionable',
  40: 'PR in progress',
  50: 'CI',
  60: 'Review',
  70: 'Rework',
  71: 'Author wait',
  72: 'Fixer wait',
  74: 'Prep unverified',
  80: 'Merge gate',
  85: 'Needs decision',
  90: 'Manual merge',
};

const state = {
  rows: [],
  filter: 'all',
  density: 'compact',
  tab: 'activity',
  theme: 'light',
  agent: {
    name: 'scanner',
    displayName: 'scanner',
    paused: false,
    busy: 'idle',
    cli: 'claude',
    model: 'claude-sonnet-5',
    interval: '5m',
    nextKick: 'in 3m',
    lastAction: 'Triaged #16420 (lane split mismatch)',
    lastActionAt: '2m ago',
  },
};

const elements = {
  accountButton: document.querySelector('#account-button'),
  accountDialog: document.querySelector('#account-dialog'),
  activityList: document.querySelector('#activity-list'),
  activitySection: document.querySelector('#activity-monitor-section'),
  activitySummary: document.querySelector('#activity-summary'),
  agentCard: document.querySelector('#agent-card'),
  agentsSection: document.querySelector('#agents-section'),
  detailActions: document.querySelector('#detail-actions'),
  detailDialog: document.querySelector('#detail-dialog'),
  detailQuestion: document.querySelector('#detail-question'),
  detailTitle: document.querySelector('#detail-title'),
  fixtureStatus: document.querySelector('#fixture-status'),
  moreDialog: document.querySelector('#more-dialog'),
  navWaitingCount: document.querySelector('#nav-waiting-count'),
  themeButton: document.querySelector('#theme-button'),
  themeIcon: document.querySelector('#theme-icon'),
  waitingButton: document.querySelector('#waiting-button'),
  waitingCount: document.querySelector('#waiting-count'),
};

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function button(text, className, action, values = {}) {
  const node = element('button', className, text);
  node.type = 'button';
  node.dataset.action = action;
  for (const [key, value] of Object.entries(values)) node.dataset[key] = value;
  return node;
}

function stageLabel(stage) {
  return STAGE_LABELS[stage] || `Stage ${stage}`;
}

function decisionFor(row) {
  if (row.decision_needed && !row.decision_needed.resolved) {
    return { item: row, decision: row.decision_needed };
  }
  for (const pr of row.linked_prs || []) {
    if (pr.decision_needed && !pr.decision_needed.resolved) {
      return { item: pr, decision: pr.decision_needed };
    }
  }
  return null;
}

function rowNeedsPerson(row) {
  return Boolean(row.manual_merge || row.operator_action_count > 0 || decisionFor(row));
}

function waitingCount() {
  return state.rows.filter(rowNeedsPerson).length;
}

function filteredRows() {
  return state.rows.filter((row) => {
    if (state.filter === 'waiting') return rowNeedsPerson(row);
    if (state.filter === 'prs') return row.kind === 'pr' || Boolean(row.linked_prs?.length);
    if (state.filter === 'issues') return row.kind === 'issue';
    return true;
  });
}

function setStatus(message) {
  elements.fixtureStatus.textContent = message;
}

function renderAgent() {
  elements.agentCard.replaceChildren();
  const body = element('div', 'card-body p-4 gap-3');
  const header = element('div', 'flex min-w-0 items-start justify-between gap-3');
  const identity = element('div', 'flex min-w-0 items-center gap-2');
  identity.append(
    element('span', state.agent.paused ? 'badge badge-error badge-xs' : 'badge badge-success badge-xs', ''),
    element('span', 'truncate font-semibold', `🔭 ${state.agent.displayName}`),
    element('span', 'badge badge-ghost badge-sm', 'sandboxed'),
  );
  header.append(
    identity,
    element(
      'span',
      state.agent.paused ? 'badge badge-error' : 'badge badge-success',
      state.agent.paused ? 'Paused' : 'Idle',
    ),
  );

  const facts = element('div', 'grid grid-cols-2 gap-2 text-xs');
  const cliFact = element('div', 'min-w-0 rounded-box bg-base-200 p-2');
  cliFact.append(
    element('div', 'text-base-content/60', 'CLI / Model'),
    element('div', 'truncate font-medium', `${state.agent.cli} · ${state.agent.model}`),
  );
  const kickFact = element('div', 'min-w-0 rounded-box bg-base-200 p-2');
  kickFact.append(
    element('div', 'text-base-content/60', 'Next kick'),
    element('div', 'truncate font-medium', state.agent.paused ? 'paused' : `${state.agent.nextKick} (${state.agent.interval})`),
  );
  facts.append(cliFact, kickFact);

  const pause = button(
    state.agent.paused ? '▶ Resume' : '⏸ Pause',
    state.agent.paused ? 'btn btn-error min-h-11 w-full' : 'btn btn-outline min-h-11 w-full',
    'toggleAgent',
    { agent: state.agent.name, paused: String(state.agent.paused) },
  );
  pause.addEventListener('click', toggleAgent);

  body.append(
    header,
    facts,
    element('p', 'truncate text-xs text-base-content/65', `Last: ${state.agent.lastAction} · ${state.agent.lastActionAt}`),
    pause,
  );
  elements.agentCard.append(body);
}

function renderDecision(row, decisionMatch) {
  const panel = element('div', 'rounded-box border border-warning/30 bg-warning/10 p-3');
  panel.append(
    element(
      'p',
      'text-sm font-semibold text-warning',
      `#${decisionMatch.item.number}: ${decisionMatch.decision.question}`,
    ),
  );
  const actions = element('div', 'mt-2 grid grid-cols-2 gap-2');
  const approve = button(
    'Approve',
    'btn btn-primary min-h-11',
    'decideItem',
    { number: String(decisionMatch.item.number), decision: 'decide:approve' },
  );
  approve.addEventListener('click', () => decideItem(row, decisionMatch.item, 'Approve'));
  const options = button(
    'Options…',
    'btn btn-outline min-h-11',
    'openItemDetail',
    { number: String(row.number) },
  );
  options.addEventListener('click', () => openDetail(row));
  actions.append(approve, options);
  panel.append(actions);
  return panel;
}

function renderActivity() {
  elements.activityList.replaceChildren();
  const rows = filteredRows();
  elements.activitySummary.textContent = `Showing ${rows.length} of ${state.rows.length} fixture items`;
  elements.activitySection.dataset.hamDensity = state.density;

  for (const row of rows) {
    const card = element('article', 'card border border-base-300 bg-base-100 shadow-sm');
    const body = element('div', state.density === 'comfortable' ? 'card-body gap-3 p-4' : 'card-body gap-2 p-3');
    const header = element('div', 'flex min-w-0 items-center justify-between gap-2');
    const identity = element('div', 'flex min-w-0 items-center gap-2');
    identity.append(
      element('span', 'badge badge-ghost badge-sm', row.repo.split('/')[1] || row.repo),
      element('span', 'shrink-0 text-xs font-semibold text-base-content/65', `#${row.number}`),
    );
    const decisionMatch = decisionFor(row);
    header.append(
      identity,
      element(
        'span',
        decisionMatch ? 'badge badge-warning badge-sm' : 'badge badge-ghost badge-sm',
        decisionMatch ? 'Needs decision' : row.manual_merge ? 'Manual merge' : stageLabel(row.stage),
      ),
    );
    body.append(
      header,
      element('p', state.density === 'comfortable' ? 'text-base font-medium leading-snug' : 'text-sm font-medium leading-snug', row.title),
    );

    if (row.linked_prs?.length) {
      const prs = element('div', 'flex flex-wrap gap-1.5');
      for (const pr of row.linked_prs) {
        prs.append(element('span', 'badge badge-outline badge-sm', `PR #${pr.number} · ${stageLabel(pr.stage)}`));
      }
      body.append(prs);
    }
    if (decisionMatch) body.append(renderDecision(row, decisionMatch));

    const footer = element('div', 'flex items-center justify-between gap-2');
    footer.append(
      element(
        'span',
        'truncate text-xs text-base-content/65',
        row.manual_merge
          ? 'Unblocked for manual merge'
          : row.operator_action_count
            ? 'Needs operator triage'
            : `${row.linked_prs?.length || 0} linked PRs`,
      ),
    );
    const inspect = button('Inspect', 'btn btn-ghost btn-sm min-h-11 shrink-0', 'openItemDetail', {
      number: String(row.number),
    });
    inspect.addEventListener('click', () => openDetail(row));
    footer.append(inspect);
    body.append(footer);
    card.append(body);
    elements.activityList.append(card);
  }
}

function renderCounts() {
  const count = waitingCount();
  elements.waitingCount.textContent = String(count);
  elements.navWaitingCount.textContent = String(count);
}

function renderControls() {
  for (const control of document.querySelectorAll('[data-action="hamFilter"]')) {
    control.classList.toggle('btn-primary', control.dataset.filter === state.filter);
  }
  for (const control of document.querySelectorAll('[data-action="hamDensitySet"]')) {
    control.classList.toggle('btn-primary', control.dataset.density === state.density);
  }
  for (const control of document.querySelectorAll('[data-action="switchPhoneTab"]')) {
    control.classList.toggle('btn-soft', control.dataset.tab === state.tab);
  }
}

function renderSections() {
  const showActivity = state.tab === 'activity' || state.tab === 'review';
  elements.activitySection.hidden = !showActivity;
  elements.agentsSection.hidden = state.tab === 'review' || state.tab === 'more';
  if (state.tab === 'agents') elements.activitySection.hidden = true;
}

function render() {
  renderAgent();
  renderActivity();
  renderCounts();
  renderControls();
  renderSections();
}

function toggleAgent() {
  state.agent.paused = !state.agent.paused;
  state.agent.busy = state.agent.paused ? 'paused' : 'idle';
  setStatus(state.agent.paused ? 'Mocked pause on scanner — no live action sent.' : 'Mocked resume on scanner — no live action sent.');
  renderAgent();
}

function decideItem(row, item, label) {
  const decisionMatch = decisionFor(row);
  if (!decisionMatch || decisionMatch.item !== item) return;
  decisionMatch.decision.resolved = label;
  setStatus(`Mocked decision "${label}" on ${row.repo}#${item.number} — no live action sent.`);
  render();
}

function openDetail(row) {
  const decisionMatch = decisionFor(row);
  elements.detailTitle.textContent = `${row.repo}#${row.number} — ${row.title}`;
  elements.detailQuestion.textContent = decisionMatch
    ? `${decisionMatch.decision.question} (mocked fixture; no live action will be sent)`
    : 'This item is available for inspection in the offline fixture.';
  elements.detailActions.replaceChildren();
  if (decisionMatch) {
    const approve = button('Approve & continue', 'btn btn-primary min-h-11 w-full', 'decideItem', {
      number: String(decisionMatch.item.number),
    });
    approve.addEventListener('click', () => {
      decideItem(row, decisionMatch.item, 'Approve & continue');
      elements.detailDialog.close();
    });
    elements.detailActions.append(approve);
  }
  elements.detailDialog.showModal();
}

function toggleTheme() {
  state.theme = state.theme === 'light' ? 'dark' : 'light';
  document.documentElement.dataset.theme = state.theme;
  elements.themeIcon.textContent = state.theme === 'light' ? '🌙' : '☀️';
  elements.themeButton.setAttribute(
    'aria-label',
    state.theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme',
  );
}

for (const control of document.querySelectorAll('[data-action="hamFilter"]')) {
  control.addEventListener('click', () => {
    state.filter = control.dataset.filter;
    state.tab = 'activity';
    render();
  });
}

for (const control of document.querySelectorAll('[data-action="hamDensitySet"]')) {
  control.addEventListener('click', () => {
    state.density = control.dataset.density;
    renderActivity();
    renderControls();
  });
}

for (const control of document.querySelectorAll('[data-action="switchPhoneTab"]')) {
  control.addEventListener('click', () => {
    if (control.dataset.tab === 'more') {
      elements.moreDialog.showModal();
      return;
    }
    state.tab = control.dataset.tab;
    if (state.tab === 'review') state.filter = 'waiting';
    else if (state.tab === 'activity') state.filter = 'all';
    render();
  });
}

elements.themeButton.addEventListener('click', toggleTheme);
elements.accountButton.addEventListener('click', () => elements.accountDialog.showModal());
document.querySelector('[data-action="returnToActivity"]').addEventListener('click', () => {
  state.tab = 'activity';
  state.filter = 'all';
  elements.moreDialog.close();
  render();
});
elements.waitingButton.addEventListener('click', () => {
  state.tab = 'review';
  state.filter = 'waiting';
  render();
  elements.activitySection.scrollIntoView({ block: 'start' });
});

const startedAt = performance.now();
fetch('./fixtures/tracker-activity-density.json')
  .then((response) => {
    if (!response.ok) throw new Error(`fixture request returned ${response.status}`);
    return response.json();
  })
  .then((fixture) => {
    state.rows = structuredClone(fixture.rows);
    render();
    const elapsed = Math.round(performance.now() - startedAt);
    setStatus(`Offline fixture loaded at ${fixture.clock}; ${state.rows.length} rows; first render ${elapsed} ms.`);
    document.documentElement.dataset.fixtureSha = '820a2b2e43dec1b16bee204dce1222ef07a93986bbe5a7d526e352b955d0e513';
  })
  .catch((error) => {
    setStatus(`Unable to load the offline fixture: ${error.message}. Serve this directory over HTTP.`);
    elements.fixtureStatus.classList.add('alert-error');
  });
