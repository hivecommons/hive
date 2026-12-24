// Dedicated preview only: evaluate (<file contents>)({ dedicatedPreview: true }).
// A chevron too narrow for "Open · blocked" shows "Blocked", whole; a wide one
// shows all of it; both are one line high (stageTrackerChevronFitHtml).
(async ({ dedicatedPreview = false } = {}) => {
  if (!dedicatedPreview) throw new Error('Use a dedicated published-preview tab, not the user’s live dashboard');
  const NARROW = 96, WIDE = 240, TOLERANCE = 0.5;
  const WORDS = [
    ['Open · blocked', 'blocked', 'Blocked'], ['Claimed · blocked', 'blocked', 'Blocked'], ['Open · hold', 'hold', 'Hold'],
    ['PR in progress · fixing', '', 'Fixing'], ['PR in progress · draft', '', 'Draft'], ['Review · passed', '', 'Passed'],
    ['Merge queue · 2nd', '', '2nd'], ['Claimed · 12m', '', '12m'],
  ];
  const failures = [], heights = new Set();
  const root = document.getElementById('activity-monitor-section') || document.body;
  const ruler = document.createElement('canvas').getContext('2d');
  for (const width of [NARROW, WIDE]) for (const [words, parked, short] of WORDS) {
    const box = root.appendChild(document.createElement('div'));
    box.style.width = width + 'px';
    box.innerHTML = '<ol class="ham-strip" style="display:flex" aria-label="Pipeline progress"><li class="ham-seg active"><span class="ham-work-mark"></span><span class="ham-chevron-copy"><span class="ham-seg-t">' + stageTrackerChevronFitHtml(words, esc(words), parked) + '</span></span></li></ol>';
    const fit = box.querySelector('.ham-chevron-fit'), full = fit.firstChild;
    const line = fit.getBoundingClientRect(), text = full.getBoundingClientRect(), style = getComputedStyle(fit);
    const gaveWay = text.top >= line.bottom - 1;
    ruler.font = style.fontWeight + ' ' + style.fontSize + ' ' + style.fontFamily;
    const cut = gaveWay ? ruler.measureText(fit.dataset.short).width > parseFloat(getComputedStyle(fit, '::before').width) + TOLERANCE : text.width > line.width + TOLERANCE;
    heights.add(box.offsetHeight);
    box.remove();
    if (gaveWay !== (width === NARROW)) failures.push(words + ' at ' + width + 'px shows ' + (gaveWay ? 'the short form' : 'all of it'));
    if (fit.dataset.short !== short) failures.push(words + ' is shortened to ' + fit.dataset.short + ', want ' + short);
    if (cut) failures.push(words + ' is cut off at ' + width + 'px');
  }
  if (heights.size !== 1) failures.push('chevron heights differ: ' + [...heights].join(', '));
  if (failures.length) throw new Error(JSON.stringify({ viewport: innerWidth, failures }));
  return { viewport: innerWidth, checked: 2 * WORDS.length, failures };
})
