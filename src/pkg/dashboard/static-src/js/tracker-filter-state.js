    // URL views (hivecommons/hive#15924): `am.*` query parameters describe a
    // filter and group so a display link reproduces the view in a fresh
    // browser profile. waitingOnYou is per-user and stays on the one-shot
    // `?filter=waiting-on-you`; it is never an `am.*` key.
    // tracker url view helpers begin
    const STAGE_TRACKER_URL_PREFIX = 'am.';
    const STAGE_TRACKER_URL_KEYS = ['kind', 'repo', 'q', 'age', 'author', 'filedBy', 'acted', 'sort', 'col', 'dir', 'stages', 'labels', 'needsHuman', 'onHold', 'attention'];
    const STAGE_TRACKER_URL_BOOLS = ['needsHuman', 'onHold', 'attention'];
    const STAGE_TRACKER_URL_LISTS = ['stages', 'labels'];
    const STAGE_TRACKER_URL_CREDENTIAL_PARAMS = ['token', 'access_token'];
    // Pure: the { filter, group } an `am.*` URL describes, or null when it
    // carries no `am.*` parameter. Values go through
    // stageTrackerNormalizeFilter, so an unknown one falls back to its default.
    function stageTrackerFilterFromUrl(href) {
      let url;
      try { url = new URL(href); } catch { return null; }
      const p = url.searchParams;
      if (!Array.from(p.keys()).some(k => k.indexOf(STAGE_TRACKER_URL_PREFIX) === 0)) return null;
      const raw = {};
      for (const k of STAGE_TRACKER_URL_KEYS) {
        const v = p.get(STAGE_TRACKER_URL_PREFIX + k);
        if (v === null) continue;
        if (STAGE_TRACKER_URL_LISTS.indexOf(k) >= 0) raw[k] = v.split(',').map(l => l.trim()).filter(Boolean);
        else if (STAGE_TRACKER_URL_BOOLS.indexOf(k) >= 0) raw[k] = v === '1' || v === 'true';
        else raw[k] = v;
      }
      const g = p.get(STAGE_TRACKER_URL_PREFIX + 'group');
      return { filter: stageTrackerNormalizeFilter(raw), group: STAGE_TRACKER_GROUPS.indexOf(g) >= 0 ? g : STAGE_TRACKER_GROUP_DEFAULT };
    }
    // Pure: href with `am.*` set to describe filter + group. Defaults are
    // omitted; other query params and the hash are kept; credentials never
    // ride along.
    function stageTrackerViewUrl(href, filter, group) {
      let url;
      try { url = new URL(href); } catch { return ''; }
      for (const k of Array.from(url.searchParams.keys())) {
        if (k.indexOf(STAGE_TRACKER_URL_PREFIX) === 0 || STAGE_TRACKER_URL_CREDENTIAL_PARAMS.indexOf(k) >= 0) url.searchParams.delete(k);
      }
      url.username = '';
      url.password = '';
      const f = stageTrackerNormalizeFilter(filter);
      const d = stageTrackerDefaultFilter();
      for (const k of STAGE_TRACKER_URL_KEYS) {
        if (STAGE_TRACKER_URL_LISTS.indexOf(k) >= 0) { if (f[k].length) url.searchParams.set(STAGE_TRACKER_URL_PREFIX + k, f[k].join(',')); continue; }
        if (f[k] === d[k]) continue;
        url.searchParams.set(STAGE_TRACKER_URL_PREFIX + k, STAGE_TRACKER_URL_BOOLS.indexOf(k) >= 0 ? '1' : String(f[k]));
      }
      if (STAGE_TRACKER_GROUPS.indexOf(group) >= 0 && group !== STAGE_TRACKER_GROUP_DEFAULT) url.searchParams.set(STAGE_TRACKER_URL_PREFIX + 'group', group);
      return url.toString();
    }
    // tracker url view helpers end
    // Display playlists (hivecommons/hive#15932): a display-mode URL may
    // carry repeated `am.view` params, each a URL-encoded `am.*` query
    // string, plus `interval=Ns|Nm` (10 s–1 h, default 60 s). The playlist
    // lives entirely in the URL — there are no named presets anywhere. A
    // view is today an `am.*` tracker filter; another view kind would be one
    // more branch in stageTrackerPlaylistView.
    // tracker display playlist helpers begin
    const STAGE_TRACKER_PLAYLIST_PARAM = 'am.view';
    const STAGE_TRACKER_PLAYLIST_INTERVAL_PARAM = 'interval';
    const STAGE_TRACKER_PLAYLIST_INTERVAL_DEFAULT_MS = 60000;
    const STAGE_TRACKER_PLAYLIST_INTERVAL_MIN_MS = 10000;
    const STAGE_TRACKER_PLAYLIST_INTERVAL_MAX_MS = 3600000;
    // Pure: `interval` (`45s`, `5m`) in ms, clamped; anything else is the default.
    function stageTrackerPlaylistIntervalMs(raw) {
      const m = /^\s*(\d{1,7})\s*([sm])\s*$/i.exec(raw == null ? '' : String(raw));
      if (!m) return STAGE_TRACKER_PLAYLIST_INTERVAL_DEFAULT_MS;
      const ms = Number(m[1]) * (m[2].toLowerCase() === 'm' ? 60000 : 1000);
      return Math.min(STAGE_TRACKER_PLAYLIST_INTERVAL_MAX_MS, Math.max(STAGE_TRACKER_PLAYLIST_INTERVAL_MIN_MS, ms));
    }
    // Pure: one decoded `am.view` value as { filter, group }, or null when it
    // names no known `am.*` key (or nests another am.view) — such a view is
    // skipped.
    function stageTrackerPlaylistView(raw) {
      let p;
      try { p = new URLSearchParams(String(raw == null ? '' : raw).replace(/^\?/, '')); } catch { return null; }
      const keys = Array.from(p.keys());
      if (keys.indexOf(STAGE_TRACKER_PLAYLIST_PARAM) >= 0) return null;
      const known = STAGE_TRACKER_URL_KEYS.concat(['group']).map(k => STAGE_TRACKER_URL_PREFIX + k);
      if (!keys.some(k => known.indexOf(k) >= 0)) return null;
      return stageTrackerFilterFromUrl('https://hive.invalid/?' + p.toString());
    }
    // Pure: { views: [{ filter, group }…], intervalMs } for a URL. Fewer than
    // two views means the caller does not rotate.
    function stageTrackerParsePlaylist(href) {
      let url;
      try { url = new URL(href); } catch { return { views: [], intervalMs: STAGE_TRACKER_PLAYLIST_INTERVAL_DEFAULT_MS }; }
      const views = url.searchParams.getAll(STAGE_TRACKER_PLAYLIST_PARAM).map(stageTrackerPlaylistView).filter(Boolean);
      return { views, intervalMs: stageTrackerPlaylistIntervalMs(url.searchParams.get(STAGE_TRACKER_PLAYLIST_INTERVAL_PARAM)) };
    }
    // Pure: which of n views is showing. Derived from wall-clock time (pass
    // startMs 0), so a reload or an SSE reconnect lands on the same view.
    function stageTrackerPlaylistIndex(startMs, nowMs, intervalMs, n) {
      if (!(n >= 2) || !(intervalMs > 0)) return 0;
      const k = Math.floor((Number(nowMs) - Number(startMs)) / intervalMs);
      if (!Number.isFinite(k)) return 0;
      return ((k % n) + n) % n;
    }
    // Pure: ms left before the next view.
    function stageTrackerPlaylistRemainingMs(startMs, nowMs, intervalMs) {
      if (!(intervalMs > 0)) return 0;
      const e = (((Number(nowMs) - Number(startMs)) % intervalMs) + intervalMs) % intervalMs;
      return Number.isFinite(e) ? intervalMs - e : 0;
    }
    // Pure: the reduced-motion label.
    function stageTrackerPlaylistNextLabel(remainingMs) {
      return 'next in ' + Math.max(0, Math.ceil((Number(remainingMs) || 0) / 1000)) + 's';
    }
    // tracker display playlist helpers end
    // The tab's URL view, read once. While it is set the filter and group
    // are session-only: saves stay in this object and never reach
    // localStorage, so two screens on one profile cannot clobber each other.
    var _stageTrackerUrlView;
    function stageTrackerUrlView() {
      if (_stageTrackerUrlView === undefined) {
        _stageTrackerUrlView = null;
        try { _stageTrackerUrlView = stageTrackerFilterFromUrl(window.location.href); } catch {}
      }
      return _stageTrackerUrlView;
    }
    function stageTrackerLoadFilter() {
      const view = stageTrackerUrlView();
      if (view) _stageTrackerFilter = stageTrackerNormalizeFilter(view.filter);
      else try { _stageTrackerFilter = stageTrackerNormalizeFilter(JSON.parse(localStorage.getItem(STAGE_TRACKER_FILTER_KEY) || 'null')); } catch { _stageTrackerFilter = stageTrackerDefaultFilter(); }
      _stageTrackerFilter.page = 1;
    }
    function stageTrackerSaveFilter() {
      const view = stageTrackerUrlView();
      if (view) { view.filter = Object.assign({}, _stageTrackerFilter); return; }
      try { const f = Object.assign({}, _stageTrackerFilter); delete f.page; localStorage.setItem(STAGE_TRACKER_FILTER_KEY, JSON.stringify(f)); } catch {}
    }
    // Repo chip / group settings and the per-repo collapsed set (localStorage).
    function stageTrackerRepoChipSetting() {
      let v = '';
      try { v = localStorage.getItem(STAGE_TRACKER_REPO_CHIP_KEY) || ''; } catch { v = ''; }
      return STAGE_TRACKER_REPO_CHIP_MODES.some(m => m.id === v) ? v : STAGE_TRACKER_REPO_CHIP_DEFAULT;
    }
    function stageTrackerSetRepoChip(id) {
      const v = STAGE_TRACKER_REPO_CHIP_MODES.some(m => m.id === id) ? id : STAGE_TRACKER_REPO_CHIP_DEFAULT;
      try { localStorage.setItem(STAGE_TRACKER_REPO_CHIP_KEY, v); } catch {}
      return v;
    }
    function stageTrackerGroupSetting() {
      const view = stageTrackerUrlView();
      if (view) return view.group;
      let v = '';
      try { v = localStorage.getItem(STAGE_TRACKER_GROUP_KEY) || ''; } catch { v = ''; }
      return STAGE_TRACKER_GROUPS.indexOf(v) >= 0 ? v : STAGE_TRACKER_GROUP_DEFAULT;
    }
    function stageTrackerSetGroup(id) {
      const v = STAGE_TRACKER_GROUPS.indexOf(id) >= 0 ? id : STAGE_TRACKER_GROUP_DEFAULT;
      const view = stageTrackerUrlView();
      if (view) { view.group = v; return v; }
      try { localStorage.setItem(STAGE_TRACKER_GROUP_KEY, v); } catch {}
      return v;
    }
    function stageTrackerLoadCollapsed() {
      try {
        const o = JSON.parse(localStorage.getItem(STAGE_TRACKER_GROUP_COLLAPSED_KEY) || '{}');
        if (!o || typeof o !== 'object' || Array.isArray(o)) return {};
        const out = {};
        for (const k of Object.keys(o)) if (o[k]) out[k] = true;
        return out;
      } catch { return {}; }
    }
    function stageTrackerSaveCollapsed(c) {
      try { localStorage.setItem(STAGE_TRACKER_GROUP_COLLAPSED_KEY, JSON.stringify(c || {})); } catch {}
    }
    // Pure: the collapsed set with one repo toggled.
    function stageTrackerToggleCollapsed(collapsed, repo) {
      const out = Object.assign({}, collapsed || {});
      if (out[repo]) delete out[repo]; else out[repo] = true;
      return out;
    }
    // The shared-PR groups a viewer folded (hive.tracker.shared.collapsed):
    // { 'owner/repo/issue#M': true } by the primary row's key, same shape
    // and lifecycle as the per-repo collapsed set.
    function stageTrackerLoadSharedCollapsed() {
      try {
        const o = JSON.parse(localStorage.getItem(STAGE_TRACKER_SHARED_COLLAPSED_KEY) || '{}');
        if (!o || typeof o !== 'object' || Array.isArray(o)) return {};
        const out = {};
        for (const k of Object.keys(o)) if (o[k]) out[k] = true;
        return out;
      } catch { return {}; }
    }
    function stageTrackerSaveSharedCollapsed(c) {
      try { localStorage.setItem(STAGE_TRACKER_SHARED_COLLAPSED_KEY, JSON.stringify(c || {})); } catch {}
    }
    function stageTrackerLoadGrouping() {
      _stageTrackerGroup = stageTrackerGroupSetting();
      _stageTrackerCollapsed = stageTrackerLoadCollapsed();
      // Guarded: harnesses lift this function without the shared-PR fold.
      if (typeof stageTrackerLoadSharedCollapsed === 'function') _stageTrackerSharedCollapsed = stageTrackerLoadSharedCollapsed();
    }
    function stageTrackerPrimaryRepo() { return (typeof window !== 'undefined' && window._primaryRepo) || ''; }
    function hamGroup(value) {
      _stageTrackerGroup = stageTrackerSetGroup(value);
      _stageTrackerFilter.page = 1;
      renderStageTracker();
      stageTrackerRenderSettings();
    }
    function hamGroupToggle(repo) {
      _stageTrackerCollapsed = stageTrackerToggleCollapsed(_stageTrackerCollapsed, repo);
      stageTrackerSaveCollapsed(_stageTrackerCollapsed);
      renderStageTracker();
    }
    // The caret on a primary row's "also closes #N" pill: fold or unfold
    // the secondary issues' rows drawn under it (key = the primary's row key).
    function hamSharedToggle(key) {
      _stageTrackerSharedCollapsed = stageTrackerToggleCollapsed(_stageTrackerSharedCollapsed, key);
      stageTrackerSaveSharedCollapsed(_stageTrackerSharedCollapsed);
      renderStageTracker();
    }
    // A row's repo chip: filter to that repo, or back to all when it already is.
    function hamRepoChip(repo) { hamFilter('repo', _stageTrackerFilter.repo === repo ? '' : repo); }
    function stageTrackerRepoChipChange(value) {
      stageTrackerSetRepoChip(value);
      renderStageTracker();
    }

    // Paging keeps the monitor where the reader is. The pager they clicked is
    // rebuilt with the rows (both ham-meta bars rewrite their innerHTML) and a
    // shorter page pulls everything after it up: anchored to the document, the
    // reader lands below the section and the monitor appears to jump off
    // screen. Capture the clicked pager's viewport offset before the render
    // and put it back after, so only the contents page.
    const STAGE_TRACKER_PAGER_ANCHOR_MIN_PX = 1;
    function stageTrackerPagerAnchor(btn) {
      const host = btn && btn.closest ? btn.closest('.ham-meta') : null;
      const pager = host ? host.querySelector('.ham-pager') : null;
      if (!pager || typeof pager.getBoundingClientRect !== 'function') return null;
      return { host, top: pager.getBoundingClientRect().top };
    }
    function stageTrackerPagerRestore(anchor) {
      if (!anchor || !anchor.host) return;
      const pager = anchor.host.querySelector('.ham-pager');
      if (!pager) return;
      const delta = pager.getBoundingClientRect().top - anchor.top;
      // In its own fixed-size box the monitor scrolls inside the box
      // (js/section-size.js); otherwise with the page.
      if (Math.abs(delta) >= STAGE_TRACKER_PAGER_ANCHOR_MIN_PX) { if (typeof sectionScrollBy === 'function') sectionScrollBy(pager, delta); else window.scrollBy(0, delta); }
    }

    function hamFilter(key, value) {
      const f = _stageTrackerFilter;
      // Only a page change re-draws the same list under the reader; a filter
      // change rebuilds a different list (and resets to page 1), so it keeps
      // its plain render.
      const pagerAnchor = key === 'page' ? stageTrackerPagerAnchor(this) : null;
      switch (key) {
        case 'kind': f.kind = value || 'all'; break;
        case 'repo': f.repo = value || ''; break;
        case 'q': f.q = value || ''; break;
        case 'age': f.age = value || 'any'; break;
        case 'author': f.author = value || 'any'; break;
        case 'filedBy': f.filedBy = value || ''; break;
        case 'attention': f.attention = value === 'toggle' ? !f.attention : !!value; break;
        case 'acted': f.acted = value || 'any'; break;
        case 'sort': {
          const v = String(value || '');
          if (v.indexOf('column:') === 0) { f.sort = 'column'; f.col = v.slice(7); } else { f.sort = v || 'furthest'; f.col = ''; }
          break;
        }
        // A column header click (stageTrackerHeaderSortSync): the first
        // click sorts by that column descending, the next flips it. The
        // since header is the Longest waiting sort.
        case 'column': {
          const col = String(value || '');
          const on = col === 'since' ? f.sort === 'waiting' : f.sort === 'column' && f.col === col;
          if (on) f.dir = f.dir === 'asc' ? 'desc' : 'asc';
          else { f.sort = col === 'since' ? 'waiting' : 'column'; f.col = col === 'since' ? '' : col; f.dir = 'desc'; }
          break;
        }
        case 'dir': f.dir = value === 'toggle' ? (f.dir === 'asc' ? 'desc' : 'asc') : value; break;
        case 'size': f.size = Number(value) || STAGE_TRACKER_DEFAULT_PAGE_SIZE; break;
        case 'label': { const l = String(value || '').toLowerCase(); const i = f.labels.indexOf(l); if (i >= 0) f.labels.splice(i, 1); else if (l) f.labels.push(l); break; }
        // Legacy 🙋 needs-human callers: the value set here never survives
        // stageTrackerNormalizeFilter, which migrates it to the Your turn
        // filter (the chip is retired, hivecommons/hive#24141 P0-3).
        case 'needsHuman': f.needsHuman = value === 'toggle' ? !f.needsHuman : !!value; break;
        case 'stage': f.stages = f.stages.indexOf(value) >= 0 ? f.stages.filter(s => s !== value) : f.stages.concat(value); break;
        case 'starred': f.starred = value === 'toggle' ? !f.starred : !!value; break;
        case 'waitingOnYou': f.waitingOnYou = value === 'toggle' ? !f.waitingOnYou : !!value; if (!f.waitingOnYou) f.yourTurnKind = 'all'; break;
        // One of the four health counts (tracker-health.js); pressing the
        // count that is on turns it off.
        case 'health': f.health = f.health === String(value || '') ? '' : String(value || ''); break;
        // The dialog's Clear button counts the Your turn and stage chips
        // in what it clears (stageTrackerLabelDialogData selected), so the
        // reset covers both, not just the labels.
        case 'labelsClear': f.labels = []; f.stages = []; f.starred = false; f.waitingOnYou = false; f.yourTurnKind = 'all'; break;
        case 'page': f.page = value === 'prev' ? f.page - 1 : value === 'next' ? f.page + 1 : Number(value) || 1; break;
        case 'reset': { const keep = { sort: f.sort, col: f.col, dir: f.dir, size: f.size }; _stageTrackerFilter = Object.assign(stageTrackerDefaultFilter(), keep); break; }
      }
      if (key !== 'page') _stageTrackerFilter.page = 1;
      _stageTrackerFilter = stageTrackerNormalizeFilter(_stageTrackerFilter);
      stageTrackerSaveFilter();
      renderStageTracker();
      if (pagerAnchor) stageTrackerPagerRestore(pagerAnchor);
    }

    // One sub-filter of the Your turn list (All, Decisions, Triage,
    // Review & merge, Release to agent). It implies the Your turn filter,
    // so a click from any surface lands on the same list.
    function hamYourTurnFilter(which) {
      const valid = typeof STAGE_TRACKER_YOUR_TURN_FILTERS !== 'undefined' && STAGE_TRACKER_YOUR_TURN_FILTERS.some(f => f.id === which);
      _stageTrackerFilter.waitingOnYou = true;
      _stageTrackerFilter.yourTurn = true;
      _stageTrackerFilter.yourTurnKind = valid ? which : 'all';
      _stageTrackerFilter.page = 1;
      _stageTrackerFilter = stageTrackerNormalizeFilter(_stageTrackerFilter);
      stageTrackerSaveFilter();
      renderStageTracker();
    }

    function stageTrackerFiledByOptions(items, selected, viewerLogin) {
      const logins = new Map();
      for (const item of items) {
        if (!item.author || stageTrackerIsStandingMeta(item)) continue;
        const key = item.author.toLowerCase();
        if (!logins.has(key)) logins.set(key, item.author);
      }
      // Keep an explicit selection visible if its last row leaves the tracker.
      if (selected && selected !== '@me' && !logins.has(selected)) logins.set(selected, selected);
      const option = (value, label) => `<option value="${esc(value)}"${selected === value ? ' selected' : ''}>${esc(label)}</option>`;
      return option('', 'Anyone') + (viewerLogin ? option('@me', 'Me') : '')
        + Array.from(logins.keys()).sort().map(key => option(key, logins.get(key))).join('');
    }

    // Push the filter state into the toolbar controls (they may have been
    // restored from storage or reset).
    function stageTrackerSyncToolbar(f) {
      document.querySelectorAll('#activity-monitor-toolbar .ham-chip[data-arg0="kind"]').forEach(b => b.setAttribute('aria-pressed', b.dataset.arg1 === f.kind ? 'true' : 'false'));
      const setVal = (id, v) => { const el = document.getElementById(id); if (el && el.value !== String(v) && document.activeElement !== el) el.value = String(v); };
      setVal('activity-monitor-q', f.q);
      setVal('activity-monitor-age', f.age);
      setVal('activity-monitor-author', f.author);
      setVal('activity-monitor-acted', f.acted);
      setVal('activity-monitor-sort', f.sort === 'column' ? 'column:' + f.col : f.sort);
      setVal('activity-monitor-group', _stageTrackerGroup);
      setVal('activity-monitor-size', f.size);
      const att = document.getElementById('activity-monitor-attention');
      if (att) att.setAttribute('aria-pressed', f.attention ? 'true' : 'false');
      const wait = document.getElementById('activity-monitor-waiting');
      if (wait) wait.setAttribute('aria-pressed', f.waitingOnYou ? 'true' : 'false');
      const dir = document.getElementById('activity-monitor-dir');
      if (dir) { dir.textContent = f.dir === 'asc' ? '↑' : '↓'; dir.setAttribute('title', (f.dir === 'asc' ? 'Ascending — click for descending' : 'Descending — click for ascending') + (f.sort === 'progress' ? STAGE_TRACKER_PROGRESS_DIR_NOTE : STAGE_TRACKER_DIR_TIER_NOTE)); }
      const reset = document.getElementById('activity-monitor-reset');
      if (reset) reset.hidden = !stageTrackerFilterActive(f);
      stageTrackerSyncCompact(f);
    }
    // Column headers sort the list (hamFilter 'column'): each header cell
    // carrying data-ham-sort-col, and the since cell, becomes a button
    // whose arrow shows the active column and direction. Applied to the
    // live nodes after each render, so the header HTML stays one pure
    // function and a kept header node keeps its focus.
    function stageTrackerHeaderSortSync(root, f) {
      if (!root || typeof root.querySelectorAll !== 'function') return;
      for (const cols of root.querySelectorAll('.ham-cols')) {
        cols.removeAttribute('aria-hidden');
        const cells = Array.from(cols.querySelectorAll('[data-ham-sort-col]'));
        const since = cols.querySelector('.ham-since');
        if (since) { since.setAttribute('data-ham-sort-col', 'since'); cells.push(since); }
        for (const cell of cells) {
          const col = cell.getAttribute('data-ham-sort-col');
          const on = col === 'since' ? f.sort === 'waiting' : f.sort === 'column' && f.col === col;
          const t = cell.querySelector('.ham-seg-t');
          const name = col === 'since' ? 'since' : (t ? Array.from(t.childNodes).filter(n => n.nodeType === 3).map(n => n.textContent).join('').trim() : '') || col;
          if (!cell.hasAttribute('data-ham-col-hint')) cell.setAttribute('data-ham-col-hint', cell.getAttribute('title') || '');
          const hint = cell.getAttribute('data-ham-col-hint');
          cell.classList.add('ham-sortable');
          cell.classList.toggle('ham-sorted', on);
          cell.setAttribute('role', 'button');
          cell.setAttribute('tabindex', '0');
          cell.setAttribute('data-action', 'hamFilter');
          cell.setAttribute('data-keydown-action', 'hamFilter');
          cell.setAttribute('data-keys', 'Enter, ');
          cell.setAttribute('data-prevent', '1');
          cell.setAttribute('data-arg0', 'column');
          cell.setAttribute('data-arg1', col);
          cell.setAttribute('aria-pressed', on ? 'true' : 'false');
          if (on) cell.setAttribute('data-ham-sort-dir', f.dir); else cell.removeAttribute('data-ham-sort-dir');
          const label = col === 'since'
            ? (!on ? 'Sort by time on step, longest waiting first' : f.dir === 'asc' ? 'Shortest waiting first — click for longest first' : 'Longest waiting first — click for shortest first')
            : (!on ? `Sort by ${name}: its rows first, longest on step first` : f.dir === 'asc' ? `${name} rows first, shortest on step first — click for longest first` : `${name} rows first, longest on step first — click for shortest first`);
          cell.setAttribute('title', hint && hint !== name ? hint + ' · ' + label : label);
          cell.setAttribute('aria-label', label);
        }
      }
    }
    // The phone compact bar (#17159) mirrors the kind / attention /
    // waiting chips and counts the filters the sheet holds on ⋯ Filters.
    function stageTrackerSyncCompact(f) {
      const bar = document.getElementById('activity-monitor-compact');
      if (!bar) return;
      bar.querySelectorAll('.ham-chip[data-arg0="kind"]').forEach(b => b.setAttribute('aria-pressed', b.dataset.arg1 === f.kind ? 'true' : 'false'));
      const att = document.getElementById('activity-monitor-compact-attention');
      if (att) att.setAttribute('aria-pressed', f.attention ? 'true' : 'false');
      const wait = document.getElementById('activity-monitor-compact-waiting');
      if (wait) wait.setAttribute('aria-pressed', f.waitingOnYou ? 'true' : 'false');
      const more = document.getElementById('activity-monitor-filters');
      const n = more && more.querySelector('.ham-chip-n');
      if (n) { const count = stageTrackerSheetFilterCount(f); n.textContent = String(count); n.hidden = !count; more.toggleAttribute('data-ham-active', count > 0); }
    }
    // ⋯ Filters: the toolbar and the label chips move, as they are, into a
    // .hive-dialog.modal-sheet (same ids, same hamFilter actions, so every
    // render keeps syncing them) and move back home when the sheet closes
    // (Esc / ✕ / backdrop / Done via hiveWireDialog).
    var _stageTrackerFilterSheetReturnFocus = null;
    function openStageTrackerFilterSheet() {
      if (document.getElementById('activity-monitor-filters-overlay')) return;
      const toolbar = document.getElementById('activity-monitor-toolbar');
      const labels = document.getElementById('activity-monitor-labels');
      if (!toolbar) return;
      _stageTrackerFilterSheetReturnFocus = document.activeElement;
      const overlay = document.createElement('div');
      overlay.id = 'activity-monitor-filters-overlay';
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = `<div class="hive-dialog ham-filter-sheet" role="dialog" aria-modal="true" aria-labelledby="activity-monitor-filters-title">
        <div id="activity-monitor-filters-title" class="hive-dialog-title">Filters</div>
        <div class="hive-dialog-body modal-scroll ham-filter-sheet-body"></div>
        <div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-primary hive-dialog-btn primary">Done</button></div>
      </div>`;
      const body = overlay.querySelector('.ham-filter-sheet-body');
      const homes = [toolbar, labels].filter(Boolean).map(node => {
        const home = document.createComment('ham-filter-sheet-home');
        node.parentNode.insertBefore(home, node);
        body.appendChild(node);
        return { node, home };
      });
      // Row density and a manual refresh live here on a phone: the meta line
      // carries only the 13px age (the sticky bar is at its 100px budget), so
      // the 44px controls would cost the fold if they stayed in the chrome.
      const density = typeof stageTrackerDensity === 'function' ? stageTrackerDensity() : 'compact';
      const extra = document.createElement('div');
      extra.className = 'ham-filter-sheet-extra';
      extra.innerHTML = '<div class="ham-filter-sheet-title">Row density</div>'
        + '<div class="ham-chips" role="group" aria-label="Row density">'
        + '<button type="button" class="ham-chip" data-ux-tier="intermediate" data-action="hamDensitySet" data-arg0="compact" data-arg-types="s" data-ham-density-opt="compact" aria-pressed="' + (density === 'compact' ? 'true' : 'false') + '">Compact</button>'
        + '<button type="button" class="ham-chip" data-ux-tier="intermediate" data-action="hamDensitySet" data-arg0="comfortable" data-arg-types="s" data-ham-density-opt="comfortable" aria-pressed="' + (density === 'comfortable' ? 'true' : 'false') + '">Comfortable</button>'
        + '</div>'
        + '<button type="button" class="ham-chip" data-ux-tier="intermediate" data-action="hamFreshRefresh">Refresh now</button>';
      body.appendChild(extra);
      document.body.appendChild(overlay);
      const more = document.getElementById('activity-monitor-filters');
      if (more) more.setAttribute('aria-expanded', 'true');
      hiveWireDialog(overlay, () => {
        homes.forEach(({ node, home }) => { if (home.parentNode) { home.parentNode.insertBefore(node, home); home.remove(); } });
        if (more) more.setAttribute('aria-expanded', 'false');
        const ret = _stageTrackerFilterSheetReturnFocus;
        _stageTrackerFilterSheetReturnFocus = null;
        if (ret && ret.focus && document.contains(ret)) setTimeout(() => ret.focus({ preventScroll: true }), 0);
      }, undefined, '.primary', null, close => close());
    }

    function stageTrackerLabelChipHtml(c) {
      return `<button type="button" class="ham-chip ham-label-chip" data-action="hamFilter" data-arg0="label" data-arg1="${esc(c.label)}" aria-pressed="${c.on ? 'true' : 'false'}" title="${esc((c.on ? 'Remove label filter ' : 'Filter by label ') + c.label)}">${esc(c.label)}<span class="ham-chip-n">${c.count}</span></button>`;
    }
    function stageTrackerYourTurnChipHtml(y) {
      if (!y) return '';
      const tip = (y.on ? 'Remove the Your turn filter. ' : '') + 'Only items the hive is waiting on you for: the same set as the topbar pill, the sidebar badge and the Overview tile.';
      return `<button type="button" class="ham-chip ham-your-turn-chip" data-action="hamFilter" data-arg0="waitingOnYou" data-arg1="toggle" aria-pressed="${y.on ? 'true' : 'false'}" title="${esc(tip)}">${typeof STAGE_TRACKER_YOUR_TURN_WORD === 'string' ? STAGE_TRACKER_YOUR_TURN_WORD : 'Your turn'}<span class="ham-chip-n">${y.count}</span></button>`;
    }
    // The sub-filters under the Your turn chip, the same vocabulary on every
    // surface that opens the set (hivecommons/hive#24141 P0-3).
    function stageTrackerYourTurnFiltersHtml(f) {
      if (!f || !f.waitingOnYou) return '';
      const kind = f.yourTurnKind || 'all';
      if (typeof STAGE_TRACKER_YOUR_TURN_FILTERS === 'undefined') return '';
      return `<div class="ham-yourturn-filters" role="group" aria-label="Your turn by kind">${STAGE_TRACKER_YOUR_TURN_FILTERS.map(x => `<button type="button" class="ham-chip ham-yourturn-filter" data-ux-tier="beginner" data-action="hamYourTurnFilter" data-arg0="${esc(x.id)}" aria-pressed="${kind === x.id ? 'true' : 'false'}">${esc(x.label)}</button>`).join('')}</div>`;
    }
    function stageTrackerStageChipsHtml(stages) {
      return (stages || []).map(c => {
        const tip = c.name === STAGE_TRACKER_SIMPLE_MARKERS.hold ? STAGE_TRACKER_ON_HOLD_TIP : c.name === STAGE_TRACKER_SIMPLE_DECISION_WORD ? 'Only rows that wait for your answer' : 'Only rows whose lit chevron is ' + c.name;
        return `<button type="button" class="ham-chip ham-stage-chip" data-ux-tier="beginner" data-action="hamFilter" data-arg0="stage" data-arg1="${esc(c.name)}" aria-pressed="${c.on ? 'true' : 'false'}" title="${esc((c.on ? 'Remove this stage filter. ' : '') + tip)}">${esc(c.name)}<span class="ham-chip-n">${c.count}</span></button>`;
      }).join('');
    }
    function stageTrackerStarredChipHtml(st) {
      if (!st || (!st.count && !st.on)) return '';
      const tip = (st.on ? 'Remove the Starred filter. ' : '') + 'Only the rows you starred with ☆ at the left of a row.';
      return `<button type="button" class="ham-chip ham-starred-chip" data-ux-tier="intermediate" data-action="hamFilter" data-arg0="starred" data-arg1="toggle" aria-pressed="${st.on ? 'true' : 'false'}" title="${esc(tip)}">★ Starred<span class="ham-chip-n">${st.count}</span></button>`;
    }
    function stageTrackerLabelsHtml(facets) {
      // The Your turn chip and the nine stage chips are standing controls
      // (present even at zero), so this row
      // always renders — the chips exist at zero by design; only a payload
      // with no facet objects at all could hide it.
      if (!facets.chips.length && !facets.yourTurn && !facets.stages) return '';
      return stageTrackerYourTurnChipHtml(facets.yourTurn)
        + stageTrackerYourTurnFiltersHtml(facets.filter)
        + stageTrackerStageChipsHtml(facets.stages)
        + stageTrackerStarredChipHtml(facets.starred)
        + facets.chips.map(stageTrackerLabelChipHtml).join('')
        + (facets.hidden ? `<button type="button" class="ham-chip ham-labels-more" data-action="openStageTrackerLabelDialog" aria-haspopup="dialog" title="Show all ${facets.all.length} labels with counts; pick any to filter">+${facets.hidden} more</button>` : '');
    }

    // "All labels" dialog: every label with its count, same order as the
    // row, a type-to-filter box, the same toggle the chips use and Clear.
    // In-app modal (config-overlay recipe), never a native prompt.
    function stageTrackerLabelDialogHtml(data) {
      return `<div class="ham-label-dialog-tools"><input type="search" class="ham-input" id="activity-monitor-labels-q" placeholder="Type to filter labels…" autocomplete="off" spellcheck="false" aria-label="Filter the label list" value="${esc(data.query)}" data-input-action="stageTrackerLabelDialogQuery" data-arg-types="w"><span class="ham-count">${esc(stageTrackerLabelDialogCountText(data))}</span><button type="button" class="hv-btn btn-secondary btn-sm" data-action="hamFilter" data-arg0="labelsClear"${data.selected ? '' : ' disabled'} title="Clear every label filter">Clear</button></div>`
        + (data.yourTurn || data.stages ? `<div class="ham-labels ham-label-dialog-facets">${stageTrackerYourTurnChipHtml(data.yourTurn)}${stageTrackerStageChipsHtml(data.stages)}</div>` : '')
        + `<div class="ham-labels ham-label-dialog-list" role="group" aria-label="All labels">${stageTrackerLabelDialogListHtml(data)}</div>`;
    }
    function stageTrackerLabelDialogListHtml(data) {
      return data.rows.length ? data.rows.map(stageTrackerLabelChipHtml).join('') : `<div class="ham-empty">No label matches “${esc(data.query)}”</div>`;
    }
    function stageTrackerLabelDialogCountText(data) {
      return (data.rows.length === data.total ? data.total + ' labels' : data.rows.length + ' of ' + data.total + ' labels') + ' · ' + data.selected + ' selected';
    }
    // Redraw the open dialog. While the filter box has focus only the list,
    // the count, the Clear button and the Your turn / stage chips are
    // patched so a poll-driven render never steals the caret.
    function stageTrackerRenderLabelDialog() {
      const body = document.getElementById('activity-monitor-labels-body');
      if (!body || !_stageTracker || !Array.isArray(_stageTracker.items)) return;
      const facets = stageTrackerLabelFacets(_stageTracker.items, _stageTrackerFilter, stageTrackerYourTurn(_stageTracker).count, _hamStars, _stageTrackerFilterCtx);
      const data = stageTrackerLabelDialogData(facets, _stageTrackerLabelQuery);
      const q = document.getElementById('activity-monitor-labels-q');
      if (!q || document.activeElement !== q) { setIfChanged(body, stageTrackerLabelDialogHtml(data)); return; }
      const list = body.querySelector('.ham-label-dialog-list');
      if (list) setIfChanged(list, stageTrackerLabelDialogListHtml(data));
      const count = body.querySelector('.ham-label-dialog-tools .ham-count');
      if (count && count.textContent !== stageTrackerLabelDialogCountText(data)) count.textContent = stageTrackerLabelDialogCountText(data);
      const clear = body.querySelector('.ham-label-dialog-tools .hv-btn');
      if (clear) clear.disabled = !data.selected;
      const nh = body.querySelector('.ham-label-dialog-facets');
      if (nh) setIfChanged(nh, stageTrackerYourTurnChipHtml(data.yourTurn) + stageTrackerStageChipsHtml(data.stages));
    }
    var _stageTrackerLabelDialogReturnFocus = null;
    // The context of the last render (clock, viewer, stages, items), so the
    // open dialog counts with the same one as the list.
    var _stageTrackerFilterCtx = null;
    function openStageTrackerLabelDialog() {
      if (document.getElementById('activity-monitor-labels-overlay')) return;
      _stageTrackerLabelDialogReturnFocus = document.activeElement;
      const overlay = document.createElement('div');
      overlay.id = 'activity-monitor-labels-overlay';
      overlay.className = 'config-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = `<div class="config-modal overview-settings-modal ham-label-dialog" role="dialog" aria-modal="true" aria-labelledby="activity-monitor-labels-title">
        <div class="config-header">
          <h2 class="config-title" id="activity-monitor-labels-title">All labels</h2>
          <button type="button" class="config-close" data-action="closeStageTrackerLabelDialog" aria-label="Close the label list">&times;</button>
        </div>
        <div class="config-body overview-settings-body modal-scroll" id="activity-monitor-labels-body"></div>
      </div>`;
      overlay.addEventListener('click', e => { if (e.target === overlay) closeStageTrackerLabelDialog(); });
      document.body.appendChild(overlay);
      stageTrackerRenderLabelDialog();
      const q = document.getElementById('activity-monitor-labels-q');
      if (q) setTimeout(() => q.focus({ preventScroll: true }), 0);
    }
    function closeStageTrackerLabelDialog() {
      const overlay = document.getElementById('activity-monitor-labels-overlay');
      if (overlay) overlay.remove();
      _stageTrackerLabelQuery = '';
      const ret = _stageTrackerLabelDialogReturnFocus;
      _stageTrackerLabelDialogReturnFocus = null;
      if (ret && ret.focus && document.contains(ret)) setTimeout(() => ret.focus({ preventScroll: true }), 0);
    }
    function stageTrackerLabelDialogQuery(value) {
      _stageTrackerLabelQuery = String(value || '');
      stageTrackerRenderLabelDialog();
    }

