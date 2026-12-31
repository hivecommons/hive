    // The phone-only count line above the list: one button that is the Waiting
    // on you chip (same hamFilter action). '' when nothing is parked on anyone.
    // The freshness line below it is driven by the payload's generated_at and
    // re-stamped by the tracker clock, not a fake timer.
    function stageTrackerAttentionLineHtml(waiting, attention, on, fresh) {
      const banner = (!waiting && !attention) ? '' : `<button type="button" class="ham-attn-line" data-action="hamFilter" data-arg0="waitingOnYou" data-arg1="toggle" aria-pressed="${on ? 'true' : 'false'}" title="${on ? 'Show every row again' : 'Show only the rows in your turn'}"><span aria-hidden="true">⚠</span> ${waiting} in your turn · ${attention} need${attention === 1 ? 's' : ''} attention</button>`;
      return banner + (fresh || '');
    }
    // "updated 12s ago" for the phone freshness line. Seconds under a minute,
    // the shared short words after that.
    function stageTrackerFreshAgeText(at, nowMs) {
      if (!at) return '';
      const ageMs = Math.max(0, (Number(nowMs) || Date.now()) - at);
      const sec = Math.floor(ageMs / 1000);
      if (sec < 60) return sec + 's';
      return typeof stageTrackerShortAgo === 'function' ? stageTrackerShortAgo(ageMs) : '';
    }
    // The one statement on how old the board is (hivecommons/hive#28040): the
    // age of the data on screen, or that it is not updating. "" with no data.
    // After a failed draw the rows are older than the payload in hand, so the
    // age is that of the last payload that was drawn (_stageTrackerShownAt).
    function stageTrackerFreshWords(d, nowMs, pollError) {
      const at = Date.parse((typeof _stageTrackerShownAt === 'string' && _stageTrackerShownAt) || (d && d.generated_at) || '') || 0;
      if (!at) return '';
      const age = stageTrackerFreshAgeText(at, nowMs);
      if (!pollError) return 'updated ' + age + ' ago';
      return 'not updating: ' + (stageTrackerSignedOut(pollError) ? 'sign in again' : 'retrying') + ' · data from ' + age + ' ago';
    }
    function stageTrackerSignedOut(pollError) { return pollError === 'HTTP 401' || pollError === 'HTTP 403'; }
    function stageTrackerFreshLineHtml(d, nowMs) {
      const failing = typeof _stageTrackerPollError === 'string' ? _stageTrackerPollError : '';
      return (failing ? '' : '<span class="ham-fresh-dot" aria-hidden="true">●</span> ') + esc(stageTrackerFreshWords(d, nowMs, failing));
    }
    function stageTrackerFreshHtml(d, nowMs) {
      const at = Date.parse((d && d.generated_at) || '') || 0;
      if (!at) return '';
      const density = typeof stageTrackerDensity === 'function' ? stageTrackerDensity() : 'compact';
      const comfortable = density === 'comfortable';
      return `<div class="ham-fresh" aria-live="off"><span class="ham-fresh-age">${stageTrackerFreshLineHtml(d, nowMs)}</span><span class="ham-density" role="group" aria-label="Row density"><button type="button" class="ham-chip ham-density-opt" id="activity-monitor-density-compact" data-action="hamDensitySet" data-arg0="compact" data-arg-types="s" data-ham-density-opt="compact" aria-pressed="${comfortable ? 'false' : 'true'}" title="Compact rows (default)">Compact</button><button type="button" class="ham-chip ham-density-opt" id="activity-monitor-density-comfortable" data-action="hamDensitySet" data-arg0="comfortable" data-arg-types="s" data-ham-density-opt="comfortable" aria-pressed="${comfortable ? 'true' : 'false'}" title="Comfortable rows: larger text and taller actions">Comfortable</button></span><button type="button" class="ham-fresh-pull" data-action="hamFreshRefresh" title="Refresh the activity monitor now">pull to refresh</button></div>`;
    }
    function hamFreshRefresh() {
      if (typeof fetchStageTracker === 'function') fetchStageTracker();
    }
    function stageTrackerPagerHtml(page) {
      if (page.pages <= 1) return '';
      return `<nav class="ham-pager" aria-label="Tracker pages"><button type="button" class="ham-chip" data-action="hamFilter" data-arg0="page" data-arg1="prev"${page.page <= 1 ? ' disabled' : ''} aria-label="Previous page">‹ Prev</button><span>page ${page.page} of ${page.pages}</span><button type="button" class="ham-chip" data-action="hamFilter" data-arg0="page" data-arg1="next"${page.page >= page.pages ? ' disabled' : ''} aria-label="Next page">Next ›</button></nav>`;
    }

    // The Repo filter's options: `owner/repo (12)`, each number the rows that
    // option would draw under the other filters in force (never the Repo
    // filter itself). A project with nothing matching still lists, at (0), so
    // an idle repository stays visible rather than vanishing from the menu.
    function stageTrackerRepoOptionsHtml(counts, active) {
      const repo = r => `<option value="${esc(r)}"${r === active ? ' selected' : ''}>${esc(r)} (${Number(counts.byRepo[r]) || 0})</option>`;
      const all = `<option value=""${active ? '' : ' selected'}>All repos (${Number(counts.all) || 0})</option>`;
      return all + counts.repos.map(repo).join('');
    }

    // The empty state before the first payload: the shape of a row list, not
    // a zero. Named so the mock/probe row count is one constant.
    const STAGE_TRACKER_SKELETON_ROWS = 4;
    function stageTrackerSkeletonHtml() {
      let out = '<div class="ham-skeleton" role="status" aria-busy="true" aria-label="Loading the activity monitor">';
      for (let i = 0; i < STAGE_TRACKER_SKELETON_ROWS; i++) {
        out += '<div class="ham-skeleton-row"><span class="ham-skeleton-line ham-skeleton-line-lead"></span><span class="ham-skeleton-line"></span></div>';
      }
      return out + '</div>';
    }
    // One hydrate attempt per page: a missing cache falls through to the
    // skeleton, and a cached payload renders through the normal path once.
    var _stageTrackerCacheHydrated = false;
    // Signature of the view controls (filters, sort, page, grouping) the last
    // render drew. A change rebuilds the list from scratch; it is not rows
    // arriving or leaving, so nothing flashes (stageTrackerViewSignature).
    var _stageTrackerViewSig = '';

    // "updated 12s ago" — re-stamped every STAGE_TRACKER_CLOCK_MS without a
    // fetch; amber once the payload is older than two TTLs or once the poll
    // itself is failing (pollError = short reason, '' = ok). Where the server
    // took the payload from (fresh, cache, or stale while it rebuilds) is not
    // the page's own state, so it is in the hover only.
    function stageTrackerUpdatedHtml(d, nowMs, pollError, pollErrorSinceMs) {
      const at = Date.parse((d && d.generated_at) || '') || 0;
      if (!at) return '';
      const ageMs = Math.max(0, nowMs - at);
      const ttlMs = (Number(d.cache_ttl_s) || 0) * 1000;
      const failing = !!pollError;
      const countsStale = d.open_counts_stale_reason;
      const stale = !!countsStale || failing || (ttlMs > 0 && ageMs > 2 * ttlMs);
      const src = d.source === 'fresh' && !failing ? 'built for this request' : 'from the server cache';
      const failTip = failing ? '. Not updating (' + pollError + (pollErrorSinceMs ? ', since ' + agentNowClockTime(pollErrorSinceMs, nowMs) : '') + '): the dashboard keeps showing this payload until the server answers again' : '';
      const words = esc(stageTrackerFreshWords(d, nowMs, pollError));
      return `<span class="ham-updated${stale ? ' ham-stale' : ''}" title="${esc('Payload built ' + agentNowClockTime(at, nowMs) + ' ' + src + (ttlMs ? '; the server rebuilds it at most every ' + Math.round(ttlMs / 1000) + 's and makes no GitHub call per request' : '') + failTip + (countsStale ? '. ' + countsStale : ''))}">${failing ? `<span class="ham-poll-failing">${words}</span>` : words}${countsStale ? ' · counts incomplete' : ''}</span>`;
    }
    function stageTrackerTickClock() {
      if (typeof stageTrackerRowResultExpire === 'function') stageTrackerRowResultExpire(document, Date.now());
      // The line lives in the attention block on desktop and in the sticky
      // bar's slot on a phone; one class query covers both hosts.
      const fresh = document.querySelector('.ham-fresh-age');
      if (fresh && _stageTracker) {
        const at = Date.parse(_stageTracker.generated_at || '') || 0;
        if (at) fresh.innerHTML = stageTrackerFreshLineHtml(_stageTracker, Date.now());
      }
      const el = document.querySelector('#activity-monitor-meta .ham-updated');
      if (!el || !_stageTracker) return;
      const wrap = document.createElement('span');
      wrap.innerHTML = stageTrackerUpdatedHtml(_stageTracker, Date.now(), _stageTrackerPollError, _stageTrackerPollErrorSince);
      if (wrap.firstChild) el.replaceWith(wrap.firstChild);
    }
    function stageTrackerPollFailed(reason) {
      if (!_stageTrackerPollError) _stageTrackerPollErrorSince = Date.now();
      _stageTrackerPollError = reason;
      stageTrackerTickClock();
      if (!stageTrackerSignedOut(reason)) stageTrackerRetrySoon();
    }
    function stageTrackerPollOk() {
      _stageTrackerPollError = '';
      _stageTrackerPollErrorSince = 0;
      clearTimeout(_stageTrackerRetryTimer);
      _stageTrackerRetryTimer = _stageTrackerRetries = 0;
    }
    // While the read or the draw fails the page asks again by itself, sooner
    // than the poll at first, then every last step (hivecommons/hive#28040).
    const STAGE_TRACKER_RETRY_MS = [2000, 4000, 8000, 15000];
    var _stageTrackerRetryTimer = 0;
    var _stageTrackerRetries = 0;
    function stageTrackerRetrySoon() {
      if (_stageTrackerRetryTimer) return;
      const wait = STAGE_TRACKER_RETRY_MS[Math.min(_stageTrackerRetries++, STAGE_TRACKER_RETRY_MS.length - 1)];
      _stageTrackerRetryTimer = setTimeout(() => {
        _stageTrackerRetryTimer = 0;
        if (document.hidden) { _stageTrackerNudgeSkipped = true; return; }
        fetchStageTracker();
      }, wait);
    }

    // ---- Drawing a payload (hivecommons/hive#28040) ----
    // A payload counts as shown once it is drawn. A draw that threw used to
    // leave the old rows on screen while the next 304 said "updated 2s ago".
    var _stageTrackerUndrawn = false;
    // generated_at of the payload whose rows are on screen.
    var _stageTrackerShownAt = '';
    function stageTrackerDraw(d) {
      try {
        try { renderStageTracker(d); } catch (err) {
          console.error('[hive] activity monitor: the board could not be drawn', err);
          const plain = stageTrackerPlainBoard(_stageTracker, err);
          renderStageTracker(plain);
        }
        _stageTrackerUndrawn = false;
      } catch (err) {
        _stageTrackerUndrawn = true;
        stageTrackerDropGone(_stageTracker);
        stageTrackerPollFailed('this page could not draw the board');
        return false;
      }
      stageTrackerDrawn();
      return true;
    }
    // The server confirmed the payload in hand. One that could not be drawn is
    // drawn again first; only drawn rows are up to date.
    function stageTrackerDrawn() {
      if (_stageTrackerUndrawn) { stageTrackerDraw(_stageTracker); return; }
      _stageTrackerShownAt = (_stageTracker && _stageTracker.generated_at) || '';
      stageTrackerPollOk();
      stageTrackerTickClock();
    }
    // The payload with each row that cannot be drawn replaced by a plain one:
    // its number, title and stage, without the parts that may be malformed. A
    // row that fails even so is left out. Both are logged. Throws `err` again
    // when no single row is the cause.
    function stageTrackerPlainBoard(d, err) {
      let found = 0;
      const items = [];
      for (const it of (d && Array.isArray(d.items) ? d.items : [])) {
        let bad = stageTrackerRowFault(it, d);
        if (!bad) { items.push(it); continue; }
        found++;
        console.error('[hive] activity monitor: drew a plain row for ' + (it && it.repo) + '#' + (it && it.number), bad);
        const plain = stageTrackerPlainItem(it);
        bad = plain ? stageTrackerRowFault(plain, d) : bad;
        if (bad) console.error('[hive] activity monitor: left the row out', bad); else items.push(plain);
      }
      if (!found) throw err;
      return Object.assign({}, d, { items });
    }
    function stageTrackerPlainItem(it) {
      if (!it || typeof it !== 'object' || !it.repo || !Number(it.number)) return null;
      const out = {};
      for (const k of Object.keys(it)) if (it[k] === null || typeof it[k] !== 'object') out[k] = it[k];
      return Object.assign(out, { repo: String(it.repo), title: String(it.title || ''), modifiers: [], linked_prs: [] });
    }
    // What a row throws on its way through the filters, the sort and the row
    // itself, on its own; null when it draws.
    function stageTrackerRowFault(it, d) {
      try {
        const nowMs = Date.now(), stages = d.stages || [], one = Object.assign({}, d, { items: [it] });
        const f = stageTrackerNormalizeFilter(_stageTrackerFilter);
        (it.linked_prs || []).forEach(lp => stageTrackerItemKey(stageTrackerLinkedPRItem(it, lp)));
        stageTrackerMergeState(one, null);
        stageTrackerColMap([it], stages);
        stageTrackerTerminalView(one, nowMs);
        const ctx = Object.assign({}, _stageTrackerFilterCtx, {
          nowMs, stages, moves: {}, viewerLogin: window._hiveGitHubLogin || '', workflows: d.workflows || null,
          workers: stageTrackerWorkers(window._lastStatus), events: _stageTrackerEvents, noteTuck: stageTrackerNoteTuckSetting(),
          sharedPRs: stageTrackerSharedPRs([it]), items: [it], starred: _hamStars,
        });
        for (const only of [f, { attention: true }, stageTrackerDefaultFilter()]) stageTrackerVisible([it], only, ctx);
        stageTrackerSort([it, it], stages, f, { phone: stageTrackerPhone(), workflows: ctx.workflows });
        stageTrackerRowCount([it], ctx);
        stageTrackerLabelFacets([it], f, 0, _hamStars, ctx);
        const simple = stageTrackerSimpleOn();
        if (simple) { stageTrackerSimpleSort([it, it], [it], f.dir); stageTrackerPRGroups([it]); }
        (simple ? stageTrackerSimpleRowHtml : stageTrackerRowHtml)(it, stages, Object.assign({}, ctx, { prevRow: null, nextRow: null, trains: 0, trainIndex: {} }));
        return null;
      } catch (err) { return err || new Error('unknown'); }
    }
    // Rows the server no longer lists leave even when the board cannot be
    // drawn. A pull request named on another row is still listed.
    function stageTrackerDropGone(d) {
      const el = document.getElementById('activity-monitor-panel');
      if (!el || !d || !Array.isArray(d.items)) return;
      const listed = new Set();
      for (const it of d.items) {
        if (!it) continue;
        listed.add(stageTrackerItemKey(it));
        for (const lp of (Array.isArray(it.linked_prs) ? it.linked_prs : [])) if (lp) listed.add(stageTrackerPRKey(lp.repo || it.repo, lp.number));
      }
      for (const row of Array.from(el.querySelectorAll('[data-ham-key]'))) {
        const key = row.getAttribute('data-ham-key') || '';
        if (/\/(issue|pr)#\d+$/.test(key) && !listed.has(key)) row.remove();
      }
    }

    // The page the reader chose, while the list is too short to have it. One
    // short answer (a hive that is starting, a poll that read half) used to
    // put them on page 1 for good. It comes back with the rows, unless the
    // reader scrolled or paged since, or it has been gone for a while.
    const STAGE_TRACKER_PAGE_KEEP_MS = 120000;
    let _stageTrackerPageGone = { page: 0 };
    // The list the page belongs to: every filter, the order and the grouping.
    function stageTrackerPageList(f) { return stageTrackerViewSignature(Object.assign({}, f, { page: 0 }), _stageTrackerGroup); }
    function stageTrackerPageKeep(f, nowMs) {
      if (!f) { _stageTrackerPageGone = { page: 0 }; return; }
      if (_stageTrackerPageGone.page !== f.page) _stageTrackerPageGone = { page: f.page, list: stageTrackerPageList(f), at: nowMs, shown: typeof performance !== 'undefined' ? performance.now() : 0 };
    }
    // The page to ask for now.
    function stageTrackerPageKept(f, nowMs) {
      const gone = _stageTrackerPageGone, page = f.page;
      if (!gone.page || nowMs - gone.at > STAGE_TRACKER_PAGE_KEEP_MS || gone.list !== stageTrackerPageList(f)) return page;
      if (typeof sectionReaderScrolledAt === 'function' && sectionReaderScrolledAt() > gone.shown) return page;
      return Math.max(page, gone.page);
    }

    function renderStageTracker(data, countRefresh = false) {
      if (typeof hamUpdateWaits === 'function') {
        const readers = _stageTrackerViewSig !== stageTrackerViewSignature(stageTrackerNormalizeFilter(_stageTrackerFilter), _stageTrackerGroup);
        if (hamUpdateWaits(data, countRefresh, readers)) return;
        data = hamUpdateTake(data, readers);
      }
      const updateMark = typeof hamUpdateBegin === 'function' ? hamUpdateBegin() : null;
      // The 095 caption ships without its countdown so the payload (and its
      // ETag) stays byte-stable while a soak runs (#28840); the page adds
      // the words back here, before anything reads the captions.
      if (data && typeof data === 'object' && typeof stageTrackerSoakCaptionsLive === 'function') stageTrackerSoakCaptionsLive(data);
      if (data && typeof data === 'object') { _stageTracker = data; stageTrackerReconcileMerges(data); stageTrackerNoteOpened(data); stageTrackerNoteMoves(data); }
      if (typeof stageTrackerApplyDensity === 'function') stageTrackerApplyDensity();
      // Row-action feedback rides the payload: a result toast leaves and a
      // row stops "acting" once the item it targets reads a new state.
      if (data && typeof data === 'object' && typeof stageTrackerResultToastsSync === 'function') { stageTrackerNoteEvents(data); stageTrackerResultToastsSync(data); stageTrackerPendingExpire(data); }
      const el = document.getElementById('activity-monitor-panel');
      if (!el) return;
      const nowMs = Date.now();
      // Rows under a "Merging" hold the payload already dropped ride along (#15245).
      const held = typeof stageTrackerMergingHoldView === 'function' ? stageTrackerMergingHoldView(_stageTracker, _stageTrackerMergingHold, nowMs) : _stageTracker;
      const d = typeof stageTrackerTerminalView === 'function' ? stageTrackerTerminalView(held, nowMs) : held;
      if (!d || d.status === 'initializing' || !Array.isArray(d.items)) {
        // A reload used to paint "Waiting for the first scan…" and a 0 badge
        // for as long as the first poll took, even with rows from a moment
        // ago. If the previous payload is still cached, draw it (honestly
        // stale, via its own generated_at) instead of the empty state; with
        // no cache at all, draw the rows' shape, never a zero count.
        if (!_stageTracker && !_stageTrackerCacheHydrated && typeof stageTrackerCacheLoad === 'function') {
          _stageTrackerCacheHydrated = true;
          const cached = stageTrackerCacheLoad();
          if (cached) { renderStageTracker(cached); return; }
        }
        if (typeof stageTrackerPreparationVisualSync === 'function') stageTrackerPreparationVisualSync(null, [], [], [], nowMs);
        if (typeof stageTrackerNativeQueueSync === 'function') stageTrackerNativeQueueSync(null, [], nowMs, '');
        if (typeof stageTrackerExecutionSync === 'function') stageTrackerExecutionSync(null, nowMs);
        stageTrackerSidebarCountsUnknown();
        setIfChanged(el, typeof stageTrackerSkeletonHtml === 'function' ? stageTrackerSkeletonHtml() : '');
        return;
      }
      // The monitor is not on screen (js/one-section.js): the counts, "Your
      // turn" and the toasts stay live, the rows are drawn when it is shown.
      if (typeof oneSectionDefer === 'function' && oneSectionDefer('activity-monitor-section', 'tracker', () => stageTrackerDraw())) {
        oneSectionTrackerCounts(d, nowMs, !!data || countRefresh);
        return;
      }
      const f = _stageTrackerFilter = stageTrackerNormalizeFilter(_stageTrackerFilter);
      const pageWas = f.page;
      if (typeof stageTrackerPageKept === 'function') f.page = stageTrackerPageKept(f, nowMs);
      if (typeof stageTrackerTerminalEvents === 'function') stageTrackerTerminalEvents(nowMs);
      const stages = d.stages || [];
      const repos = Array.from(new Set(d.items.map(it => it.repo).filter(Boolean))).sort();
      const viewerLogin = window._hiveGitHubLogin || '';
      const filer = document.getElementById('activity-monitor-filed-by');
      if (filer) {
        const want = stageTrackerFiledByOptions(d.items, f.filedBy, viewerLogin);
        if (filer.innerHTML !== want) filer.innerHTML = want;
        if (f.filedBy === '@me' && !viewerLogin) filer.selectedIndex = -1;
      }
      const sortCols = document.getElementById('activity-monitor-sort-columns');
      if (sortCols && typeof stageTrackerSortColumnOptions === 'function') {
        const want = stageTrackerSortColumnOptions(stages, d.workflows).map(o => `<option value="${esc(o.value)}">${esc(o.label)}</option>`).join('');
        if (sortCols.innerHTML !== want) sortCols.innerHTML = want;
      }
      stageTrackerSyncToolbar(f);
      // Simple view: one-answer rows, oldest first (tracker-row-simple.js).
      const simple = typeof stageTrackerSimpleOn === 'function' && stageTrackerSimpleOn();
      if (typeof stageTrackerSimpleSyncToolbar === 'function') stageTrackerSimpleSyncToolbar(simple);
      const ctx = { nowMs, stages, moves: _stageTrackerMoves, viewerLogin };
      // Workflow-model columns for bound repositories (hivecommons/hive#17620).
      ctx.workflows = d.workflows || null;
      ctx.workers = stageTrackerWorkers(window._lastStatus);
      ctx.events = _stageTrackerEvents;
      ctx.noteTuck = stageTrackerNoteTuckSetting();
      ctx.sharedPRs = stageTrackerSharedPRs(d.items);
      ctx.items = d.items;
      ctx.starred = _hamStars;
      _stageTrackerFilterCtx = ctx;
      // The Repo filter's own options, each carrying the row count it would
      // draw under every other filter in force (#HAM repo counts). Populated
      // here, not above, because the count needs the finished ctx.
      const sel = document.getElementById('activity-monitor-repo');
      if (sel) {
        const want = stageTrackerRepoOptionsHtml(stageTrackerRepoCounts(d.items, f, ctx), f.repo);
        if (sel.innerHTML !== want) sel.innerHTML = want;
      }
      // Repo chips ride the setting against how many repos the payload spans.
      if (stageTrackerRepoChipOn(stageTrackerRepoChipSetting(), repos.length)) ctx.repoChips = { primary: stageTrackerPrimaryRepo(), active: f.repo };
      const visible = stageTrackerVisible(d.items, f, ctx);
      const sorted = f.sort === 'progress' ? stageTrackerProgressSort(visible, d, f.dir, stages) : simple && f.sort === 'furthest' ? stageTrackerTrainContiguous(stageTrackerSimpleSort(visible, d.items, f.dir)) : stageTrackerTrainContiguous(stageTrackerSort(visible, stages, f, { phone: stageTrackerPhone(), workflows: ctx.workflows }));
      // Simple view: the issues one pull request fixes are one entry from here
      // to the page's rows (tracker-pr-group.js). membersOf is what it holds.
      const fold = simple && typeof stageTrackerPRGroupFold === 'function' ? stageTrackerPRGroupFold(sorted, stageTrackerPRGroups(d.items)) : null;
      const membersOf = fold ? it => stageTrackerPRGroupMembers(it, fold.units) : undefined;
      const weightOf = fold ? it => membersOf(it).length : undefined;
      const lined = fold ? fold.rows : sorted;
      const prepared = typeof stageTrackerPreparationOrderRows === 'function' ? stageTrackerPreparationOrderRows(d, lined, stages) : lined;
      // Starred rows lead in every order, filtered or grouped (then within
      // each group). A TV display is a shared screen, nobody's own stars.
      // Shared-PR contiguity still keeps secondary rows with their primary.
      const pinStars = typeof stageTrackerStarredFirst === 'function' && !(typeof stageTrackerDisplayTv === 'function' && stageTrackerDisplayTv());
      const preparedPinned = pinStars ? (fold ? stageTrackerPRGroupStarredFirst(prepared, fold.units, d, f.kind, stages, _hamStars) : stageTrackerStarredFirst(prepared, d, f.kind, stages, _hamStars)) : prepared;
      // Shared-PR groups last, so a secondary issue always sits right after
      // its primary whatever the lead sort or train put between them; the
      // groups a viewer folded leave their secondaries out of the list.
      // Guarded: test harnesses lift renderStageTracker without tracker-words-core.
      const sharing = typeof stageTrackerSharedPRContiguous === 'function';
      // Only the Detailed view draws the fold's caret, so only it folds.
      const collapsedShared = simple || !sharing ? {} : _stageTrackerSharedCollapsed;
      ctx.shared = sharing ? Object.assign(stageTrackerSharedPRGroups(preparedPinned, stages), { collapsed: collapsedShared }) : null;
      const ordered = sharing ? stageTrackerSharedPRContiguous(preparedPinned, stages, collapsedShared) : preparedPinned;
      const foldedShared = preparedPinned.length - ordered.length;
      // A TV display (display=1&density=tv) shows the rows that fit the
      // screen, ungrouped, with "+N more" in place of the pager.
      const tv = typeof stageTrackerDisplayTv === 'function' && stageTrackerDisplayTv();
      // Group → Contributor (hivecommons/hive#22383, off by default) pages
      // like the repo grouping, one header per person.
      const byPerson = _stageTrackerGroup === 'contributor' && typeof stageTrackerPersonGroups === 'function';
      const grouping = (_stageTrackerGroup === 'repo' || byPerson) && !tv;
      const holding = !tv && typeof hamPageBegin === 'function', pageList = holding ? stageTrackerPageList(f) : '';
      if (holding) hamPageBegin(pageList, f.page);
      const page = tv
        ? stageTrackerDisplayCapPage(ordered, stageTrackerDisplayTvCap(), weightOf)
        : grouping
          ? stageTrackerGroupPage(byPerson ? stageTrackerPersonGroups(ordered, { collapsed: _stageTrackerCollapsed, membersOf }) : stageTrackerGroups(ordered, { primary: stageTrackerPrimaryRepo(), collapsed: _stageTrackerCollapsed, stages, membersOf }), f, weightOf)
          : stageTrackerPage(ordered, f, weightOf);
      const clamped = !tv && page.page !== f.page;
      if (typeof stageTrackerPageKeep === 'function') stageTrackerPageKeep(clamped ? f : null, nowMs);
      if (clamped) f.page = page.page;
      const pagedByData = f.page !== pageWas;
      if (holding) hamPageDrawn(pageList, page.page, page.page === page.pages, page.rows.map(e => grouping ? e.item : e).filter(Boolean).map(stageTrackerItemKey));
      // Rows bound to a workflow model wear its columns (tracker-workflows.js),
      // so the header over them must be that model's too (hivecommons/hive#18002:
      // hive-default names over cncf-techdocs chevrons). Ungrouped, the
      // page is partitioned by model (stable, first-seen order) with a
      // header per run; grouped, a group header carries its own columns
      // when the sticky header is another model's. The sticky header is
      // the lead row's. A hive with no binding resolves one run, no model.
      const wfRuns = !simple && !grouping && ctx.workflows && typeof stageTrackerWorkflowRuns === 'function' ? stageTrackerWorkflowRuns(page.rows, ctx, pinStars && _hamStars.size ? stageTrackerStarredRows(ordered, d, f.kind, stages, _hamStars) : null) : null;
      if (wfRuns && wfRuns.length > 1) page.rows = wfRuns.reduce((all, run) => all.concat(run.rows), []);
      const leadRepo = page.rows.length ? (grouping ? (byPerson ? ((page.rows[0].group.rows[0] || {}).repo || '') : page.rows[0].group.repo) : page.rows[0].repo) : '';
      ctx.leadWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, leadRepo) : null;
      // A folded secondary is not filtered out: it counts toward the total.
      if (foldedShared > 0) page.total += foldedShared;
      // The rows this render draws (this page, group headers aside), for
      // stageTrackerPRListedOwnRow: a covered issue defers to its PR's row
      // only when that row is actually on screen. Kept beside the payload,
      // not on it — the payload object stays the server's.
      _stageTrackerRows = page.rows.map(e => grouping ? e.item : e).filter(Boolean);
      if (membersOf) _stageTrackerRows = _stageTrackerRows.flatMap(membersOf);
      if (typeof stageTrackerPreparationVisualSync === 'function') stageTrackerPreparationVisualSync(d, ordered, page.rows, stages, nowMs);
      if (typeof stageTrackerNativeQueueSync === 'function') stageTrackerNativeQueueSync(d, page.rows, nowMs, f.repo);
      if (typeof prtOverlapSync === 'function') prtOverlapSync(d);
      if (typeof stageTrackerExecutionSync === 'function') stageTrackerExecutionSync(d, nowMs);
      // Attention is counted in rows: the ones the Needs attention toggle
      // would show on top of the filters in force.
      const attention = stageTrackerVisible(d.items, Object.assign({}, f, { attention: true }), ctx).length;
      // The badge is the default view's row count, whatever the filters say;
      // the "filtered out" number is measured against the rows of the kind
      // tab in force, so shown + filtered out is always that tab's total.
      const allRows = stageTrackerRowCount(d.items, ctx);
      const tabRows = stageTrackerRowSet(d.items, f.kind).length;
      // The sidebar pill, the header lead and the "of N" line come out of
      // one stageTrackerCountsText call per render, so they cannot
      // disagree: allRows is the count the pill shows (owner: rows, not
      // items — a covering PR shares its issue's row); needs-attention is the
      // warn-coloured header suffix and the pill's tooltip, counted over every
      // row regardless of filter. The same count lands on the monitor
      // header's own pill, the one chrome-less views can see.
      const attentionAll = stageTrackerVisible(d.items, { attention: true }, ctx).length;
      const counts = stageTrackerCountsText(page, allRows, attention, stageTrackerOpenCounts(d), attentionAll, stageTrackerFoldedCount(d.items, ctx), stageTrackerStandingCount(d.items), tabRows);
      const countsStale = d.open_counts_stale_reason;
      setSectionSummary('activity-monitor-section', (countsStale ? '<span class="text-warn">Counts stale</span> · ' : '') + counts.header.replace(/(\d+) needs? attention/, m => `<span class="text-warn">${m}</span>`));
      navCountBind(STAGE_TRACKER_COUNT_BADGE_IDS, counts.badge, countsStale ? `Counts stale: ${countsStale} ${counts.badgeTitle}` : counts.badgeTitle, !countsStale && (!!data || countRefresh));
      stageTrackerRenderWaiting(d, nowMs, !!data || countRefresh);
      // Freshness: on a phone it rides the meta line just above the sticky
      // bar (whose 100px acceptance budget the two filter rows already fill),
      // so the fold is unchanged; desktop keeps it in the attention block.
      const phoneFresh = typeof stageTrackerPhoneLayout === 'function' && stageTrackerPhoneLayout();
      const attnLine = document.getElementById('activity-monitor-attn-line');
      let freshHtml = '';
      if (typeof stageTrackerFreshHtml === 'function' && (attnLine || phoneFresh)) freshHtml = stageTrackerFreshHtml(d, nowMs);
      if (attnLine) setIfChanged(attnLine, stageTrackerAttentionLineHtml(stageTrackerYourTurn(d).count || 0, attentionAll, f.waitingOnYou, phoneFresh ? '' : freshHtml));
      if (typeof stageTrackerRenderHealth === 'function') stageTrackerRenderHealth(d);
      if (typeof stageTrackerRenderFlow === 'function') stageTrackerRenderFlow(d);
      if (typeof stageTrackerApplyDensity === 'function') stageTrackerApplyDensity();
      if (typeof stageTrackerPhoneBarSync === 'function') stageTrackerPhoneBarSync();
      const labelsEl = document.getElementById('activity-monitor-labels');
      if (labelsEl) setIfChanged(labelsEl, stageTrackerLabelsHtml(stageTrackerLabelFacets(d.items, f, stageTrackerYourTurn(d).count, _hamStars, ctx)));
      stageTrackerRenderLabelDialog();
      const meta = document.getElementById('activity-monitor-meta');
      if (meta) setIfChanged(meta, `<span class="ham-count"${counts.note ? ` title="${esc(counts.note)}"` : ''}>${esc(counts.showing)}</span>${stageTrackerUpdatedHtml(d, nowMs, _stageTrackerPollError, _stageTrackerPollErrorSince)}${stageTrackerPagerHtml(page)}${phoneFresh ? freshHtml : ''}`);
      const foot = document.getElementById('activity-monitor-meta-foot');
      if (foot) setIfChanged(foot, tv ? stageTrackerDisplayMoreHtml(page.more) : page.pages > 1 ? `<span class="ham-count">${esc(counts.showing)}</span>${stageTrackerPagerHtml(page)}` : '');
      let effect = stageTrackerMotionEffect(stageTrackerMotionSetting(), stageTrackerReducedMotion());
      if (typeof stageTrackerDisplayEffect === 'function') effect = stageTrackerDisplayEffect(effect);
      // A filter / sort / paging / grouping change is a view change: the rows
      // it swaps are not arrivals and departures, so the first paint and every
      // view change suppress the row flash (the reconcile still runs).
      const viewSig = stageTrackerViewSignature(f, _stageTrackerGroup);
      const viewChanged = _stageTrackerViewSig !== '' && _stageTrackerViewSig !== viewSig && !pagedByData;
      _stageTrackerViewSig = viewSig;
      // A view change is the viewer's own: the pin holds rows across data
      // refreshes only, and must not chase a row to wherever a new sort or
      // filter put it.
      if (viewChanged && typeof hamViewPinDrop === 'function') hamViewPinDrop();
      const rowOpts = { effect, hidden: document.hidden, suppress: viewChanged, reduced: stageTrackerReducedMotion() };
      if (!visible.length && !Object.keys(_stageTrackerCelebrating).length) {
        _stageTrackerMoves = {};
        stageTrackerSelectionSync(el, []);
        if (typeof stageTrackerPeekClose === 'function') stageTrackerPeekClose(false);
        const emptyHtml = (typeof stageTrackerPreparationMissingRows === 'function' ? stageTrackerPreparationMissingRows().map(row => row.html).join('') : '') + `<div class="ham-empty">${d.items.length ? 'Nothing matches the current filters.' : esc(countsStale || 'Nothing open is being tracked right now.')}</div>`;
        // The counter goes back to its toolbar home before the header
        // (and its slot) leaves with the rows.
        if (el.querySelector('[data-ham-key]')) {
          stageTrackerReconcile(el, [], rowOpts);
          // Departing rows are held, then collapse; the empty line follows
          // them out once hold and collapse have both had their time.
          if (el.querySelector('.ham-leaving')) { setTimeout(() => { if (!el.querySelector('[data-ham-key]')) setIfChanged(el, emptyHtml); }, STAGE_TRACKER_ROW_GONE_MS * 1.5); return; }
        }
        setIfChanged(el, emptyHtml);
        return;
      }
      // Grouped: header rows keyed group:owner/repo sit between the item
      // rows; the reconcile treats them like any keyed row (kept while
      // unchanged, collapsed out with their last row).
      // A row celebrating its merge is pinned past the payload that
      // dropped it (stageTrackerPinnedRows) until its moment is over.
      // A merge train's rows carry a header line and a rail (#15117); the
      // row renderer sees its neighbours to close the rail on the last one.
      const pageItems = stageTrackerAdoptOrphanPRs(page.rows.map(e => grouping ? e.item : e));
      // Every train on the page, so a queue word can name its train when
      // there is more than one and each train's rows share a rail accent.
      const trains = typeof stageTrackerTrainIndex === 'function' ? stageTrackerTrainIndex(pageItems) : { count: 0, index: {} };
      const drawRow = simple ? stageTrackerSimpleRowHtml : stageTrackerRowHtml;
      const itemRow = (it, i, rail) => {
        const near = Object.assign({}, ctx, { prevRow: i > 0 && pageItems[i - 1] ? pageItems[i - 1] : null, nextRow: pageItems[i + 1] ? pageItems[i + 1] : null, trains: trains.count, trainIndex: trains.index, simpleTrain: rail });
        const unit = fold && fold.units.get(stageTrackerItemKey(it));
        if (unit) return stageTrackerPRGroupRow(unit, it, stages, near);
        return { key: stageTrackerItemKey(it), html: drawRow(it, stages, near) };
      };
      const rowOf = (e, i, rail) => grouping && !e.item
        ? { key: e.group.key, html: byPerson ? stageTrackerPersonGroupHeaderHtml(e.group, d) : stageTrackerGroupHeaderHtml(e.group, stages, ctx) }
        : itemRow(pageItems[i], i, rail);
      const trainRows = simple ? stageTrackerSimpleRows(grouping ? page.rows : pageItems, rowOf, stages) : stageTrackerTrainRows(page.rows, rowOf, typeof stageTrackerTrainWhere === 'function' ? stageTrackerTrainWhere(ordered, d.items) : null);
      const inlineRows = !simple && typeof stageTrackerPreparationInlineRows === 'function' ? stageTrackerPreparationInlineRows(trainRows, pageItems, stages) : trainRows;
      const runRows = wfRuns && wfRuns.length > 1 ? stageTrackerWorkflowRunHeaderRows(inlineRows, wfRuns, stages) : inlineRows;
      const headHtml = simple ? stageTrackerSimpleHeaderHtml() : typeof stageTrackerColumnsHeaderHtml === 'function' ? stageTrackerColumnsHeaderHtml(ctx.leadWorkflow, stages) : stageTrackerHeaderHtml(stages);
      const rows = stageTrackerPinnedRows(el, [{ key: STAGE_TRACKER_HEADER_KEY, html: headHtml }].concat(runRows), nowMs, it => drawRow(it, stages, ctx));
      const rec = stageTrackerReconcile(el, rows, rowOpts);
      if (updateMark) hamUpdateEnd(updateMark);
      if (rec.deferred) stageTrackerScheduleSettle();
      // Selection is keyed on the row, never baked into its HTML, so a kept
      // node stays selected across the refresh and a departed row leaves it.
      stageTrackerSelectionSync(el, rows.flatMap(r => [r.key].concat(r.subs || [])));
      if (typeof stageTrackerPeekSync === 'function') stageTrackerPeekSync();
      if (typeof stageTrackerHeaderSortSync === 'function') stageTrackerHeaderSortSync(el, f);
      if (typeof stageTrackerPendingSync === 'function') stageTrackerPendingSync(el);
      stageTrackerCueAgeSync(el, nowMs);
      stageTrackerCueTick();
      if (tv) stageTrackerDisplayMeasureRows(el);
      // Moves play once, on the render that follows the payload; a filter
      // or paging re-render of the same payload does not replay them.
      if (Object.keys(_stageTrackerMoves).length) { stageTrackerAnimateMoves(el); _stageTrackerMoves = {}; }
    }

    // Stateful: reduce the payload to columns, diff against the previous
    // one, and keep the moves for the render that follows.
    function stageTrackerNoteMoves(d) {
      const next = stageTrackerColMap(d && d.items, d && d.stages);
      _stageTrackerMoves = stageTrackerColMoves(_stageTrackerCols, next);
      _stageTrackerCols = next;
    }

    // The endpoint is served from a server-side cache with an ETag; a poll
    // that matches it costs one 304 and no re-render. The filter/sort state
    // is restored from storage on the first fetch.
    // SSE nudges arrive once per status publish and once per webhook
    // delivery, uncoalesced: a busy hive sent ~36 a minute, each a refetch
    // and a reconcile of the list. The first nudge in a window fetches at
    // once; the rest collapse into one trailing fetch when the window ends.
    // A nudge that lands while the tab is hidden is remembered and served
    // on the next visibilitychange instead.
    const STAGE_TRACKER_NUDGE_COALESCE_MS = 2000;
    let _stageTrackerNudgeTimer = null;
    let _stageTrackerNudgeAt = 0;
    let _stageTrackerNudgeSkipped = false;
    function stageTrackerNudge(now) {
      now = typeof now === 'number' ? now : Date.now();
      if (document.hidden) { _stageTrackerNudgeSkipped = true; return false; }
      const wait = _stageTrackerNudgeAt + STAGE_TRACKER_NUDGE_COALESCE_MS - now;
      if (wait <= 0) { _stageTrackerNudgeAt = now; fetchStageTracker(); return true; }
      if (!_stageTrackerNudgeTimer) {
        _stageTrackerNudgeTimer = setTimeout(() => {
          _stageTrackerNudgeTimer = null;
          _stageTrackerNudgeAt = Date.now();
          if (document.hidden) { _stageTrackerNudgeSkipped = true; return; }
          fetchStageTracker();
        }, wait);
      }
      return false;
    }
    function stageTrackerResumeIfSkipped() {
      if (!_stageTrackerNudgeSkipped) return;
      _stageTrackerNudgeSkipped = false;
      _stageTrackerNudgeAt = Date.now();
      fetchStageTracker();
    }
