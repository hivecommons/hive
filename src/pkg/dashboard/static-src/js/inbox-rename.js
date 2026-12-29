    // ── Inbox: rename any item ──
    // ✏ Rename on every item, of every kind, through the inline field; POST
    // /api/inbox/rename {source, item_id, name}. A name is hive-wide state
    // (pkg/inbox/rename.go), so it survives a reload and every viewer of
    // this hive sees it. The source's own title is never changed: a renamed
    // item keeps it as secondary text ("original: …") and as its tooltip,
    // so it still traces back to the file, mail or recording it came from.
    // This is what makes an item the source never named useful: a Plaud
    // recording listed as its timestamp can be given a name people know.
    //
    // Affordance: the ✏ button (owner or read-write), r on the keyboard
    // cursor, or Enter in the field to save and Escape to cancel.
    const INBOX_RENAME_MAX = 200; // mirrors inbox.MaxItemNameRunes
    let _inboxRenameKey = '';
    let _inboxRenameDraft = '';

    function inboxRenameMax() { return INBOX_RENAME_MAX; }
    // inboxCanRename: owner or read-write, the same role the other Inbox
    // actions that change an item use. A rename changes nothing about the
    // item itself, so it has no per-kind rule like delete has.
    function inboxCanRename(it, role) {
      if (!it) return false;
      return typeof inboxCanShare === 'function' ? inboxCanShare(role) : (role === 'owner' || role === 'read-write');
    }
    // inboxRenameName is the name the list shows: the custom one when it is
    // set, else the source's own title.
    function inboxRenameName(it) {
      const custom = String((it && it.display_name) || '').trim();
      return custom || inboxRenameOriginal(it);
    }
    function inboxRenamed(it) { return !!(it && String(it.display_name || '').trim()); }
    // inboxRenameOriginal is the source's own title, kept for provenance.
    function inboxRenameOriginal(it) {
      return String((it && (it.title || it.id)) || '');
    }
    // inboxRenameEditing reports whether the row is in its inline field.
    function inboxRenameEditing(key) {
      return typeof _inboxRenameKey !== 'undefined' && !!_inboxRenameKey && _inboxRenameKey === key;
    }
    function inboxRenameButtonHtml(it) {
      if (!inboxCanRename(it, window._hiveRole)) return '';
      return '<button type="button" class="hv-btn btn-icon btn-sm inbox-action inbox-rename" data-action="inboxRenameStart" data-ux-tier="beginner" data-arg0="' + escapeHtml(it.source) + '" data-arg1="' + escapeHtml(it.id) + '" aria-label="Rename" title="Rename this item (Enter saves, Esc cancels)">' + inboxIconSvg('rename') + '</button>';
    }
    // The inline field replaces the row's title while an item is renamed.
    // The field and its two buttons carry the (source, id) pair; data-keys
    // gives Enter to save and Escape to cancel.
    function inboxRenameEditorHtml(it) {
      const src = escapeHtml(it.source), id = escapeHtml(it.id);
      const original = inboxRenameOriginal(it);
      return '<div class="inbox-rename-edit">' +
        '<input type="text" class="kb-search-box inbox-rename-input" value="' + escapeHtml(_inboxRenameDraft) + '" maxlength="' + INBOX_RENAME_MAX + '" autocomplete="off" spellcheck="false" aria-label="New name for this item" placeholder="A name for this item"' +
        ' data-input-action="inboxRenameField" data-keydown-action="inboxRenameField" data-arg-types="s,s,v,e" data-keys="Enter,Escape"' +
        ' data-arg0="' + src + '" data-arg1="' + id + '">' +
        '<button type="button" class="hv-btn btn-primary btn-sm" data-action="inboxRenameSave" data-ux-tier="beginner" data-arg0="' + src + '" data-arg1="' + id + '" title="Save the new name (Enter)">Save</button>' +
        '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="inboxRenameCancel" data-ux-tier="beginner" title="Keep the current name (Esc)">Cancel</button>' +
        '<span class="muted-xs inbox-rename-hint">Enter saves · Esc cancels</span>' +
        (original ? '<span class="muted-xs inbox-rename-original">Original: ' + escapeHtml(original) + '</span>' : '') +
        '</div>';
    }
    // inboxRenameFocusRow puts focus back on the row's ✏ button after the
    // field closed, so a keyboard user does not land at the top of the page.
    function inboxRenameFocusRow(key) {
      if (!key || typeof document === 'undefined' || !document.querySelector) return;
      const i = key.indexOf('/');
      if (i < 0) return;
      const esc = s => String(s).replace(/["\\]/g, '\\$&');
      let btn = null;
      try {
        btn = document.querySelector('.inbox-rename[data-arg0="' + esc(key.slice(0, i)) + '"][data-arg1="' + esc(key.slice(i + 1)) + '"]');
      } catch (e) {
        return; // an id the selector grammar cannot carry: focus stays where it is
      }
      if (btn && btn.focus) btn.focus({ preventScroll: true });
    }
    function inboxRenameStart(src, id) {
      const it = typeof inboxFind === 'function' ? inboxFind(src, id) : null;
      if (!it || !inboxCanRename(it, window._hiveRole)) return;
      _inboxRenameKey = src + '/' + id;
      _inboxRenameDraft = inboxRenameName(it);
      renderInbox();
      const input = document.querySelector('.inbox-rename-input');
      if (input && input.focus) {
        input.focus({ preventScroll: true });
        if (input.select) input.select();
      }
    }
    function inboxRenameCancel() {
      if (!_inboxRenameKey) return;
      const key = _inboxRenameKey;
      _inboxRenameKey = '';
      _inboxRenameDraft = '';
      renderInbox();
      inboxRenameFocusRow(key);
    }
    // inboxRenameField is the field's input and keydown handler in one: a
    // keystroke records the draft, Enter saves it and Escape cancels.
    function inboxRenameField(src, id, value, event) {
      if (event && event.type === 'keydown') {
        if (event.key === 'Escape') {
          event.preventDefault();
          event.stopPropagation();
          inboxRenameCancel();
          return;
        }
        if (event.key === 'Enter') {
          event.preventDefault();
          event.stopPropagation();
          inboxRenameSave(src, id);
        }
        return;
      }
      if (_inboxRenameKey === src + '/' + id) _inboxRenameDraft = value;
    }
    // inboxRenameSave validates the draft the same way the server does
    // (trimmed, non-empty, at most INBOX_RENAME_MAX) and posts it. On a
    // refusal the field stays open with the draft intact, so nothing typed
    // is lost.
    async function inboxRenameSave(src, id) {
      const it = typeof inboxFind === 'function' ? inboxFind(src, id) : null;
      if (!it || !inboxCanRename(it, window._hiveRole)) return;
      const name = String(_inboxRenameDraft || '').trim();
      if (!name) { showToast('A name is required', 'error'); return; }
      if (Array.from(name).length > INBOX_RENAME_MAX) {
        showToast('A name may be at most ' + INBOX_RENAME_MAX + ' characters', 'error');
        return;
      }
      let saved;
      try {
        const r = await fetch('/api/inbox/rename', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ source: src, item_id: id, name: name }),
        });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        saved = data.rename || {};
      } catch (e) {
        showToast('Could not rename: ' + e.message, 'error');
        return;
      }
      _inboxRenameKey = '';
      _inboxRenameDraft = '';
      // Reflect the name now; the refetch below confirms it from the hive.
      it.display_name = saved.display_name || name;
      renderInbox();
      showToast('Item renamed', 'success');
      if (typeof fetchInbox === 'function') await fetchInbox();
    }
    // Drop the inline field when the item it was opened on is gone (deleted
    // or filtered out between renders).
    function inboxRenamePrune(items) {
      if (!_inboxRenameKey) return;
      const i = _inboxRenameKey.indexOf('/');
      const still = (items || []).some(it => it.source === _inboxRenameKey.slice(0, i) && it.id === _inboxRenameKey.slice(i + 1));
      if (!still) { _inboxRenameKey = ''; _inboxRenameDraft = ''; }
    }
