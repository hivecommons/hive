// ── Spatial navigation for the tv form factor (RFC #22969 S-21) ──
// Arrow keys move focus between the focusable elements on screen, the way a
// TV remote's D-pad does: pick the best candidate in the pressed direction
// — closest along the primary axis, tie-broken by alignment on the cross
// axis. No library, no DOM mutation: it only calls focus(), so the page's
// own :focus-visible styling (the 4px brand ring in css/form-factors.css)
// paints the selection.
//
// Active only while <html data-ff="tv"> — on any other form factor the
// arrows keep their meaning (text carets, chart panes) and this listener
// stays dormant.
(function(){
  var DIRECTIONS = { ArrowUp: 'up', ArrowDown: 'down', ArrowLeft: 'left', ArrowRight: 'right' };
  // A candidate this many px of overlap (or less) on the cross axis counts
  // as "in line" with the current element, preferred over farther ones.
  var ALIGNMENT_TOLERANCE_PX = 24;
  var FOCUSABLE_SELECTOR = [
    'a[href]', 'button:not([disabled])', 'input:not([disabled])',
    'select:not([disabled])', 'textarea:not([disabled])',
    '[tabindex]:not([tabindex="-1"])',
  ].join(',');

  function rectCenter(r){
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  }

  // hiveSpatialNavPick is the pure scoring core: given the current
  // rectangle, the candidate rectangles and a direction, return the index
  // of the best candidate or -1. Rects are plain {left, top, width, height}
  // objects (DOMRect works), so the node tests can drive it without a
  // browser.
  //
  // A candidate qualifies when its center moved in the pressed direction.
  // Score = primary-axis distance; the cross-axis misalignment is added as
  // a penalty once it exceeds the tolerance, so an in-line neighbor always
  // wins over an equally distant diagonal one.
  window.hiveSpatialNavPick = function(current, rects, dir){
    if (!current || !rects || !rects.length) return -1;
    var horizontal = dir === 'left' || dir === 'right';
    var forward = dir === 'right' || dir === 'down';
    var from = rectCenter(current);
    var best = -1;
    var bestScore = Infinity;
    for (var i = 0; i < rects.length; i++) {
      var r = rects[i];
      if (!r || r === current) continue;
      var to = rectCenter(r);
      var primary = horizontal ? to.x - from.x : to.y - from.y;
      if (forward ? primary <= 0 : primary >= 0) continue;
      var distance = Math.abs(primary);
      var cross = horizontal ? Math.abs(to.y - from.y) : Math.abs(to.x - from.x);
      var penalty = Math.max(0, cross - ALIGNMENT_TOLERANCE_PX);
      var score = distance + penalty;
      if (score < bestScore) {
        bestScore = score;
        best = i;
      }
    }
    return best;
  };

  function isTV(){
    var root = document.documentElement;
    return !!(root && root.getAttribute('data-ff') === 'tv');
  }

  // An open dialog, menu or popover owns the arrow keys: its own keyboard
  // handling moves focus through its actions (the tracker decision dialog's
  // ArrowDown entry), so the D-pad must not pull focus out from under it or
  // wander the page behind it. Visibility is measured, not assumed, because
  // the document keeps closed dialogs in the tree.
  var OVERLAY_SELECTOR = '[role="dialog"], [role="menu"], [role="listbox"]';
  function overlayOpen(){
    var overlays = document.querySelectorAll(OVERLAY_SELECTOR);
    for (var i = 0; i < overlays.length; i++) {
      if (overlays[i].getClientRects().length) return true;
    }
    return false;
  }

  function visibleFocusables(){
    var els = document.querySelectorAll(FOCUSABLE_SELECTOR);
    var out = [];
    for (var i = 0; i < els.length; i++) {
      var el = els[i];
      var rect = el.getBoundingClientRect();
      // Offscreen targets (the hidden sidebar, a closed dialog's controls)
      // are not remote-reachable.
      if (rect.width <= 0 || rect.height <= 0) continue;
      if (rect.bottom < 0 || rect.top > (window.innerHeight || 0) || rect.right < 0 || rect.left > (window.innerWidth || 0)) continue;
      var style = window.getComputedStyle(el);
      if (style.visibility === 'hidden' || style.display === 'none') continue;
      out.push(el);
    }
    return out;
  }

  function onKey(e){
    var dir = DIRECTIONS[e.key];
    if (!dir || e.altKey || e.ctrlKey || e.metaKey) return;
    if (!isTV()) return;
    if (overlayOpen()) return;
    // Let the browser handle arrows inside inputs — a TV search field is a
    // keyboard like any other.
    var tag = (e.target && e.target.tagName || '').toLowerCase();
    if (tag === 'input' || tag === 'textarea' || tag === 'select') return;
    var focusables = visibleFocusables();
    if (!focusables.length) return;
    var active = document.activeElement;
    var current = null;
    var rects = [];
    for (var i = 0; i < focusables.length; i++) {
      var rect = focusables[i].getBoundingClientRect();
      rects.push(rect);
      if (focusables[i] === active) current = rect;
    }
    var picked = window.hiveSpatialNavPick(current || { left: 0, top: 0, width: 1, height: 1 }, rects, dir);
    if (picked >= 0) {
      e.preventDefault();
      focusables[picked].focus({ preventScroll: true });
    }
  }

  document.addEventListener('keydown', onKey);
})();
