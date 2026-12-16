    /* ---- Your turn -------------------------------------------------------
       One concept, one name, one set (hivecommons/hive#24141 P0-3). The
       stage tracker payload carries your_turn (the same block as
       waiting_on_human, stage_tracker_waiting.go): every open item parked on
       the signed-in operator / maintainers, with a kind (needs-decision,
       triage, ready-for-human-merge, approve-needed, re-review-requested,
       returned-to-contributor, returned-to-contributor-offline,
       other-human-wait) and who the wait is attributed to. The Overview
       tile, the topbar pill, the sidebar badge and the activity monitor
       chip all read this one count and open the same list, filtered by the
       same vocabulary (?filter=waiting-on-you deep-links to it). */
    const STAGE_TRACKER_YOUR_TURN_WORD = 'Your turn';
    const STAGE_TRACKER_WAITING_TOAST_GAP_MS = 10 * 60 * 1000;
    const STAGE_TRACKER_WAITING_TOOLTIP_MAX = 5;
    const STAGE_TRACKER_WAITING_TOAST_NUMBERS = 3;
    const STAGE_TRACKER_WAITING_TOAST_KEY = 'hive-waiting-on-you-toast-at';
    const STAGE_TRACKER_WAITING_FILTER_PARAM = 'waiting-on-you';
    // The Your turn list's sub-filters, in order. Each names the server's
    // wait kinds it keeps; All keeps every item in the set. The same list
    // is drawn on every surface that opens the set, and the hub board pins
    // it verbatim (TestActivityDisplay_DefinesTrackerViewGlobalsWithSpokeValues),
    // so it stays one line the contract test can read.
    const STAGE_TRACKER_YOUR_TURN_FILTERS = [ { id: 'all', label: 'All', kinds: [] }, { id: 'decisions', label: 'Decisions', kinds: ['needs-decision'] }, { id: 'triage', label: 'Triage', kinds: ['triage'] }, { id: 'review-merge', label: 'Review & merge', kinds: ['ready-for-human-merge', 're-review-requested', 'approve-needed'] }, { id: 'release', label: 'Release to agent', kinds: ['returned-to-contributor', 'returned-to-contributor-offline', 'other-human-wait'] } ];
    const STAGE_TRACKER_WAIT_KIND_WORDS = {
      'needs-decision': 'needs your decision',
      'triage': 'needs your triage',
      'ready-for-human-merge': 'ready for you to merge',
      'approve-needed': 'needs your approval',
      'returned-to-contributor': 'contributor online, grace elapsed — adopt or wait',
      'returned-to-contributor-offline': 'contributor offline — adopt or reroute',
      're-review-requested': 'waiting on a re-review',
      'other-human-wait': 'needs a person',
    };
    var _stageTrackerWaitingPrevCount = null;

    // Pure: does item belong in the Your turn sub-filter `id`? An unknown id
    // is All, so a stale stored value never hides the set.
    function stageTrackerYourTurnMatch(item, id) {
      const spec = STAGE_TRACKER_YOUR_TURN_FILTERS.find(f => f.id === id) || STAGE_TRACKER_YOUR_TURN_FILTERS[0];
      return !spec.kinds.length || spec.kinds.indexOf(String((item && item.wait_kind) || '')) >= 0;
    }

    // The your_turn block (waiting_on_human on an older spoke), rebuilt from
    // the per-item flags when the header block is absent. One function for
    // every surface, so they cannot compute different numbers.
    function stageTrackerYourTurn(d) {
      const w = d && (d.your_turn || d.waiting_on_human);
      if (w) return { count: Array.isArray(w.items) && Number.isSafeInteger(w.count) && w.count >= 0 ? w.count : null, items: Array.isArray(w.items) ? w.items : [] };
      if (!Array.isArray(d?.items)) return { count: null, items: [] };
      const items = d.items.filter(it => it && it.waiting_on_you && !it.nested_under)
        .map(it => ({ repo: it.repo, number: it.number, type: it.kind, kind: it.wait_kind || 'other-human-wait', since: it.stage_since, who: 'operator' }));
      return { count: items.length, items };
    }

    function stageTrackerWaitKindWords(kind) { return STAGE_TRACKER_WAIT_KIND_WORDS[kind] || STAGE_TRACKER_WAIT_KIND_WORDS['other-human-wait']; }

    // Tooltip: "N in your turn" then the five longest waits, one per line.
    function stageTrackerWaitingTitle(w, nowMs) {
      if (!w.count) return 'Nothing is in your turn';
      const lines = w.items.slice(0, STAGE_TRACKER_WAITING_TOOLTIP_MAX).map(it => {
        const since = it.since ? Date.parse(it.since) : NaN;
        const ago = Number.isFinite(since) && nowMs ? ' · ' + stageTrackerActedAgo(nowMs - since) : '';
        const who = it.who && it.who !== 'operator' ? ' (@' + it.who + ')' : '';
        return it.repo.split('/').pop() + '#' + it.number + ' — ' + stageTrackerWaitKindWords(it.kind) + who + ago;
      });
      const more = w.count > lines.length ? '\n… and ' + (w.count - lines.length) + ' more' : '';
      return w.count + ' in your turn — click to show\n' + lines.join('\n') + more;
    }

    // Sidebar badge, topbar pill, activity monitor chip and the Overview
    // tile. Called from renderStageTracker on every payload; every one of
    // them reads the same count and opens the same list.
    function stageTrackerRenderWaiting(d, nowMs, live = true) {
      const w = stageTrackerYourTurn(d);
      const badge = document.getElementById('activity-monitor-waiting-badge');
      if (w.count === null) {
        navCountDelta(badge, null);
        _stageTrackerWaitingPrevCount = null;
        return;
      }
      const title = stageTrackerWaitingTitle(w, nowMs);
      if (badge) {
        badge.textContent = String(w.count);
        badge.title = title;
        badge.setAttribute('aria-label', w.count + ' in your turn');
        if (w.count) badge.removeAttribute('data-zero'); else badge.setAttribute('data-zero', '');
        navCountDelta(badge, w.count, w.count + ' in your turn', live);
      }
      const pill = document.getElementById('oc-waiting-on-you');
      if (pill) {
        pill.hidden = !w.count;
        pill.title = title;
        pill.setAttribute('aria-label', w.count + ' in your turn — show in the activity monitor');
        // Phones show only the dot and this count (responsive.css).
        pill.setAttribute('data-count', String(w.count));
        const label = pill.querySelector('.nav-chip__label');
        if (label) label.textContent = STAGE_TRACKER_YOUR_TURN_WORD + ' · ' + w.count;
      }
      const chip = document.getElementById('activity-monitor-waiting');
      if (chip) chip.textContent = w.count ? STAGE_TRACKER_YOUR_TURN_WORD + ' (' + w.count + ')' : STAGE_TRACKER_YOUR_TURN_WORD;
      // The Overview tile is the fourth surface: patch its number from the
      // same block when the tracker payload lands after the tile drew. The
      // data attributes go with the text so the KPI machinery (the count-up
      // animation and its delta) reads the same number the tile shows, not
      // the card value it was rendered with; renderOverviewKPIs draws this
      // count directly once _stageTracker is in hand, so a re-render cannot
      // revert the tile in between.
      const tile = document.getElementById('overview-tile-your-turn-count');
      if (tile) {
        tile.textContent = String(w.count);
        tile.setAttribute('data-overview-kpi-value', String(w.count));
        tile.setAttribute('data-overview-kpi-display', String(w.count));
      }
      const compact = document.getElementById('activity-monitor-compact-waiting');
      const compactN = compact && compact.querySelector('.ham-chip-n');
      if (compactN) { compactN.textContent = String(w.count); compactN.hidden = !w.count; }
      stageTrackerWaitingToast(w, nowMs);
    }

    // One toast per ten minutes at most, only when the count rose since the
    // previous payload, never in kiosk mode (a wall display cannot act).
    // The item set the operator last dismissed with the ×; the same set
    // never toasts again until it changes.
    let _stageTrackerWaitingDismissedSig = '';
    function stageTrackerWaitingSig(w) {
      return w.items.map(it => (it.repo || '') + '#' + it.number).sort().join(',');
    }

    function stageTrackerWaitingToast(w, nowMs) {
      const prev = _stageTrackerWaitingPrevCount;
      _stageTrackerWaitingPrevCount = w.count;
      if (prev === null || w.count <= prev) return;
      if (typeof window.hiveKioskMode === 'function' && window.hiveKioskMode()) return;
      let last = 0;
      try { last = Number(localStorage.getItem(STAGE_TRACKER_WAITING_TOAST_KEY)) || 0; } catch {}
      if (nowMs - last < STAGE_TRACKER_WAITING_TOAST_GAP_MS) return;
      const sig = stageTrackerWaitingSig(w);
      if (sig === _stageTrackerWaitingDismissedSig) return;
      try { localStorage.setItem(STAGE_TRACKER_WAITING_TOAST_KEY, String(nowMs)); } catch {}
      if (typeof showToast !== 'function') return;
      showToast(stageTrackerWaitingToastText(w), 'warning', { actionLabel: 'Show', onAction: () => showYourTurn('all'), autoDismissMs: stageTrackerToastMs('info'), dismissible: true, onDismiss: () => { _stageTrackerWaitingDismissedSig = sig; } });
    }

    function stageTrackerWaitingToastText(w) {
      const nums = w.items.slice(0, STAGE_TRACKER_WAITING_TOAST_NUMBERS).map(it => '#' + it.number).join(', ');
      const tail = w.count > STAGE_TRACKER_WAITING_TOAST_NUMBERS ? ' …' : '';
      return w.count + (w.count === 1 ? ' item is' : ' items are') + ' in your turn — ' + nums + tail;
    }

    // Land on the Activity Monitor with only the Your turn rows, narrowed to
    // one sub-filter. Every surface calls this, so every click resolves to
    // the same list with the same vocabulary. hamYourTurnFilter implies the
    // Your turn filter (it sets waitingOnYou itself), so there is one call,
    // one save and one render.
    function showYourTurn(which) {
      if (typeof ocNavigate === 'function') ocNavigate('activity-monitor-section');
      if (typeof hamYourTurnFilter === 'function') hamYourTurnFilter(which || 'all');
    }
    // The sidebar's activity monitor item is the same click as the pill and
    // the tile: it always opens the Your turn list — at zero included — so
    // a stored sub-filter or a stale waitingOnYou state cannot leave a
    // different list behind.
    function showYourTurnSection() { showYourTurn('all'); }

    // ?filter=waiting-on-you (from a notification link or the pill's URL)
    // applies the filter once, then drops the parameter so a reload does
    // not re-apply it over whatever the operator chose next.
    function stageTrackerApplyUrlFilter() {
      let url;
      try { url = new URL(window.location.href); } catch { return false; }
      if (url.searchParams.get('filter') !== STAGE_TRACKER_WAITING_FILTER_PARAM) return false;
      url.searchParams.delete('filter');
      url.hash = '#section-activity-monitor-section';
      try { history.replaceState(null, '', url.toString()); } catch {}
      stageTrackerLoadFilter();
      _stageTrackerFilter.waitingOnYou = true;
      stageTrackerSaveFilter();
      return true;
    }
