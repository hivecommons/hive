    // ── Inbox mail actions (hivecommons/hive#24422), on the folder shell of
    // PR A: read/unread and flags, the Archive and Trash mailboxes, the
    // composer with drafts, server-side search, bulk actions and Apple
    // Mail's keyboard shortcuts. All state is per-identity sidecar state on
    // the hive; an older hive without the folder payload renders none of
    // this. Send is honest: there is no outbound mail transport in the tree
    // (#24423), so it says so, keeps the draft and never fakes a sent
    // message.
    // System views in the rail, next to the user folders.
    const INBOX_MAIL_VIEW_ARCHIVE = 'archive';
    const INBOX_MAIL_VIEW_TRASH = 'trash';
    const INBOX_MAIL_VIEW_DRAFTS = 'drafts';
    const INBOX_MAIL_VIEW_ICONS = { archive: '📦', trash: '🗑', drafts: '✏️' };
    const INBOX_MAIL_VIEW_LABELS = { archive: 'Archive', trash: 'Trash', drafts: 'Drafts' };
    // How long after the last keystroke the composer auto-saves its draft.
    const INBOX_COMPOSER_AUTOSAVE_MS = 800;
    // Keyboard shortcuts, Apple Mail's idiom. ? shows this list.
    const INBOX_SHORTCUTS = [['j / ↓', 'next item'], ['k / ↑', 'previous item'], ['Enter', 'open in the reading pane'], ['r', 'reply'], ['a', 'reply all'], ['f', 'forward'], ['e', 'archive'], ['#', 'move to Trash'], ['s', 'flag or unflag'], ['x', 'select'], ['/', 'search'], ['Esc', 'close the reading pane'], ['?', 'this list']];
    // Selected system view ('' = the Inbox or a folder), the keyboard
    // cursor, the last checkbox ticked (for shift-click ranges), the active
    // search and its results, and the composer's draft id.
    let _inboxMailViewSel = '';
    let _inboxMailCursor = '';
    let _inboxLastCheck = '';
    let _inboxMailSearchQ = '';
    let _inboxMailSearchItems = null;
    let _inboxComposerDraftId = '';
    let _inboxComposerTimer = null;

    function inboxMailEnabled() { return inboxFoldersEnabled(); }
    function inboxMailViewSel() { return inboxMailEnabled() ? _inboxMailViewSel : ''; }
    function inboxMailSearchActive() { return !!_inboxMailSearchItems; }
    function inboxMailCanWrite() { return inboxMailEnabled() && inboxCanShare(window._hiveRole); }

    // Which items the list shows: search results while searching, otherwise
    // the selected view's items (the Inbox or a folder lists mailbox ""
    // items, Archive and Trash their own). Drafts render their own list.
    // The "show processed" triage filter applies to the Inbox and folders
    // only: Archive and Trash hold items that are done being triaged.
    function inboxMailListItems() {
      if (!inboxMailEnabled()) return null;
      if (_inboxMailSearchItems) return _inboxMailSearchItems;
      if (_inboxMailViewSel === INBOX_MAIL_VIEW_DRAFTS) return [];
      const triage = _inboxMailViewSel === '';
      return ((_inboxCache || {}).items || []).filter(it => (!triage || _inboxShowProcessed || !it.processed) &&
        ((it.mailbox || '') === _inboxMailViewSel) &&
        (!triage || (it.folder_id || '') === (_inboxFolderSel || '')));
    }
    // The main pane: the drafts list in the Drafts view, or the search
    // results (whose header renders even with no hits). Null lets the plain
    // message list and its empty state render.
    function inboxMailMainHtml(shown) {
      if (!inboxMailEnabled()) return null;
      if (_inboxMailViewSel === INBOX_MAIL_VIEW_DRAFTS) return inboxDraftsHtml();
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
      if (!inboxMailCanWrite() || !keys.length) return;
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
        const r = await fetch('/api/inbox/mail/state', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ items: keys.map(inboxKeyRef), read: patch.read, flagged: patch.flagged, mailbox: patch.mailbox }) });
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
    function inboxMailMarkRead(src, id) {
      const it = inboxFind(src, id);
      if (it && it.read === false) inboxMailSetState([src + '/' + id], { read: true });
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
        '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-archive" data-action="inboxMailArchive" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-label="Archive" title="Archive (e)">🗄</button>' +
        '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-trash" data-action="inboxMailTrash" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" aria-label="Move to Trash" title="Move to Trash (#)">🗑</button>';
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
        { id: 'mail-archive', label: 'Archive' },
        { id: 'mail-trash', label: 'Move to Trash' },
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

    // ── The rail's system views ── Archive, Trash and Drafts with counts.
    function inboxMailRailHtml() {
      if (!inboxMailEnabled()) return '';
      const items = (_inboxCache || {}).items || [];
      const counts = {};
      for (const it of items) counts[it.mailbox || ''] = (counts[it.mailbox || ''] || 0) + 1;
      const drafts = ((_inboxCache || {}).drafts || []).length;
      const row = (view, n) => {
        const sel = _inboxMailViewSel === view && !_inboxFolderSel;
        return '<div class="inbox-folder-row' + (sel ? ' is-selected' : '') + '" data-inbox-drop="' + (view === INBOX_MAIL_VIEW_TRASH ? view : '') + '">' +
          '<button type="button" class="inbox-folder-select" data-action="inboxMailSelectView" data-ux-tier="beginner" data-arg0="' + view + '"' + (sel ? ' aria-current="true"' : '') + ' title="' + INBOX_MAIL_VIEW_LABELS[view] + '">' +
          '<span class="inbox-folder-icon" aria-hidden="true">' + INBOX_MAIL_VIEW_ICONS[view] + '</span><span class="inbox-folder-name">' + INBOX_MAIL_VIEW_LABELS[view] + '</span></button>' +
          '<span class="inbox-folder-count">' + (n || '') + '</span></div>';
      };
      return '<div class="inbox-folders-group-title muted-xs">Mailbox</div>' +
        '<div class="inbox-folders-list">' +
        row(INBOX_MAIL_VIEW_ARCHIVE, counts[INBOX_MAIL_VIEW_ARCHIVE]) +
        row(INBOX_MAIL_VIEW_TRASH, counts[INBOX_MAIL_VIEW_TRASH]) +
        row(INBOX_MAIL_VIEW_DRAFTS, drafts) +
        '</div>';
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

    // ── The composer ── Reply, Reply All and Forward prefill it with a
    // quoted original; drafts auto-save and restore; Send is honest about
    // there being no outbound transport (#24423).
    function inboxComposeQuote(it) {
      const tp = inboxTitleParts((it && it.title) || '');
      const when = it && it.recorded_at && !String(it.recorded_at).startsWith('0001') ? formatDashboardDateTime(it.recorded_at) : '';
      const src = it ? it.source + ' · ' + (tp.title || it.id) : 'the inbox';
      const body = it ? [(it.summary || it.excerpt || ''), (it.transcription ? '' : '')].filter(Boolean).join('\n\n') : '';
      return 'On ' + (when || 'no date') + ', ' + src + ' recorded:' + (body ? '\n\n' + body.split('\n').map(l => l ? '> ' + l : '').join('\n') : '');
    }
    function inboxCompose(mode, src, id) {
      if (!inboxMailCanWrite()) return;
      const it = src ? inboxFind(src, id) : null;
      const tp = it ? inboxTitleParts(it.title || it.id) : { title: '' };
      const prefix = mode === 'forward' ? 'Fwd: ' : 'Re: ';
      const pre = {
        to: mode === 'reply' || mode === 'reply-all' ? ((it && it.sender) || '') : '',
        subject: it && (mode === 'reply' || mode === 'reply-all' || mode === 'forward') ? prefix + tp.title : '',
        body: it ? inboxComposeQuote(it) : '',
        in_reply_to: it ? inboxItemKey(it) : '',
      };
      _inboxComposerDraftId = '';
      const body = '<div class="inbox-compose">' +
        '<label class="muted-note inbox-field">To<input class="kb-search-box mt-2" id="inbox-compose-to" autocomplete="off" value="' + escapeHtml(pre.to) + '"></label>' +
        '<label class="muted-note inbox-field">Subject<input class="kb-search-box mt-2" id="inbox-compose-subject" autocomplete="off" value="' + escapeHtml(pre.subject) + '"></label>' +
        '<label class="muted-note inbox-field">Message<textarea class="kb-search-box mt-2" id="inbox-compose-body" rows="10">' + escapeHtml(pre.body) + '</textarea></label>' +
        '<p class="muted-xs m-0">Drafts save on their own while you type. Sending needs an outbound mail transport, which this hive does not have yet: Send will say so and keep the draft.</p>' +
        '<div class="hive-dialog-error" role="alert" id="inbox-compose-error"></div>' +
        '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="inboxComposeDiscard" data-ux-tier="beginner">Discard draft</button>' +
        '<button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="inboxComposeSend" data-ux-tier="beginner">Send</button></div></div>';
      kbShowModal(mode === 'forward' ? 'Forward' : (mode === 'new' ? 'New message' : 'Reply'), body, { width: '560px' });
      for (const id2 of ['inbox-compose-to', 'inbox-compose-subject', 'inbox-compose-body']) {
        const el = document.getElementById(id2);
        if (el) el.addEventListener('input', inboxComposeAutosave);
      }
    }
    function inboxComposeFields() {
      const v = id => { const el = document.getElementById(id); return el ? String(el.value || '') : ''; };
      return { to: v('inbox-compose-to'), subject: v('inbox-compose-subject'), body: v('inbox-compose-body') };
    }
    function inboxComposeAutosave() {
      clearTimeout(_inboxComposerTimer);
      _inboxComposerTimer = setTimeout(inboxComposeSave, INBOX_COMPOSER_AUTOSAVE_MS);
    }
    async function inboxComposeSave() {
      if (!inboxMailCanWrite()) return '';
      const f = inboxComposeFields();
      if (!f.to && !f.subject && !f.body) return _inboxComposerDraftId;
      const last = (_inboxCache || {}).drafts || [];
      const prior = last.find(d => d.id === _inboxComposerDraftId);
      if (prior && prior.to === f.to && prior.subject === f.subject && prior.body === f.body) return _inboxComposerDraftId;
      try {
        const r = await fetch('/api/inbox/drafts', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: _inboxComposerDraftId, to: f.to, subject: f.subject, body: f.body, in_reply_to: prior ? prior.in_reply_to : (window._inboxComposeInReplyTo || '') }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        _inboxComposerDraftId = ((data.draft) || {}).id || _inboxComposerDraftId;
        const drafts = ((_inboxCache || {}).drafts || []).filter(d => d.id !== _inboxComposerDraftId);
        drafts.unshift(data.draft);
        _inboxCache.drafts = drafts;
      } catch (e) {
        // A failed auto-save is surfaced by Send; the text stays in the
        // composer either way, so nothing is lost silently.
        const errEl = document.getElementById('inbox-compose-error');
        if (errEl) errEl.textContent = 'Draft not saved: ' + e.message;
      }
      return _inboxComposerDraftId;
    }
    async function inboxComposeSend() {
      const errEl = document.getElementById('inbox-compose-error');
      if (errEl) errEl.textContent = '';
      const id = await inboxComposeSave();
      if (!id) { if (errEl) errEl.textContent = 'Nothing to send yet.'; return; }
      try {
        const r = await fetch('/api/inbox/drafts/' + encodeURIComponent(id) + '/send', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        // A transport appeared: close the composer and report success (not reachable today).
        kbCloseModal();
        showToast('Message sent', 'success');
        fetchInbox();
      } catch (e) {
        // The honest state: no outbound transport, the draft is kept, no
        // success toast, nothing faked.
        if (errEl) errEl.textContent = e.message;
        showToast('Not sent: ' + e.message, 'error');
      }
    }
    function inboxComposeDiscard() {
      const id = _inboxComposerDraftId;
      kbCloseModal();
      _inboxComposerDraftId = '';
      if (!id) return;
      fetch('/api/inbox/drafts/' + encodeURIComponent(id) + '/delete', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
        .then(() => { _inboxCache.drafts = ((_inboxCache || {}).drafts || []).filter(d => d.id !== id); renderInbox(); })
        .catch(() => showToast('Could not discard the draft', 'error'));
    }
    function inboxComposeFromDraft(id) {
      const d = ((_inboxCache || {}).drafts || []).find(x => x.id === id);
      if (!d) return;
      _inboxComposerDraftId = d.id;
      window._inboxComposeInReplyTo = d.in_reply_to || '';
      const body = '<div class="inbox-compose">' +
        '<label class="muted-note inbox-field">To<input class="kb-search-box mt-2" id="inbox-compose-to" autocomplete="off" value="' + escapeHtml(d.to || '') + '"></label>' +
        '<label class="muted-note inbox-field">Subject<input class="kb-search-box mt-2" id="inbox-compose-subject" autocomplete="off" value="' + escapeHtml(d.subject || '') + '"></label>' +
        '<label class="muted-note inbox-field">Message<textarea class="kb-search-box mt-2" id="inbox-compose-body" rows="10">' + escapeHtml(d.body || '') + '</textarea></label>' +
        '<p class="muted-xs m-0">Drafts save on their own while you type. Sending needs an outbound mail transport, which this hive does not have yet: Send will say so and keep the draft.</p>' +
        '<div class="hive-dialog-error" role="alert" id="inbox-compose-error"></div>' +
        '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="inboxComposeDiscard" data-ux-tier="beginner">Discard draft</button>' +
        '<button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="inboxComposeSend" data-ux-tier="beginner">Send</button></div></div>';
      kbShowModal('Draft', body, { width: '560px' });
      for (const id2 of ['inbox-compose-to', 'inbox-compose-subject', 'inbox-compose-body']) {
        const el = document.getElementById(id2);
        if (el) el.addEventListener('input', inboxComposeAutosave);
      }
    }
    function inboxComposeReply(src, id) { inboxCompose('reply', src, id); }
    function inboxComposeReplyAll(src, id) { inboxCompose('reply-all', src, id); }
    function inboxComposeForward(src, id) { inboxCompose('forward', src, id); }
    function inboxComposeNew() { window._inboxComposeInReplyTo = ''; inboxCompose('new'); }

    // The Drafts view: one row per draft, click to keep writing.
    function inboxDraftsHtml() {
      const drafts = (_inboxCache || {}).drafts || [];
      if (!drafts.length) return '<div class="muted-note">No drafts. Reply to an item, or forward one, and the composer keeps what you type here.</div>';
      return '<div class="inbox-list-head"><span class="muted-xs">Drafts</span><span class="muted-xs inbox-list-count">' + drafts.length + '</span></div>' +
        '<div class="kb-fact-list inbox-list">' + drafts.map(d =>
        '<div class="kb-fact-item inbox-item inbox-draft" data-inbox-draft="' + escapeHtml(d.id) + '">' +
        '<div class="inbox-icon" aria-hidden="true">✏️</div>' +
        '<div class="kb-fact-body"><button type="button" class="kb-fact-title inbox-title inbox-draft-open" data-action="inboxComposeFromDraft" data-ux-tier="beginner" data-arg0="' + escapeHtml(d.id) + '" title="Keep writing">' + escapeHtml(d.subject || '(no subject)') + '</button>' +
        '<div class="muted-xs inbox-meta">' + [escapeHtml(d.to || ''), d.in_reply_to ? 're: ' + escapeHtml(d.in_reply_to) : '', 'saved ' + relativeTimeShort(d.updated_at)].filter(Boolean).join(' · ') + '</div>' +
        (d.body ? '<div class="inbox-summary is-collapsed">' + escapeHtml(d.body.slice(0, 200)) + '</div>' : '') +
        '</div></div>').join('') + '</div>';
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
        case 'r': if (it) { e.preventDefault(); inboxComposeReply(it.source, it.id); } break;
        case 'a': if (it) { e.preventDefault(); inboxComposeReplyAll(it.source, it.id); } break;
        case 'f': if (it) { e.preventDefault(); inboxComposeForward(it.source, it.id); } break;
        case 'e': if (it) { e.preventDefault(); inboxMailArchive(it.source, it.id); } break;
        case '#': if (it) { e.preventDefault(); inboxMailTrash(it.source, it.id); } break;
        case 's': if (it) { e.preventDefault(); inboxMailFlag(it.source, it.id); } break;
        case 'x': if (it) { e.preventDefault(); const k = inboxItemKey(it); if (_inboxSelected.has(k)) _inboxSelected.delete(k); else _inboxSelected.add(k); renderInbox(); } break;
        case '/': { e.preventDefault(); const box = document.getElementById('inbox-search-box'); if (box && box.focus) box.focus(); break; }
        case '?': e.preventDefault(); inboxShortcutsHelp(); break;
      }
    });
    function inboxShortcutsHelp() {
      kbShowModal('Keyboard shortcuts',
        '<table class="inbox-shortcuts-table"><tbody>' + INBOX_SHORTCUTS.map(([k, d]) =>
          '<tr><td><kbd>' + escapeHtml(k) + '</kbd></td><td>' + escapeHtml(d) + '</td></tr>').join('') + '</tbody></table>', { width: '440px' });
    }
