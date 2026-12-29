    // ── Inbox folders, Apple Mail style: mailboxes rail, sorting, drag and
    // drop ── Folder state is per-identity sidecar state on the hive
    // (pkg/inbox/folders.go): GET /api/inbox carries the viewer's folders and
    // each item's folder_id. An older hive sends neither, and then none of
    // this renders: the Inbox stays the single implicit list. Folder writes
    // (create, rename, delete, move) are owner/read-write, like every other
    // Inbox action that changes an item; a read-only viewer still sees
    // folders and items.
    // Sort orders: Newest and Oldest are decided server-side (GET
    // /api/inbox?sort=, the default total order or its reverse) so paging
    // stays correct; Title and Source are purely presentational and sorted
    // in the browser. The choice is persisted per identity, as is the rail's
    // expanded/collapsed state - one browser serves several logins.
    const INBOX_SORT_NEWEST = 'newest';
    const INBOX_SORT_OLDEST = 'oldest';
    const INBOX_SORT_TITLE = 'title';
    const INBOX_SORT_SOURCE = 'source';
    const INBOX_SORTS = [INBOX_SORT_NEWEST, INBOX_SORT_OLDEST, INBOX_SORT_TITLE, INBOX_SORT_SOURCE];
    const INBOX_SORT_LABELS = { newest: 'Newest', oldest: 'Oldest', title: 'Title', source: 'Source' };
    const INBOX_SORT_DEFAULT = INBOX_SORT_NEWEST;
    // localStorage keys are suffixed with the identity so one browser's
    // logins never read each other's choices.
    const INBOX_SORT_KEY_PREFIX = 'hive.inbox.sort:';
    const INBOX_FOLDER_UI_KEY_PREFIX = 'hive.inbox.folders.ui:';
    // A long press this long (ms) starts a touch drag; moving further than
    // the slop (px) before it fires is a scroll and cancels the press.
    const INBOX_DRAG_LONGPRESS_MS = 350;
    const INBOX_DRAG_SLOP_PX = 8;
    // ms in one day, for the Today / Yesterday date groups.
    const INBOX_DAY_MS = 86400000;
    // Selected folder ('' = the Inbox), and whether the phone drawer is open.
    let _inboxFolderSel = '';
    let _inboxFolderDrawerOpen = false;
    // Live drag state: the HTML5 drag key, the pointer-drag ghost and the
    // pending long press.
    let _inboxDragKey = '';
    let _inboxDragGhost = null;
    let _inboxPointerDrag = null;
    let _inboxPointerPending = null;

    function inboxFoldersEnabled() { return Array.isArray((_inboxCache || {}).folders); }
    // Filing needs owner or read-write, the same admission as the folder APIs.
    function inboxFoldersCanFile() { return inboxFoldersEnabled() && inboxCanShare(window._hiveRole); }
    function inboxIdentity() { return window._hiveUser || 'local'; }

    // Sort choice, persisted per identity. Default Newest.
    function inboxSortRead() {
      try { const v = localStorage.getItem(INBOX_SORT_KEY_PREFIX + inboxIdentity()); return INBOX_SORTS.indexOf(v) >= 0 ? v : ''; } catch (e) { return ''; }
    }
    function inboxSortEffective() { return inboxSortRead() || INBOX_SORT_DEFAULT; }
    function inboxSortPersist(v) { try { if (INBOX_SORTS.indexOf(v) >= 0) localStorage.setItem(INBOX_SORT_KEY_PREFIX + inboxIdentity(), v); } catch (e) { /* convenience only */ } }
    // Only the date orders go to the server; the rest are presentational.
    function inboxSortServerValue(v) { return v === INBOX_SORT_OLDEST ? INBOX_SORT_OLDEST : INBOX_SORT_NEWEST; }
    // The listing URL carries the server-side sort choice.
    function inboxListUrl() { return '/api/inbox?sort=' + inboxSortServerValue(inboxSortEffective()); }
    function inboxSortChange(el) {
      const v = el ? el.value : '';
      if (INBOX_SORTS.indexOf(v) < 0) return;
      inboxSortPersist(v);
      if (v === INBOX_SORT_NEWEST || v === INBOX_SORT_OLDEST) fetchInbox();
      else renderInbox();
    }
    // The server already decided the date orders; the browser only re-sorts
    // for the presentational ones, so the payload order is never fighting
    // the client.
    function inboxSortedItems(items) {
      const order = inboxSortEffective();
      const list = (items || []).slice();
      const byKey = (a, b) => inboxItemKey(a).localeCompare(inboxItemKey(b));
      if (order === INBOX_SORT_TITLE) list.sort((a, b) => String(a.title || a.id || '').localeCompare(String(b.title || b.id || '')) || byKey(a, b));
      else if (order === INBOX_SORT_SOURCE) list.sort((a, b) => String(a.source || '').localeCompare(String(b.source || '')) || byKey(a, b));
      return list;
    }
    function inboxSortControlHtml() {
      const cur = inboxSortEffective();
      return '<label class="inbox-sort"><span class="muted-xs">Sort</span><select class="kb-search-box" data-change-action="inboxSortChange" data-ux-tier="beginner" data-arg-types="t" aria-label="Sort messages">' +
        INBOX_SORTS.map(v => '<option value="' + v + '"' + (v === cur ? ' selected' : '') + '>' + INBOX_SORT_LABELS[v] + '</option>').join('') + '</select></label>';
    }

    // Rail (expanded/collapsed) state, persisted per identity; the group
    // starts expanded, like Apple Mail's mailbox list.
    function inboxFolderUIRead() {
      try { const v = JSON.parse(localStorage.getItem(INBOX_FOLDER_UI_KEY_PREFIX + inboxIdentity())); return v && typeof v === 'object' ? v : {}; } catch (e) { return {}; }
    }
    function inboxFolderUIWrite(st) { try { localStorage.setItem(INBOX_FOLDER_UI_KEY_PREFIX + inboxIdentity(), JSON.stringify(st)); } catch (e) { /* convenience only */ } }
    function inboxFolderGroupOpen() { return inboxFolderUIRead().groupOpen !== false; }
    function inboxFolderToggleGroup() {
      const st = inboxFolderUIRead();
      st.groupOpen = !inboxFolderGroupOpen();
      inboxFolderUIWrite(st);
      renderInbox();
    }
    function inboxFolderDrawerToggle() { _inboxFolderDrawerOpen = !_inboxFolderDrawerOpen; renderInbox(); }
    function inboxFolderSelect(id) {
      _inboxFolderSel = id || '';
      _inboxFolderDrawerOpen = false;
      // Selecting a folder leaves the system views (archive, trash).
      if (typeof inboxMailNoteFolderSelected === 'function') inboxMailNoteFolderSelected();
      renderInbox();
    }

    // Per-folder counts: unfiled items belong to the Inbox row (''). Unread
    // is the viewer's read state when the payload carries it (inbox-mail.js),
    // else the triaged state.
    function inboxFolderCounts() {
      const counts = { '': { unread: 0, total: 0 } };
      for (const f of (_inboxCache || {}).folders || []) counts[f.id] = { unread: 0, total: 0 };
      for (const it of (_inboxCache || {}).items || []) {
        const id = it.folder_id || '';
        if (!counts[id]) counts[id] = { unread: 0, total: 0 };
        counts[id].total++;
        if (typeof inboxMailIsUnread === 'function' ? inboxMailIsUnread(it) : !it.processed) counts[id].unread++;
      }
      return counts;
    }
    function inboxFolderCountHtml(c) {
      if (!c || (!c.total && !c.unread)) return '<span class="inbox-folder-count" aria-hidden="true"></span>';
      return '<span class="inbox-folder-count">' + (c.unread ? '<strong>' + c.unread + '</strong>/' : '') + c.total + '<span class="inbox-sr-only"> items</span></span>';
    }
    // The mailboxes rail: one collapsible Folders group (chevron, name,
    // per-row unread/total count on the right, a selected state), the
    // implicit Inbox row first. Writers get the ＋ new-folder control and a
    // per-folder actions menu; drop targets accept dragged items.
    function inboxFoldersRailHtml() {
      const folders = (_inboxCache || {}).folders || [];
      const counts = inboxFolderCounts();
      const canFile = inboxFoldersCanFile();
      const open = inboxFolderGroupOpen();
      const row = (id, icon, name, extra) => {
        const sel = (_inboxFolderSel || '') === id;
        // A private folder is not a drop target for a non-owner: the server
        // refuses that move, so do not offer it.
        const droppable = typeof inboxFolderDropAllowed === 'function' ? inboxFolderDropAllowed(id) : true;
        return '<div class="inbox-folder-row' + (sel ? ' is-selected' : '') + '"' + (droppable ? ' data-inbox-drop="' + escapeHtml(id) + '"' : '') + '>' +
          '<button type="button" class="inbox-folder-select" data-action="inboxFolderSelect" data-ux-tier="beginner" data-arg0="' + escapeHtml(id) + '"' + (sel ? ' aria-current="true"' : '') + ' title="' + escapeHtml(name) + '">' +
          '<span class="inbox-folder-icon" aria-hidden="true">' + icon + '</span><span class="inbox-folder-name">' + escapeHtml(name) + '</span></button>' +
          inboxFolderCountHtml(counts[id]) + (extra || '') + '</div>';
      };
      const editBtn = f => '<button type="button" class="inbox-folder-edit" data-action="inboxFolderMenu" data-ux-tier="beginner" data-arg0="' + escapeHtml(f.id) + '" data-arg-types="s,t" aria-haspopup="menu" aria-expanded="false" aria-label="Folder actions for ' + escapeHtml(f.name) + '" title="Rename or delete this folder">⋯</button>';
      // The Inbox row and the system mailboxes are governed by the server's
      // system_folders list: one the viewer may not see is absent, so it is
      // never rendered even as an empty row.
      // An older hive sends no system_folders and the rail keeps its original
      // look (Inbox always); a newer one lists exactly the visible system
      // folders, so a hidden Inbox renders no row.
      const systems = (_inboxCache || {}).system_folders;
      const hasRoot = Array.isArray(systems) ? systems.some(f => f.kind === 'root') : true;
      const privacyBtn = typeof inboxFolderPrivacyButtonHtml === 'function' ? inboxFolderPrivacyButtonHtml : () => '';
      // Rename and delete are owner-only now; do not show the menu to a
      // read-writer who would get 403.
      const canManage = typeof inboxFolderLifecycleCanEdit === 'function' ? inboxFolderLifecycleCanEdit() : canFile;
      return '<nav class="inbox-folders-rail" id="inbox-folders-rail" aria-label="Mailboxes">' +
        '<div class="inbox-folders-head-row">' +
        '<button type="button" class="inbox-folders-head" data-action="inboxFolderToggleGroup" data-ux-tier="beginner" aria-expanded="' + (open ? 'true' : 'false') + '" title="' + (open ? 'Collapse' : 'Expand') + ' the folder list"><span class="inbox-folder-chevron" aria-hidden="true">' + (open ? '▾' : '▸') + '</span> Folders</button>' +
        (canFile ? '<button type="button" class="hv-btn btn-secondary btn-sm inbox-folder-new" data-action="inboxFolderNew" data-ux-tier="beginner" title="New folder" aria-label="New folder">＋</button>' : '') +
        (typeof inboxHiddenFromYouButtonHtml === 'function' ? inboxHiddenFromYouButtonHtml() : '') +
        '</div>' +
        '<div class="inbox-folders-list"' + (open ? '' : ' hidden') + '>' +
        (hasRoot ? row('', '📥', 'Inbox', privacyBtn('inbox', 'Inbox')) : '') +
        folders.map(f => row(f.id, '📁', f.name, (canManage ? editBtn(f) : '') + privacyBtn(f.id, f.name))).join('') +
        '</div>' +
        // The system views (Archive, Trash) sit in their own group.
        (typeof inboxMailRailHtml === 'function' ? inboxMailRailHtml() : '') +
        '</nav>';
    }

    // The mail layout, three panes: the rail (when the payload has
    // folders), the message list, and the reading pane. On phone widths the
    // rail becomes a drawer behind the Folders toolbar button and an opened
    // item replaces the list.
    //
    // has-reading-pane marks that the reading pane is rendered at all, empty
    // state included: its slot (the list column's second grid row, where the
    // first item card starts) is reserved whether or not an item is open, so
    // the empty state sits exactly where the item content will and nothing
    // jumps on the first selection. has-reading is only the opened-item
    // state, which on phone widths hides the list.
    function inboxMailShellHtml(inner) {
      const rail = inboxFoldersEnabled() ? inboxFoldersRailHtml() : '';
      const reading = typeof inboxReadingPaneHtml === 'function' ? inboxReadingPaneHtml() : '';
      return '<div class="inbox-mail' + (rail ? '' : ' no-rail') + (_inboxReadingKey ? ' has-reading' : '') + (reading ? ' has-reading-pane' : '') + (_inboxFolderDrawerOpen ? ' drawer-open' : '') + '">' + rail +
        '<div class="inbox-mail-main">' + inner + '</div>' + reading + '</div>';
    }

    // ── Reading pane ── Clicking an item's title (or pressing Enter on it)
    // opens it here: the full summary, transcript and highlights, the audio
    // player, attachments and the item's actions. Esc or the ✕ closes it.
    let _inboxReadingKey = '';
    function inboxOpenReading(src, id) {
      _inboxReadingKey = src + '/' + id;
      // Opening an item reads it, like every mail client. Marking it draws
      // the Inbox, so a click draws it once.
      if (!(typeof inboxMailMarkRead === 'function' && inboxMailMarkRead(src, id))) renderInbox();
      // The pane stays beside the rows on screen (css/inbox.css); on a phone
      // it takes the list's place, and is shown if that is off screen.
      if (typeof sectionReveal === 'function') sectionReveal(document.getElementById('inbox-reading'));
      const cached = _inboxContent[_inboxReadingKey];
      if (!cached || cached.error) inboxLoadContent(src, id);
    }
    function inboxCloseReading() {
      if (!_inboxReadingKey) return;
      _inboxReadingKey = '';
      renderInbox();
    }
    document.addEventListener('keydown', e => {
      if (e.key !== 'Escape' || !_inboxReadingKey) return;
      // A field owns Esc while it is being edited (the inline rename).
      if (e.target && e.target.closest && e.target.closest('input, textarea, select, [contenteditable="true"]')) return;
      // A modal or a pop menu owns Esc while it is open.
      const overlay = document.getElementById('kb-modal-overlay');
      if ((overlay && overlay.style.display !== 'none') || document.querySelector('.ham-menu')) return;
      _inboxReadingKey = '';
      renderInbox();
    });
    // The pane's action row: the same actions the list row has, plus close.
    function inboxReadingActionsHtml(it) {
      const src = escapeHtml(it.source), id = escapeHtml(it.id);
      let html = '';
      if (inboxViewerCanPlay() && inboxItemHasAudio(it) && !it.audio_expired) html += '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="inboxPlay" data-arg0="' + src + '" data-arg1="' + id + '" data-ux-tier="beginner" title="Play recording (streams through this hive)">▶ Play</button>';
      if (it.source === 'email' && inboxViewerCanPlay()) html += '<a class="hv-btn btn-secondary btn-sm" href="' + escapeHtml(inboxEmailFileUrl(it)) + '" target="_blank" rel="noopener noreferrer" data-ux-tier="beginner">Open file</a>';
      if (typeof inboxRenameButtonHtml === 'function') html += inboxRenameButtonHtml(it);
      html += (typeof inboxMoveButtonHtml === 'function' ? inboxMoveButtonHtml(it) : '');
      if (typeof inboxItemPrivacyButtonHtml === 'function') html += inboxItemPrivacyButtonHtml(it);
      return html ? '<div class="inbox-actions">' + html + '</div>' : '';
    }
    function inboxReadingPaneHtml() {
      const head = '<div class="inbox-reading-head"><span class="muted-xs inbox-reading-title-label">Reading</span>' +
        '<button type="button" class="hv-btn btn-icon btn-sm inbox-reading-close" data-action="inboxCloseReading" data-ux-tier="beginner" aria-label="Close reading pane" title="Close (Esc)">✕</button></div>';
      if (!_inboxReadingKey) return '<aside class="inbox-reading" id="inbox-reading" aria-label="Reading pane">' + head +
        '<div class="muted-note inbox-reading-empty">Select an item to read it here.</div></aside>';
      const ref = inboxKeyRef(_inboxReadingKey);
      const it = typeof inboxFind === 'function' ? inboxFind(ref.source, ref.id) : null;
      if (!it) return '<aside class="inbox-reading" id="inbox-reading" aria-label="Reading pane">' + head +
        '<div class="muted-note inbox-reading-empty">Select an item to read it here.</div></aside>';
      const key = _inboxReadingKey;
      const c = (typeof _inboxContent !== 'undefined' && _inboxContent[key]) || {};
      // A renamed item is titled with the name a person gave it; its
      // source's own title stays on the meta line (inbox-rename.js).
      const renamed = typeof inboxRenamed === 'function' && inboxRenamed(it);
      const tp = renamed
        ? { title: inboxRenameName(it), id: '', full: inboxRenameOriginal(it) }
        : inboxTitleParts(it.title || it.id);
      const originalMeta = renamed ? 'original: ' + escapeHtml(inboxRenameOriginal(it)) : '';
      // The same resolved date the list row and its date group use. An item
      // the source never dated carries the hive's ingest time and says so.
      const dateAt = typeof inboxItemDate === 'function' ? inboxItemDate(it) : it.recorded_at;
      const when = dateAt ? formatDashboardDateTime(dateAt) : '';
      const whenMeta = when ? (typeof inboxDateHtml === 'function' ? inboxDateHtml(it, when) : escapeHtml(when)) : '';
      let body = '';
      if (c.error) body += '<div class="kc-error muted-xs" role="alert">' + escapeHtml(c.error) + '</div>';
      if (!c.error && !c.transcript && !c.summary && !c.markdown && !c.pending && !c.highlights) body += '<div class="muted-xs">Loading…</div>';
      if (c.summary) body += '<div class="inbox-reading-section"><div class="muted-xs"><strong>Summary</strong></div><div class="inbox-reading-text">' + escapeHtml(c.summary) + '</div></div>';
      if (c.transcript) body += '<div class="inbox-reading-section"><div class="muted-xs"><strong>' + (c.transcript_label ? escapeHtml(c.transcript_label) : 'Transcript') + '</strong></div><pre class="inbox-reading-text inbox-reading-pre">' + escapeHtml(c.transcript) + '</pre></div>';
      else if (c.markdown && it.source === 'upload' && !inboxItemHasAudio(it)) body += '<div class="inbox-reading-section"><div class="muted-xs"><strong>Extracted text</strong></div><pre class="inbox-reading-text inbox-reading-pre">' + escapeHtml(c.markdown) + '</pre></div>';
      if (c.highlights) body += '<div class="inbox-reading-section"><div class="muted-xs"><strong>Highlights</strong> (flagged on the device)</div><pre class="inbox-reading-text inbox-reading-pre">' + escapeHtml(c.highlights) + '</pre></div>';
      if (c.pending) body += '<div class="muted-xs">This item has no text yet; it appears here once it is transcribed.</div>';
      return '<aside class="inbox-reading" id="inbox-reading" aria-label="Reading pane">' + head +
        '<div class="inbox-reading-item">' +
        '<div class="kb-fact-title inbox-title">' + escapeHtml(tp.title) + '</div>' +
        '<div class="muted-xs inbox-meta">' + [escapeHtml(it.source), whenMeta, it.sender ? 'from ' + escapeHtml(it.sender) : '', it.origin ? escapeHtml(it.origin) : '', originalMeta].filter(Boolean).join(' · ') + '</div>' +
        (it.excerpt && !c.summary && !c.transcript ? '<div class="kb-fact-snippet">' + escapeHtml(it.excerpt) + '</div>' : '') +
        '<div class="inbox-media" data-inbox-reading-media="' + escapeHtml(key) + '"></div>' +
        (it.source === 'email' && it.upload_kind === 'image' && inboxViewerCanPlay() ? '<img class="inbox-email-image" loading="lazy" src="' + escapeHtml(inboxEmailFileUrl(it)) + '" alt="' + escapeHtml(it.title || 'mailed-in image') + '">' : '') +
        body + inboxReadingActionsHtml(it) + '</div></aside>';
    }

    // Date groups, Apple Mail style: Today, Yesterday, then the date. Only
    // the date orders group (a title or source order would interleave the
    // groups). The label is derived from the same resolved date every other
    // view uses (inboxItemDate): items the server dated by ingest time group
    // under that date, and no group is ever labelled as undated. A payload
    // with no usable timestamp at all (an older hive that predates the
    // ingest stamp) falls into the trailing **Earlier** group rather than
    // an undated heading; a current hive never produces it.
    function inboxDateGroupLabel(ts) {
      const t = Date.parse(ts || '');
      if (!ts || String(ts).startsWith('0001') || isNaN(t)) return 'Earlier';
      const day = new Date(t); day.setHours(0, 0, 0, 0);
      const today = new Date(); today.setHours(0, 0, 0, 0);
      const diff = Math.round((today - day) / INBOX_DAY_MS);
      if (diff === 0) return 'Today';
      if (diff === 1) return 'Yesterday';
      return formatDashboardDate(ts, { month: 'short', day: 'numeric', year: 'numeric' });
    }
    // Conversation threading, only where the data supports it: consecutive
    // items carrying the same real thread id collapse into one block. No
    // source is forced to group; an item without a thread id stands alone.
    function inboxThreadWrap(items) {
      let html = '', run = [], runId = '';
      const flush = () => {
        if (!run.length) return;
        if (runId) html += '<div class="inbox-thread" data-thread-id="' + escapeHtml(runId) + '"><div class="inbox-thread-head muted-xs">' + run.length + ' message' + (run.length === 1 ? '' : 's') + ' in this thread</div>' + run.map(inboxItemHtml).join('') + '</div>';
        else html += run.map(inboxItemHtml).join('');
        run = [];
      };
      for (const it of items || []) {
        const tid = it.thread_id || '';
        if (tid && tid === runId) run.push(it);
        else { flush(); runId = tid; run = [it]; }
      }
      flush();
      return html;
    }
    // Date groups split into the leading heading and the rest: the first
    // heading belongs to the list header (inboxListHtml), so the item list
    // and the reading pane start from the same grid row without the layout
    // assuming a heading height. The rest of the headings stay between
    // items, exactly where they were.
    function inboxGroupedItemsHtmlParts(items) {
      const order = inboxSortEffective();
      const list = items || [];
      if (order !== INBOX_SORT_NEWEST && order !== INBOX_SORT_OLDEST) return { lead: '', items: inboxThreadWrap(list) };
      let lead = '', html = '', label = null, group = [];
      const flushGroup = () => { html += inboxThreadWrap(group); group = []; };
      for (const it of list) {
        const l = inboxDateGroupLabel(typeof inboxItemDate === 'function' ? inboxItemDate(it) : it.recorded_at);
        if (l !== label) {
          flushGroup(); label = l;
          const heading = '<div class="inbox-date-group" role="heading" aria-level="3">' + escapeHtml(l) + '</div>';
          if (lead) html += heading; else lead = heading;
        }
        group.push(it);
      }
      flushGroup();
      return { lead, items: html };
    }
    function inboxGroupedItemsHtml(items) {
      const parts = inboxGroupedItemsHtmlParts(items);
      return parts.lead + parts.items;
    }
    // The message list for whichever folder is selected, in the chosen
    // order, with date groups and the sort control (or the search results
    // header, while a search is active) on top. The controls and the first
    // date group heading share one header block; the item list follows it as
    // the second child, which is what lets the reading pane align with the
    // first item.
    function inboxListHtml(shown) {
      const searching = typeof inboxMailSearchActive === 'function' && inboxMailSearchActive();
      if (!shown.length && !searching) return '';
      const head = searching && typeof inboxMailSearchHeadHtml === 'function'
        ? inboxMailSearchHeadHtml()
        : '<div class="inbox-list-head">' + inboxSortControlHtml() + (typeof inboxMailSearchBoxHtml === 'function' ? inboxMailSearchBoxHtml() : '') + '<span class="muted-xs inbox-list-count">' + shown.length + ' item' + (shown.length === 1 ? '' : 's') + '</span></div>';
      // A filtered empty state keeps the header (and the controls) so the
      // reading pane aligns with the top of the list body, where the first
      // item would be.
      if (!shown.length) return '<div class="inbox-list-header">' + head + '</div><div class="kb-fact-list inbox-list"><div class="muted-note">No results.</div></div>';
      const grouped = inboxGroupedItemsHtmlParts(shown);
      return '<div class="inbox-list-header' + (grouped.lead ? ' has-lead' : '') + '">' + head + grouped.lead + '</div>' +
        '<div class="kb-fact-list inbox-list">' + grouped.items + '</div>';
    }
    function inboxEmptyMessage(hasItems) {
      if (inboxFoldersEnabled() && _inboxFolderSel) return 'This folder is empty. Drag items onto it, or use Move to folder on an item, to file them here.';
      return hasItems ? 'Everything is triaged. Toggle “show processed” to see filed and dismissed items.' : 'Nothing yet. Connect Plaud or another voice source under Knowledge → Integrations; new recordings land here after the next sync (a newly added connector starts on the next hive restart).';
    }

    // ── Folder writes: dialogs, then POST; every failure is visible ──
    function inboxFolderNameField(id, value) {
      return '<label class="muted-note inbox-field">Name<input class="kb-search-box mt-2" id="' + id + '" maxlength="80" autocomplete="off" value="' + escapeHtml(value || '') + '"></label>';
    }
    // A duplicate name is refused up front (the store refuses it again
    // server-side): two folders with one name would be indistinguishable in
    // the rail.
    function inboxFolderNameTaken(name, skipId) {
      return ((_inboxCache || {}).folders || []).some(f => f.name === name && f.id !== skipId);
    }
    function inboxFolderNew() {
      if (!inboxFoldersCanFile()) return;
      kbShowModal('New folder',
        '<p class="muted-note m-0">A folder holds inbox items you file into it. Items are never changed or deleted by filing; deleting the folder returns them to the Inbox.</p>' +
        inboxFolderNameField('inbox-folder-name', '') +
        '<div class="hive-dialog-error" role="alert" id="inbox-folder-error"></div>' +
        '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="kbCloseModal" data-ux-tier="beginner">Cancel</button>' +
        '<button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-action="inboxFolderCreate" data-ux-tier="beginner">Create</button></div>', { width: '440px' });
      const el = document.getElementById('inbox-folder-name');
      if (el && el.focus) el.focus({ preventScroll: true });
    }
    async function inboxFolderCreate() {
      const el = document.getElementById('inbox-folder-name');
      const errEl = document.getElementById('inbox-folder-error');
      const name = el ? String(el.value || '').trim() : '';
      if (!name) { if (errEl) errEl.textContent = 'A folder needs a name.'; return; }
      if (inboxFolderNameTaken(name)) { if (errEl) errEl.textContent = 'A folder with that name already exists.'; return; }
      try {
        const r = await fetch('/api/inbox/folders', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        kbCloseModal();
        showToast('Folder created', 'success');
        await fetchInbox();
      } catch (e) {
        if (errEl) errEl.textContent = e.message; else showToast('Could not create the folder: ' + e.message, 'error');
      }
    }
    function inboxFolderRenameDialog(id) {
      const f = ((_inboxCache || {}).folders || []).find(x => x.id === id);
      if (!f) return;
      kbShowModal('Rename folder',
        '<p class="muted-note m-0">Renaming keeps the folder and everything filed in it; only the name changes.</p>' +
        inboxFolderNameField('inbox-folder-name', f.name) +
        '<div class="hive-dialog-error" role="alert" id="inbox-folder-error"></div>' +
        '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="kbCloseModal" data-ux-tier="beginner">Cancel</button>' +
        '<button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-action="inboxFolderRename" data-ux-tier="beginner" data-arg0="' + escapeHtml(id) + '">Rename</button></div>', { width: '440px' });
      const el = document.getElementById('inbox-folder-name');
      if (el && el.focus) { el.focus({ preventScroll: true }); el.select(); }
    }
    async function inboxFolderRename(id) {
      const el = document.getElementById('inbox-folder-name');
      const errEl = document.getElementById('inbox-folder-error');
      const name = el ? String(el.value || '').trim() : '';
      if (!name) { if (errEl) errEl.textContent = 'A folder needs a name.'; return; }
      if (inboxFolderNameTaken(name, id)) { if (errEl) errEl.textContent = 'A folder with that name already exists.'; return; }
      try {
        const r = await fetch('/api/inbox/folders/' + encodeURIComponent(id) + '/rename', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        kbCloseModal();
        showToast('Folder renamed', 'success');
        await fetchInbox();
      } catch (e) {
        if (errEl) errEl.textContent = e.message; else showToast('Could not rename the folder: ' + e.message, 'error');
      }
    }
    async function inboxFolderDelete(id) {
      const f = ((_inboxCache || {}).folders || []).find(x => x.id === id);
      if (!f) return;
      const n = (inboxFolderCounts()[id] || {}).total || 0;
      const ok = await hiveConfirm({
        title: 'Delete folder “' + f.name + '”?',
        message: 'The folder goes away and its ' + n + ' item' + (n === 1 ? '' : 's') + ' return' + (n === 1 ? 's' : '') + ' to the Inbox. No item is deleted.',
        confirmLabel: 'Delete folder',
        danger: true
      });
      if (!ok) return;
      try {
        const r = await fetch('/api/inbox/folders/' + encodeURIComponent(id) + '/delete', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        if (_inboxFolderSel === id) _inboxFolderSel = '';
        showToast('Folder deleted; its items are back in the Inbox', 'success');
        await fetchInbox();
      } catch (e) {
        showToast('Could not delete the folder: ' + e.message, 'error');
      }
    }
    // Per-folder actions menu (⋯ on a rail row).
    function inboxFolderMenu(id, btn) {
      const f = ((_inboxCache || {}).folders || []).find(x => x.id === id);
      if (!f || !btn) return;
      const items = [{ id: 'rename', label: 'Rename…', run: () => inboxFolderRenameDialog(id) }, { id: 'delete', label: 'Delete…', run: () => inboxFolderDelete(id) }];
      inboxPopMenu(btn, '<div class="ham-menu inbox-share-menu" role="menu" aria-label="Folder actions" tabindex="-1">' + items.map(a =>
        '<button type="button" role="menuitem" class="ham-menu-item" tabindex="-1" data-inbox-folder-act="' + a.id + '"><span>' + escapeHtml(a.label) + '</span></button>').join('') + '</div>',
        d => { const a = items.find(x => x.id === d.inboxFolderAct); if (a) a.run(); });
    }

    // ── Moving items ── Every move is optimistic: the cache is updated and
    // re-rendered at once, rolled back and reported loudly on failure.
    async function inboxMoveItems(keys, folderId) {
      if (!inboxFoldersCanFile() || !keys.length) return;
      const items = (_inboxCache || {}).items || [];
      const touched = [];
      for (const it of items) {
        if (keys.indexOf(inboxItemKey(it)) >= 0 && (it.folder_id || '') !== folderId) touched.push([it, it.folder_id || '']);
      }
      if (!touched.length) return;
      for (const [it] of touched) it.folder_id = folderId;
      renderInbox();
      try {
        const r = await fetch('/api/inbox/folders/move', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ items: inboxWireItems(keys), folder_id: folderId || '' }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
      } catch (e) {
        for (const [it, prev] of touched) it.folder_id = prev;
        renderInbox();
        showToast('Could not move ' + (touched.length === 1 ? 'the item' : touched.length + ' items') + ': ' + e.message, 'error');
        return;
      }
      const name = folderId ? (((_inboxCache || {}).folders || []).find(f => f.id === folderId) || {}).name || 'the folder' : 'the Inbox';
      showToast('Moved ' + touched.length + ' item' + (touched.length === 1 ? '' : 's') + ' to ' + name, 'success');
      fetchInbox();
    }
    // Move to folder: the accessible menu on every item, so filing never
    // needs a pointer drag.
    function inboxMoveMenu(src, id, btn) {
      if (!inboxFoldersCanFile() || !btn) return;
      const folders = (_inboxCache || {}).folders || [];
      const cur = (inboxFind(src, id) || {}).folder_id || '';
      // Only destinations the viewer can see: the Inbox when its root is
      // visible, then the visible folders. A hidden folder is not offered.
      const systems = (_inboxCache || {}).system_folders;
      const hasRoot = Array.isArray(systems) ? systems.some(f => f.kind === 'root') : true;
      const dropAllowed = fId => (typeof inboxFolderDropAllowed === 'function' ? inboxFolderDropAllowed(fId) : true);
      const entries = (hasRoot && dropAllowed('inbox') ? [{ id: '', label: '📥 Inbox', run: () => inboxMoveItems([src + '/' + id], '') }] : [])
        .concat(folders.filter(f => dropAllowed(f.id)).map(f => ({ id: f.id, label: '📁 ' + f.name, run: () => inboxMoveItems([src + '/' + id], f.id) })));
      inboxPopMenu(btn, '<div class="ham-menu inbox-share-menu" role="menu" aria-label="Move to folder" tabindex="-1">' + entries.map(a =>
        '<button type="button" role="menuitem" class="ham-menu-item' + (a.id === cur ? ' ham-menu-item-hinted' : '') + '" tabindex="-1" data-inbox-move-dest="' + escapeHtml(a.id) + '"' + (a.id === cur ? ' aria-disabled="true"' : '') + '><span>' + escapeHtml(a.label) + (a.id === cur ? ' (current)' : '') + '</span></button>').join('') + '</div>',
        d => { const a = entries.find(x => x.id === d.inboxMoveDest); if (a && a.id !== cur) a.run(); });
    }
    function inboxMoveButtonHtml(it) {
      if (!inboxFoldersCanFile()) return '';
      // A non-owner cannot move an item out of a private folder: do not show
      // the control that would 403.
      if (typeof inboxItemMoveAllowed === 'function' && !inboxItemMoveAllowed(it)) return '';
      return '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-move" data-action="inboxMoveMenu" data-ux-tier="beginner" data-arg0="' + escapeHtml(it.source) + '" data-arg1="' + escapeHtml(it.id) + '" data-arg-types="s,s,t" aria-haspopup="menu" aria-expanded="false" aria-label="Move to folder" title="Move to folder (or drag the item onto a folder)">📁</button>';
    }

    // ── Drag and drop ── Dragging an item files it into a folder (the list
    // is not reorderable): drop it on a folder row in the rail, or use the
    // 📁 Move to folder button. The card is not a drag handle: only the
    // narrow grab bar on its left edge is, so the title, the chips and the
    // action buttons keep their normal cursor and click targets. Desktop
    // drags the bar with HTML5 DnD (the drag image carries the item title);
    // touch holds it, because iOS has no HTML5 DnD. A press that moves
    // before the long-press fires is a scroll and cancels, so list scrolling
    // is never broken. The bar is focusable and Enter opens the same Move
    // to folder menu, so filing never depends on a pointer.
    function inboxItemGrabBarHtml(it) {
      if (!inboxFoldersCanFile() || !it) return '';
      const src = escapeHtml(it.source), id = escapeHtml(it.id);
      const key = escapeHtml(it.source + '/' + it.id);
      return '<span class="inbox-grab-bar" role="button" tabindex="0" draggable="true" data-inbox-drag="' + key + '" data-action="inboxMoveMenu" data-ux-tier="beginner" data-keydown-action="inboxMoveMenu" data-keys="Enter" data-arg0="' + src + '" data-arg1="' + id + '" data-arg-types="s,s,t" aria-haspopup="menu" aria-expanded="false" aria-label="Move this item to a folder" title="Drag this bar onto a folder to file the item, or press Enter to choose a folder"><span class="inbox-grab-grip" aria-hidden="true"></span></span>';
    }
    function inboxDragCleanup() {
      _inboxDragKey = '';
      if (_inboxDragGhost) { _inboxDragGhost.remove(); _inboxDragGhost = null; }
      document.querySelectorAll('.inbox-folder-row.is-drop-target').forEach(el => el.classList.remove('is-drop-target'));
      document.body.classList.remove('inbox-pointer-dragging');
    }
    function inboxDragGhostFor(key, title) {
      const ghost = document.createElement('div');
      ghost.className = 'inbox-drag-ghost';
      ghost.textContent = '📁 ' + (title || key);
      document.body.appendChild(ghost);
      return ghost;
    }
    document.addEventListener('dragstart', e => {
      if (!inboxFoldersCanFile()) return;
      const row = e.target && e.target.closest ? e.target.closest('[data-inbox-drag]') : null;
      if (!row) return;
      _inboxDragKey = row.getAttribute('data-inbox-drag') || '';
      const it = inboxKeyRef(_inboxDragKey);
      const item = inboxFind(it.source, it.id);
      if (e.dataTransfer) {
        e.dataTransfer.setData('text/plain', _inboxDragKey);
        e.dataTransfer.effectAllowed = 'move';
        _inboxDragGhost = inboxDragGhostFor(_inboxDragKey, item && item.title);
        e.dataTransfer.setDragImage(_inboxDragGhost, 0, 0);
      }
    });
    document.addEventListener('dragover', e => {
      if (!_inboxDragKey) return;
      const row = e.target && e.target.closest ? e.target.closest('[data-inbox-drop]') : null;
      if (!row) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
      document.querySelectorAll('.inbox-folder-row.is-drop-target').forEach(el => { if (el !== row) el.classList.remove('is-drop-target'); });
      row.classList.add('is-drop-target');
    });
    document.addEventListener('drop', e => {
      if (!_inboxDragKey) return;
      const row = e.target && e.target.closest ? e.target.closest('[data-inbox-drop]') : null;
      if (!row) return;
      e.preventDefault();
      const key = _inboxDragKey;
      inboxDragCleanup();
      inboxMoveItems([key], row.getAttribute('data-inbox-drop') || '');
    });
    document.addEventListener('dragend', inboxDragCleanup);

    // Long-press drag (touch, and a pointer fallback for desktops whose
    // HTML5 DnD is unavailable). The ghost follows the pointer; the drop
    // target is whatever folder row is under it on release.
    function inboxPointerDragBegin(key, x, y) {
      const it = inboxKeyRef(key);
      const item = inboxFind(it.source, it.id);
      _inboxPointerDrag = { key, ghost: inboxDragGhostFor(key, item && item.title) };
      document.body.classList.add('inbox-pointer-dragging');
      inboxPointerDragMove(x, y);
    }
    function inboxPointerDragMove(x, y) {
      const d = _inboxPointerDrag;
      if (!d) return;
      d.ghost.style.setProperty('left', x + 'px');
      d.ghost.style.setProperty('top', y + 'px');
      const row = inboxDropRowAt(x, y);
      document.querySelectorAll('.inbox-folder-row.is-drop-target').forEach(el => { if (el !== row) el.classList.remove('is-drop-target'); });
      if (row) row.classList.add('is-drop-target');
    }
    function inboxDropRowAt(x, y) {
      const el = document.elementFromPoint(x, y);
      return el && el.closest ? el.closest('[data-inbox-drop]') : null;
    }
    function inboxPointerDragEnd(e) {
      const d = _inboxPointerDrag;
      if (!d) return;
      const row = inboxDropRowAt(e.clientX, e.clientY);
      const key = d.key;
      inboxDragCleanup();
      _inboxPointerDrag = null;
      if (row) inboxMoveItems([key], row.getAttribute('data-inbox-drop') || '');
    }
    function inboxPointerCancel() {
      if (_inboxPointerPending) { clearTimeout(_inboxPointerPending.timer); _inboxPointerPending = null; }
      if (_inboxPointerDrag) { inboxDragCleanup(); _inboxPointerDrag = null; }
    }
    document.addEventListener('pointerdown', e => {
      if (!inboxFoldersCanFile() || e.pointerType === 'mouse') return; // HTML5 DnD covers the mouse
      const row = e.target && e.target.closest ? e.target.closest('[data-inbox-drag]') : null;
      if (!row || (e.target.closest && e.target.closest('button, input, textarea, select, a, label, [contenteditable="true"]'))) return;
      const start = { x: e.clientX, y: e.clientY };
      const key = row.getAttribute('data-inbox-drag') || '';
      const timer = setTimeout(() => {
        _inboxPointerPending = null;
        inboxPointerDragBegin(key, start.x, start.y);
      }, INBOX_DRAG_LONGPRESS_MS);
      _inboxPointerPending = { timer, start };
    });
    document.addEventListener('pointermove', e => {
      if (_inboxPointerDrag) { inboxPointerDragMove(e.clientX, e.clientY); return; }
      const p = _inboxPointerPending;
      if (p && Math.hypot(e.clientX - p.start.x, e.clientY - p.start.y) > INBOX_DRAG_SLOP_PX) inboxPointerCancel();
    });
    document.addEventListener('pointerup', e => { if (_inboxPointerDrag) inboxPointerDragEnd(e); else inboxPointerCancel(); });
    document.addEventListener('pointercancel', inboxPointerCancel);
    // Once a long-press drag is live, the touch must not scroll the list.
    document.addEventListener('touchmove', e => { if (_inboxPointerDrag && e.cancelable) e.preventDefault(); }, { passive: false });
