    // ── One section at a time ───────────────────────────────────────────
    // The page shows one section, chosen from the left menu, instead of one
    // long scroll (hivecommons/hive#27845). js/one-section-boot.js puts the
    // layout on the document before the first paint; this part switches the
    // sections, keeps the address, runs only the visible section's polling
    // and drawing, and draws the Overview tiles. With the setting off none of
    // it does anything and the long page is as it was.
    //
    // Which sections exist, their order and which are hidden is read from the
    // section elements and the left menu, where the skin (js/skins.js), the
    // view level (js/experience.js), the feature flags and the viewer's own
    // hiding already write it. There is no list of sections here.
    const ONE_SECTION_PLACES_KEY = 'hive.dashboard.oneSectionPlaces';
    const ONE_SECTION_NOTE_ID = 'one-section-note';
    const ONE_SECTION_LOADING_CLASS = 'one-section-loading';
    const ONE_SECTION_NAV_OFF_CLASS = 'one-nav-off';
    const ONE_SECTION_NAV_EXTRA_ATTR = 'data-one-nav-extra';
    const ONE_SECTION_OWN_HIDDEN_ATTR = 'data-one-own-hidden';
    const ONE_SECTION_MONITOR = 'activity-monitor-section';
    const ONE_SECTION_NAV_GROUP_ID = 'dashboard-section-nav-group';
    // A section that is shown again refreshes unless it did this recently.
    const ONE_SECTION_REFRESH_GAP_MS = 2000;
    // The normal refresh of a loader that has no timer of its own.
    const ONE_SECTION_DEFAULT_PERIOD_MS = 60000;
    // The loading placeholder never stays longer than this: what the section
    // had is then shown, and the refresh lands when it lands.
    const ONE_SECTION_LOADING_MAX_MS = 10000;
    // How long a load waits for the answers that say which sections this
    // viewer has before it settles for Overview.
    const ONE_SECTION_SETTLE_MS = 15000;
    const ONE_SECTION_PLACE_SAVE_MS = 400;
    const ONE_SECTION_WAITING_MAX = 5;
    // The part of the window the banners may take (css/one-section.css).
    const ONE_SECTION_NOTICES_SHARE = 0.4;
    // Loaders that something outside their section depends on, so they run
    // whichever section is open: the header's "Your turn" count, the merge
    // toasts and the monitor's counts (stage-tracker), the upgrade banner
    // (version-*, git-version), whether Approvals has anything to show
    // (approvals), and what the Settings dialog and the agent cards read once
    // (backend-discovery, budget-ignore).
    const ONE_SECTION_ALWAYS = Object.freeze(['stage-tracker', 'approvals', 'version-check', 'version-reload-check', 'git-version', 'backend-discovery', 'budget-ignore']);
    // Timers that are not in DASHBOARD_TASK_SECTIONS but only serve sections.
    const ONE_SECTION_TIMERS = Object.freeze({
      'budget-pace': ['governor', 'overview-section'],
      'customers': ['customers-section'],
      'fleetCostRotor': ['governor', 'agents-section'],
      'kb-sync-progress': ['knowledge-section'],
      'meeting-drafts': ['meetings-section', 'sessions-section'],
      'meetings': ['meetings-section', 'calendar-section'],
      'run-activity-timers': ['runs-section', 'agents-section'],
      'sessions-log': ['sessions-section'],
      'stage-tracker-clock': ['activity-monitor-section'],
      'stage-tracker-cue': ['activity-monitor-section'],
    });
    // Sections that draw from another section's loader too.
    const ONE_SECTION_SHARED = Object.freeze({
      'history': ['agents-section', 'governor', 'token-panel'],
      'weekly-trends': ['agents-section', 'governor', 'token-panel'],
      'stat-sources': ['oc-agent-detail'],
    });
    // Deferred redraws by section: key -> draw. A section's own drawing asked
    // for while it is away runs when it is shown (oneSectionDefer).
    const _oneDeferred = new Map();
    const _oneRanAt = new Map();
    let _onePage = '';
    let _onePending = '';
    let _oneStartedAt = 0;
    let _oneChosen = false;
    let _oneSyncQueued = false;
    let _oneObserver = null;
    let _oneWaiting = new Set();
    let _oneLoadingTimer = 0;
    let _onePlaceTimer = 0;
    let _onePlaces = {};
    let _oneHold = null;
    let _oneTilesSig = '';

    // False when the boot part has not run (the main script by itself).
    function oneSectionActive() { return typeof oneSectionOn === 'function' && oneSectionOn(); }
    // Pure: the section element that holds a page.
    function oneSectionHost(page) { return ONE_SECTION_PARTS[page] || page; }
    function oneSectionCurrent() { return _onePage; }
    function oneSectionCurrentHost() { return oneSectionHost(_onePage || document.documentElement.getAttribute(ONE_SECTION_ATTR) || ONE_SECTION_HOME); }

    // ---- which sections there are --------------------------------------
    function oneSectionEls() {
      return Array.prototype.slice.call(document.querySelectorAll('#hive-dashboard-root > [data-dashboard-section]'));
    }
    function oneSectionNavItem(page) {
      return Array.prototype.find.call(document.querySelectorAll('.oc-nav-item[data-section]'), a => a.getAttribute('data-section') === page) || null;
    }
    // Pure: whether a section can be opened, from what is written on its
    // element (section), on the element of the part it is (part, or null) and
    // on its menu entry (nav, or null). Each is { classes, hidden }. Without
    // a menu entry the section's own state decides: it is there when it shows.
    function oneSectionCanOpen(section, part, nav, featureOff) {
      if (!section || featureOff) return false;
      const off = ['dashboard-section-hidden', 'hive-skin-hidden', 'xp-section-hidden'];
      const hides = el => !!el && off.some(c => el.classes.indexOf(c) >= 0);
      if (hides(section) || hides(part)) return false;
      if (!nav) return !section.hidden;
      return !nav.hidden && nav.classes.indexOf('xp-nav-hidden') < 0;
    }
    // A section's own hidden state, not counting this layout's.
    function oneSectionOwnHidden(sec) {
      const own = sec.hasAttribute(ONE_SECTION_OWN_HIDDEN_ATTR) ? sec.getAttribute(ONE_SECTION_OWN_HIDDEN_ATTR) === '1' : sec.hidden;
      return own || !!(sec.style && sec.style.display === 'none');
    }
    function oneSectionFacts(el, hidden) { return el ? { classes: Array.from(el.classList), hidden: !!hidden } : null; }
    function oneSectionAvailable(page) {
      // Overview is always there: every other answer falls back to it.
      if (page === ONE_SECTION_HOME) return true;
      const host = oneSectionHost(page), sec = document.getElementById(host);
      if (!sec || !sec.hasAttribute('data-dashboard-section')) return false;
      const part = host === page ? null : document.getElementById(page);
      const nav = oneSectionNavItem(page);
      const own = nav && !nav.hasAttribute(ONE_SECTION_NAV_EXTRA_ATTR) ? nav : null;
      return oneSectionCanOpen(oneSectionFacts(sec, oneSectionOwnHidden(sec)), oneSectionFacts(part, false),
        own ? oneSectionFacts(own, own.hidden || own.style.display === 'none') : null,
        !own && typeof dashboardFeatureSectionHidden === 'function' && dashboardFeatureSectionHidden(host));
    }
    // The pages in the order the skin or the viewer put the sections in, each
    // section followed by the parts of it that have a menu entry.
    function oneSectionPages() {
      const pages = [];
      oneSectionEls().forEach(function(sec) {
        pages.push(sec.id);
        Object.keys(ONE_SECTION_PARTS).forEach(function(part) { if (ONE_SECTION_PARTS[part] === sec.id && oneSectionNavItem(part)) pages.push(part); });
      });
      return pages.filter(oneSectionAvailable);
    }
    function oneSectionName(page) {
      const nav = oneSectionNavItem(page), text = nav && nav.querySelector('.oc-nav-text');
      if (text && text.textContent.trim()) return text.textContent.trim();
      const sec = document.getElementById(page);
      return (sec && typeof dashboardLayoutCardName === 'function' && dashboardLayoutCardName(sec)) || page;
    }
    function oneSectionIcon(page) {
      const nav = oneSectionNavItem(page), icon = nav && nav.querySelector('.oc-nav-emoji');
      return icon ? icon.textContent : '';
    }

    // ---- the address -----------------------------------------------------
    function oneSectionAddress(page) {
      return '#' + (page === ONE_SECTION_AGENT_PAGE ? encodeURIComponent(_ocSelectedAgent || '') : 'section-' + page);
    }
    // Pure: what an address asks for: { kind: 'section', page }, { kind:
    // 'agent', name }, or { kind: 'dialog' } for one that opens a dialog over
    // the section that is already there.
    function oneSectionAsk(hash, sectionOf) {
      const h = String(hash || '').replace(/^#/, '');
      if (/^(config|settings)\//.test(h) || h.indexOf('plan=') === 0) return { kind: 'dialog' };
      const page = sectionOf();
      if (page) return { kind: 'section', page: page };
      if (!h) return { kind: 'section', page: ONE_SECTION_HOME };
      let name = h;
      try { name = decodeURIComponent(h); } catch (e) { /* as it is */ }
      return { kind: 'agent', name: name };
    }
    function oneSectionWriteAddress(page, push) {
      const url = window.hiveURLWithHash ? window.hiveURLWithHash(oneSectionAddress(page)) : oneSectionAddress(page);
      const state = { oneSection: page };
      if (push) history.pushState(state, '', url); else history.replaceState(state, '', url);
    }
    // The browser's back and forward buttons, and a link to a section.
    function oneSectionFromHistory(ev) {
      const ask = oneSectionAsk(location.hash, _ocSectionFromHash);
      if (ask.kind === 'dialog') return;
      _oneChosen = true;
      // An entry this layout wrote is a place the reader comes back to. A
      // link that was followed has no such mark and opens at the top.
      const back = !!(ev && ev.state && ev.state.oneSection);
      if (ask.kind === 'agent') { oneSectionOpenAgent(ask.name, false); return; }
      oneSectionLeaveAgent();
      if (!oneSectionAvailable(ask.page)) { oneSectionFallBack(ask.page); return; }
      oneSectionShow(ask.page, { top: !back, focus: true, address: back ? '' : 'mark' });
    }

    // ---- switching ---------------------------------------------------------
    function oneSectionLeaveAgent() {
      _ocSelectedAgent = null;
      ocStopPanePoll();
      const detail = document.getElementById(ONE_SECTION_AGENT_PAGE);
      if (detail) { detail.classList.remove('active'); detail.innerHTML = ''; }
      ocUpdateFocusedState();
    }
    // The page asked for is not one this viewer has: Overview, and why.
    function oneSectionFallBack(page) {
      const known = !!document.getElementById(oneSectionHost(page));
      oneSectionLeaveAgent();
      oneSectionShow(ONE_SECTION_HOME, { top: true, focus: true, address: 'replace' });
      if (!known || typeof showToast !== 'function') return;
      const bySkin = typeof hiveSkinSectionHidden === 'function' && hiveSkinSectionHidden(oneSectionHost(page));
      const opts = typeof openSkinCoach === 'function' ? { actionLabel: 'Change view', onAction: openSkinCoach } : undefined;
      showToast((bySkin ? 'This skin' : 'Your current view') + ' does not show ' + oneSectionName(page) + '. Showing Overview.', 'info', opts);
    }
    // ocNavigate in this layout: the left menu, the Overview tiles, and every
    // button that goes to a section. The section opens at its top.
    function oneSectionNavigate(section) {
      const page = dashboardAliasSectionId(section);
      _oneChosen = true;
      if (typeof hiveSkinCoachRecordSection === 'function') hiveSkinCoachRecordSection(page);
      // Hidden by the viewer themselves: the click asks for it back.
      if (dashboardSectionHidden(page)) dashboardSetSectionHidden(page, false);
      oneSectionLeaveAgent();
      if (!oneSectionAvailable(page)) { oneSectionFallBack(page); return; }
      const same = page === _onePage;
      oneSectionShow(page, { top: true, focus: true, address: same ? 'replace' : 'push' });
      if (typeof hfOnNavigate === 'function') hfOnNavigate(page);
    }
    // An agent of the left menu is a page of its own.
    function oneSectionOpenAgent(name, push) {
      _oneChosen = true;
      _ocSelectedAgent = name;
      ocRenderAgentDetail();
      ocUpdateFocusedState();
      ocStartPanePoll();
      oneSectionShow(ONE_SECTION_AGENT_PAGE, { top: true, focus: true, address: push ? 'push' : '' });
    }
    // Show a page. how: top (from its top, else its own last place), focus
    // (move the focus to its heading and say so), address ('push', 'replace',
    // 'mark' to note this layout on the entry that is there, '' to leave it).
    function oneSectionShow(page, how) {
      const opts = how || {}, before = _onePage, changed = page !== before;
      if (before && changed) {
        oneSectionPlaceSave();
        oneSectionCloseRowOverlays();
        if (before === ONE_SECTION_MONITOR && typeof hamViewPinDrop === 'function') hamViewPinDrop();
      }
      _oneHold = null;
      _onePage = page;
      _onePending = '';
      oneSectionMark(page);
      oneSectionApplyHidden();
      oneSectionMenu();
      if (opts.address === 'push') oneSectionWriteAddress(page, true);
      else if (opts.address === 'replace') oneSectionWriteAddress(page, false);
      else if (opts.address === 'mark') { try { history.replaceState({ oneSection: page }, '', location.href); } catch (e) { /* not allowed here */ } }
      const el = document.getElementById(oneSectionHost(page));
      if (changed || !before) oneSectionRefresh();
      if (el && page === ONE_SECTION_AGENT_PAGE) el.scrollTop = 0;
      else if (el && opts.top) { sectionToTop(el); oneSectionPlaceQueueSave(); }
      else if (el) oneSectionPlaceRestore(page);
      if (opts.focus) {
        oneSectionFocus(el);
        if (changed && typeof dashboardLayoutAnnounce === 'function') dashboardLayoutAnnounce('Showing ' + (page === ONE_SECTION_AGENT_PAGE ? 'agent ' + (_ocSelectedAgent || '') : oneSectionName(page)) + '.');
      }
    }
    // Focus the section's heading, so the keyboard and a screen reader carry
    // on from the section that was opened. Nothing scrolls for it.
    function oneSectionFocus(el) {
      if (!el) return;
      const part = document.documentElement.getAttribute(ONE_SECTION_PART_ATTR);
      const from = (part && document.getElementById(part)) || el;
      const heading = Array.from(from.querySelectorAll('h1, h2, h3, .dash-card-title, .gov-title, .token-title, .cost-title')).find(h => h.getClientRects().length) || from;
      if (!heading.hasAttribute('tabindex')) heading.setAttribute('tabindex', '-1');
      heading.focus({ preventScroll: true });
    }
    // Every section but the one on screen is hidden, for everybody. The rest
    // of the page also writes `hidden` on some sections (no data yet, a
    // feature that is off): that is kept aside and counts for the section
    // when it is the one on screen.
    function oneSectionApplyHidden() {
      const host = oneSectionCurrentHost();
      if (_oneObserver) oneSectionRecords(_oneObserver.takeRecords(), false);
      oneSectionEls().forEach(function(sec) {
        if (!sec.hasAttribute(ONE_SECTION_OWN_HIDDEN_ATTR)) sec.setAttribute(ONE_SECTION_OWN_HIDDEN_ATTR, sec.hidden ? '1' : '0');
        const want = sec.id === host ? sec.getAttribute(ONE_SECTION_OWN_HIDDEN_ATTR) === '1' : true;
        if (sec.hidden !== want) sec.hidden = want;
      });
      // Written here, not by the page: not the section's own state.
      if (_oneObserver) oneSectionRecords(_oneObserver.takeRecords(), true);
      oneSectionNote();
    }
    // Pure: which of the records tell a section's own hidden state. mine says
    // the `hidden` ones are this layout's own writes.
    function oneSectionRecords(records, mine) {
      let rest = false;
      (records || []).forEach(function(r) {
        const t = r.target;
        if (r.attributeName === 'hidden' && t.hasAttribute('data-dashboard-section')) {
          if (!mine) { t.setAttribute(ONE_SECTION_OWN_HIDDEN_ATTR, t.hidden ? '1' : '0'); rest = true; }
        } else rest = true;
      });
      if (rest) oneSectionQueueSync();
      return rest;
    }
    // What stands in for a section that has nothing to show, or not yet.
    function oneSectionNote() {
      const note = document.getElementById(ONE_SECTION_NOTE_ID);
      if (!note) return;
      const sec = document.getElementById(oneSectionCurrentHost());
      const empty = !!sec && sec.hasAttribute('data-dashboard-section') && oneSectionOwnHidden(sec);
      const text = !empty ? '' : _oneWaiting.size || !window._lastStatus ? 'Loading ' + oneSectionName(_onePage) + '…' : oneSectionName(_onePage) + ' has nothing to show yet.';
      note.hidden = !empty;
      if (note.textContent !== text) note.textContent = text;
    }

    // ---- the left menu -----------------------------------------------------
    // Pure: what one menu entry should be: shown or not, current or not.
    function oneSectionMenuState(page, current, available, viewerHid) {
      return { off: !available && !viewerHid, current: page === current };
    }
    function oneSectionMenu() {
      const current = _onePage;
      oneSectionMenuExtras();
      document.querySelectorAll('.oc-nav-item[data-section], .oc-bottom-bar-item[data-section]').forEach(function(item) {
        const page = item.getAttribute('data-section');
        const st = oneSectionMenuState(page, current, oneSectionAvailable(page), dashboardSectionHidden(page));
        item.classList.toggle(ONE_SECTION_NAV_OFF_CLASS, st.off);
        item.classList.toggle('active', st.current);
        if (st.current) item.setAttribute('aria-current', 'page'); else item.removeAttribute('aria-current');
        if (item.tagName === 'A' && !item.hasAttribute('tabindex')) { item.setAttribute('tabindex', '0'); item.setAttribute('role', 'link'); }
      });
      document.querySelectorAll('.oc-nav-item[data-agent-nav]').forEach(function(item) {
        item.classList.toggle('active', current === ONE_SECTION_AGENT_PAGE && item.getAttribute('data-agent-nav') === _ocSelectedAgent);
      });
    }
    // A section without a menu entry (the long page only scrolls to it) needs
    // one here, or it could not be reached. A skin that brings one in gets it
    // the same way.
    function oneSectionMenuExtras() {
      const group = document.getElementById(ONE_SECTION_NAV_GROUP_ID);
      if (!group) return;
      const have = Array.from(document.querySelectorAll('[' + ONE_SECTION_NAV_EXTRA_ATTR + ']'));
      const need = oneSectionEls().filter(function(sec) {
        const nav = oneSectionNavItem(sec.id);
        return (!nav || nav.hasAttribute(ONE_SECTION_NAV_EXTRA_ATTR)) && oneSectionAvailable(sec.id);
      }).map(sec => sec.id);
      have.forEach(function(a) { if (need.indexOf(a.getAttribute('data-section')) < 0) a.remove(); });
      need.forEach(function(id) {
        if (oneSectionNavItem(id)) return;
        const a = document.createElement('a');
        a.className = 'oc-nav-item';
        a.setAttribute(ONE_SECTION_NAV_EXTRA_ATTR, '1');
        a.setAttribute('data-section', id);
        a.setAttribute('data-action', 'ocNavigate');
        a.setAttribute('data-arg0', id);
        const sec = document.getElementById(id), text = document.createElement('span');
        text.className = 'oc-nav-text';
        text.textContent = dashboardLayoutCardName(sec);
        a.appendChild(text);
        group.appendChild(a);
      });
    }
    // Enter and Space on a menu entry, which is a link without an address.
    function oneSectionMenuKey(ev) {
      if (ev.key !== 'Enter' && ev.key !== ' ') return;
      const item = ev.target && ev.target.classList && ev.target.classList.contains('oc-nav-item') ? ev.target : null;
      if (!item || !item.hasAttribute('data-section') || item.hasAttribute('data-keydown-action')) return;
      ev.preventDefault();
      item.click();
    }

    // ---- only the section on screen works ----------------------------------
    // Pure: true when work for `sections` waits because none of them is on
    // screen. Work that belongs to no section is the page's own and runs.
    function oneSectionGated(key, sections, host) {
      if (!sections || !sections.length || ONE_SECTION_ALWAYS.indexOf(key) >= 0) return false;
      return sections.concat(ONE_SECTION_SHARED[key] || []).indexOf(host) < 0;
    }
    // Asked by the page's one scheduler (js/progressive.js) for every loader
    // and draw it is about to run. What has to wait stays queued: a loader
    // keeps its one place in the queue, a draw keeps the newest data.
    function oneSectionHoldsWork(job) {
      return oneSectionActive() && oneSectionGated(job.key, job.sections, oneSectionCurrentHost());
    }
    // The same for a timer that runs its own function (js/history-sparklines.js).
    function oneSectionHoldsTimer(key) {
      return oneSectionActive() && oneSectionGated(key, ONE_SECTION_TIMERS[key], oneSectionCurrentHost());
    }
    // For a section's own drawing, called straight from its loader: true when
    // the section is away, and then draw runs once when it is shown.
    // True while a section is not on screen in this layout: its elements have
    // no box, so nothing may measure them.
    function oneSectionAway(sectionId) { return oneSectionActive() && oneSectionCurrentHost() !== sectionId; }
    function oneSectionDefer(sectionId, key, draw) {
      if (!oneSectionAway(sectionId)) return false;
      _oneDeferred.set(key, { sectionId, draw });
      return true;
    }
    function oneSectionRan(key) {
      _oneRanAt.set(key, Date.now());
      if (!_oneWaiting.delete(key) || _oneWaiting.size) return;
      oneSectionLoading(false);
    }
    // Pure: what the section on screen has to load now, from its loaders as
    // { key, period, ranAt }: `run` those that did not just run, `stale`
    // those whose data is older than their normal refresh (or never came).
    function oneSectionDue(loaders, now, gap) {
      const run = [], stale = [];
      (loaders || []).forEach(function(l) {
        const age = l.ranAt ? now - l.ranAt : Infinity;
        if (age > gap) run.push(l.key);
        if (age > l.period) stale.push(l.key);
      });
      return { run, stale };
    }
    function oneSectionLoaders(host) {
      const serves = (key, list) => (list || []).concat(ONE_SECTION_SHARED[key] || []).indexOf(host) >= 0;
      const out = [];
      Object.keys(DASHBOARD_TASK_SECTIONS).forEach(function(key) {
        const timer = DASHBOARD_INTERVALS[key];
        if (serves(key, DASHBOARD_TASK_SECTIONS[key]) && (timer || _dashboardBackgroundJobs.has(key))) out.push({ key, period: timer ? timer.ms : ONE_SECTION_DEFAULT_PERIOD_MS, ranAt: _oneRanAt.get(key) || 0 });
      });
      Object.keys(ONE_SECTION_TIMERS).forEach(function(key) {
        const timer = DASHBOARD_INTERVALS[key];
        if (serves(key, ONE_SECTION_TIMERS[key]) && timer) out.push({ key, period: timer.ms, ranAt: _oneRanAt.get(key) || 0 });
      });
      return out;
    }
    // The section on screen changed: draw what it missed, and load afresh.
    function oneSectionRefresh() {
      const host = oneSectionCurrentHost();
      const due = oneSectionDue(oneSectionLoaders(host), Date.now(), ONE_SECTION_REFRESH_GAP_MS);
      _oneWaiting = new Set(due.stale);
      oneSectionLoading(_oneWaiting.size > 0);
      Array.from(_oneDeferred.entries()).forEach(function(e) {
        if (e[1].sectionId !== host) return;
        _oneDeferred.delete(e[0]);
        try { e[1].draw(); } catch (err) { console.error('dashboard redraw ' + e[0] + ' failed', err); }
      });
      due.run.forEach(function(key) {
        const timer = DASHBOARD_INTERVALS[key];
        if (!timer) return; // queued from the start and never run: the wake below runs it
        try { Promise.resolve(dashboardRunInterval(timer)).catch(console.error); } catch (err) { console.error(err); }
      });
      if (host === ONE_SECTION_HOME) oneSectionOverview();
      dashboardProgressiveWake();
    }
    function oneSectionLoading(on) {
      clearTimeout(_oneLoadingTimer);
      const host = oneSectionCurrentHost();
      document.querySelectorAll('.' + ONE_SECTION_LOADING_CLASS).forEach(function(el) { if (!on || el.id !== host) { el.classList.remove(ONE_SECTION_LOADING_CLASS); el.removeAttribute('aria-busy'); } });
      const sec = on ? document.getElementById(host) : null;
      // Overview draws from what the page already has: never a placeholder.
      if (sec && host !== ONE_SECTION_HOME && host !== ONE_SECTION_MONITOR) {
        sec.classList.add(ONE_SECTION_LOADING_CLASS);
        sec.setAttribute('aria-busy', 'true');
      }
      if (on) _oneLoadingTimer = setTimeout(function() { _oneWaiting.clear(); oneSectionLoading(false); }, ONE_SECTION_LOADING_MAX_MS);
      oneSectionNote();
    }
    // The menu's counts that a section's drawing used to write. Called with
    // every status frame, from the frame's own data; nothing is drawn.
    function oneSectionCounts(data) {
      if (!oneSectionActive() || !data) return;
      const host = oneSectionCurrentHost();
      if (host !== ONE_SECTION_HOME) overviewSidebarBadgeSync(data.repos || []);
      if (host !== 'governor') governorSidebarBadgeSync(data);
      if (host !== 'runs-section') runsSidebarBadgeSync(dashboardRunsFromStatus(data));
      oneSectionQueueSync();
    }
    // The tracker payload while the monitor is away: its counts in the menu,
    // the header's "Your turn" and its toast, none of its rows.
    function oneSectionTrackerCounts(d, nowMs, live) {
      const stages = d.stages || [];
      const ctx = { nowMs, stages, moves: {}, viewerLogin: window._hiveGitHubLogin || '', workflows: d.workflows || null, workers: stageTrackerWorkers(window._lastStatus), events: _stageTrackerEvents, sharedPRs: stageTrackerSharedPRs(d.items), items: d.items, starred: _hamStars };
      const rows = stageTrackerRowCount(d.items, ctx);
      const attention = stageTrackerVisible(d.items, { attention: true }, ctx).length;
      const counts = stageTrackerCountsText({ total: rows, from: 0, to: 0 }, rows, attention, stageTrackerOpenCounts(d), attention, stageTrackerFoldedCount(d.items, ctx), stageTrackerStandingCount(d.items), rows);
      const stale = d.open_counts_stale_reason;
      navCountBind(STAGE_TRACKER_COUNT_BADGE_IDS, counts.badge, stale ? 'Counts stale: ' + stale + ' ' + counts.badgeTitle : counts.badgeTitle, !stale && live);
      stageTrackerRenderWaiting(d, nowMs, live);
      oneSectionOverviewQueue();
    }

    // ---- each section's own place ----------------------------------------
    // Pure: the stored places, { page: { top, block, off, rows } }.
    function oneSectionPlacesParse(value) {
      const out = {}, places = value && value.v === ONE_SECTION_VERSION && value.places && typeof value.places === 'object' ? value.places : {};
      Object.keys(places).forEach(function(page) {
        const p = places[page], top = Number(p && p.top);
        if (!Number.isFinite(top) || !(top > 0)) return;
        const b = p.block;
        out[page] = {
          top, off: Number(p.off) || 0,
          block: b && typeof b.sel === 'string' && Number.isInteger(b.idx) && typeof b.print === 'string' ? { sel: b.sel, idx: b.idx, print: b.print } : null,
          rows: (Array.isArray(p.rows) ? p.rows : []).filter(r => r && typeof r.key === 'string' && Number.isFinite(r.off)).map(r => ({ key: r.key, off: r.off })),
        };
      });
      return out;
    }
    function oneSectionPlaceSave() {
      clearTimeout(_onePlaceTimer);
      _onePlaceTimer = 0;
      // Still on the way back to a place: do not write over it.
      if (_oneHold || !_onePage || _onePage === ONE_SECTION_AGENT_PAGE) return;
      const sec = document.getElementById(oneSectionHost(_onePage));
      if (!sec || !sec.getClientRects().length) return;
      if (sec.scrollTop > 0) {
        const held = sectionAnchorOf(sec);
        _onePlaces[_onePage] = Object.assign(held || { block: null, off: 0 }, { top: Math.round(sec.scrollTop), rows: _onePage === ONE_SECTION_MONITOR ? dashboardPlaceRows() : [] });
      } else delete _onePlaces[_onePage];
      hivePrefs.set(ONE_SECTION_PLACES_KEY, { v: ONE_SECTION_VERSION, places: _onePlaces });
    }
    function oneSectionPlaceQueueSave() {
      if (!_onePlaceTimer) _onePlaceTimer = setTimeout(oneSectionPlaceSave, ONE_SECTION_PLACE_SAVE_MS);
    }
    // Back to where the reader left the section. After a reload its content
    // is still arriving, so the place is held until the content is there; the
    // reader's own scrolling, or their going elsewhere, ends that at once.
    function oneSectionPlaceRestore(page) {
      const place = _onePlaces[page];
      const sec = document.getElementById(oneSectionHost(page));
      if (!sec) return;
      if (!place) { sec.scrollTop = 0; return; }
      if (page === ONE_SECTION_MONITOR) hamViewPinFree();
      const hold = _oneHold = { page, place, since: performance.now(), near: false };
      (function step() {
        if (_oneHold !== hold) return;
        if (sectionReaderScrolledAt() > hold.since) { _oneHold = null; return; }
        // The stored position first, then the block or row that was there. A
        // block in a bar that sticks to the top is at the same height at any
        // position, so on its own it would leave the section at its top.
        if (!hold.near) {
          sec.scrollTop = place.top;
          hold.near = Math.abs(sec.scrollTop - place.top) < SECTION_ANCHOR_MIN_DELTA_PX;
        }
        const there = oneSectionPlaceApply(sec, place) && hold.near;
        if (dashboardPopulated() && (there || oneSectionAtEnd(sec))) { _oneHold = null; return; }
        requestAnimationFrame(step);
      })();
    }
    function oneSectionAtEnd(sec) { return sec.scrollTop >= sec.scrollHeight - sec.clientHeight - SECTION_ANCHOR_MIN_DELTA_PX; }
    // One attempt. The monitor goes back to its row, any other section to the
    // block that was at its top, both to the stored position when that is not
    // drawn. Returns true when it is in place.
    function oneSectionPlaceApply(sec, place) {
      if (sec.id === ONE_SECTION_MONITOR && place.rows.length) {
        const panel = hamViewPinPanel();
        const hit = panel ? hamViewPinDelta(place.rows.map(r => ({ key: r.key, top: r.off })), key => hamViewPinRowTop(panel, key), 0) : null;
        if (hit) {
          const before = sec.scrollTop;
          if (Math.abs(hit.delta) >= SECTION_ANCHOR_MIN_DELTA_PX) sec.scrollTop = before + hit.delta;
          hamViewPinCapture();
          return Math.abs(sec.scrollTop - before - hit.delta) < SECTION_ANCHOR_MIN_DELTA_PX;
        }
      }
      return sectionAnchorRestore(sec, place);
    }

    // ---- what is open over the page ----------------------------------------
    // Popovers, menus and questions that belong to a row or a control of the
    // section go with it. What belongs to the whole page stays: Settings, the
    // Getting started checklist, feedback, sign-in, chat, toasts, banners.
    function oneSectionCloseRowOverlays() {
      const run = fn => { try { fn(); } catch (err) { console.error('dashboard overlay close failed', err); } };
      if (typeof stageTrackerCloseMenu === 'function') run(() => stageTrackerCloseMenu(false));
      if (typeof stageTrackerCloseDecisionPop === 'function') run(() => stageTrackerCloseDecisionPop(false));
      if (typeof stageTrackerTrainPopClose === 'function') run(() => stageTrackerTrainPopClose(false));
      if (typeof stageTrackerProvenanceClose === 'function') run(() => stageTrackerProvenanceClose(false));
      if (typeof closeYourTurnMenu === 'function') run(() => closeYourTurnMenu(false));
      if (typeof hideConfigTooltip === 'function') run(hideConfigTooltip);
      // A question asked from inside Settings is Settings' own.
      const settings = document.getElementById('config-overlay');
      if (!(settings && hiveOverlayIsOpen(settings))) document.querySelectorAll('.hive-dialog-overlay').forEach(function(el) { run(() => { if (typeof el.hiveDialogClose === 'function') el.hiveDialogClose(); else el.remove(); }); });
      const opened = function(id, close) { const el = document.getElementById(id); if (el && hiveOverlayIsOpen(el)) run(close); };
      opened('overview-chart-settings-overlay', () => closeOverviewChartSettings());
      opened('activity-monitor-settings-overlay', () => closeStageTrackerSettings());
      opened('activity-monitor-labels-overlay', () => closeStageTrackerLabelDialog());
      opened('nous-config-overlay', () => closeNousConfig());
      // The Merged and queue lists of the monitor's header, and the menu a
      // long press on a row opens.
      if (typeof hamMergedToggle === 'function') run(() => hamMergedToggle(false));
      if (typeof hamQueueToggle === 'function') run(() => hamQueueToggle(false));
      document.querySelectorAll('.hive-row-menu').forEach(el => el.remove());
    }
    // Dialogs written inside a section are hidden with it and, in a browser
    // that anchors fixed boxes to a size container, positioned inside it.
    // They move out to the dashboard root, which this layout does not make a
    // container; ids, classes and handlers are the same.
    function oneSectionLiftDialogs() {
      const root = document.getElementById('hive-dashboard-root');
      if (!root) return;
      root.querySelectorAll('[data-dashboard-section] .config-overlay, [data-dashboard-section] .nous-config-overlay').forEach(function(el) { root.appendChild(el); });
    }
    // Something on a section that is not on screen is about to be scrolled
    // to: a toast's action, a link inside a dialog. Its section is opened
    // first, when it was the reader who asked just now. A background redraw
    // never switches the section.
    function oneSectionBringFor(el, readerActed) {
      if (!oneSectionActive() || !readerActed || !el || !el.closest) return false;
      const sec = el.closest('[data-dashboard-section]');
      if (!sec || sec.id === oneSectionCurrentHost()) return false;
      const part = Object.keys(ONE_SECTION_PARTS).find(p => el.closest('#' + p));
      const page = part || sec.id;
      if (!oneSectionAvailable(page)) return false;
      oneSectionNavigate(page);
      return true;
    }

    // ---- Overview ----------------------------------------------------------
    // Pure: how many open items are in review, from the tracker's own answer
    // for each row; null when the payload does not carry it.
    function oneSectionInReview(items) {
      const known = (items || []).filter(it => it && it.simple);
      return known.length ? known.filter(it => it.simple.stage === 'Review').length : null;
    }
    // What the counts in the left menu count, for a tile that shows the same.
    const ONE_SECTION_COUNT_WORDS = Object.freeze({
      'inbox-section': 'to triage', 'calendar-section': 'live or awaiting approval', 'governor': 'actionable issues / PRs',
      'runs-section': 'active', 'repos-section': 'projects', 'contributors-section': 'online / registered', 'knowledge-section': 'facts',
    });
    function oneSectionMenuCount(page) {
      const nav = oneSectionNavItem(page), badge = nav && nav.querySelector('.oc-nav-count');
      if (!badge || badge.hidden || (badge.style && badge.style.display === 'none')) return '';
      return Array.from(badge.childNodes).filter(n => n.nodeType === 3).map(n => n.textContent).join('').trim();
    }
    // One or two numbers for a tile, only from what the page already holds.
    // '' is a tile with its name alone.
    function oneSectionTileFact(page) {
      const status = window._lastStatus || {};
      const d = typeof _stageTracker !== 'undefined' ? _stageTracker : null;
      if (page === ONE_SECTION_MONITOR) {
        const h = d && d.health;
        return h ? (Number(h.moving) || 0) + ' moving · ' + (Number(h.waiting_for_you) || 0) + ' waiting for you · ' + (Number(h.stuck) || 0) + ' stuck' : '';
      }
      if (page === 'review-queue-section') {
        const n = d ? oneSectionInReview(d.items) : null;
        const loaded = _oneRanAt.has('review-queue');
        return [n === null ? '' : n + ' in review', loaded ? _reviewQueueTotal + ' in the review queue' : ''].filter(Boolean).join(' · ');
      }
      if (page === 'agents-section') {
        const agents = window._lastAgents || [];
        return agents.length ? agents.filter(a => a && a.busy === 'working').length + ' working of ' + agents.length : '';
      }
      if (page === 'token-panel') {
        const t = status.tokens && status.tokens.totals;
        return t && t.sessions ? formatNumber(t.sessions) + ' sessions' : '';
      }
      if (page === 'advisory-section') {
        const n = Number(status.advisoryDigest && status.advisoryDigest.total_count) || 0;
        return n ? n + ' open' : '';
      }
      const count = oneSectionMenuCount(page);
      const word = ONE_SECTION_COUNT_WORDS[page];
      return count && word ? count + ' ' + (count === '1' ? word.replace(/^(project|fact)s$/, '$1') : word) : '';
    }
    // Pure: the tiles. Each opens its section; the number is its own element
    // so a new count changes the text and nothing else.
    function oneSectionTilesHtml(tiles) {
      return (tiles || []).map(t => '<li><button type="button" class="one-tile" data-ux-tier="beginner" data-action="ocNavigate" data-arg0="' + esc(t.page) + '">' +
        '<span class="one-tile-icon" aria-hidden="true">' + esc(t.icon) + '</span><span class="one-tile-name">' + esc(t.name) + '</span>' +
        '<span class="one-tile-fact" data-one-fact="' + esc(t.page) + '"></span></button></li>').join('');
    }
    // Pure: the first few items waiting on the viewer.
    function oneSectionWaitingHtml(w, urlOf, wordsOf) {
      if (!w || w.count === null) return '<p class="one-wait-none">Your turn is still loading.</p>';
      if (!w.count) return '<p class="one-wait-none">Nothing is waiting for you.</p>';
      const items = (w.items || []).slice(0, ONE_SECTION_WAITING_MAX).map(function(it) {
        const ref = esc(String(it.repo || '').split('/').pop() + '#' + it.number), url = urlOf(it);
        return '<li>' + (url ? '<a href="' + esc(url) + '" target="_blank" rel="noopener">' + ref + '</a>' : ref) + ' <span class="one-wait-why">' + esc(wordsOf(it.kind)) + '</span></li>';
      }).join('');
      return '<ul class="one-wait-list">' + items + '</ul><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="showYourTurn" data-arg0="all">Show all ' + w.count + '</button>';
    }
    function oneSectionItemUrl(it) {
      const items = (typeof _stageTracker !== 'undefined' && _stageTracker && _stageTracker.items) || [];
      const hit = items.find(x => x && x.repo === it.repo && Number(x.number) === Number(it.number));
      return hit && /^https?:\/\//.test(String(hit.url || '')) ? hit.url : '';
    }
    // Pure: the health line's four counts, each opening its rows.
    function oneSectionHealthHtml(h) {
      if (!h) return '';
      const part = (filter, word, n, warn) => '<button type="button" class="one-health-part' + (warn && n ? ' one-health-part--attention' : '') + '" data-ux-tier="beginner" data-action="oneSectionHealth" data-arg0="' + filter + '"><b>' + (Number(n) || 0) + '</b> ' + word + '</button>';
      return part('moving', 'moving', h.moving) + part('waiting-for-you', 'waiting for you', h.waiting_for_you) + part('waiting-outside', 'waiting on something else', h.waiting_outside) + part('stuck', 'stuck', h.stuck, true);
    }
    function oneSectionHealth(filter) {
      ocNavigate(ONE_SECTION_MONITOR);
      if (_onePage === ONE_SECTION_MONITOR && String(_stageTrackerFilter.health || '') !== filter) hamFilter('health', filter);
    }
    function oneSectionOverviewQueue() {
      if (oneSectionCurrentHost() === ONE_SECTION_HOME) dashboardRenderSection('one-overview', [ONE_SECTION_HOME], oneSectionOverview);
    }
    function oneSectionOverview() {
      const box = document.getElementById('one-overview');
      if (!box || !oneSectionActive()) return;
      box.hidden = false;
      const d = typeof _stageTracker !== 'undefined' ? _stageTracker : null;
      const health = document.getElementById('one-overview-health');
      setIfChanged(health, oneSectionHealthHtml(d && d.health) || '<span class="one-wait-none">The health line is still loading.</span>');
      setIfChanged(document.getElementById('one-overview-waiting'), oneSectionWaitingHtml(d ? stageTrackerYourTurn(d) : null, oneSectionItemUrl, stageTrackerWaitKindWords));
      const tiles = oneSectionPages().filter(p => p !== ONE_SECTION_HOME).map(p => ({ page: p, name: oneSectionName(p), icon: oneSectionIcon(p) }));
      const sig = JSON.stringify(tiles), list = document.getElementById('one-overview-tiles');
      if (sig !== _oneTilesSig) { _oneTilesSig = sig; list.innerHTML = oneSectionTilesHtml(tiles); }
      list.querySelectorAll('[data-one-fact]').forEach(function(el) {
        const fact = oneSectionTileFact(el.getAttribute('data-one-fact'));
        if (el.textContent !== fact) el.textContent = fact;
      });
    }

    // ---- what the skin, the level or a feature changed ------------------
    // Pure: what to do about the page on screen after such a change. known:
    // the answers that say which sections this viewer has are in. pending: a
    // page the address asked for that was not there yet. chosen: the reader
    // has opened something themselves since the load.
    function oneSectionNext(st) {
      if (st.pending && st.pendingOpen && !st.chosen) return { show: st.pending };
      if (!st.open && st.known) return { home: true };
      return {};
    }
    function oneSectionKnown(page) {
      if (!window._lastStatus) return false;
      if (page === ONE_SECTION_AGENT_PAGE) return true;
      if (performance.now() - _oneStartedAt > ONE_SECTION_SETTLE_MS) return true;
      if (typeof hiveExperienceMatrix === 'function' && !hiveExperienceMatrix()) return false;
      // A feature says it is on with an answer of its own, after the status.
      const nav = oneSectionNavItem(page);
      return !(nav && nav.hidden);
    }
    // An agent, or a doctor, the hive has. Until it said which, any name is.
    function oneSectionAgentThere(name) {
      const lists = [window._lastAgents, window._lastDoctors, window._configuredAgents].filter(Array.isArray);
      return !lists.some(l => l.length) || lists.some(l => l.some(a => (a && a.name || a) === name));
    }
    function oneSectionQueueSync() {
      if (_oneSyncQueued) return;
      _oneSyncQueued = true;
      queueMicrotask(function() { _oneSyncQueued = false; oneSectionSync(); });
    }
    function oneSectionSync() {
      if (!oneSectionActive() || !_onePage) return;
      const agent = _onePage === ONE_SECTION_AGENT_PAGE;
      const next = oneSectionNext({
        open: agent ? oneSectionAgentThere(_ocSelectedAgent) : oneSectionAvailable(_onePage), known: oneSectionKnown(_onePage),
        pending: _onePending, pendingOpen: !!_onePending && oneSectionKnown(_onePending) && oneSectionAvailable(_onePending), chosen: _oneChosen,
      });
      if (next.show) { oneSectionShow(next.show, { address: 'replace' }); return; }
      if (next.home) {
        // Gone with a change of skin, level or feature: Overview, quietly at
        // load, with a word when the reader was on it.
        if (agent) { oneSectionLeaveAgent(); oneSectionShow(ONE_SECTION_HOME, { address: 'replace' }); } // an address that names nothing
        else if (_oneChosen) oneSectionFallBack(_onePage);
        else { _onePending = _onePage; const wanted = _onePending; oneSectionShow(ONE_SECTION_HOME, { address: 'replace' }); _onePending = wanted; }
        return;
      }
      oneSectionApplyHidden();
      oneSectionMenu();
      if (window._lastStatus && typeof hiveExperienceMatrix === 'function' && hiveExperienceMatrix()) {
        const last = JSON.stringify({ v: ONE_SECTION_VERSION, ids: oneSectionPages() });
        if (hivePrefs.text(ONE_SECTION_LAST_KEY) !== last) hivePrefs.set(ONE_SECTION_LAST_KEY, last);
      }
      oneSectionOverviewQueue();
    }

    // ---- the setting -----------------------------------------------------
    function oneSectionSetting() { return oneSectionPrefOn(hivePrefs.get(ONE_SECTION_KEY, null)); }
    // Both choices are written down: no value is the default, not a choice.
    function oneSectionStore(on) {
      if (hivePrefs.set(ONE_SECTION_KEY, { v: ONE_SECTION_VERSION, on: !!on })) return true;
      showToast('This browser does not let the dashboard store the layout setting.', 'error');
      return false;
    }
    // The button in the page header: switch now. The page is loaded again, so
    // each layout starts the way it always does; the address keeps the
    // section, and it opens in the other layout.
    function oneSectionToggle() {
      const on = !oneSectionSetting();
      if (!oneSectionStore(on)) return;
      if (oneSectionActive()) oneSectionPlaceSave();
      window.location.reload();
    }
    // The choice in Settings: stored now, applied by a reload the viewer
    // starts, so nothing they have not saved in Settings is lost.
    function oneSectionSettingChange(value) {
      const on = value === 'one';
      if (!oneSectionStore(on)) return;
      if (on === oneSectionActive()) { showToast('Dashboard layout: no change.', 'info'); return; }
      showToast('Dashboard layout saved: ' + (on ? 'one section at a time' : 'one long page') + '. It applies when the page is loaded again.', 'success', { actionLabel: 'Reload now', onAction: () => window.location.reload() });
    }
    function renderOneSectionSetting() {
      const on = oneSectionSetting();
      const option = (value, label, picked) => '<option value="' + value + '"' + (picked ? ' selected' : '') + '>' + label + '</option>';
      return '<div class="config-section" id="dashboard-one-section-settings">' +
        '<h3>Dashboard layout</h3>' +
        '<p class="text-muted fs-base">One section on screen at a time, chosen from the left menu, with an Overview page to start from, or one long page with every section. The setting is kept in this browser. The button in the page header switches it too.</p>' +
        '<div class="config-field-row"><div class="config-field"><label for="dashboard-one-section-select">Layout</label>' +
        '<select id="dashboard-one-section-select" data-ux-tier="beginner" data-change-action="oneSectionSettingChange" data-arg-types="v">' +
        option('one', 'One section at a time (default)', on) + option('long', 'One long page', !on) + '</select></div></div></div>';
    }
    function oneSectionButtons() {
      const on = oneSectionActive();
      const title = on ? 'Show one long page instead of one section at a time' : 'Show one section at a time instead of one long page';
      document.querySelectorAll('[data-one-section-toggle]').forEach(function(btn) {
        btn.setAttribute(btn.getAttribute('role') === 'menuitemcheckbox' ? 'aria-checked' : 'aria-pressed', String(on));
        btn.title = title;
        if (!btn.hasAttribute('role')) btn.setAttribute('aria-label', title);
      });
    }

    // Many banners at once: they scroll by themselves, so the section keeps
    // most of the window. One or two are never capped, which would clip what
    // opens from them.
    function oneSectionNoticesFit(notices) {
      notices.classList.toggle('one-notices-tall', notices.scrollHeight > window.innerHeight * ONE_SECTION_NOTICES_SHARE);
    }

    // The long page opens at its top. The menu says so until something is
    // chosen: the markup marks no entry, because the script knows which.
    function oneSectionLongPageMenu() {
      if (typeof oneSectionOn !== 'function') return; // the main script by itself
      const home = oneSectionNavItem(ONE_SECTION_HOME);
      if (home && !document.querySelector('.oc-nav-item.active')) home.classList.add('active');
    }
    function initOneSection() {
      oneSectionButtons();
      if (!oneSectionActive()) { oneSectionLongPageMenu(); return; }
      _oneStartedAt = performance.now();
      _onePlaces = oneSectionPlacesParse(hivePrefs.get(ONE_SECTION_PLACES_KEY, null));
      try { if ('scrollRestoration' in history) history.scrollRestoration = 'manual'; } catch (e) { /* not allowed here */ }
      const root = document.getElementById('hive-dashboard-root');
      if (!root) return;
      const note = document.createElement('div');
      note.id = ONE_SECTION_NOTE_ID;
      note.className = 'one-section-note';
      note.setAttribute('role', 'status');
      note.hidden = true;
      root.appendChild(note);
      oneSectionLiftDialogs();
      const notices = document.getElementById('dash-notices');
      if (notices && typeof ResizeObserver !== 'undefined') new ResizeObserver(() => oneSectionNoticesFit(notices)).observe(notices);
      // An address without a section (a dialog that closed clears it) keeps
      // naming the section that is on screen.
      const urlWith = window.hiveURLWithHash;
      if (urlWith) window.hiveURLWithHash = hash => urlWith(hash && hash !== '#' ? hash : oneSectionAddress(_onePage || ONE_SECTION_HOME));
      _oneObserver = new MutationObserver(records => oneSectionRecords(records, false));
      oneSectionEls().forEach(sec => _oneObserver.observe(sec, { attributes: true, attributeFilter: ['class', 'hidden', 'style'] }));
      document.querySelectorAll('.oc-nav-item[data-section]').forEach(item => _oneObserver.observe(item, { attributes: true, attributeFilter: ['class', 'hidden', 'style'] }));
      _oneObserver.observe(root, { childList: true });
      window.addEventListener('popstate', oneSectionFromHistory);
      document.addEventListener('hive:experience-layer', oneSectionQueueSync);
      setTimeout(oneSectionQueueSync, ONE_SECTION_SETTLE_MS);
      document.addEventListener('keydown', oneSectionMenuKey);
      document.addEventListener('scroll', function(ev) { if (ev.target && ev.target.id === oneSectionCurrentHost()) oneSectionPlaceQueueSave(); }, { capture: true, passive: true });
      window.addEventListener('pagehide', oneSectionPlaceSave);
      // The page the address asks for. The boot part has it on screen.
      const ask = oneSectionAsk(location.hash, _ocSectionFromHash);
      if (ask.kind === 'agent') { _ocSelectedAgent = ask.name; oneSectionShow(ONE_SECTION_AGENT_PAGE, { address: 'mark' }); return; }
      _ocSelectedAgent = null;
      const page = ask.kind === 'section' ? ask.page : ONE_SECTION_HOME;
      const booted = document.documentElement.getAttribute(ONE_SECTION_PART_ATTR) || document.documentElement.getAttribute(ONE_SECTION_ATTR);
      const exists = !!document.getElementById(oneSectionHost(page)) && document.getElementById(oneSectionHost(page)).hasAttribute('data-dashboard-section');
      if (!exists || (booted === ONE_SECTION_HOME && page !== ONE_SECTION_HOME)) {
        oneSectionShow(ONE_SECTION_HOME, { address: 'replace' });
        if (exists) _onePending = page;
      } else oneSectionShow(page, { address: ask.kind === 'dialog' ? '' : location.hash ? 'mark' : 'replace' });
    }
    // After js/section-size.js and js/page-place.js, which start the same way.
    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initOneSection);
      else queueMicrotask(initOneSection);
    }
