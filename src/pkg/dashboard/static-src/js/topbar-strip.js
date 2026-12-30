    /* ---- Top-bar right strip on phones -------------------------------------
       In the phone tier (below 640px, or a coarse pointer below 820px) the
       strip scrolls sideways when its chips don't fit (responsive.css). It
       starts scrolled to the end, so Help and the account menu stay in view,
       and stays there as chips come and go, until the user
       scrolls it; scrolling back to the end pins it again. On wider screens
       the strip never overflows and this does nothing. */
    const TOPBAR_STRIP_END_EPS = 2;
    function topbarStripAtEnd(strip) {
      return (strip.scrollLeft || 0) + (strip.clientWidth || 0) >= (strip.scrollWidth || 0) - TOPBAR_STRIP_END_EPS;
    }
    function initTopbarStripScroll() {
      const strip = document.querySelector('.oc-topbar-right');
      if (!strip || !strip.dataset || strip.dataset.stripScrollWired) return;
      strip.dataset.stripScrollWired = '1';
      let pinned = true;
      // Flag a strip scrolled away from its start so CSS can fade the left
      // edge: a chip cut by that edge then reads as "more this way", not as
      // an empty pill.
      const markStart = () => { strip.dataset.overflowStart = (strip.scrollLeft || 0) > TOPBAR_STRIP_END_EPS ? 'true' : 'false'; };
      const pin = () => { if (pinned) strip.scrollLeft = strip.scrollWidth; markStart(); };
      strip.addEventListener('scroll', () => { pinned = topbarStripAtEnd(strip); markStart(); }, { passive: true });
      if (typeof ResizeObserver === 'function') new ResizeObserver(pin).observe(strip);
      if (typeof MutationObserver === 'function') new MutationObserver(pin).observe(strip, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['hidden', 'style', 'class'] });
      if (window.addEventListener) window.addEventListener('resize', pin, { passive: true });
      pin();
    }
    initTopbarStripScroll();

    /* ---- Top-bar center floor (#20787) -------------------------------------
       .oc-topbar-center is a size container (the upcoming-agent cards use
       container queries), so the fleet breaker chip inside it never counts
       toward the middle grid track's minimum. A long project name could then
       take the whole track and the chip was clipped to "ning". Publish the
       chip group's width as --topbar-center-min, the track's floor in
       topbar.css, so the left group (which ellipsizes) gives way instead. The
       width is 0 while the breaker is hidden, so nothing is reserved then. */
    function topbarCenterMin(wrap) {
      const rect = wrap.getBoundingClientRect ? wrap.getBoundingClientRect() : null;
      const width = rect ? rect.width : (wrap.offsetWidth || 0);
      return Math.ceil(width || 0) + 'px';
    }
    function initTopbarCenterFloor() {
      const bar = document.getElementById('oc-topbar');
      const wrap = document.getElementById('fleet-breaker-wrap');
      if (!bar || !wrap || !wrap.dataset || wrap.dataset.centerFloorWired) return;
      wrap.dataset.centerFloorWired = '1';
      const reserve = () => bar.style.setProperty('--topbar-center-min', topbarCenterMin(wrap));
      if (typeof ResizeObserver === 'function') new ResizeObserver(reserve).observe(wrap);
      reserve();
    }
    initTopbarCenterFloor();
