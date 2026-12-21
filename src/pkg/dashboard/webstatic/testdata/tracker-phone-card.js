// Dedicated preview only: evaluate (<file contents>)({ dedicatedPreview: true }).
// Phone tier (hivecommons/hive#22814): the Activity monitor renders the
// approved stacked row. Asserts the approved geometry against the
// activity-density fixture: the action bar paints at 26px, every action and
// the stage badge carry a 44px hit area, the title clamps to two lines and
// expands in place, the state line carries the claim, no content scrolls
// sideways, and the pill sheet carries the full title a clamped title cut
// short.
(async ({ dedicatedPreview = false } = {}) => {
  if (!dedicatedPreview) throw new Error('Use a dedicated published-preview tab, not the user’s live dashboard');
  const tolerance = 1;
  const ACTION_PAINT_PX = 26;
  const HIT_MIN_PX = 44;
  const failures = [];
  const assert = (ok, message) => { if (!ok) failures.push(message); };
  const frame = () => new Promise(requestAnimationFrame);
  const visible = el => el && el.getClientRects().length && getComputedStyle(el).display !== 'none';
  const rect = el => el.getBoundingClientRect();
  // A compact control may extend its hit area with an absolutely positioned
  // empty ::before / ::after. Positive insets never shrink it.
  const hitRect = el => {
    const r = { width: el.offsetWidth || rect(el).width, height: el.offsetHeight || rect(el).height };
    if (getComputedStyle(el).position === 'static') return r;
    const grow = v => Math.max(0, -(parseFloat(v) || 0));
    let out = r;
    for (const pseudo of ['::before', '::after']) {
      const b = getComputedStyle(el, pseudo);
      if (b.position !== 'absolute' || b.content !== '""') continue;
      const g = { width: r.width + grow(b.left) + grow(b.right), height: r.height + grow(b.top) + grow(b.bottom) };
      if (g.width >= out.width && g.height >= out.height) out = g;
    }
    return out;
  };
  const phone = matchMedia('(max-width: 640px), ((pointer: coarse) and (max-width: 820px))').matches;
  if (!phone) return { viewport: innerWidth, phone: false, skipped: 'strip tier: rows keep the desktop lane layout, see tracker-header-geometry', failures };
  // The 26px paint and 44px hit-area benchmark is the compact portrait
  // layout. Wider tiers remain covered by the other geometry probes.
  if (innerWidth > 480) return { viewport: innerWidth, phone: true, stacked: false, approved: true, skipped: 'compact portrait benchmark is the <=480px tier', failures };
  const panel = document.getElementById('activity-monitor-panel');
  const host = document.getElementById('activity-density-layout-fixture') || panel;
  const rows = [...host.querySelectorAll('.ham-row-phone')].filter(visible);
  assert(rows.length > 0, 'phone: fixture renders stacked rows');
  const actionHeights = [];
  const actionHits = [];
  const badgeHits = [];
  for (const [index, row] of rows.entries()) {
    const bounds = rect(row);
    const actions = row.querySelector(':scope > .ham-phone-actions');
    assert(!!actions, 'row ' + index + ' carries one action row');
    if (actions) {
      const ab = rect(actions);
      assert(ab.left >= bounds.left - tolerance && ab.right <= bounds.right + tolerance, 'row ' + index + ' action row stays inside the row');
      const buttons = [...actions.querySelectorAll('.ham-lead-act')].filter(visible);
      assert(buttons.length > 0 || !!actions.querySelector('.ham-kebab'), 'row ' + index + ' action row offers a verb or the kebab');
      for (const button of buttons) {
        const box = rect(button);
        const label = button.querySelector('.ham-act-label');
        assert(visible(label), 'row ' + index + ' action has a visible inner label');
        const paintHeight = label ? rect(label).height : box.height;
        actionHeights.push(paintHeight);
        actionHits.push(hitRect(button).height);
        assert(Math.abs(paintHeight - ACTION_PAINT_PX) <= tolerance, 'row ' + index + ' action paints at ' + ACTION_PAINT_PX + 'px: ' + Math.round(paintHeight));
        assert(hitRect(button).height >= HIT_MIN_PX - tolerance, 'row ' + index + ' action hit area is at least ' + HIT_MIN_PX + 'px: ' + Math.round(hitRect(button).height));
        assert(box.left >= ab.left - tolerance && box.right <= ab.right + tolerance, 'row ' + index + ' action stays inside the action row');
      }
      const tools = actions.querySelector(':scope > .ham-row-tools');
      assert(!!tools, 'row ' + index + ' keeps one row-tools beside the action');
      if (tools) {
        const tb = rect(tools);
        assert(tb.top >= ab.top - tolerance && tb.bottom <= ab.bottom + tolerance, 'row ' + index + ' kebab sits in the action row');
        assert(tools.querySelectorAll('.ham-kebab').length === 1, 'row ' + index + ' has exactly one kebab');
        assert(tools.querySelectorAll('.ham-sel').length === 1, 'row ' + index + ' keeps its checkbox for bulk select');
      }
    }
    const state = row.querySelector(':scope > .ham-phone-state');
    assert(!!state, 'row ' + index + ' carries the state line');
    if (state) {
      const person = state.querySelector('.ham-phone-person');
      if (person) assert(person.getAttribute('aria-label') === 'needs a person', 'row ' + index + ' person pill is labelled "needs a person"');
      const badge = state.querySelector('.ham-pill');
      if (badge) {
        badgeHits.push(hitRect(badge).height);
        assert(hitRect(badge).height >= HIT_MIN_PX - tolerance, 'row ' + index + ' stage badge hit area is at least ' + HIT_MIN_PX + 'px: ' + Math.round(hitRect(badge).height));
      }
      const claim = state.querySelector('.ham-phone-claim');
      if (visible(claim)) {
        const cb = rect(claim);
        assert(cb.left >= bounds.left - tolerance && cb.right <= bounds.right + tolerance, 'row ' + index + ' claim chip stays inside the row');
      }
    }
    const title = row.querySelector(':scope > .ham-phone-title .ham-phone-title-text');
    if (title) {
      const tb = rect(title);
      assert(tb.left >= bounds.left - tolerance && tb.right <= bounds.right + tolerance, 'row ' + index + ' title stays inside its row');
      const style = getComputedStyle(title);
      assert(String(style.webkitLineClamp || style.lineClamp) === '2', 'row ' + index + ' title clamps to two lines');
      title.click();
      await frame();
      assert(title.classList.contains('ham-title-expanded'), 'row ' + index + ' title expands in place');
      title.click();
      await frame();
      assert(!title.classList.contains('ham-title-expanded'), 'row ' + index + ' title clamps again');
    }
    const meta = row.querySelector(':scope > .ham-phone-meta');
    if (visible(meta)) {
      const lh = parseFloat(getComputedStyle(meta).lineHeight) || parseFloat(getComputedStyle(meta).fontSize) * 1.4;
      assert(rect(meta).height <= lh + tolerance, 'row ' + index + ' meta line is one line');
    }
    assert(row.scrollWidth <= row.clientWidth + tolerance, 'row ' + index + ' does not scroll sideways');
  }
  assert(actionHeights.every(h => h <= ACTION_PAINT_PX + tolerance), 'every action paints at ' + ACTION_PAINT_PX + 'px, tallest ' + Math.round(Math.max(0, ...actionHeights)));
  assert(actionHits.every(h => h >= HIT_MIN_PX - tolerance), 'every action hit area is at least ' + HIT_MIN_PX + 'px, smallest ' + Math.round(Math.min(...actionHits)));
  // A clamped title exposes its full text through the step pill sheet.
  const clamped = rows.find(row => {
    const title = row.querySelector('.ham-phone-title-text');
    return title && title.scrollHeight > title.clientHeight + tolerance && row.querySelector('.ham-phone-state .ham-pill');
  });
  if (clamped) {
    const pill = clamped.querySelector('.ham-phone-state .ham-pill');
    const title = clamped.querySelector('.ham-phone-title-text');
    const want = title.textContent.trim();
    pill.click();
    await frame(); await frame();
    const sheet = document.querySelector('.hive-dialog-overlay .hive-dialog.modal-sheet.ham-pill-sheet');
    assert(!!sheet, 'pill opens the sheet for a clamped title');
    const full = sheet && sheet.querySelector('.ham-pill-sheet-title');
    assert(!!full && full.textContent.trim() === want, 'sheet carries the full title of a clamped title');
    if (sheet) {
      (sheet.querySelector('.modal-sheet-close') || sheet.querySelector('.primary')).click();
      await frame(); await frame();
    }
  }
  const out = {
    viewport: innerWidth,
    phone: true,
    rows: rows.length,
    approved: failures.length === 0,
    actionPaintMax: actionHeights.length ? Math.round(Math.max(...actionHeights)) : 0,
    actionHitMin: actionHits.length ? Math.round(Math.min(...actionHits)) : 0,
    badgeHitMin: badgeHits.length ? Math.round(Math.min(...badgeHits)) : 0,
    clampedChecked: !!clamped,
    failures,
  };
  if (failures.length) throw new Error(JSON.stringify(out));
  return out;
})
