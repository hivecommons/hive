// Dedicated preview only: evaluate (<file contents>)({ dedicatedPreview: true }).
// On phones every rendered text node in the Activity monitor must be >= 11px.
// The approved 80 percent pill scale trims padding and gaps; chip and badge
// text has an explicit 11px floor and is checked separately so a scale change
// cannot quietly push it below that floor (#22814).
(async ({ dedicatedPreview = false } = {}) => {
  if (!dedicatedPreview) throw new Error('Use a dedicated published-preview tab, not the user’s live dashboard');
  const root = document.getElementById('activity-monitor-section');
  if (!root) throw new Error(JSON.stringify({ viewport: innerWidth, failures: ['#activity-monitor-section missing'] }));
  const phone = innerWidth <= 640;
  const MIN_TEXT_PX = 11;
  const CHIP_MIN_PX = 11;
  const CHIP_SELECTOR = '.ham-chip, .ham-badge, .ham-repo-chip, .ham-base-pill, .ham-pill, .ham-phone-claim, .ham-phone-age, .ham-phone-line, .ham-title-tag, .ham-claim-age, .ham-pill-step, .ham-pill-label';
  const failures = [];
  const small = [];
  const chipSmall = [];
  let checked = 0;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    if (!node.nodeValue.trim()) continue;
    const el = node.parentElement;
    const style = getComputedStyle(el);
    if (style.display === 'none' || style.visibility === 'hidden' || !el.getClientRects().length) continue;
    checked++;
    const size = parseFloat(style.fontSize);
    if (size < MIN_TEXT_PX) small.push(el.className + ' ' + style.fontSize);
    if (size < CHIP_MIN_PX && el.closest(CHIP_SELECTOR)) chipSmall.push(el.className + ' ' + style.fontSize);
  }
  if (phone) {
    if (!checked) failures.push('no visible text nodes in the Activity monitor');
    if (small.length) failures.push(small.length + ' text nodes below ' + MIN_TEXT_PX + 'px: ' + [...new Set(small)].slice(0, 10).join('; '));
    if (chipSmall.length) failures.push(chipSmall.length + ' chip or badge text nodes below ' + CHIP_MIN_PX + 'px: ' + [...new Set(chipSmall)].slice(0, 10).join('; '));
    if (document.documentElement.scrollWidth > innerWidth) failures.push('horizontal overflow: scrollWidth ' + document.documentElement.scrollWidth + ' > ' + innerWidth);
  }
  if (failures.length) throw new Error(JSON.stringify({ viewport: innerWidth, checked, failures }));
  return { viewport: innerWidth, checked, belowFloor: small.length, chipBelowFloor: chipSmall.length, failures };
})
