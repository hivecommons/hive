    // ── Settings save: one path for every section (hivecommons/hive#27678) ──
    //
    // The footer Save used to show "Configuration saved" whenever every
    // request answered 2xx. A 2xx is not proof that a value is stored: a
    // handler can ignore a field it does not know, and a save can be undone
    // by a restart. Everything here answers one question after a save: what
    // does the server hold now?
    //
    //   settingsSaveFetch    every section's request goes through it; it
    //                        records what the server said it did not apply
    //                        and notices a hive that is restarting.
    //   settingsVerifySaved  reads the settings back and compares them with
    //                        what was sent; anything that did not move is
    //                        named in a "Not saved: <label>" message and the
    //                        form goes back to the stored values.
    //   settingsSyncWriteStatus  shows "The hive is restarting. Changes
    //                        cannot be saved right now." at the top of the
    //                        dialog, keeps Save disabled, and reads the
    //                        settings again once the hive can save.
    var SETTINGS_UNAPPLIED_HEADER = 'X-Hive-Settings-Unapplied';
    var SETTINGS_CODE_RESTARTING = 'hive_restarting';
    var SETTINGS_RESTARTING_MESSAGE = 'The hive is restarting. Changes cannot be saved right now.';
    var SETTINGS_STATUS_POLL_MS = 5000;
    var SETTINGS_WRITE_BANNER_ID = 'config-write-banner';
    var SETTINGS_NOTE_CLASS = 'settings-save-note';
    var SETTINGS_HTTP_BAD_REQUEST = 400;
    var SETTINGS_HTTP_CONFLICT = 409;
    var SETTINGS_HTTP_SERVER_ERROR = 500;
    // Settings the page itself describes as needing a restart. '*' means the
    // whole section.
    var SETTINGS_RESTART_REQUIRED = {
      channels: '*',
      features: ['rossoctlEnabled', 'rossoctlControlUrl', 'rossoctlHarnessUrl', 'rossoctlTokenEnv'],
    };
    var SETTINGS_RESTART_NOTE = 'Saved, takes effect after restart';

    var _settingsSave = {
      loaded: null,        // deep copy of the settings as last read from the server
      report: null,        // the save in progress: { unapplied: {section: [field]}, keepEdits: bool }
      notSaved: {},        // 'section\u0000key' -> reason, shown on the control
      restartPending: {},  // 'section\u0000key' -> true, saved this session, needs a restart
      status: null,        // settings_write block of the last settings read
      pollTimer: 0,
    };

    function settingsControlId(section, key) { return section + '\u0000' + key; }

    function settingsClone(v) {
      try { return JSON.parse(JSON.stringify(v === undefined ? null : v)); } catch (e) { return null; }
    }

    function settingsIsObject(v) { return !!v && typeof v === 'object' && !Array.isArray(v); }

    // settingsNoteLoaded records what the server holds, right after the
    // dialog read it. Called by loadConfigData.
    function settingsNoteLoaded(type, data) {
      _settingsSave.loaded = settingsClone(data);
      _settingsSave.notSaved = {};
      settingsApplyWriteStatus(type === 'governor' ? (data || {}).settings_write : null);
    }

    // settingsWriteBlockedMessage is why a save cannot be accepted right now,
    // or '' when it can.
    function settingsWriteBlockedMessage() {
      var st = _settingsSave.status;
      if (!st || st.writable !== false) return '';
      return st.message || SETTINGS_RESTARTING_MESSAGE;
    }

    function settingsApplyWriteStatus(status) {
      _settingsSave.status = settingsIsObject(status) ? status : null;
      settingsRenderWriteBanner();
      if (settingsWriteBlockedMessage()) settingsStartStatusPoll();
      else settingsStopStatusPoll();
    }

    function settingsRenderWriteBanner() {
      if (typeof document === 'undefined') return;
      var msg = settingsWriteBlockedMessage();
      var banner = document.getElementById(SETTINGS_WRITE_BANNER_ID);
      if (!msg) {
        if (banner) banner.remove();
        return;
      }
      var body = document.getElementById('config-body');
      if (!body || !body.parentNode) return;
      if (!banner) {
        banner = document.createElement('div');
        banner.id = SETTINGS_WRITE_BANNER_ID;
        banner.className = 'cmp-banner';
        banner.setAttribute('role', 'alert');
        body.parentNode.insertBefore(banner, body);
      }
      banner.textContent = '';
      var strong = document.createElement('strong');
      strong.textContent = msg;
      banner.appendChild(strong);
      var detail = document.createElement('div');
      detail.className = 'cmp-banner-detail';
      detail.textContent = 'Save is turned off until the hive can store changes again. The settings are read again as soon as it can.';
      banner.appendChild(detail);
    }

    function settingsStopStatusPoll() {
      if (_settingsSave.pollTimer) { clearTimeout(_settingsSave.pollTimer); _settingsSave.pollTimer = 0; }
    }

    // While saves are blocked the settings are read again every few seconds.
    // The first read that says the hive can save replaces what the dialog
    // shows, so no edit is ever made on top of values from before a restart.
    function settingsStartStatusPoll() {
      if (_settingsSave.pollTimer) return;
      _settingsSave.pollTimer = setTimeout(settingsStatusPollTick, SETTINGS_STATUS_POLL_MS);
    }

    // One read per tick, and the next tick is set only while saves are still
    // blocked, so the poll ends by itself.
    function settingsStatusPollTick() {
      _settingsSave.pollTimer = 0;
      if (!_configModalOpen || _configState.type !== 'governor') return;
      fetch('/api/config/governor').then(function(res) {
        if (!res.ok) return null;
        return res.json();
      }).then(function(data) {
        if (!_configModalOpen || _configState.type !== 'governor') return;
        var st = data && data.settings_write;
        if (!data || (st && st.writable === false)) {
          if (st) settingsApplyWriteStatus(st);
          else settingsStartStatusPoll();
          settingsSyncSaveGuard();
          return;
        }
        var hadEdits = Object.keys(_configState.dirty || {}).length > 0;
        _configState.data = data;
        _configState.dirty = {};
        settingsNoteLoaded('governor', data);
        if (_configState.tab) renderConfigTab(_configState.tab);
        showToast(hadEdits
          ? 'The hive can save again. The settings were read again; changes that were not saved have to be made again.'
          : 'The hive can save again. The settings were read again.', hadEdits ? 'warning' : 'info');
      }).catch(function() {
        // Still restarting: ask again on the next tick.
        settingsStartStatusPoll();
      });
    }

    function settingsSyncSaveGuard() {
      if (typeof syncRepoSaveGuard === 'function') syncRepoSaveGuard();
    }

    // settingsSaveBegin starts the record of one footer Save.
    function settingsSaveBegin() {
      _settingsSave.report = { unapplied: {}, keepEdits: false };
      _settingsSave.notSaved = {};
    }

    // settingsSaveFetch returns the fetch every request of one section's save
    // goes through. The response is handed back untouched; on the way the
    // helper notes the fields the server did not apply, a hive that is
    // restarting, and whether the failure was a refused value (the edit
    // stays in the form to be corrected) or a save that did not land (the
    // form goes back to what is stored).
    function settingsSaveFetch(section) {
      return async function(url, opts) {
        var res = await globalThis.fetch(url, opts);
        var method = ((opts && opts.method) || 'GET').toUpperCase();
        if (method === 'GET' || !_settingsSave.report) return res;
        var unapplied = (res.headers && res.headers.get && res.headers.get(SETTINGS_UNAPPLIED_HEADER)) || '';
        if (unapplied) {
          var list = _settingsSave.report.unapplied[section] || (_settingsSave.report.unapplied[section] = []);
          unapplied.split(',').forEach(function(f) { f = f.trim(); if (f) list.push(f); });
        }
        if (!res.ok) {
          var refusedValue = res.status >= SETTINGS_HTTP_BAD_REQUEST && res.status < SETTINGS_HTTP_SERVER_ERROR && res.status !== SETTINGS_HTTP_CONFLICT;
          if (refusedValue) _settingsSave.report.keepEdits = true;
          var body = null;
          try { body = await res.clone().json(); } catch (e) { /* non-JSON body */ }
          if (body && body.code === SETTINGS_CODE_RESTARTING) {
            settingsApplyWriteStatus({ writable: false, code: body.code, message: body.error || SETTINGS_RESTARTING_MESSAGE });
            settingsSyncSaveGuard();
          }
        }
        return res;
      };
    }

    // settingsControlEl finds the rendered control of a setting, by the
    // section and key it is saved under.
    function settingsControlEl(section, key) {
      if (typeof document === 'undefined' || typeof CSS === 'undefined' || !CSS.escape) return null;
      var s = CSS.escape(String(section)), k = CSS.escape(String(key));
      return document.querySelector(
        '#config-body [data-section="' + s + '"][data-key="' + k + '"], ' +
        '#config-body [data-arg0="' + s + '"][data-arg1="' + k + '"]');
    }

    function settingsControlRow(el) {
      return el ? (el.closest('.config-toggle, .config-field') || el.parentElement) : null;
    }

    // settingsLabel is the words the page shows beside a setting, or
    // "section: key" when its control is not on the tab being shown.
    function settingsLabel(section, key) {
      var row = settingsControlRow(settingsControlEl(section, key));
      var lab = row && row.querySelector('.config-toggle-label, label');
      if (lab) {
        var text = '';
        lab.childNodes.forEach(function(n) { if (n.nodeType === 3) text += n.textContent; });
        text = text.replace(/\s+/g, ' ').trim();
        if (text) return text;
      }
      return section + ': ' + key;
    }

    function settingsStoredValue(data, section, key) {
      if (!settingsIsObject(data)) return undefined;
      var holders = [data[section], data[String(section).replace(/-/g, '_')]];
      for (var i = 0; i < holders.length; i++) {
        var h = holders[i];
        if (settingsIsObject(h) && Object.prototype.hasOwnProperty.call(h, key)) return h[key];
      }
      return undefined;
    }

    // A value is judged only where the comparison cannot mislead: switches.
    // Text and lists are normalised by the server (trimmed, sorted, "3m"
    // stored as "3m0s") and some numbers are read back in another unit than
    // they are sent in, so for those the server's own answer is the evidence:
    // it refuses a save that did not land and reports fields it did not apply.
    function settingsComparable(v) {
      return typeof v === 'boolean' ? v : undefined;
    }

    // settingsUnmoved reports whether a sent value changed nothing: the
    // stored value is what it was before the save, and that is not what was
    // sent. An object is judged leaf by leaf.
    function settingsUnmoved(sent, before, after) {
      if (settingsIsObject(sent)) {
        if (!settingsIsObject(before) || !settingsIsObject(after)) return false;
        return Object.keys(sent).some(function(k) { return settingsUnmoved(sent[k], before[k], after[k]); });
      }
      var s = settingsComparable(sent), b = settingsComparable(before), a = settingsComparable(after);
      if (s === undefined || b === undefined || a === undefined) return false;
      return s !== b && a === b;
    }

    function settingsMarkNotSaved(section, key, why) {
      _settingsSave.notSaved[settingsControlId(section, key)] = why;
    }

    // settingsReadBack reads the dialog's settings again. null when the read
    // failed.
    async function settingsReadBack() {
      var url = _configState.type === 'governor' ? '/api/config/governor' : '/api/config/agent/' + _configState.agent;
      try {
        var res = await fetch(url);
        if (!res.ok) return null;
        return await res.json();
      } catch (e) {
        return null;
      }
    }

    // settingsShowStored puts the stored values back in the form: the data
    // is replaced by what the server holds, the pending edits are dropped and
    // the tab is drawn again with a note on each control that was not saved.
    function settingsShowStored(fresh) {
      var notSaved = _settingsSave.notSaved;
      _configState.data = fresh;
      _configState.dirty = {};
      _settingsSave.loaded = settingsClone(fresh);
      settingsApplyWriteStatus(_configState.type === 'governor' ? (fresh || {}).settings_write : _settingsSave.status);
      _settingsSave.notSaved = notSaved;
      if (_configState.tab) renderConfigTab(_configState.tab);
    }

    // settingsVerifySaved is the last step of every footer Save whose
    // requests all answered 2xx. It returns true only when nothing that was
    // sent is known to be missing from what the server now holds.
    async function settingsVerifySaved(dirty) {
      var report = _settingsSave.report || { unapplied: {} };
      var before = _settingsSave.loaded;
      var fresh = await settingsReadBack();
      var labels = [];
      var seen = {};
      function flag(section, key, why) {
        var id = settingsControlId(section, key);
        if (seen[id]) return;
        seen[id] = true;
        labels.push(settingsLabel(section, key));
        settingsMarkNotSaved(section, key, why);
      }
      Object.keys(dirty || {}).forEach(function(section) {
        var values = dirty[section];
        if (!settingsIsObject(values)) return;
        var unapplied = report.unapplied[section] || [];
        Object.keys(values).forEach(function(key) {
          var dropped = unapplied.some(function(f) { return f === key || f.indexOf(key + '.') === 0; });
          if (dropped) { flag(section, key, 'Not saved: this hive does not know this setting.'); return; }
          if (!fresh || !before) return;
          var was = settingsStoredValue(before, section, key);
          var now = settingsStoredValue(fresh, section, key);
          if (settingsUnmoved(values[key], was, now)) flag(section, key, 'Not saved: the hive still holds the previous value.');
        });
      });
      if (labels.length) {
        showToast('Not saved: ' + labels.join(', ') + '. The form now shows what the hive holds.', 'error', true);
        if (fresh) settingsShowStored(fresh);
        return false;
      }
      if (!fresh) {
        showToast('The settings could not be read back to confirm the save. Open Settings again to check the values before relying on them.', 'warning', true);
      }
      return true;
    }

    // settingsSaveSectionFailed reports a section whose request failed. A
    // refused value keeps the edit in the form so it can be corrected; any
    // other failure is a save that did not land.
    function settingsSaveSectionFailed(section, err) {
      var values = (_configState.dirty || {})[section];
      var labels = settingsIsObject(values) ? Object.keys(values).map(function(k) {
        settingsMarkNotSaved(section, k, 'Not saved: ' + ((err && err.message) || 'the save failed'));
        return settingsLabel(section, k);
      }) : [];
      var what = labels.length ? labels.join(', ') : section;
      showToast('Not saved: ' + what + '. ' + ((err && err.message) || 'The save failed.'), 'error', true);
    }

    // settingsSaveFailed runs once after a footer Save in which something
    // failed. Unless a value was refused (the operator is correcting it), the
    // form is drawn again from what the server holds.
    async function settingsSaveFailed() {
      var report = _settingsSave.report;
      if (report && report.keepEdits) { settingsDecorateControls(); return; }
      var fresh = await settingsReadBack();
      if (fresh && _configModalOpen) settingsShowStored(fresh);
      else settingsDecorateControls();
    }

    function settingsNeedsRestart(section, key) {
      var rule = SETTINGS_RESTART_REQUIRED[section];
      if (rule === '*') return true;
      return Array.isArray(rule) && rule.indexOf(key) !== -1;
    }

    // settingsNoteRestartRequired says, for a save that landed, which of the
    // saved settings only take effect after a restart, and remembers them so
    // the control carries the note when Settings is opened again.
    function settingsNoteRestartRequired(dirty) {
      var labels = [];
      Object.keys(dirty || {}).forEach(function(section) {
        var values = dirty[section];
        if (!settingsIsObject(values)) return;
        Object.keys(values).forEach(function(key) {
          if (!settingsNeedsRestart(section, key)) return;
          _settingsSave.restartPending[settingsControlId(section, key)] = true;
          labels.push(settingsLabel(section, key));
        });
      });
      if (labels.length) showToast(SETTINGS_RESTART_NOTE + ': ' + labels.join(', ') + '.', 'warning', true);
    }

    function settingsAddNote(el, text, kind) {
      var row = settingsControlRow(el);
      if (!row) return;
      var note = document.createElement('div');
      note.className = 'config-help ' + SETTINGS_NOTE_CLASS + (kind ? ' ' + SETTINGS_NOTE_CLASS + '-' + kind : '');
      note.setAttribute('role', kind === 'error' ? 'alert' : 'note');
      note.textContent = text;
      row.appendChild(note);
    }

    // settingsDecorateControls marks the controls of the tab being shown:
    // "Not saved" on one whose save did not land, "Saved, takes effect after
    // restart" on one saved this session, and read-only with the reason on
    // one whose value is fixed outside the dashboard. Runs after every tab
    // render (from syncRepoSaveGuard).
    function settingsDecorateControls() {
      if (typeof document === 'undefined') return;
      var body = document.getElementById('config-body');
      if (!body) return;
      body.querySelectorAll('.' + SETTINGS_NOTE_CLASS).forEach(function(n) { n.remove(); });
      Object.keys(_settingsSave.notSaved).forEach(function(id) {
        var parts = id.split('\u0000');
        var el = settingsControlEl(parts[0], parts[1]);
        if (el) settingsAddNote(el, _settingsSave.notSaved[id], 'error');
      });
      Object.keys(_settingsSave.restartPending).forEach(function(id) {
        var parts = id.split('\u0000');
        var el = settingsControlEl(parts[0], parts[1]);
        if (el) settingsAddNote(el, SETTINGS_RESTART_NOTE + '.', 'restart');
      });
      var readOnly = ((_settingsSave.status || {}).read_only) || [];
      readOnly.forEach(function(ro) {
        var el = settingsControlEl(ro.section, ro.key);
        if (!el) return;
        el.classList.add('disabled');
        el.dataset.disabled = 'true';
        el.setAttribute('aria-disabled', 'true');
        if ('readOnly' in el) el.readOnly = true;
        if (el.tagName === 'SELECT' || el.tagName === 'BUTTON') el.disabled = true;
        settingsAddNote(el, 'Read-only here. ' + (ro.reason || ''), 'readonly');
      });
    }
