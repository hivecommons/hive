// Layout probe for the Activity monitor's "All labels" dialog and the two
// settings dialogs built on the same body (hivecommons/hive#27917). Serialized
// into the harness's isolated file:// page only, so it must stay
// self-contained.
//
// The body was a grid that shared its free height out over its rows: an empty
// band above the filter box and stage chips several times as tall as a label
// chip. The probe opens the real dialogs over mock rows and measures them.
// `keepOpen` leaves the labels dialog on screen for a screenshot.
export async function labelsDialogProbe({ dedicatedPreview = false, keepOpen = false, tolerancePx = 2 } = {}) {
  if (!dedicatedPreview) throw new Error('Labels dialog probe requires a dedicated preview page');
  const LABELS_ID = 'activity-monitor-labels-overlay';
  // The space between a dialog's body edge and its first row is padding only.
  const MAX_LEAD_PX = 48;
  const failures = [];
  const frames = async () => { for (let i = 0; i < 3; i++) await new Promise(requestAnimationFrame); };
  const box = el => el.getBoundingClientRect();
  const heights = els => els.map(el => Math.round(box(el).height * 10) / 10);
  const longName = 'do-not-merge/' + 'a-label-name-that-is-far-too-long-for-one-chip-'.repeat(4);
  const names = ['agent/guide', 'agent/outreach', 'agent/quality', 'agent/scanner', 'agent/strategist', 'approved', 'author/hive',
    'blocked', 'bug', 'ci-failure', 'community', 'dco', 'dependencies', 'documentation', 'enhancement', 'help wanted', 'hive/claimed-by-human',
    'hive/partially-addressed', 'hive/verified-open', 'hold', 'kind/bug', 'kind/design', 'kind/feature', 'lgtm', 'needs-human', 'needs-rebase',
    'partner', 'proposal', 'quality', 'roadmap', 'size/l', 'size/m', 'size/xl', 'size/xs', 'size/xxl', 'testing', 'triage/accepted', longName];
  _stageTracker = { items: names.map((name, i) => ({ repo: 'fixture/labels', kind: 'issue', number: i + 1, stage: 10, state: 'open',
    title: 'Mock row ' + (i + 1), url: 'https://example.invalid/labels/' + (i + 1), labels: [name, names[(i * 7) % names.length]] })) };

  hamFilter('labelsClear'); // the filter is kept per browser: start from none
  openStageTrackerLabelDialog();
  await frames();
  const overlay = document.getElementById(LABELS_ID);
  if (!overlay) return { failures: ['the labels dialog did not open'] };
  const dialog = overlay.querySelector('.ham-label-dialog');
  const input = overlay.querySelector('#activity-monitor-labels-q');
  const chips = selector => [...overlay.querySelectorAll(selector)];
  const stageChips = chips('.ham-stage-chip, .ham-your-turn-chip');
  const labelChips = chips('.ham-label-chip');
  if (!stageChips.length || labelChips.length !== names.length) failures.push('chips drawn: ' + stageChips.length + ' stages, ' + labelChips.length + ' of ' + names.length + ' labels');
  const all = heights([...stageChips, ...labelChips]);
  const stageChipHeight = Math.max(...heights(stageChips)), labelChipHeight = Math.max(...heights(labelChips));
  const spread = Math.max(...all) - Math.min(...all);
  if (spread > tolerancePx) failures.push('chip heights differ by ' + Math.round(spread) + 'px (tallest stage chip ' + stageChipHeight + ', tallest label chip ' + labelChipHeight + ')');
  const lead = box(input).top - box(overlay.querySelector('.config-header')).bottom;
  if (lead > MAX_LEAD_PX) failures.push('the filter box starts ' + Math.round(lead) + 'px under the title bar');
  const frame = box(dialog);
  if (frame.left < -tolerancePx || frame.right > innerWidth + tolerancePx || frame.top < -tolerancePx || frame.bottom > innerHeight + tolerancePx) failures.push('the dialog leaves the window');
  for (const el of chips('.ham-chip, .ham-count, .hv-btn, #activity-monitor-labels-q')) {
    if (box(el).right > frame.right + tolerancePx || box(el).left < frame.left - tolerancePx) failures.push('past the dialog edge: ' + el.textContent.slice(0, 40));
  }
  const long = labelChips.find(el => el.dataset.arg1 === longName);
  if (long && !long.title.includes(longName)) failures.push('a shortened label must keep its full name in the title');

  // Pressing a chip selects it, counts it and keeps the keyboard on it.
  const press = labelChips.find(el => el.dataset.arg1 === 'kind/bug');
  if (press) {
    press.focus({ preventScroll: true });
    press.click();
    await frames();
    const now = chips('.ham-label-chip').find(el => el.dataset.arg1 === 'kind/bug');
    if (now?.getAttribute('aria-pressed') !== 'true') failures.push('pressing a label chip did not select it');
    if (document.activeElement !== now) failures.push('pressing a label chip lost the keyboard focus');
    if (!overlay.querySelector('.ham-count').textContent.endsWith('1 selected')) failures.push('the count does not say 1 selected');
    if (!keepOpen) { hamFilter('labelsClear'); await frames(); }
  }
  const result = { stageChipHeight, labelChipHeight, lead: Math.round(lead),
    dialog: { width: Math.round(frame.width), height: Math.round(frame.height) } };
  if (keepOpen) return { ...result, failures };

  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await frames();
  if (document.getElementById(LABELS_ID)) { failures.push('Escape did not close the labels dialog'); closeStageTrackerLabelDialog(); }

  for (const [id, open, close] of [
    ['activity-monitor-settings-overlay', openStageTrackerSettings, closeStageTrackerSettings],
    ['overview-chart-settings-overlay', openOverviewChartSettings, closeOverviewChartSettings],
  ]) {
    open();
    await frames();
    const body = document.querySelector('#' + id + ' .overview-settings-body');
    const first = body?.firstElementChild;
    if (!first) failures.push('#' + id + ' drew nothing');
    else if (box(first).top - box(body).top > MAX_LEAD_PX) failures.push('#' + id + ' starts ' + Math.round(box(first).top - box(body).top) + 'px under its title bar');
    close();
  }
  return { ...result, failures };
}
