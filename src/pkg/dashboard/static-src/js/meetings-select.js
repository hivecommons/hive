    // ── Meetings: select several and delete them (hivecommons/hive#28176) ──
    // The checkbox, the bar and the click rules are the activity monitor's
    // (.ham-sel, .ham-selbar, stageTrackerSelectionNext): a click toggles one,
    // Shift+click takes the range from the last one. Only a meeting that may
    // be deleted can be selected (meetingsCanDelete): one hive is still in is
    // left first. The API deletes one meeting per call, so a selection is
    // deleted one after the other and each answer is kept.
    let _meetingsSel = new Set();
    let _meetingsSelAnchor = '';
    let _meetingsDeleting = false;

    function meetingsSelectable() {
      return (_meetingsList || []).filter(m => meetingsCanDelete(m, window._hiveRole)).map(m => m.id);
    }
    function meetingsSelectBoxHtml(m) {
      if (window._hiveRole !== 'owner') return '';
      const name = m.state === 'requested' && m.requested_by ? 'join request from ' + (m.requested_by.name || m.requested_by.id || 'someone') : meetingsLabel(m);
      if (!meetingsCanDelete(m, window._hiveRole)) {
        return '<button type="button" class="ham-sel" role="checkbox" aria-checked="false" disabled aria-label="' + escapeHtml('Cannot select ' + name) + '" title="Hive is still in this meeting. Leave it first, then it can be deleted."></button>';
      }
      const on = _meetingsSel.has(m.id);
      return '<span class="ham-has-sel"><button type="button" class="ham-sel" role="checkbox" aria-checked="' + on + '" data-meeting-sel="' + escapeHtml(m.id) + '" data-ux-tier="beginner" data-action="meetingsSelectClick" data-arg-types="e,t" data-stop="1"' +
        ' aria-label="' + escapeHtml('Select ' + name + ' (Shift+click for a range)') + '"></button></span>';
    }
    // The bar stands above the list whenever something can be selected, so
    // the list does not move when the first box is ticked.
    function meetingsSelectBarHtml() {
      if (!meetingsSelectable().length) return '';
      return '<div class="ham-selbar ham-has-sel" role="toolbar" aria-label="Selected meetings" id="meetings-selbar">' +
        '<button type="button" class="ham-sel" role="checkbox" data-ux-tier="beginner" data-action="meetingsSelectAll" aria-label="Select all meetings that can be deleted"></button>' +
        '<span class="ham-sel-count" role="status"></span>' +
        '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="meetingsDeleteSelected">🗑 Delete selected</button>' +
        '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="meetingsSelectClear">Clear</button></div>';
    }
    // Writes the selection into the nodes that are there: a tick never draws
    // the list again, so nothing moves and the box keeps the focus.
    function meetingsSelectSync(host) {
      host = host || document.getElementById('meetings-panel');
      const can = meetingsSelectable();
      _meetingsSel = new Set(can.filter(id => _meetingsSel.has(id)));
      if (can.indexOf(_meetingsSelAnchor) < 0) _meetingsSelAnchor = '';
      if (!host) return;
      Array.from(host.querySelectorAll('[data-meeting-sel]')).forEach(b => b.setAttribute('aria-checked', String(_meetingsSel.has(b.getAttribute('data-meeting-sel')))));
      const bar = host.querySelector('#meetings-selbar');
      if (!bar) return;
      const n = _meetingsSel.size, all = bar.querySelector('.ham-sel');
      all.setAttribute('aria-checked', !n ? 'false' : n === can.length ? 'true' : 'mixed');
      all.textContent = n && n < can.length ? '–' : '';
      bar.querySelector('.ham-sel-count').textContent = n ? n + ' selected' : 'Select meetings to delete';
      Array.from(bar.querySelectorAll('.hv-btn')).forEach(b => { b.disabled = !n || _meetingsDeleting; });
    }
    function meetingsSelectClick(e, btn) {
      const id = btn && btn.getAttribute('data-meeting-sel');
      if (!id || _meetingsDeleting) return;
      const next = stageTrackerSelectionNext(_meetingsSel, _meetingsSelAnchor, meetingsSelectable(), id, { shift: !!(e && e.shiftKey), meta: !!(e && (e.metaKey || e.ctrlKey)) });
      _meetingsSel = next.sel;
      _meetingsSelAnchor = next.anchor;
      meetingsSelectSync();
    }
    function meetingsSelectAll() {
      if (_meetingsDeleting) return;
      const can = meetingsSelectable();
      _meetingsSel = new Set(_meetingsSel.size === can.length ? [] : can);
      meetingsSelectSync();
    }
    function meetingsSelectClear() {
      _meetingsSel = new Set();
      _meetingsSelAnchor = '';
      meetingsSelectSync();
      const all = document.querySelector('#meetings-selbar .ham-sel');
      if (all) all.focus({ preventScroll: true });
    }
    // The list is drawn again on every refresh: hand the focus back to the
    // selection control that had it. Returns the function that does so.
    function meetingsSelectKeepFocus(host) {
      const a = document.activeElement;
      if (!a || !host.contains(a) || typeof a.getAttribute !== 'function') return () => {};
      const id = a.getAttribute('data-meeting-sel');
      const inBar = !!(a.closest && a.closest('#meetings-selbar'));
      if (!id && !inBar) return () => {};
      const action = a.getAttribute('data-action');
      return () => {
        const same = Array.from(host.querySelectorAll('[data-action]')).find(b => b.getAttribute('data-action') === action && (!id || b.getAttribute('data-meeting-sel') === id) && !b.disabled);
        const to = same || host.querySelector('#meetings-selbar .ham-sel');
        if (to) to.focus({ preventScroll: true });
      };
    }

    // One DELETE. Resolves the server's answer; a meeting that is already
    // gone counts as deleted. Throws with the server's reason.
    async function meetingsDeleteCall(id) {
      const r = await fetch('/api/meetings/' + encodeURIComponent(id), { method: 'DELETE' });
      const data = await r.json().catch(() => ({}));
      if (r.status === 404) return { id };
      if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
      return data;
    }
    async function meetingsDeleteSelected() {
      const picked = (_meetingsList || []).filter(m => _meetingsSel.has(m.id) && meetingsCanDelete(m, window._hiveRole));
      if (!picked.length || _meetingsDeleting) return;
      if (!await hiveConfirm({ title: meetingsDeleteTitle(picked), message: meetingsDeleteText(picked), confirmLabel: 'Delete ' + picked.length, danger: true })) return;
      _meetingsDeleting = true;
      meetingsSelectSync();
      const done = [], failed = [];
      let upstream = 0;
      try {
        for (const m of picked) {
          try {
            const d = await meetingsDeleteCall(m.id);
            if (d.upstream_error) upstream++;
            done.push(m.id);
          } catch (e) { failed.push({ m, why: e.message }); }
        }
      } finally { _meetingsDeleting = false; }
      // What could not be deleted stays selected, to try again.
      _meetingsSel = new Set(failed.map(f => f.m.id));
      const said = 'Deleted ' + done.length + (failed.length ? ' of ' + picked.length : '') + (picked.length === 1 ? ' item' : ' items') + meetingsUpstreamText(upstream);
      if (failed.length) showToast(said + '. Not deleted, still selected: ' + failed.map(f => meetingsLabel(f.m) + ' (' + f.why + ')').join('; '), 'error');
      else showToast(said, upstream ? 'warning' : 'success');
      if (done.length) meetingsAfterDelete(done);
      await fetchMeetings();
    }
