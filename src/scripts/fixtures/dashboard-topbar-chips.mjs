// Top-bar chip overlap probe (hivecommons/hive#20787). Serialized into the
// existing harness's isolated file:// Chrome page only, so it must stay
// self-contained.
//
// Fills the top bar the way the operator's screenshot showed it: a long
// project name, the level chip, the fleet breaker chip ("running"), and the
// providers, waiting-on-you and degraded health chips on the right. Then it
// measures what a viewer actually sees of every chip (its box intersected with
// each overflow-clipping ancestor and the viewport) and fails when two chips'
// visible boxes overlap, or when a center-group chip is cut short. Before the
// fix the middle grid track collapsed and the breaker chip was clipped to
// "ning" next to the level chip.
export async function topbarChipOverlapFixture({ dedicatedPreview = false, tolerancePx = 1 } = {}) {
  if (!dedicatedPreview) throw new Error('Top-bar chip probe requires a dedicated preview page');
  const failures = [];
  const bar = document.getElementById('oc-topbar');
  if (!bar) return { failures: ['#oc-topbar is missing'] };
  const show = (id, text) => {
    const el = document.getElementById(id);
    if (!el) { failures.push('#' + id + ' is missing'); return null; }
    el.hidden = false;
    el.style.display = '';
    if (text != null) (el.querySelector('.nav-chip__label') || el).textContent = text;
    return el;
  };
  show('oc-project-name', 'marinatedconcrete/config-with-a-much-longer-project-name');
  show('acmm-badge', 'L5 · Semi-Autonomous');
  show('fleet-breaker-wrap');
  show('fleet-breaker-btn2');
  show('fleet-breaker-pill', 'running');
  show('oc-providers', 'Providers: claude');
  show('oc-waiting-on-you', 'Waiting on you · 12');
  show('oc-health', 'Degraded');
  show('oc-gh-avatar-wrap');
  // Up-next cards share the center group with the breaker (shown above
  // 900px), adding a gap and their end padding past the published floor.
  const upnext = show('agent-navbar-upnext');
  if (upnext) {
    upnext.textContent = '';
    for (const name of ['scanner', 'reviewer', 'triager']) {
      const tile = document.createElement('button');
      tile.type = 'button';
      tile.className = 'agent-navbar-tile';
      tile.innerHTML = '<span class="agent-tile-name"></span><span class="agent-tile-dot"></span><span class="agent-tile-next">in 5m</span><span class="agent-up-next">next</span>';
      tile.querySelector('.agent-tile-name').textContent = name;
      upnext.appendChild(tile);
    }
  }
  // ResizeObserver callbacks run between layout and paint; give the center
  // floor and the grid a few frames to settle.
  for (let i = 0; i < 4; i++) await new Promise((resolve) => requestAnimationFrame(resolve));

  const label = (el) => '#' + (el.id || (el.className && String(el.className).split(' ')[0]) || el.tagName.toLowerCase());
  const clip = (r, c) => ({ left: Math.max(r.left, c.left), right: Math.min(r.right, c.right),
    top: Math.max(r.top, c.top), bottom: Math.min(r.bottom, c.bottom) });
  const visibleRect = (el) => {
    let r = el.getBoundingClientRect();
    r = clip({ left: r.left, right: r.right, top: r.top, bottom: r.bottom },
      { left: 0, right: innerWidth, top: 0, bottom: innerHeight });
    for (let a = el.parentElement; a && a !== document.body; a = a.parentElement) {
      const cs = getComputedStyle(a);
      if (cs.overflowX !== 'visible' || cs.overflowY !== 'visible') r = clip(r, a.getBoundingClientRect());
      if (a === bar) break;
    }
    return r;
  };
  const chips = [...bar.querySelectorAll('.nav-chip, #oc-project-name')]
    .filter((el) => el.getClientRects().length && getComputedStyle(el).visibility === 'visible')
    .map((el) => {
      const box = el.getBoundingClientRect();
      const seen = visibleRect(el);
      return { el, name: label(el), box, seen, seenWidth: Math.max(0, seen.right - seen.left),
        seenHeight: Math.max(0, seen.bottom - seen.top), center: !!el.closest('.oc-topbar-center') };
    })
    .filter((c) => c.box.width > 0 && c.box.height > 0);

  const overlaps = [];
  for (let i = 0; i < chips.length; i++) {
    for (let j = i + 1; j < chips.length; j++) {
      const a = chips[i], b = chips[j];
      if (a.el.contains(b.el) || b.el.contains(a.el)) continue;
      if (a.seenWidth <= tolerancePx || b.seenWidth <= tolerancePx) continue;
      const o = clip(a.seen, b.seen);
      const w = o.right - o.left, h = o.bottom - o.top;
      if (w > tolerancePx && h > tolerancePx) overlaps.push({ a: a.name, b: b.name, width: w, height: h });
    }
  }
  for (const o of overlaps) failures.push(o.a + ' overlaps ' + o.b + ' by ' + o.width.toFixed(1) + 'px');

  const centerShown = getComputedStyle(bar.querySelector('.oc-topbar-center') || bar).display !== 'none';
  if (centerShown) {
    for (const c of chips.filter((chip) => chip.center)) {
      if (c.seenWidth < c.box.width - tolerancePx) {
        failures.push(c.name + ' in the center group is clipped to ' + c.seenWidth.toFixed(1) + 'px of ' + c.box.width.toFixed(1) + 'px');
      }
    }
  }
  return {
    viewport: { width: innerWidth, height: innerHeight },
    centerShown,
    centerMin: bar.style.getPropertyValue('--topbar-center-min') || null,
    chips: chips.map((c) => ({ name: c.name, center: c.center,
      box: { left: c.box.left, right: c.box.right, top: c.box.top, bottom: c.box.bottom },
      seen: c.seen, seenWidth: c.seenWidth })),
    failures,
  };
}
