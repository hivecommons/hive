    // ── Inbox mail actions (hivecommons/hive#24422), on the folder shell:
    // read/unread and flags, the Archive and Trash mailboxes, server-side
    // search, bulk actions and Apple Mail's keyboard shortcuts. All state
    // is per-identity sidecar state on the hive; an older hive without the
    // folder payload renders none of this. The Inbox is a reader and
    // organizer: there is no compose or send surface.
    // System views in the rail, next to the user folders.
    const INBOX_MAIL_VIEW_ARCHIVE = 'archive';
    const INBOX_MAIL_VIEW_TRASH = 'trash';
    const INBOX_MAIL_VIEW_ICONS = { archive: '📦', trash: '🗑' };
    const INBOX_MAIL_VIEW_LABELS = { archive: 'Archive', trash: 'Trash' };
    // Keyboard shortcuts, Apple Mail's idiom. ? shows this list.
    const INBOX_SHORTCUTS = [['j / ↓', 'next item'], ['k / ↑', 'previous item'], ['Enter', 'open in the reading pane'], ['e', 'archive'], ['#', 'move to Trash'], ['s', 'flag or unflag'], ['r', 'rename'], ['x', 'select'], ['/', 'search'], ['Esc', 'close the reading pane'], ['?', 'this list']];
    // Selected system view ('' = the Inbox or a folder), the keyboard
    // cursor, the last checkbox ticked (for shift-click ranges), and the
    // active search and its results.
    let _inboxMailViewSel = '';
    let _inboxMailCursor = '';
    let _inboxLastCheck = '';
    let _inboxMailSearchQ = '';
    let _inboxMailSearchItems = null;

    function inboxMailEnabled() { return inboxFoldersEnabled(); }
    function inboxMailViewSel() { return inboxMailEnabled() ? _inboxMailViewSel : ''; }
    function inboxMailSearchActive() { return !!_inboxMailSearchItems; }
    function inboxMailCanWrite() { return inboxMailEnabled() && inboxCanShare(window._hiveRole); }
    function inboxMailCanMoveTo(view) {
      const systems = (_inboxCache || {}).system_folders;
      return inboxMailCanWrite() && (!view || !Array.isArray(systems) || systems.some(f => f.kind === view));
    }

    // Which items the list shows: search results while searching, otherwise
    // the selected view's items (the Inbox or a folder lists mailbox ""
    // items, Archive and Trash their own).
    // The "show processed" triage filter applies to the Inbox and folders
    // only: Archive and Trash hold items that are done being triaged.
    function inboxMailListItems() {
      if (!inboxMailEnabled()) return null;
      if (_inboxMailSearchItems) return _inboxMailSearchItems;
      const triage = _inboxMailViewSel === '';
      return ((_inboxCache || {}).items || []).filter(it => (!triage || _inboxShowProcessed || !it.processed) &&
        ((it.mailbox || '') === _inboxMailViewSel) &&
        (!triage || (it.folder_id || '') === (_inboxFolderSel || '')));
    }
    // The main pane: the search results (whose header renders even with no
    // hits). Null lets the plain message list and its empty state render.
    function inboxMailMainHtml(shown) {
      if (!inboxMailEnabled()) return null;
      if (_inboxMailSearchItems) return inboxListHtml(shown);
      return null;
    }
    function inboxMailSelectView(view) {
      _inboxMailViewSel = view || '';
      _inboxFolderSel = '';
      _inboxFolderDrawerOpen = false;
      inboxMailSearchClear();
      renderInbox();
    }
    // Selecting a folder leaves the system views.
    function inboxMailNoteFolderSelected() { _inboxMailViewSel = ''; }

    // ── Read/unread and flags ── Optimistic, rolled back and reported on
    // failure, like moves.
    async function inboxMailSetState(keys, patch, onDone) {
      if (!inboxMailCanWrite() || !keys.length || ('mailbox' in patch && !inboxMailCanMoveTo(patch.mailbox))) return;
      const items = (_inboxCache || {}).items || [];
      const touched = [];
      for (const it of items) {
        const k = inboxItemKey(it);
        if (keys.indexOf(k) < 0) continue;
        const before = { read: it.read, flagged: it.flagged, mailbox: it.mailbox || '' };
        let changed = false;
        for (const f of Object.keys(patch)) {
          if ((it[f] === undefined ? (f === 'read' ? it.processed : f === 'mailbox' ? '' : false) : it[f]) !== patch[f]) changed = true;
        }
        if (!changed) continue;
        touched.push([it, before]);
        Object.assign(it, patch);
      }
      if (!touched.length) { if (onDone) onDone(true); return; }
      renderInbox();
      try {
        const r = await fetch('/api/inbox/mail/state', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ items: inboxWireItems(keys), read: patch.read, flagged: patch.flagged, mailbox: patch.mailbox }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
      } catch (e) {
        for (const [it, before] of touched) { it.read = before.read; it.flagged = before.flagged; it.mailbox = before.mailbox; }
        renderInbox();
        showToast('Could not save: ' + e.message, 'error');
        if (onDone) onDone(false);
        return;
      }
      if (onDone) onDone(true);
      fetchInbox();
    }
    // True when it marked the item, and so has drawn the Inbox already.
    function inboxMailMarkRead(src, id) {
      const it = inboxFind(src, id);
      if (!it || it.read !== false || !inboxMailCanWrite()) return false;
      inboxMailSetState([src + '/' + id], { read: true });
      return true;
    }
    function inboxMailFlag(src, id) {
      if (!inboxMailCanWrite()) return;
      const it = inboxFind(src, id);
      if (!it) return;
      inboxMailSetState([src + '/' + id], { flagged: !it.flagged });
    }
    function inboxMailArchive(src, id) { inboxMailSetState([src + '/' + id], { mailbox: INBOX_MAIL_VIEW_ARCHIVE }); }
    function inboxMailTrash(src, id) { inboxMailSetState([src + '/' + id], { mailbox: INBOX_MAIL_VIEW_TRASH }); }
    function inboxMailRestore(src, id) { inboxMailSetState([src + '/' + id], { mailbox: '' }); }
    // The row's mail buttons: a flag toggle always, Archive and Trash
    // outside the Trash view, Restore inside it (the permanent delete is
    // the row's own Delete button, shown only in Trash).
    function inboxMailRowButtonsHtml(it) {
      if (!inboxMailCanWrite()) return '';
      const src = escapeHtml(it.source), id = escapeHtml(it.id);
      const flag = '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-flag" data-action="inboxMailFlag" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-pressed="' + (it.flagged ? 'true' : 'false') + '" aria-label="' + (it.flagged ? 'Unflag' : 'Flag') + '" title="' + (it.flagged ? 'Unflag (s)' : 'Flag (s)') + '">' + (it.flagged ? '★' : '☆') + '</button>';
      if (inboxMailViewSel() === INBOX_MAIL_VIEW_TRASH) {
        return flag + '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-restore" data-action="inboxMailRestore" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-label="Restore to the Inbox" title="Restore to the Inbox">♻</button>';
      }
      return flag +
        (inboxMailCanMoveTo(INBOX_MAIL_VIEW_ARCHIVE) ? '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-archive" data-action="inboxMailArchive" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-label="Archive" title="Archive (e)">🗄</button>' : '') +
        (inboxMailCanMoveTo(INBOX_MAIL_VIEW_TRASH) ? '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-trash" data-action="inboxMailTrash" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-label="Move to Trash" title="Move to Trash (#)">🗑</button>' : '');
    }
    // Bulk, from the multi-select Hive menu.
    function inboxMailSelectedKeys() { return Array.from(_inboxSelected); }
    function inboxMailBulkRun(act) {
      const keys = inboxMailSelectedKeys();
      if (!keys.length) return;
      if (act === 'mail-read') return inboxMailSetState(keys, { read: true }).then(() => { _inboxSelected.clear(); });
      if (act === 'mail-unread') return inboxMailSetState(keys, { read: false }).then(() => { _inboxSelected.clear(); });
      if (act === 'mail-archive') return inboxMailSetState(keys, { mailbox: INBOX_MAIL_VIEW_ARCHIVE }).then(() => { _inboxSelected.clear(); });
      if (act === 'mail-trash') return inboxMailSetState(keys, { mailbox: INBOX_MAIL_VIEW_TRASH }).then(() => { _inboxSelected.clear(); });
      if (act === 'mail-move') return inboxMailMovePicker(keys);
    }
    function inboxMailBulkGroups() {
      if (!inboxMailCanWrite()) return [];
      return [{ id: 'mail', label: 'Mailbox', items: [
        { id: 'mail-move', label: 'Move to folder…' },
        { id: 'mail-read', label: 'Mark read' },
        { id: 'mail-unread', label: 'Mark unread' },
        ...(inboxMailCanMoveTo(INBOX_MAIL_VIEW_ARCHIVE) ? [{ id: 'mail-archive', label: 'Archive' }] : []),
        ...(inboxMailCanMoveTo(INBOX_MAIL_VIEW_TRASH) ? [{ id: 'mail-trash', label: 'Move to Trash' }] : []),
      ] }];
    }
    function inboxMailMovePicker(keys) {
      const folders = (_inboxCache || {}).folders || [];
      const entries = [{ id: '', label: '📥 Inbox' }].concat(folders.map(f => ({ id: f.id, label: '📁 ' + f.name })));
      const btn = document.querySelector('[data-action="inboxBulkMenu"]');
      if (!btn) return;
      inboxPopMenu(btn, '<div class="ham-menu inbox-share-menu" role="menu" aria-label="Move to folder" tabindex="-1">' + entries.map(a =>
        '<button type="button" role="menuitem" class="ham-menu-item" tabindex="-1" data-inbox-move-dest="' + escapeHtml(a.id) + '"><span>' + escapeHtml(a.label) + '</span></button>').join('') + '</div>',
        d => { const a = entries.find(x => x.id === d.inboxMoveDest); if (a) inboxMoveItems(keys, a.id).then(() => { _inboxSelected.clear(); renderInbox(); }); });
    }

    // Shift-click range selection: the click records the anchor and fills
    // the range; the checkbox's own change handler then toggles the clicked
    // item on top.
    document.addEventListener('click', e => {
      const box = e.target && e.target.closest ? e.target.closest('.inbox-check input') : null;
      if (!box || !inboxMailEnabled()) return;
      const row = box.closest('[data-inbox-key]');
      const key = row ? row.getAttribute('data-inbox-key') : '';
      if (!key) return;
      if (e.shiftKey && _inboxLastCheck && _inboxLastCheck !== key) {
        const shown = inboxShownItems().map(inboxItemKey);
        const a = shown.indexOf(_inboxLastCheck), b = shown.indexOf(key);
        if (a >= 0 && b >= 0) {
          for (const k of shown.slice(Math.min(a, b), Math.max(a, b) + 1)) {
            if (k !== key) _inboxSelected.add(k);
          }
          renderInbox();
        }
      }
      _inboxLastCheck = key;
    });

    // ── The rail's system views ── Archive and Trash with counts.
    function inboxMailRailHtml() {
      if (!inboxMailEnabled()) return '';
      const items = (_inboxCache || {}).items || [];
      const counts = {};
      for (const it of items) counts[it.mailbox || ''] = (counts[it.mailbox || ''] || 0) + 1;
      const row = (view, n) => {
        const sel = _inboxMailViewSel === view && !_inboxFolderSel;
        return '<div class="inbox-folder-row' + (sel ? ' is-selected' : '') + '" data-inbox-drop="' + (view === INBOX_MAIL_VIEW_TRASH ? view : '') + '">' +
          '<button type="button" class="inbox-folder-select" data-action="inboxMailSelectView" data-ux-tier="beginner" data-arg0="' + view + '"' + (sel ? ' aria-current="true"' : '') + ' title="' + INBOX_MAIL_VIEW_LABELS[view] + '">' +
          '<span class="inbox-folder-icon" aria-hidden="true">' + INBOX_MAIL_VIEW_ICONS[view] + '</span><span class="inbox-folder-name">' + INBOX_MAIL_VIEW_LABELS[view] + '</span></button>' +
          '<span class="inbox-folder-count">' + (n || '') + '</span>' +
          (typeof inboxFolderPrivacyButtonHtml === 'function' ? inboxFolderPrivacyButtonHtml(view, INBOX_MAIL_VIEW_LABELS[view]) : '') + '</div>';
      };
      // Only the system mailboxes the server says this viewer may see are
      // rendered; Archive and Trash are owner-only by default and may be
      // private. A hidden one never appears, even as an empty row.
      // An older hive sends no system_folders, so both mailboxes render as
      // before. A newer one lists exactly what the viewer may see.
      const systems = (_inboxCache || {}).system_folders;
      const sys = kind => Array.isArray(systems) ? systems.find(f => f.kind === kind) : true;
      const rows = [INBOX_MAIL_VIEW_ARCHIVE, INBOX_MAIL_VIEW_TRASH].filter(v => sys(v)).map(v => row(v, counts[v])).join('');
      return rows ? '<div class="inbox-folders-group-title muted-xs">Mailbox</div>' +
        '<div class="inbox-folders-list">' + rows + '</div>' : '';
    }
    // Unread is the viewer's read state (an unprocessed item starts
    // unread); an older payload falls back to the triaged state.
    function inboxMailIsUnread(it) { return it.read === false || (it.read === undefined && !it.processed); }

    // ── Search ── Server-side (GET /api/inbox/search), so it spans every
    // folder, not just the loaded page. Operators: from:, subject:,
    // has:attachment, is:unread, in:<folder>, before:/after:.
    const INBOX_SEARCH_PLACEHOLDER = 'Search (from:, subject:, has:attachment, is:unread, in:, before:, after:)';
    function inboxMailSearchRun(q) {
      q = String(q || '').trim();
      if (!q || !inboxMailEnabled()) return Promise.resolve();
      _inboxMailSearchQ = q;
      return fetch('/api/inbox/search?q=' + encodeURIComponent(q))
        .then(r => r.json().catch(() => ({})))
        .then(data => {
          if (!Array.isArray(data.items)) throw new Error(data.error || 'search failed');
          _inboxMailSearchItems = data.items;
          renderInbox();
        })
        .catch(e => { showToast('Search failed: ' + e.message, 'error'); });
    }
    function inboxMailSearchClear() {
      if (!_inboxMailSearchItems && !_inboxMailSearchQ) return;
      _inboxMailSearchQ = '';
      _inboxMailSearchItems = null;
      const box = document.getElementById('inbox-search-box');
      if (box) box.value = '';
      renderInbox();
    }
    function inboxMailSearchHeadHtml() {
      return '<div class="inbox-list-head inbox-search-head"><span class="muted-xs">Results for <strong>' + escapeHtml(_inboxMailSearchQ) + '</strong> · ' + _inboxMailSearchItems.length + '</span>' +
        '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="inboxMailSearchClear" data-ux-tier="beginner" title="Back to the folder">✕ Clear</button></div>';
    }
    function inboxMailSearchBoxHtml() {
      if (!inboxMailEnabled()) return '';
      return '<input type="search" class="kb-search-box inbox-search-box" id="inbox-search-box" placeholder="' + INBOX_SEARCH_PLACEHOLDER + '" aria-label="Search the inbox" data-enter-action="inboxMailSearchRun" data-arg-types="w" value="' + escapeHtml(_inboxMailSearchQ) + '">';
    }

    // ── Keyboard shortcuts, Apple Mail's idiom ── Active only when the
    // Inbox is on screen, nothing is focused that takes keys, and no modal
    // or menu is open. ? shows the list.
    function inboxMailShortcutsActive(e) {
      if (e.metaKey || e.ctrlKey || e.altKey) return false;
      const t = e.target;
      if (t && t.closest && t.closest('input, textarea, select, [contenteditable="true"]')) return false;
      const overlay = document.getElementById('kb-modal-overlay');
      if ((overlay && overlay.style.display !== 'none') || document.querySelector('.ham-menu')) return false;
      return !!document.getElementById('inbox-panel');
    }
    function inboxMailCursorMove(delta) {
      const shown = inboxShownItems();
      if (!shown.length) return;
      const keys = shown.map(inboxItemKey);
      let i = keys.indexOf(_inboxMailCursor);
      if (i < 0) i = delta > 0 ? -1 : 0;
      i = Math.max(0, Math.min(keys.length - 1, i + delta));
      _inboxMailCursor = keys[i];
      renderInbox();
      const row = document.querySelector('[data-inbox-key="' + CSS.escape(_inboxMailCursor) + '"]');
      if (row && row.scrollIntoView) row.scrollIntoView({ block: 'nearest' });
    }
    function inboxMailCursorItem() {
      const ref = inboxKeyRef(_inboxMailCursor);
      return _inboxMailCursor ? inboxFind(ref.source, ref.id) : null;
    }
    document.addEventListener('keydown', e => {
      if (!inboxMailEnabled() || !inboxMailShortcutsActive(e)) return;
      const it = inboxMailCursorItem();
      const open = () => { if (it) { const ref = inboxKeyRef(_inboxMailCursor); inboxOpenReading(ref.source, ref.id); } };
      switch (e.key) {
        case 'j': case 'ArrowDown': e.preventDefault(); inboxMailCursorMove(1); break;
        case 'k': case 'ArrowUp': e.preventDefault(); inboxMailCursorMove(-1); break;
        case 'Enter': if (it) { e.preventDefault(); open(); } break;
        case 'e': if (it && inboxMailCanMoveTo(INBOX_MAIL_VIEW_ARCHIVE)) { e.preventDefault(); inboxMailArchive(it.source, it.id); } break;
        case '#': if (it && inboxMailCanMoveTo(INBOX_MAIL_VIEW_TRASH)) { e.preventDefault(); inboxMailTrash(it.source, it.id); } break;
        case 's': if (it) { e.preventDefault(); inboxMailFlag(it.source, it.id); } break;
        case 'r': if (it && typeof inboxRenameStart === 'function') { e.preventDefault(); inboxRenameStart(it.source, it.id); } break;
        case 'x': if (it) { e.preventDefault(); const k = inboxItemKey(it); if (_inboxSelected.has(k)) _inboxSelected.delete(k); else _inboxSelected.add(k); renderInbox(); } break;
        case '/': { e.preventDefault(); const box = document.getElementById('inbox-search-box'); if (box && box.focus) box.focus({ preventScroll: true }); break; }
        case '?': e.preventDefault(); inboxShortcutsHelp(); break;
      }
    });
    function inboxShortcutsHelp() {
      kbShowModal('Keyboard shortcuts',
        '<table class="inbox-shortcuts-table"><tbody>' + INBOX_SHORTCUTS.filter(([k]) =>
          k === 'e' ? inboxMailCanMoveTo(INBOX_MAIL_VIEW_ARCHIVE) : k === '#' ? inboxMailCanMoveTo(INBOX_MAIL_VIEW_TRASH) : true).map(([k, d]) =>
          '<tr><td><kbd>' + escapeHtml(k) + '</kbd></td><td>' + escapeHtml(d) + '</td></tr>').join('') + '</tbody></table>', { width: '440px' });
    }
