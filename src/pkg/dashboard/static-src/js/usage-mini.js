    // Mini usage gauges (#20894): a compact block pinned top right, just under
    // the navbar, with one horseshoe per provider the hive is signed in with.
    // The coloured arc and the number are the share LEFT, exactly as the
    // Overview "Usage left" dials read, coloured with the same thresholds. It reuses the Overview gauge's readings
    // (subscriptionGaugeCurrentModel) and renders from
    // renderSubscriptionGaugeSurfaces, so it adds no polling of its own.
    // It hides while the Overview "Usage left" panel is on screen and flies
    // out of that panel into the corner when the panel scrolls away.
    // The Overview dials' thresholds (subscriptionGaugeModel's statusFor):
    // red at 10% left or less, amber at 25% or less.
    const USAGE_MINI_ERROR_LEFT = 10;
    const USAGE_MINI_WARN_LEFT = 25;
    const USAGE_MINI_PCT_MAX = 100;
    // Horseshoe geometry in the 44x36 viewBox: a 270 degree arc opening at the bottom.
    const USAGE_MINI_VIEW_W = 44;
    const USAGE_MINI_VIEW_H = 36;
    const USAGE_MINI_R = 15;
    const USAGE_MINI_CX = 22;
    const USAGE_MINI_CY = 21;
    const USAGE_MINI_TEXT_DY = 4;
    const USAGE_MINI_START_DEG = 135;
    const USAGE_MINI_SWEEP_DEG = 270;
    const USAGE_MINI_HALF_TURN_DEG = 180;
    // The Overview panel counts as on screen from this share visible.
    const USAGE_MINI_VISIBLE_RATIO = 0.15;
    // Fly-in from the big gauges into the corner.
    const USAGE_MINI_FLY_MS = 520;
    const USAGE_MINI_FLY_EASING = 'cubic-bezier(.2,.8,.2,1)';
    const USAGE_MINI_FLY_SCALE = 2.2;
    // When the big gauges are scrolled away, aim just off the viewport edge.
    const USAGE_MINI_FLY_CLAMP_TOP_PX = -80;
    const USAGE_MINI_FLY_CLAMP_BOTTOM_PX = 40;

    // usageMiniLeftPct is the Overview's "% left", clamped to 0-100.
    function usageMiniLeftPct(pctLeft) {
      const left = Number(pctLeft);
      if (!Number.isFinite(left)) return 0;
      return Math.max(0, Math.min(USAGE_MINI_PCT_MAX, Math.round(left)));
    }

    // usageMiniStatus colours by what is left, as the Overview dials do.
    function usageMiniStatus(left) {
      if (left <= USAGE_MINI_ERROR_LEFT) return 'error';
      if (left <= USAGE_MINI_WARN_LEFT) return 'warn';
      return 'ok';
    }

    // usageMiniPickDial picks the one provider total: never a model-specific
    // limit ("Weekly (Fable)"); the all-models weekly limit first, then
    // Copilot's premium requests, else the longest remaining window (the
    // model sorts dials longest first).
    function usageMiniPickDial(dials) {
      const list = (Array.isArray(dials) ? dials : []).filter((d) => d && d.shortName !== 'model');
      return list.find((d) => d.shortName === '') ||
        list.find((d) => d.id === 'premium_interactions') ||
        list[0] || null;
    }

    // usageMiniItems maps a subscriptionGaugeModel result to one mini gauge
    // per provider with a reading.
    function usageMiniItems(model) {
      if (!model || !model.shown) return [];
      const rows = Array.isArray(model.rows) && model.rows.length ? model.rows : [model];
      const seen = new Set();
      const items = [];
      rows.forEach((row) => {
        if (!row || row.state !== 'reading' || !row.provider || seen.has(row.provider)) return;
        const dial = usageMiniPickDial(row.dials);
        if (!dial) return;
        seen.add(row.provider);
        const left = usageMiniLeftPct(dial.pctLeft);
        items.push({
          provider: row.provider,
          name: row.name || row.provider,
          label: dial.label || '',
          left: left,
          status: usageMiniStatus(left),
          resetsAt: dial.resetsAt || '',
          outOfDate: !!row.outOfDate,
          account: row.account || null,
        });
      });
      return items;
    }

    // usageMiniVisibility decides the block's next state from whether the
    // Overview panel is on screen. Leaving the Overview flies the block in;
    // returning only fades it out (no fly-back); reduced motion just shows or
    // hides. effect 'none' means nothing changed.
    function usageMiniVisibility(prevShown, overviewInView, reduceMotion) {
      const shown = !overviewInView;
      if (prevShown === shown) return { shown: shown, effect: 'none' };
      if (reduceMotion) return { shown: shown, effect: shown ? 'show' : 'hide' };
      return { shown: shown, effect: shown ? 'fly-in' : 'fade-out' };
    }

    // usageMiniInView reads an IntersectionObserver entry.
    function usageMiniInView(entry) {
      return !!(entry && entry.isIntersecting && entry.intersectionRatio >= USAGE_MINI_VISIBLE_RATIO);
    }

    function usageMiniArc(fromDeg, toDeg) {
      const pt = (deg) => {
        const a = deg * Math.PI / USAGE_MINI_HALF_TURN_DEG;
        return (USAGE_MINI_CX + USAGE_MINI_R * Math.cos(a)).toFixed(2) + ' ' + (USAGE_MINI_CY + USAGE_MINI_R * Math.sin(a)).toFixed(2);
      };
      const large = (toDeg - fromDeg) > USAGE_MINI_HALF_TURN_DEG ? 1 : 0;
      return 'M ' + pt(fromDeg) + ' A ' + USAGE_MINI_R + ' ' + USAGE_MINI_R + ' 0 ' + large + ' 1 ' + pt(toDeg);
    }

    function usageMiniAriaLabel(item, resetText, who) {
      return item.name + (who ? ' (' + who + ')' : '') + ' plan: ' + item.left + '% remaining' + (item.label ? ' of the ' + item.label + ' limit' : '') +
        (resetText ? ', resets ' + resetText : '') + (item.outOfDate ? ' (reading out of date)' : '') +
        '. Open the usage gauges on the Overview.';
    }

    let _usageMiniObserver = null;
    // undefined until the first observe, so a missing panel (null) still applies once.
    let _usageMiniObserved;
    let _usageMiniShown = null;
    let _usageMiniAnim = null;
    let _usageMiniResizeBound = false;
    let _usageMiniNavbar = 0;

    function usageMiniReduceMotion() {
      return !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);
    }

    function usageMiniGauge(item) {
      const NS = 'http://www.w3.org/2000/svg';
      const node = (tag, attrs) => {
        const el = document.createElementNS(NS, tag);
        Object.keys(attrs).forEach((k) => el.setAttribute(k, String(attrs[k])));
        return el;
      };
      const resetText = item.resetsAt && typeof formatDashboardDateTime === 'function' ? formatDashboardDateTime(item.resetsAt) : '';
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'usage-mini__item';
      btn.dataset.action = 'openSubscriptionGaugeOverview';
      btn.dataset.provider = item.provider;
      btn.dataset.status = item.status;
      btn.dataset.stale = item.outOfDate ? 'true' : 'false';
      const whoLabel = item.account && typeof accountIdentityText === 'function' ? accountIdentityText(item.account) : '';
      btn.setAttribute('aria-label', usageMiniAriaLabel(item, resetText, whoLabel));
      const svg = node('svg', { viewBox: '0 0 ' + USAGE_MINI_VIEW_W + ' ' + USAGE_MINI_VIEW_H, class: 'usage-mini__dial', 'aria-hidden': 'true', focusable: 'false' });
      const start = USAGE_MINI_START_DEG;
      svg.appendChild(node('path', { class: 'usage-mini__track', d: usageMiniArc(start, start + USAGE_MINI_SWEEP_DEG) }));
      if (item.left > 0) {
        svg.appendChild(node('path', { class: 'usage-mini__fill', d: usageMiniArc(start, start + USAGE_MINI_SWEEP_DEG * item.left / USAGE_MINI_PCT_MAX) }));
      }
      const text = node('text', { class: 'usage-mini__pct', x: USAGE_MINI_CX, y: USAGE_MINI_CY + USAGE_MINI_TEXT_DY, 'text-anchor': 'middle' });
      text.textContent = String(item.left);
      svg.appendChild(text);
      btn.appendChild(svg);
      const tip = document.createElement('span');
      tip.className = 'usage-mini__tip';
      tip.setAttribute('aria-hidden', 'true');
      // One line: "Claude · N% remaining · resets <time>".
      const line = document.createElement('span');
      line.className = 'usage-mini__line';
      const name = document.createElement('b');
      name.textContent = item.name;
      line.appendChild(name);
      line.appendChild(document.createTextNode(' · ' + item.left + '% remaining' + (resetText ? ' · resets ' + resetText : '') + (item.outOfDate ? ' (out of date)' : '')));
      tip.appendChild(line);
      // The signed-in account (#20897) appears only here, in the tooltip,
      // never on the gauge face, on the line under the usage line.
      const who = item.account && typeof accountIdentityText === 'function' ? accountIdentityText(item.account) : '';
      if (who) {
        const acct = document.createElement('span');
        acct.className = 'usage-mini__account';
        acct.textContent = who;
        tip.appendChild(acct);
      }
      btn.appendChild(tip);
      return btn;
    }

    // usageMiniPlace keeps the block just under the real navbar, which grows
    // when its chips wrap at narrow widths, so it never covers navbar controls.
    function usageMiniPlace(host) {
      const bar = document.getElementById('oc-topbar');
      const bottom = bar ? bar.getBoundingClientRect().bottom : 0;
      if (bottom > 0) host.style.setProperty('--usage-mini-top', Math.round(bottom) + 'px');
      else host.style.removeProperty('--usage-mini-top');
      usageMiniApplyPlace(host);
    }

    function renderUsageMini() {
      const host = document.getElementById('usage-mini');
      if (!host) return;
      // The controls and the gauges container are script-mounted (#28602):
      // they do not ship in the page shell.
      usageMiniMount();
      const gauges = document.getElementById('usage-mini-gauges');
      if (!gauges || usageMiniHoldRender()) return;
      usageMiniBind(host);
      const wanted = typeof subscriptionGaugeOwner === 'function' && subscriptionGaugeOwner() &&
        typeof subscriptionGaugeOverviewEnabled === 'function' && subscriptionGaugeOverviewEnabled();
      const items = wanted && typeof subscriptionGaugeCurrentModel === 'function' ? usageMiniItems(subscriptionGaugeCurrentModel()) : [];
      if (!items.length) {
        host.hidden = true;
        gauges.replaceChildren();
        return;
      }
      const active = document.activeElement;
      const focusedProvider = active && gauges.contains(active) ? active.dataset.provider : '';
      gauges.replaceChildren.apply(gauges, items.map(usageMiniGauge));
      if (focusedProvider) {
        const again = gauges.querySelector('[data-provider="' + CSS.escape(focusedProvider) + '"]');
        if (again) again.focus({ preventScroll: true });
      }
      host.hidden = false;
      usageMiniSyncToggle(host, items);
      usageMiniPlace(host);
      usageMiniObserve();
    }

    function usageMiniApply(overviewInView) {
      const host = document.getElementById('usage-mini');
      if (!host) return;
      const next = usageMiniVisibility(_usageMiniShown, overviewInView, usageMiniReduceMotion() || usageMiniCollapsed());
      if (next.effect === 'none') return;
      _usageMiniShown = next.shown;
      usageMiniStopFlight(host);
      if (!next.shown) usageMiniHandOffFocus(host);
      // CSS transitions outrank script animations, so they are switched off
      // before the class change that would start them under the fly-in.
      if (next.effect === 'fly-in' && !host.hidden && typeof host.animate === 'function') host.classList.add('usage-mini--flying');
      host.classList.toggle('usage-mini--away', !next.shown);
      if (next.effect === 'fly-in' && !host.hidden) usageMiniFlyIn(host);
    }

    function usageMiniStopFlight(host) {
      if (_usageMiniAnim) { _usageMiniAnim.cancel(); _usageMiniAnim = null; }
      host.classList.toggle('usage-mini--flying', false);
    }

    // A gauge that had keyboard focus is about to become invisible (it was
    // just activated, or the Overview scrolled into view): move focus to the
    // Overview usage panel so it is not dropped to the document start.
    function usageMiniHandOffFocus(host) {
      const active = document.activeElement;
      if (!active || !host.contains(active)) return;
      const panel = document.getElementById('overview-usage-gauge');
      if (!panel) return;
      if (!panel.hasAttribute('tabindex')) panel.setAttribute('tabindex', '-1');
      panel.focus({ preventScroll: true });
    }

    // The block grows out of the big Overview gauges: it starts centred on
    // them, scaled up and transparent, and settles into the corner. When the
    // panel is not rendered (another section, or gauges hidden) it only fades in.
    function usageMiniFlyIn(host) {
      if (typeof host.animate !== 'function') return;
      const big = document.querySelector('#overview-usage-gauge .overview-usage-gauge__dials') || document.getElementById('overview-usage-gauge');
      const m = host.getBoundingClientRect();
      const b = big ? big.getBoundingClientRect() : null;
      const home = { transform: 'translate(0px, 0px) scale(1)', opacity: 1 };
      let away = { transform: 'translate(0px, 0px) scale(1)', opacity: 0 };
      if (b && b.width > 0 && b.height > 0) {
        const tx = (b.left + b.width / 2) - (m.left + m.width / 2);
        const by = Math.max(USAGE_MINI_FLY_CLAMP_TOP_PX, Math.min(window.innerHeight + USAGE_MINI_FLY_CLAMP_BOTTOM_PX, b.top + b.height / 2));
        const ty = by - (m.top + m.height / 2);
        away = { transform: 'translate(' + tx + 'px, ' + ty + 'px) scale(' + USAGE_MINI_FLY_SCALE + ')', opacity: 0 };
      }
      const anim = host.animate([away, home], { duration: USAGE_MINI_FLY_MS, easing: USAGE_MINI_FLY_EASING, fill: 'forwards' });
      _usageMiniAnim = anim;
      anim.onfinish = () => {
        anim.cancel();
        if (_usageMiniAnim === anim) { _usageMiniAnim = null; host.classList.toggle('usage-mini--flying', false); }
      };
    }

    function usageMiniNavbarBottom() {
      const bar = document.getElementById('oc-topbar');
      return bar ? Math.max(0, Math.round(bar.getBoundingClientRect().bottom)) : 0;
    }

    // The navbar grows when its chips wrap (narrow widths, rotation, chips
    // appearing): re-place the block and rebuild the observer's top margin.
    function usageMiniOnNavbarChange() {
      const el = document.getElementById('usage-mini');
      if (!el || el.hidden) return;
      usageMiniPlace(el);
      if (_usageMiniObserver && usageMiniNavbarBottom() !== _usageMiniNavbar) {
        _usageMiniObserver.disconnect();
        _usageMiniObserver = null;
        _usageMiniObserved = undefined;
        usageMiniObserve();
      }
    }

    function usageMiniObserve() {
      if (!_usageMiniResizeBound) {
        _usageMiniResizeBound = true;
        window.addEventListener('resize', usageMiniOnNavbarChange, { passive: true });
        const bar = document.getElementById('oc-topbar');
        if (bar && typeof ResizeObserver === 'function') new ResizeObserver(usageMiniOnNavbarChange).observe(bar);
      }
      const target = document.getElementById('overview-usage-gauge');
      if (target === _usageMiniObserved && (_usageMiniObserver || !target)) return;
      if (_usageMiniObserver) { _usageMiniObserver.disconnect(); _usageMiniObserver = null; }
      _usageMiniObserved = target;
      if (!target || typeof IntersectionObserver !== 'function') {
        // No Overview panel to compete with: the block shows.
        usageMiniApply(false);
        return;
      }
      // The fixed navbar covers the top of the viewport, so the panel only
      // counts as on screen below it.
      _usageMiniNavbar = usageMiniNavbarBottom();
      _usageMiniObserver = new IntersectionObserver((entries) => {
        const entry = entries[entries.length - 1];
        usageMiniApply(usageMiniInView(entry));
      }, { threshold: [0, USAGE_MINI_VISIBLE_RATIO], rootMargin: '-' + _usageMiniNavbar + 'px 0px 0px 0px' });
      _usageMiniObserver.observe(target);
    }
