    // ── Inbox item and folder privacy ── Default visibility is owner and
    // read-write. Archive and Trash are owner-only by default. A private flag
    // with an explicit access list narrows a folder or item to the people
    // checked in the selector; the list is built from this hive's own access
    // list (access_people in GET /api/inbox), never a free-text field, and
    // the server intersects it with live hive access on every read.
    //
    // The selector is a native checkbox per person inside a labelled
    // fieldset, so it works by keyboard (Tab, Space) and announces each
    // person and its checked state to a screen reader. The current selection
    // is the checked set, repeated as a summary line.

    let _inboxPrivacyPending = null;
    function inboxPrivacyPeople() { return ((_inboxCache || {}).access_people) || []; }
    // Item and folder privacy is owner-only on the server. Do not render a
    // lock that would answer 403 to a read-writer.
    function inboxPrivacyCanEdit() {
      return typeof inboxFoldersCanFile === 'function' && inboxFoldersCanFile() &&
        typeof viewerIsOwner === 'function' && viewerIsOwner();
    }
    // Folder lifecycle (rename, delete, privacy) is owner-only; filing into
    // and out of public folders stays available to read-writers.
    function inboxFolderLifecycleCanEdit() { return inboxPrivacyCanEdit(); }
    // A private folder is not a move destination for a non-owner, and an item
    // inside one cannot be moved out by a non-owner. The server enforces the
    // same rule; this keeps the rail and picker from offering a 403.
    function inboxFolderIsPrivate(id) {
      const sid = id || 'inbox';
      const systems = (_inboxCache || {}).system_folders;
      if (Array.isArray(systems)) {
        const sf = systems.find(f => f.id === sid || (sid === 'inbox' && f.kind === 'root'));
        if (sf) return !!sf.private;
      }
      const cf = (((_inboxCache || {}).folders) || []).find(f => f.id === id);
      return !!(cf && cf.private);
    }
    function inboxFolderDropAllowed(id) {
      if (inboxFolderLifecycleCanEdit()) return true;
      return !inboxFolderIsPrivate(id);
    }
    function inboxItemMoveAllowed(it) {
      if (!it) return true;
      if (inboxFolderLifecycleCanEdit()) return true;
      return !inboxFolderIsPrivate(it.folder_id || '');
    }
    function inboxPersonLabel(p) { return p && (p.name || p.identity) || 'unknown'; }

    function inboxPrivacyPeopleHtml(selected, fieldPrefix) {
      const people = inboxPrivacyPeople();
      const sel = new Set((selected || []).map(s => String(s || '').toLowerCase().replace(/^github:/, '')));
      if (!people.length) return '<p class="muted-note m-0">This hive has no owner or read-write people in its access list yet, so a private entry can be seen by nobody.</p>';
      return '<fieldset class="inbox-privacy-people"><legend class="muted-xs">People who can see this when private</legend>' +
        people.map((p, i) => {
          const key = String(p.identity || '').toLowerCase().replace(/^github:/, '');
          const checked = sel.has(key) ? ' checked' : '';
          const id = fieldPrefix + '-' + i;
          return '<label class="inbox-privacy-person" for="' + escapeHtml(id) + '">' +
            '<input type="checkbox" id="' + escapeHtml(id) + '" value="' + escapeHtml(p.identity || '') + '"' + checked + ' data-inbox-privacy-person="1">' +
            '<span class="inbox-privacy-person-name">' + escapeHtml(inboxPersonLabel(p)) + '</span>' +
            (p.role ? '<span class="muted-xs inbox-privacy-person-role">' + escapeHtml(p.role) + '</span>' : '') +
            '</label>';
        }).join('') + '</fieldset>';
    }

    function inboxPrivacyDialogHtml(kind, current, extra) {
      const privateNow = !!(current && current.private);
      return '<p class="muted-note m-0">' + escapeHtml(extra || '') + '</p>' +
        '<label class="inbox-privacy-toggle"><input type="checkbox" id="inbox-privacy-private"' + (privateNow ? ' checked' : '') + ' data-change-action="inboxPrivacyToggle" data-ux-tier="beginner"> Private: only the people checked below may see it</label>' +
        '<div id="inbox-privacy-people-wrap"' + (privateNow ? '' : ' hidden') + '>' + inboxPrivacyPeopleHtml(current && current.access, 'inbox-privacy-person') + '</div>' +
        '<div class="hive-dialog-error" role="alert" id="inbox-privacy-error"></div>' +
        '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-action="kbCloseModal" data-ux-tier="beginner">Cancel</button>' +
        '<button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-action="inboxPrivacySave" data-arg0="' + escapeHtml(kind) + '" data-ux-tier="beginner">Save</button></div>';
    }

    function inboxPrivacyToggle() {
      const cb = document.getElementById('inbox-privacy-private');
      const wrap = document.getElementById('inbox-privacy-people-wrap');
      if (wrap) wrap.hidden = !(cb && cb.checked);
    }

    function inboxPrivacySelected() {
      const out = [];
      document.querySelectorAll('[data-inbox-privacy-person]:checked').forEach(el => { if (el.value) out.push(el.value); });
      return out;
    }

    // The dialog title is written into the modal's innerHTML, and the name
    // arrives through a dispatcher data-arg (untrusted: a folder name is only
    // trimmed and length-capped). Escape it here so a hostile name renders as
    // inert text; never concatenate an action arg into markup raw.
    function inboxFolderPrivacyTitle(name) {
      return 'Privacy for “' + escapeHtml(name || 'folder') + '”';
    }
    // The entries of the last "Hidden from you" list. GET /api/inbox leaves
    // them out, so without this the dialog would open a private entry as "not
    // private", and Save would make it public.
    let _inboxHiddenEntries = [];
    function inboxHiddenEntryState(kind, source, id) {
      const e = _inboxHiddenEntries.find(x => x && x.kind === kind && (kind === 'folder' ? x.folder_id === id : x.source === source && x.item_id === id));
      return e ? { private: true, access: Array.isArray(e.access) ? e.access : [] } : null;
    }
    function inboxFolderPrivacyOpen(folderId, name) {
      if (!inboxPrivacyCanEdit()) return;
      const id = folderId || 'inbox';
      _inboxPrivacyPending = { folderId: id };
      let current = null;
      if (id === 'inbox' || id === 'archive' || id === 'trash') {
        current = (((_inboxCache || {}).system_folders) || []).find(f => f.id === id) || inboxHiddenEntryState('folder', '', id) || { private: false, access: [] };
      } else {
        current = (((_inboxCache || {}).folders) || []).find(f => f.id === id) || inboxHiddenEntryState('folder', '', id) || { private: false, access: [] };
      }
      kbShowModal(inboxFolderPrivacyTitle(name),
        inboxPrivacyDialogHtml('folder', current, 'Default: owner and read-write see this folder; Archive and Trash are owner-only until changed. A private folder is visible only to the people checked.'),
        { width: '460px' });
      const el = document.getElementById('inbox-privacy-private');
      if (el && el.focus) el.focus({ preventScroll: true });
    }

    function inboxItemPrivacyOpen(src, id) {
      if (!inboxPrivacyCanEdit()) return;
      const it = (typeof inboxFind === 'function' ? inboxFind(src, id) : null) || inboxHiddenEntryState('item', src, id) || {};
      _inboxPrivacyPending = { source: src, itemId: id };
      kbShowModal('Privacy for this item',
        inboxPrivacyDialogHtml('item', { private: it.private, access: it.access }, 'Default: owner and read-write see this item. A private item is visible only to the people checked.'),
        { width: '460px' });
      const el = document.getElementById('inbox-privacy-private');
      if (el && el.focus) el.focus({ preventScroll: true });
    }

    async function inboxPrivacySave(kind) {
      const errEl = document.getElementById('inbox-privacy-error');
      const privateCb = document.getElementById('inbox-privacy-private');
      const isPrivate = !!(privateCb && privateCb.checked);
      const access = isPrivate ? inboxPrivacySelected() : [];
      if (isPrivate && !access.length && inboxPrivacyPeople().length) {
        if (errEl) errEl.textContent = 'Choose at least one person, or turn Private off.';
        return;
      }
      const pending = (_inboxPrivacyPending || {});
      let url = '', body = { private: isPrivate, access };
      if (kind === 'folder') { url = '/api/inbox/privacy/folder'; body.folder_id = pending.folderId || 'inbox'; }
      else { url = '/api/inbox/privacy/item'; body.source = pending.source; body.item_id = pending.itemId; }
      try {
        const r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        kbCloseModal();
        showToast('Privacy saved', 'success');
        await fetchInbox();
      } catch (e) {
        if (errEl) errEl.textContent = e.message; else showToast('Could not save privacy: ' + e.message, 'error');
      }
    }

    // Rail controls: a lock button on each folder row, and a lock on an item.
    function inboxFolderPrivacyButtonHtml(folderId, name) {
      if (!inboxPrivacyCanEdit()) return '';
      return '<button type="button" class="inbox-folder-privacy" data-action="inboxFolderPrivacyOpen" data-ux-tier="beginner" data-arg0="' + escapeHtml(folderId || 'inbox') + '" data-arg1="' + escapeHtml(name || '') + '" data-arg-types="s,s" aria-label="Privacy for ' + escapeHtml(name || 'this folder') + '" title="Choose who can see this folder">🔒</button>';
    }
    function inboxItemPrivacyButtonHtml(it) {
      if (!inboxPrivacyCanEdit() || !it) return '';
      return '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-privacy" data-action="inboxItemPrivacyOpen" data-ux-tier="beginner" data-arg0="' + escapeHtml(it.source) + '" data-arg1="' + escapeHtml(it.id) + '" data-arg-types="s,s" aria-label="Privacy for this item" title="Choose who can see this item">' + (it.private ? '🔒' : '🔓') + '</button>';
    }
    // A visible marker so a private item is recognisable in the list.
    function inboxItemPrivacyPillHtml(it) {
      if (!it || !it.private) return '';
      const n = (it.access || []).length;
      return '<span class="kc-pill inbox-private-pill" title="Private: only the selected people can see this item">🔒 private' + (n ? ' (' + n + ')' : '') + '</span> ';
    }
    // The card-level marking of a locked item: a tint class and a decorative
    // watermark. The watermark is aria-hidden and non-interactive, so it is
    // never announced and never a click target; the 🔒 private pill above and
    // the item's lock button are what a screen reader hears. Both are read
    // from the live payload on every render, so unlocking drops them at once
    // (no reload) once fetchInbox re-renders the list.
    function inboxItemPrivateClass(it) { return it && it.private ? ' is-private' : ''; }
    function inboxItemPrivateWatermarkHtml(it) {
      if (!it || !it.private) return '';
      return '<span class="inbox-private-watermark" aria-hidden="true">private</span>';
    }

    // The way back from an access list that omitted the owner: list what is
    // hidden from the caller and reopen the privacy dialog for each entry.
    function inboxHiddenFromYouButtonHtml() {
      if (!inboxPrivacyCanEdit()) return '';
      return '<button type="button" class="hv-btn btn-secondary btn-sm inbox-hidden-from-you" data-action="inboxHiddenFromYouOpen" data-ux-tier="beginner" title="Items and folders whose privacy leaves you out" aria-label="Hidden from you">Hidden from you</button>';
    }
    function inboxHiddenFromYouHtml(entries, partial) {
      const note = partial ? '<p class="muted-note">Some inbox sources could not be read, so this list may be incomplete.</p>' : '';
      if (!Array.isArray(entries) || !entries.length) return note + '<p class="muted-note m-0">' + (partial ? 'No hidden entries found.' : 'Nothing is hidden from you.') + '</p>';
      return note + '<ul class="inbox-hidden-list">' + entries.map(e => {
        const label = escapeHtml(e.name || (e.kind === 'folder' ? e.folder_id : e.item_id) || 'unnamed');
        const btn = e.kind === 'folder'
          ? '<button type="button" class="hv-btn btn-sm" data-action="inboxFolderPrivacyOpen" data-ux-tier="beginner" data-arg0="' + escapeHtml(e.folder_id) + '" data-arg1="' + escapeHtml(e.name || '') + '" data-arg-types="s,s">Change privacy</button>'
          : '<button type="button" class="hv-btn btn-sm" data-action="inboxItemPrivacyOpen" data-ux-tier="beginner" data-arg0="' + escapeHtml(e.source) + '" data-arg1="' + escapeHtml(e.item_id) + '" data-arg-types="s,s">Change privacy</button>';
        return '<li class="inbox-hidden-entry">' + (e.kind === 'folder' ? '📁 ' : '') + label + ' ' + btn + '</li>';
      }).join('') + '</ul>';
    }
    async function inboxHiddenFromYouOpen() {
      if (!inboxPrivacyCanEdit()) return;
      try {
        const r = await fetch('/api/inbox/privacy/hidden');
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        _inboxHiddenEntries = Array.isArray(data.entries) ? data.entries : [];
        kbShowModal('Hidden from you', inboxHiddenFromYouHtml(data.entries, data.partial), { width: '460px' });
      } catch (e) {
        showToast('Could not list hidden entries: ' + e.message, 'error');
      }
    }

