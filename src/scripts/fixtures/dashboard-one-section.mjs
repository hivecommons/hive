// Browser acceptance for the one-section-at-a-time layout
// (hivecommons/hive#27845). Serialized into the existing harness's isolated
// file:// Chrome page only, so it must stay self-contained. The page has been
// loaded with nothing chosen, which is this layout. Content is mock; the layout, the section
// switch, the history and every overlay are the page's own.
export async function oneSectionProbe({ dedicatedPreview = false } = {}) {
  if (!dedicatedPreview) throw new Error('One-section probe requires a dedicated preview page');
  const TOLERANCE_PX = 1.5;
  const MIN_SHARE = 0.4; // of the window, for the section
  const SCROLL_PX = 240;
  const FAR_PX = 1e6;
  const failures = [], root = document.documentElement;
  const frames = async (n = 3) => { for (let i = 0; i < n; i++) await new Promise(resolve => requestAnimationFrame(resolve)); };
  const fail = (when, what) => failures.push(when + ': ' + what);
  if (!root.classList.contains('hive-one-section')) return { failures: ['the layout is not on'] };
  const shown = () => [...document.querySelectorAll('#hive-dashboard-root > [data-dashboard-section]')].filter(el => el.getClientRects().length);
  const inWindow = async (el, when) => {
    await Promise.all(el.getAnimations().map(a => a.finished.catch(() => {}))); // a toast slides in
    const r = el.getBoundingClientRect();
    if (!(r.width > 0 && r.height > 0)) { fail(when, 'has no box'); return; }
    if (r.left < -TOLERANCE_PX || r.top < -TOLERANCE_PX || r.right > innerWidth + TOLERANCE_PX || r.bottom > innerHeight + TOLERANCE_PX) fail(when, 'leaves the window: ' + JSON.stringify(r.toJSON()));
    // The tooltip portal lets the pointer through: what is painted on top is asked with that off.
    el.style.setProperty('pointer-events', 'auto', 'important');
    const at = document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2);
    el.style.removeProperty('pointer-events');
    if (at !== el && !el.contains(at)) fail(when, 'is covered by ' + ((at && (at.id || at.className)) || 'nothing'));
  };

  // Every section the menu has: alone, filling the window, one scroll.
  const pages = oneSectionPages(), sizes = {};
  if (pages.length < 5) fail('menu', 'only ' + pages.join());
  // Text for a screen reader, as Governor's model rows and Customers have it, below the end of the screen.
  const deep = document.createElement('div');
  deep.style.height = 3 * innerHeight + 'px';
  deep.innerHTML = '<div style="height:100%"></div><span class="gov-pr-verdict-sr-only">mock</span>';
  for (const page of pages) {
    ocNavigate(page);
    await frames(2);
    (document.getElementById(root.getAttribute('data-one-section')) || document.body).appendChild(deep);
    const list = shown();
    const host = document.getElementById(root.getAttribute('data-one-section'));
    if (list.some(el => el !== host) || list.length > 1) { fail(page, 'on screen: ' + list.map(el => el.id).join()); continue; }
    const bar = document.getElementById('oc-topbar').getBoundingClientRect();
    const foot = document.getElementById('oc-bottom-bar');
    const end = foot.getClientRects().length ? foot.getBoundingClientRect().top : innerHeight;
    const box = list[0] ? list[0].getBoundingClientRect() : null;
    if (box) {
      sizes[page] = Math.round(box.height);
      if (box.top < bar.bottom - TOLERANCE_PX) fail(page, 'starts under the header');
      if (box.bottom > end + TOLERANCE_PX) fail(page, 'ends below the window: ' + Math.round(box.bottom) + ' > ' + Math.round(end));
      if (box.height < (end - bar.bottom) * MIN_SHARE) fail(page, 'is only ' + Math.round(box.height) + 'px high');
      const room = document.getElementById('hive-dashboard-root').clientWidth;
      if (box.width < room - TOLERANCE_PX) fail(page, 'is ' + Math.round(box.width) + 'px wide of ' + room);
      if (box.left < -TOLERANCE_PX || box.right > innerWidth + TOLERANCE_PX) fail(page, 'is wider than the window');
    } else if (document.getElementById('one-section-note').hidden) fail(page, 'shows nothing and does not say so');
    // By script too: a focus or a scrollIntoView() moves a window that is taller than the screen (#27995).
    window.scrollTo(0, FAR_PX);
    if (scrollY > 0) fail(page, 'the window scrolls ' + Math.round(scrollY) + 'px into blank space');
    window.scrollTo(0, 0);
    if ([...document.querySelectorAll('.sec-resize')].some(el => el.getClientRects().length)) fail(page, 'has a drag bar');
    if (location.hash !== '#section-' + page) fail(page, 'address is ' + location.hash);
    const marked = [...document.querySelectorAll('.oc-nav-item.active')].map(el => el.getAttribute('data-section')).join();
    if (marked !== page) fail(page, 'the left menu marks ' + (marked || 'nothing'));
  }
  deep.remove();
  // A section the skin or the view level hides leaves nothing of its menu row behind.
  const row = document.querySelector('.oc-nav-expandable[data-nav-expandable="inbox-section"]');
  row.querySelector('.oc-nav-item').classList.add('one-nav-off');
  if (row.getClientRects().length) fail('menu', 'a hidden entry leaves its disclosure button');
  row.querySelector('.oc-nav-item').classList.remove('one-nav-off');

  // Overview opens on its own content; the sections are in the left menu (#28178).
  ocNavigate('overview-section');
  await frames();
  if (document.querySelector('#one-overview nav, .one-tile')) fail('Overview', 'lists the sections');
  if (!document.getElementById('one-overview').getClientRects().length) fail('Overview', 'does not start with the health line');

  // The line that stands in for a section and the section are never both there, wherever a skin put them.
  const slow = document.getElementById('pr-throughput-section'), line = document.getElementById('one-section-note');
  if (pages.includes('pr-throughput-section')) {
    ocNavigate('pr-throughput-section');
    line.hidden = false;
    for (const hidden of [true, false]) {
      slow.hidden = hidden;
      if (slow.getClientRects().length > 0 === hidden || line.getClientRects().length > 0 !== hidden) fail('Throughput', 'the line and the section: hidden ' + hidden);
    }
    await frames();
  }

  // Its own scroll place: back returns to it, the menu goes to the top.
  const sec = document.getElementById('activity-monitor-section');
  ocNavigate('activity-monitor-section');
  const filler = document.createElement('div');
  filler.id = 'one-section-probe-filler';
  filler.style.height = innerHeight * 3 + 'px';
  sec.appendChild(filler);
  await frames();
  window.dispatchEvent(new WheelEvent('wheel', { deltaY: SCROLL_PX }));
  sec.scrollTop = SCROLL_PX;
  await frames();
  const left = sec.scrollTop;
  if (!(left > 0)) fail('scroll', 'the section does not scroll');
  ocNavigate('faq-section');
  await frames();
  const popped = new Promise(resolve => window.addEventListener('popstate', resolve, { once: true }));
  history.back();
  await popped;
  await frames(6);
  if (root.getAttribute('data-one-section') !== 'activity-monitor-section') fail('back', 'is on ' + root.getAttribute('data-one-section'));
  if (Math.abs(sec.scrollTop - left) > TOLERANCE_PX) fail('back', 'at ' + sec.scrollTop + 'px, left at ' + left + 'px');
  ocNavigate('activity-monitor-section');
  await frames();
  if (sec.scrollTop > TOLERANCE_PX) fail('menu', 'the section opens at ' + sec.scrollTop + 'px, not at its top');

  // Overlays of the monitor: outside its box, in the window, on top; they go
  // when the section goes.
  const holder = document.createElement('div');
  holder.id = 'one-section-probe-triggers';
  holder.style.cssText = 'position:sticky;top:25%;display:flex;gap:8px;justify-content:flex-end;';
  holder.innerHTML = '<button type="button" class="ham-train-pop-trigger" data-ham-train-pop="probe">train</button>' +
    stageTrackerRowHistoryHtml({ action_history: Array.from({ length: 6 }, (_, i) => ({ action: 'Reviewed the pull request', at: new Date(Date.now() - i * 3600e3).toISOString() })) }, Date.now());
  sec.insertBefore(holder, sec.firstChild);
  await frames();
  const overlay = async (name, open, find, closes) => {
    ocNavigate('activity-monitor-section');
    await frames(2);
    open();
    await frames();
    const el = find();
    if (!el || !el.getClientRects().length) { fail(name, 'did not open'); return; }
    if (el.closest('[data-dashboard-section]')) fail(name, 'is inside the section\'s scroll box');
    await inWindow(el, name);
    // A background redraw of the section leaves it open.
    filler.style.height = innerHeight * 3 + 40 + 'px';
    await frames();
    if (!find() || !find().getClientRects().length) fail(name, 'closed when the section changed size');
    ocNavigate('faq-section');
    await frames();
    const still = find() && find().getClientRects().length > 0;
    if (closes && still) fail(name, 'stayed open over another section');
    if (!closes && !still) fail(name, 'closed with the section');
  };
  stageTrackerTrainPopWire(); // the page does this when it draws its first train
  const portal = () => { const el = document.getElementById('config-tooltip-portal'); return el && !el.hidden ? el : null; };
  await overlay('merge train popover', () => holder.querySelector('.ham-train-pop-trigger').dispatchEvent(new PointerEvent('pointerover', { bubbles: true, pointerType: 'mouse' })), () => document.querySelector('.ham-train-pop'), true);
  await overlay('row history', () => holder.querySelector('.ham-row-history').click(), portal, true);
  await overlay('decision dialog', () => { hiveConfirm({ title: 'Let hive decide?', message: 'Mock question about one row.' }); }, () => document.querySelector('.hive-dialog-overlay .hive-dialog'), true);
  await overlay('Settings', () => openConfigDialog('governor'), () => document.querySelector('#config-overlay:not(.hidden) .config-modal'), false);
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await frames();
  if (hiveOverlayIsOpen(document.getElementById('config-overlay'))) fail('Settings', 'Escape does not close it');
  if (location.hash !== '#section-faq-section') fail('Settings', 'closing it left the address at ' + location.hash);
  let acted = false;
  await overlay('toast', () => showToast('Mock notice', 'info', { actionLabel: 'Show', onAction: () => { acted = true; ocNavigate('repos-section'); } }), () => [...document.querySelectorAll('#toast-container .toast')].find(el => el.textContent.includes('Mock notice')), false);
  const action = [...document.querySelectorAll('#toast-container .toast-action')].find(el => el.textContent === 'Show');
  if (action) action.click();
  await frames();
  if (!acted || root.getAttribute('data-one-section') !== 'repos-section') fail('toast', 'its action did not open its section');

  // The menu: in the window, or behind the button that opens it.
  const toggle = document.getElementById('oc-drawer-toggle');
  if (toggle.getClientRects().length) { toggle.click(); await new Promise(resolve => setTimeout(resolve, 400)); }
  const entry = document.querySelector('.oc-nav-item[data-section="activity-monitor-section"]');
  if (getComputedStyle(document.getElementById('oc-sidebar')).visibility !== 'hidden') {
    entry.scrollIntoView({ block: 'center' });
    await frames();
    await inWindow(entry, 'menu entry');
    entry.click();
    await frames();
    if (root.getAttribute('data-one-section') !== 'activity-monitor-section') fail('menu entry', 'did not open its section');
  }
  holder.remove();
  filler.remove();
  document.querySelectorAll('#toast-container .toast').forEach(el => el.remove());
  if (typeof window.hiveCloseMobileDrawer === 'function') window.hiveCloseMobileDrawer();
  ocNavigate('overview-section');
  await frames();
  return { pages, sizes, failures };
}
