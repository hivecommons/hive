    // ── Settings save: one path for every section (hivecommons/hive#27678) ──
    //
    // The footer Save used to show "Configuration saved" whenever every
    // request answered 2xx. A 2xx is not proof that a value is stored: a
    // handler can ignore a field it does not know, and a save can be undone
    // by a restart. Everything here answers one question after a save: what
    // does the server hold now?
    //
    //   settingsSaveFetch    every section's request goes through it; it
    //                        records what the server said it did not apply.
    //   settingsSend         keeps a change while the hive is changing over
    //                        and saves it when the hive is back.
    //   settingsVerifySaved  reads the settings back and compares them with
    //                        what was sent; anything that did not move is
    //                        named in a "Not saved: <label>" message and the
    //                        form goes back to the stored values.
    var SETTINGS_UNAPPLIED_HEADER = 'X-Hive-Settings-Unapplied';
    var SETTINGS_CODE_RESTARTING = 'hive_restarting';
    var SETTINGS_CODE_NOT_ANSWERED = 'hive_not_answering';
    var SETTINGS_NOTE_CLASS = 'settings-save-note';
    var SETTINGS_BLOCKED_CLASS = 'settings-writes-blocked';
    var SETTINGS_ANY_SECTION = '*';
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
      report: null,        // the footer save in progress: { unapplied: {section: [field]}, keepEdits: bool }
      chains: {},          // path -> the last write to it, so writes to one path run in turn
      notSaved: {},        // 'section\u0000key' -> reason, shown on the control
      restartPending: {},  // 'section\u0000key' -> true, saved this session, needs a restart
      status: null,        // settings_write block of the last settings read
      labels: {},          // 'section\u0000key' -> the words shown beside the control, kept as tabs are drawn
      waiting: 0,          // saves waiting for the hive to come back
      footerWait: 0,       // goes up when the dialog closes, which ends its footer Save's wait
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
      settingsClearProblemToasts(SETTINGS_LOAD_PROBLEM_WORDS);
      // Only the governor read carries the settings_write block.
      if (type === 'governor') _settingsSave.status = (data || {}).settings_write || null;
    }

    // ── A save made while the hive is changing over (hivecommons/hive#28292) ──
    // The hive accepts saves while an upgrade is only announced. For the swap
    // itself it refuses them, or does not answer. The change is then kept in
    // this page and sent again until the hive takes it. The upgrade animation
    // in the top bar is what says an upgrade is under way; here there is one
    // toast when the wait starts and one when it ends.
    // The wait covers the 90 seconds a stopped instance can still count as
    // running (auditLeaseTTL) and the start of the new one.
    var SETTINGS_WAIT_MAX_MS = 5 * 60 * 1000;
    var SETTINGS_WAIT_RETRY_MS = 3000;
    var SETTINGS_WAIT_MESSAGE = 'Saving when the hive is back. Keep this page open.';
    var SETTINGS_WAIT_DONE_MESSAGE = 'The hive is back and the change was saved.';
    var SETTINGS_WAIT_FAILED_MESSAGE = 'The hive did not come back in time. Save the change again.';
    var SETTINGS_WAIT_CLOSED_MESSAGE = 'Not saved: Settings was closed before the hive was back.';
    var SETTINGS_GATEWAY_STATUSES = [502, 503, 504];
    var SETTINGS_GATEWAY_ERROR = 'hive unavailable'; // error-pages.yaml, error.json
    var SETTINGS_ORIGINAL_STATUS_HEADER = 'X-Hive-Status'; // hosted_gateway_status.go

    // settingsSaveWaiting is true while a save waits for the hive. The page
    // must not reload itself then (versionReloadCheck): the change is only here.
    function settingsSaveWaiting() { return _settingsSave.waiting > 0; }

    // settingsStopFooterWait ends the wait of a footer Save: its dialog closed.
    function settingsStopFooterWait() { _settingsSave.footerWait++; }

    function settingsWaitChanged(by) {
      _settingsSave.waiting += by;
      var body = typeof document !== 'undefined' && document.getElementById('config-body');
      if (body) body.classList.toggle(SETTINGS_BLOCKED_CLASS, settingsSaveWaiting());
      if (typeof syncRepoSaveGuard === 'function') syncRepoSaveGuard();
    }

    // settingsHiveAway: the hive did not take this write because it is changing
    // over. Its own refusal changed nothing, so any write may be sent again. A
    // gateway error or a dropped connection does not say whether the write
    // arrived, so only one that may arrive twice (PUT) is.
    async function settingsHiveAway(res, err, method) {
      if (err) return method === 'PUT' && err.name !== 'AbortError';
      if (res.ok) return false;
      var body = null;
      try { body = await res.clone().json(); } catch (e) { /* not JSON: a gateway's page */ }
      if (body && body.code === SETTINGS_CODE_RESTARTING) return true;
      return method === 'PUT' && SETTINGS_GATEWAY_STATUSES.indexOf(res.status) !== -1 && (!body || body.error === SETTINGS_GATEWAY_ERROR);
    }

    // settingsSend sends one write, and keeps sending it while the hive is away.
    async function settingsSend(base, url, opts, method) {
      var footer = !!(opts && opts.__settingsFooter);
      var report = footer ? _settingsSave.report : null;
      var until = 0, footerWait = 0, toast = null;
      try {
        for (;;) {
          var res = null, err = null;
          try { res = await base(url, opts); } catch (e) { err = e; }
          if (!(await settingsHiveAway(res, err, method))) {
            if (err) throw err;
            // The footer Save names what it saved once it has read it back.
            if (until && res.ok && !footer) showToast(SETTINGS_WAIT_DONE_MESSAGE, 'success');
            return res;
          }
          if (footer && until && footerWait !== _settingsSave.footerWait) {
            showToast(SETTINGS_WAIT_CLOSED_MESSAGE, 'error', true);
            return settingsFailedResponse(SETTINGS_HTTP_CONFLICT, SETTINGS_CODE_NOT_ANSWERED, SETTINGS_WAIT_CLOSED_MESSAGE, []);
          }
          // One Save waits once: after a wait that ran out, its other sections
          // are not each waited for again.
          if ((report && report.gaveUp) || (until && Date.now() >= until)) {
            // The edit stays in the form, so Save can be pressed again.
            if (report) { report.gaveUp = true; report.keepEdits = true; }
            return settingsFailedResponse(SETTINGS_HTTP_CONFLICT, SETTINGS_CODE_NOT_ANSWERED, SETTINGS_WAIT_FAILED_MESSAGE, []);
          }
          if (!until) {
            until = Date.now() + SETTINGS_WAIT_MAX_MS;
            footerWait = _settingsSave.footerWait;
            settingsWaitChanged(1);
            toast = showToast(SETTINGS_WAIT_MESSAGE, 'info', false, SETTINGS_WAIT_MAX_MS);
          }
          await new Promise(function(next) { setTimeout(next, SETTINGS_WAIT_RETRY_MS); });
        }
      } finally {
        if (until) {
          settingsWaitChanged(-1);
          if (toast && typeof dismissToast === 'function') dismissToast(toast, null, null, true);
        }
      }
    }

    // settingsSaveBegin starts the record of one footer Save.
    function settingsSaveBegin() {
      _settingsSave.report = { unapplied: {}, keepEdits: false };
      _settingsSave.notSaved = {};
    }

    // settingsSaveFetch returns the fetch every request of one section's
    // footer save goes through. It is the page-wide settings write path
    // (settingsFetch, below) with the section named, so what the server did
    // not apply is recorded against that section and the footer's own
    // read-back (settingsVerifySaved) does the comparing.
    function settingsSaveFetch(section) {
      return function(url, opts) {
        return globalThis.fetch(url, Object.assign({}, opts || {}, { __settingsFooter: section }));
      };
    }

    // settingsControlEl finds the rendered control of a setting, by the
    // section and key it is saved under.
    function settingsControlEl(section, key) {
      if (typeof document === 'undefined' || typeof CSS === 'undefined' || !CSS.escape) return null;
      var s = CSS.escape(String(section)), k = CSS.escape(String(key));
      if (section === SETTINGS_ANY_SECTION) {
        return document.querySelector('#config-body [data-key="' + k + '"], #config-body [data-arg1="' + k + '"], #config-body [name="' + k + '"]');
      }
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
      var kept = _settingsSave.labels[settingsControlId(section, key)] || settingsKeptLabelForKey(key);
      if (kept) return kept;
      var known = settingsKeyLabel(section === SETTINGS_ANY_SECTION ? String(key) : section + '.' + key) || settingsKeyLabel(String(key));
      if (known) return known;
      return section === SETTINGS_ANY_SECTION ? String(key) : section + ': ' + key;
    }

    // ── Messages in the page's own words (hivecommons/hive#27780) ──
    //
    // A message about a setting names it the way the page does. The hive's
    // own refusals name the config key ("sla.targets.open_to_merge_h must
    // be between ..."), which is not a word that appears anywhere on the
    // page; the key is replaced by the label of the control it belongs to.

    // settingsKeptLabelForKey is the label kept for a key from a tab drawn
    // earlier, whatever section it was saved under. '' when two different
    // settings share the key.
    function settingsKeptLabelForKey(key) {
      var found = '';
      var suffix = '\u0000' + key;
      var ids = Object.keys(_settingsSave.labels);
      for (var i = 0; i < ids.length; i++) {
        var id = ids[i];
        if (id.slice(-suffix.length) !== suffix) continue;
        if (found && found !== _settingsSave.labels[id]) return '';
        found = _settingsSave.labels[id];
      }
      return found;
    }

    // settingsRememberLabels keeps the label of every control on the tab
    // being shown, so a setting edited on another tab is still named by its
    // label in a message shown later.
    function settingsRememberLabels(body) {
      body.querySelectorAll('[data-section][data-key], [data-arg0][data-arg1]').forEach(function(el) {
        var section = el.dataset.section || el.dataset.arg0;
        var key = el.dataset.key || el.dataset.arg1;
        var row = settingsControlRow(el);
        var lab = row && row.querySelector('.config-toggle-label, label');
        if (!lab) return;
        var text = '';
        lab.childNodes.forEach(function(n) { if (n.nodeType === 3) text += n.textContent; });
        text = text.replace(/\s+/g, ' ').trim();
        if (text) _settingsSave.labels[settingsControlId(section, key)] = text;
      });
    }

    var _settingsKeyIndex = null;

    // settingsKeyLabel is the page's label for a config key, from the list
    // Settings search is built on: the entry whose key it is, or the entry
    // that lists it among its keys, in which case the last part of the key
    // follows in brackets. '' when the page has no label for it.
    function settingsKeyLabel(key) {
      if (typeof SETTINGS_SEARCH_STATIC_HITS === 'undefined') return '';
      if (!_settingsKeyIndex) {
        var exact = {}, listed = {}, tails = {};
        SETTINGS_SEARCH_STATIC_HITS.forEach(function(h) {
          if (h.key && !exact[h.key]) exact[h.key] = h.label;
          String(h.text || '').split(/\s+/).forEach(function(word) {
            if (word.indexOf('.') === -1 || listed[word]) return;
            listed[word] = h.label;
            // The hive often names only the last part of a key
            // ("eval_interval_s must be ..."). It is matched when exactly
            // one setting ends in it.
            var tail = word.slice(word.lastIndexOf('.') + 1);
            if (tail.indexOf('_') === -1) return;
            tails[tail] = tails[tail] === undefined || tails[tail] === h.label ? h.label : '';
          });
        });
        _settingsKeyIndex = { exact: exact, listed: listed, tails: tails };
      }
      if (_settingsKeyIndex.exact[key]) return _settingsKeyIndex.exact[key];
      var label = _settingsKeyIndex.listed[key] || (key.indexOf('.') === -1 ? _settingsKeyIndex.tails[key] : '');
      if (!label) return '';
      return label + ' (' + key.slice(key.lastIndexOf('.') + 1).replace(/_/g, ' ') + ')';
    }

    var SETTINGS_KEY_IN_MESSAGE_RE = /[a-z][a-z0-9_.]*[a-z0-9]/g;

    // settingsPlainMessage replaces each config key in a message with the
    // label the page shows for that setting. Words the page has no label
    // for are left as they are.
    function settingsPlainMessage(msg) {
      return String(msg || '').replace(SETTINGS_KEY_IN_MESSAGE_RE, function(word) {
        if (word.indexOf('.') === -1 && word.indexOf('_') === -1) return word;
        return settingsKeyLabel(word) || settingsKeptLabelForKey(word) || word;
      });
    }

    // Settings messages that report a problem, by the words they carry.
    // The first list is a settings read that failed, the second a save that
    // did not take. They are sticky, so without this they stay on screen
    // beside the "saved" message of a later attempt that worked.
    var SETTINGS_LOAD_PROBLEM_WORDS = ['Failed to load config', 'Configuration did not load', 'The settings did not load'];
    var SETTINGS_SAVE_PROBLEM_WORDS = ['Not saved', 'Not changed', 'Not a setting the hive knows', 'Failed to save', 'The settings could not be read back'];

    // settingsClearProblemToasts takes down the problem messages that a
    // later success has made out of date: a settings read that worked
    // clears the "failed to load" ones, a save that was stored clears
    // those and the "not saved" ones.
    function settingsClearProblemToasts(words) {
      if (typeof document === 'undefined' || typeof dismissToast !== 'function') return;
      document.querySelectorAll('#toast-container .toast.error, #toast-container .toast.warning').forEach(function(t) {
        var text = t.textContent || '';
        if (words.some(function(w) { return text.indexOf(w) !== -1; })) dismissToast(t, null, null, true);
      });
    }

    function settingsNoteSaveStored() {
      settingsClearProblemToasts(SETTINGS_LOAD_PROBLEM_WORDS.concat(SETTINGS_SAVE_PROBLEM_WORDS));
    }

    var SETTINGS_SAVED_NAMES_MAX = 4;

    // settingsSavedMessage names what a footer Save stored: the labels of
    // the edited settings, the first few and a count of the rest.
    function settingsSavedMessage(dirty) {
      var names = [];
      Object.keys(dirty || {}).forEach(function(section) {
        var values = dirty[section];
        if (!settingsIsObject(values)) return;
        Object.keys(values).forEach(function(key) {
          var label = settingsLabel(section, key);
          if (names.indexOf(label) === -1) names.push(label);
        });
      });
      if (!names.length) return 'Configuration saved';
      var shown = names.slice(0, SETTINGS_SAVED_NAMES_MAX).join(', ');
      var rest = names.length - SETTINGS_SAVED_NAMES_MAX;
      return 'Configuration saved: ' + shown + (rest > 0 ? ' and ' + rest + ' more' : '') + '.';
    }

    // settingsAnnounceSaved is the footer Save's success message. It runs
    // only after the stored values were read back and compared.
    function settingsAnnounceSaved(dirty) {
      settingsNoteSaveStored();
      showToast(settingsSavedMessage(dirty), 'success');
    }

    // settingsDialogNotLoaded is true while the open Settings dialog shows
    // "Could not load configuration": nothing in it came from the hive, so
    // nothing may be saved from it until a read works.
    var SETTINGS_NOT_LOADED_MESSAGE = 'Not saved: The settings did not load, so there is nothing to save. Use Retry, then make the change again.';
    var SETTINGS_CODE_NOT_LOADED = 'settings_not_loaded';
    function settingsDialogNotLoaded() {
      return typeof _configModalOpen !== 'undefined' && !!_configModalOpen && !!_configState && !_configState.isCreate && !!_configState.loadError;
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

    var SETTINGS_DURATION_RE = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;
    var SETTINGS_DURATION_PART_RE = /(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g;
    var SETTINGS_DURATION_NS = { ns: 1, us: 1e3, 'µs': 1e3, ms: 1e6, s: 1e9, m: 6e10, h: 3.6e12 };
    // A number box can be read back in another unit than it is sent in
    // (minutes sent, seconds stored). A sent value and a stored value that
    // differ by exactly one of these factors are the same setting.
    var SETTINGS_UNIT_RATIOS = [60, 1000, 3600, 86400, 1e6, 1e9, 6e10, 3.6e12];
    // A secret is never read back as it was sent (it is masked or left out).
    var SETTINGS_SECRET_KEY_RE = /key|token|secret|password|credential|private/i;
    var SETTINGS_MASKED_RE = /^[•*●·]+$|\*{3}|•{2}/;

    // settingsNorm brings a sent value and a stored value to one form, the
    // way the server does: text trimmed, a number in text read as a number,
    // a Go duration read as its length ("3m" is "3m0s"), a list compared
    // without regard to order or empty entries. undefined when the value is
    // not one this comparison judges.
    function settingsNorm(v) {
      if (typeof v === 'boolean') return 'b:' + v;
      if (typeof v === 'number') return isFinite(v) ? 'n:' + v : undefined;
      if (typeof v === 'string') {
        var t = v.trim();
        if (t !== '' && isFinite(Number(t))) return 'n:' + Number(t);
        if (SETTINGS_DURATION_RE.test(t)) {
          var ns = 0, m;
          SETTINGS_DURATION_PART_RE.lastIndex = 0;
          while ((m = SETTINGS_DURATION_PART_RE.exec(t)) !== null) ns += Number(m[1]) * SETTINGS_DURATION_NS[m[2]];
          return 'd:' + ns;
        }
        return 's:' + t;
      }
      if (Array.isArray(v)) {
        var items = [];
        for (var i = 0; i < v.length; i++) {
          var n = settingsNorm(v[i]);
          if (n === undefined) return undefined;
          if (n !== 's:') items.push(n);
        }
        return 'l:' + items.sort().join('\u0001');
      }
      return undefined;
    }

    // settingsSameSetting: the sent value is what the hive already held, as
    // far as a person would tell: equal once normalised, equal but for
    // letter case, or the same number in another unit.
    function settingsSameSetting(sent, held) {
      var s = settingsNorm(sent), h = settingsNorm(held);
      if (s === h) return true;
      if (s === undefined || h === undefined) return true;
      if (s.toLowerCase() === h.toLowerCase()) return true;
      if (s.charAt(0) === 'n' && h.charAt(0) === 'n') {
        var a = Number(s.slice(2)), b = Number(h.slice(2));
        if (a !== 0 && b !== 0) {
          for (var i = 0; i < SETTINGS_UNIT_RATIOS.length; i++) {
            var r = SETTINGS_UNIT_RATIOS[i];
            if (a * r === b || b * r === a) return true;
          }
        }
      }
      // An emptied text box and a zero are both "not set".
      if ((s === 's:' && h === 'n:0') || (s === 'n:0' && h === 's:')) return true;
      return false;
    }

    var SETTINGS_UNMOVED_HARD = 'hard';
    var SETTINGS_UNMOVED_SOFT = 'soft';

    // settingsUnmovedKind judges a sent value against the stored value
    // before and after the save. '' when it moved, or was what the hive
    // already held, or cannot be judged (the read does not carry it, a
    // masked secret). Otherwise the stored value is what it was and that is
    // not what was sent:
    //   hard  a switch. There is nothing to normalise: it was not saved.
    //   soft  text, a number or a list. The hive may have taken the value
    //         and brought it back to what it held (a trailing slash
    //         dropped, a duplicate removed, a number clamped, 0 read as
    //         "use the default"), so this alone is not proof of a lost save.
    // An object is judged leaf by leaf; one hard leaf makes it hard.
    function settingsUnmovedKind(sent, before, after) {
      if (settingsIsObject(sent)) {
        if (!settingsIsObject(before) || !settingsIsObject(after)) return '';
        var kind = '';
        Object.keys(sent).forEach(function(k) {
          if (SETTINGS_SECRET_KEY_RE.test(k)) return;
          var leaf = settingsUnmovedKind(sent[k], before[k], after[k]);
          if (leaf === SETTINGS_UNMOVED_HARD || (leaf && !kind)) kind = leaf;
        });
        return kind;
      }
      if (before === undefined || after === undefined || before === null || after === null) return '';
      if (typeof before === 'string' && SETTINGS_MASKED_RE.test(before)) return '';
      var b = settingsNorm(before), a = settingsNorm(after), s = settingsNorm(sent);
      if (s === undefined || b === undefined || a === undefined) return '';
      if (a !== b || settingsSameSetting(sent, before)) return '';
      return typeof sent === 'boolean' && typeof before === 'boolean' ? SETTINGS_UNMOVED_HARD : SETTINGS_UNMOVED_SOFT;
    }

    function settingsUnmoved(sent, before, after) {
      return settingsUnmovedKind(sent, before, after) !== '';
    }

    // settingsShown is a stored value in words, for a message.
    function settingsShown(v) {
      if (Array.isArray(v)) return v.length ? v.join(', ') : 'empty';
      if (v === '' || v === null || v === undefined) return 'empty';
      return String(v);
    }

    // settingsOutcomeMessage is the one wording for a save in which
    // something did not take, used by the footer Save and by every other
    // settings write:
    //   notSaved    switches the hive still holds at their old position
    //   notChanged  [label, held value] for text, numbers and lists the hive
    //               still holds at their old value
    //   unknown     fields the hive does not know
    //   saved       labels of what was stored (may be empty)
    function settingsOutcomeMessage(o) {
      var parts = [];
      if (o.saved && o.saved.length) parts.push('Saved: ' + o.saved.join(', '));
      if (o.notSaved && o.notSaved.length) parts.push('Not saved: ' + o.notSaved.join(', '));
      (o.notChanged || []).forEach(function(nc) {
        parts.push('Not changed: ' + nc[0] + ', the hive still holds ' + settingsShown(nc[1]));
      });
      if (o.unknown && o.unknown.length) parts.push('Not a setting the hive knows: ' + o.unknown.join(', '));
      return parts.join('. ') + '.';
    }

    var SETTINGS_TOAST_DEDUPE_MS = 500;

    // settingsToastOnce shows a message unless the caller of the write has
    // shown it already. A section's own error path usually repeats the
    // reason it was handed ("Failed to update X: <reason>"); this waits a
    // moment and stays quiet when a message carrying the same reason is up,
    // so a failure is announced once, and always at least once.
    function settingsToastOnce(msg, type) {
      if (typeof document === 'undefined') { showToast(msg, type, true); return; }
      setTimeout(function() {
        var shown = false;
        document.querySelectorAll('#toast-container .toast').forEach(function(t) {
          if ((t.textContent || '').indexOf(msg) !== -1) shown = true;
        });
        if (!shown) showToast(msg, type, true);
      }, SETTINGS_TOAST_DEDUPE_MS);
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
      if (_configState.type === 'governor' && fresh.settings_write) _settingsSave.status = fresh.settings_write;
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
      var notChanged = [];
      var unknown = [];
      var sent = 0;
      var seen = {};
      function flag(section, key, why) {
        var id = settingsControlId(section, key);
        if (seen[id]) return false;
        seen[id] = true;
        settingsMarkNotSaved(section, key, why);
        return true;
      }
      Object.keys(dirty || {}).forEach(function(section) {
        var values = dirty[section];
        if (!settingsIsObject(values)) return;
        var unapplied = report.unapplied[section] || [];
        Object.keys(values).forEach(function(key) {
          sent++;
          var dropped = unapplied.some(function(f) { return f === key || f.indexOf(key + '.') === 0; });
          if (dropped) {
            if (flag(section, key, 'Not saved: this hive does not know this setting.')) unknown.push(settingsLabel(section, key));
            return;
          }
          if (!fresh || !before) return;
          var was = settingsStoredValue(before, section, key);
          var now = settingsStoredValue(fresh, section, key);
          var kind = settingsUnmovedKind(values[key], was, now);
          if (kind === SETTINGS_UNMOVED_HARD) {
            if (flag(section, key, 'Not saved: the hive still holds the previous value.')) labels.push(settingsLabel(section, key));
          } else if (kind === SETTINGS_UNMOVED_SOFT) {
            // Text, a number or a list the hive still holds at its old
            // value. Whether the hive dropped it or brought it back to what
            // it held, the setting did not change, and "Configuration
            // saved" would say it had.
            if (flag(section, key, 'Not changed: the hive still holds ' + settingsShown(now) + '.')) notChanged.push([settingsLabel(section, key), now]);
          }
        });
      });
      var failed = labels.length + notChanged.length + unknown.length;
      if (failed) {
        var msg = '';
        if (labels.length) msg = 'Not saved: ' + labels.join(', ') + '. ';
        msg += settingsOutcomeMessage({ notChanged: notChanged, unknown: unknown }).replace(/^\.$/, '');
        if (sent > failed) msg += ' Everything else was saved.';
        showToast(msg.trim() + ' The form now shows what the hive holds.', labels.length || unknown.length ? 'error' : 'warning', true);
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
      settingsRememberLabels(body);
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

    // ── One write path for every setting on the page ──
    //
    // The footer Save is one of about seventy places that write a setting.
    // The others have their own button or save on a click: agent Channels,
    // Tools and Connections, webhooks, the workflow editors, skills,
    // variables, model gateways, the hive description, the sidebar layout,
    // and more. Rather than teach each of them the contract, every settings
    // write the page makes, from anywhere, goes through settingsFetch:
    //
    //   - the setting is read before the write and again after it, and the
    //     two are compared with what was sent;
    //   - a write the hive answered 2xx whose value did not move, or that
    //     carried a field the hive does not know, is handed back to its
    //     caller as a failed response that says "Not saved: <setting>", so
    //     the caller's own error path runs and no success message is shown;
    //   - the open Settings dialog is drawn again from what the hive holds;
    //   - a write the hive cannot take while it is changing over is kept
    //     and sent when the hive is back.
    //
    // A section added later is covered without doing anything.
    var SETTINGS_WRITE_PREFIX = '/api/config/';
    var SETTINGS_HIVE_ID_PATH = '/api/hive-id';
    // Settings saved outside /api/config/. The server's guard carries the
    // same list (settingsWritePaths in settings_write_guard.go).
    var SETTINGS_WRITE_PATHS = [
      '/api/workflows',
      '/api/task-workflows',
      '/api/meetings/settings',
      '/api/inbox/settings',
      '/api/notifications/pr-events',
      '/api/notifications/pr-prefs',
    ];
    // Routes under a settings path that are not settings writes: they
    // compile, preview, import or run something (a workflow dispatch, a task
    // workflow run and its cancel, rerun, resume and step approval, the run
    // hooks). The server's guard carries the same patterns
    // (settingsActionRoutes in settings_write_guard.go).
    var SETTINGS_ACTION_ROUTES = [
      /^\/api\/workflows\/(compile|simulate|yaml|dispatch|import|ingest(\/.*)?)$/,
      /^\/api\/workflows\/[^/]+\/[^/]+\/simulate$/,
      /^\/api\/task-workflows\/validate$/,
      /^\/api\/task-workflows\/hooks\//,
      /^\/api\/task-workflows\/[^/]+\/runs(\/.*)?$/,
    ];
    var SETTINGS_ACTION_SUFFIXES = ['/test', '/validate', '/discover', '/check-access', '/reset'];
    var SETTINGS_CODE_NOT_CHANGED = 'settings_not_changed';
    var SETTINGS_SERVER_CODES = [SETTINGS_CODE_NOT_ANSWERED, 'settings_not_saved', 'settings_changed_on_disk'];
    var SETTINGS_AGENT_SECTION_RE = /^\/api\/config\/agent\/([^/]+)\/([^/]+)$/;
    var SETTINGS_GOVERNOR_SECTION_RE = /^\/api\/config\/governor\/([^/]+)$/;

    // settingsWriteTarget says whether a request changes a setting, and
    // which: { path, method }. null for everything else.
    function settingsWriteTarget(url, opts) {
      var method = String((opts && opts.method) || (url && url.method) || 'GET').toUpperCase();
      if (method === 'GET' || method === 'HEAD') return null;
      var href = typeof url === 'string' ? url : (url && (url.url || url.href)) || '';
      var path = String(href);
      var scheme = path.indexOf('://');
      if (scheme !== -1) {
        if (typeof location !== 'undefined' && path.indexOf(location.origin) !== 0) return null;
        path = path.slice(path.indexOf('/', scheme + 3));
      }
      path = path.split('?')[0].split('#')[0];
      if (SETTINGS_ACTION_ROUTES.some(function(re) { return re.test(path); })) return null;
      var isSetting = path.indexOf(SETTINGS_WRITE_PREFIX) === 0 || path === SETTINGS_HIVE_ID_PATH ||
        SETTINGS_WRITE_PATHS.some(function(p) { return path === p || path.indexOf(p + '/') === 0; });
      return isSetting ? { path: path, method: method } : null;
    }

    // settingsReaderFor finds where a written setting can be read back:
    // the same path when it answers a GET, else the dialog read that holds
    // the section. null when nothing does, and the write is then not
    // compared (the server's own answer stands).
    async function settingsReaderFor(base, path) {
      async function get(p) {
        try {
          // The comparison must see the hive's value as it is now, not an
          // answer shared from the last half minute (config-reads.js): a
          // write that crossed the window would be judged against a value
          // the hive no longer holds. `cache: 'no-store'` also bypasses the
          // share layer, which never serves a read that carries it.
          var res = await base(p, { cache: 'no-store' });
          if (!res || !res.ok) return null;
          var data = await res.json();
          return settingsIsObject(data) ? data : null;
        } catch (e) {
          return null;
        }
      }
      var agent = SETTINGS_AGENT_SECTION_RE.exec(path);
      if (agent) {
        var agentPath = '/api/config/agent/' + agent[1];
        var read = async function() { var d = await get(agentPath); return d && settingsIsObject(d[agent[2]]) ? d[agent[2]] : null; };
        var held = await read();
        return held ? { before: held, read: read } : null;
      }
      var same = await get(path);
      if (same) return { before: same, read: function() { return get(path); } };
      var gov = SETTINGS_GOVERNOR_SECTION_RE.exec(path);
      if (gov) {
        var names = [gov[1], gov[1].replace(/-/g, '_')];
        var readGov = async function() {
          var d = await get('/api/config/governor');
          if (!d) return null;
          for (var i = 0; i < names.length; i++) if (settingsIsObject(d[names[i]])) return d[names[i]];
          return null;
        };
        var heldGov = await readGov();
        return heldGov ? { before: heldGov, read: readGov } : null;
      }
      return null;
    }

    // settingsFailedResponse is the answer handed to a caller whose write
    // did not take: a real Response, not ok, with the message in the same
    // place the hive puts its own errors.
    function settingsFailedResponse(status, code, message, fields) {
      return new Response(JSON.stringify({ ok: false, error: message, code: code, not_saved: fields || [] }), {
        status: status, headers: { 'Content-Type': 'application/json' },
      });
    }

    // settingsNamedByLabel hands a refused write back with the config keys
    // in its reason replaced by the labels the page shows, so whichever
    // message the caller builds from it names the setting the way the page
    // does. The status and every other field are the hive's own.
    function settingsNamedByLabel(res, errBody) {
      if (!settingsIsObject(errBody) || typeof errBody.error !== 'string') return res;
      var plain = settingsPlainMessage(errBody.error);
      if (plain === errBody.error) return res;
      var body = {};
      Object.keys(errBody).forEach(function(k) { body[k] = errBody[k]; });
      body.error = plain;
      return new Response(JSON.stringify(body), {
        status: res.status, statusText: res.statusText || '', headers: { 'Content-Type': 'application/json' },
      });
    }

    // settingsShowStoredAfterWrite draws the open Settings dialog again from
    // what the hive holds, with a note on each control that was not saved.
    function settingsShowStoredAfterWrite(keys, why) {
      (keys || []).forEach(function(k) { settingsMarkNotSaved(SETTINGS_ANY_SECTION, k, why); });
      if (typeof _configModalOpen === 'undefined' || !_configModalOpen || !_configState || _configState.isCreate || !_configState.type) return;
      if (typeof loadConfigData !== 'function') return;
      var notSaved = _settingsSave.notSaved;
      var tab = _configState.tab;
      loadConfigData(_configState.type, _configState.agent).then(function(current) {
        if (!current || !_configModalOpen || _configState.loadError) return;
        _settingsSave.notSaved = notSaved;
        _configState.dirty = {};
        if (tab) renderConfigTab(tab);
      }).catch(function() { /* the dialog keeps what it shows */ });
    }

    function settingsKeyLabels(keys) {
      return keys.map(function(k) { return settingsLabel(SETTINGS_ANY_SECTION, k); }).join(', ');
    }

    // settingsWriteOnce is one settings write, start to finish.
    async function settingsWriteOnce(base, url, opts, target) {
      var footerSection = opts && opts.__settingsFooter;
      var body = null;
      if (opts && typeof opts.body === 'string') {
        try { body = JSON.parse(opts.body); } catch (e) { body = null; }
      }
      var isAction = SETTINGS_ACTION_SUFFIXES.some(function(sfx) { return target.path.slice(-sfx.length) === sfx; });
      // A dialog whose settings did not load holds nothing real. A write
      // from it never leaves the page (hivecommons/hive#27780).
      if (!isAction && settingsDialogNotLoaded()) {
        settingsToastOnce(SETTINGS_NOT_LOADED_MESSAGE, 'error');
        return settingsFailedResponse(SETTINGS_HTTP_CONFLICT, SETTINGS_CODE_NOT_LOADED, SETTINGS_NOT_LOADED_MESSAGE, []);
      }
      var compare = !footerSection && !isAction && (target.method === 'PUT' || target.method === 'PATCH') && settingsIsObject(body);
      var reader = compare ? await settingsReaderFor(base, target.path) : null;

      var res = await settingsSend(base, url, opts, target.method);

      var unapplied = (res.headers && res.headers.get && res.headers.get(SETTINGS_UNAPPLIED_HEADER)) || '';
      var unappliedList = unapplied.split(',').map(function(f) { return f.trim(); }).filter(Boolean);
      if (footerSection && _settingsSave.report && unappliedList.length) {
        var list = _settingsSave.report.unapplied[footerSection] || (_settingsSave.report.unapplied[footerSection] = []);
        unappliedList.forEach(function(f) { list.push(f); });
      }
      if (!res.ok) {
        var errBody = null;
        try { errBody = await res.clone().json(); } catch (e) { /* non-JSON body */ }
        var code = errBody && errBody.code;
        if (footerSection && _settingsSave.report) {
          var status = Number(res.headers && res.headers.get && res.headers.get(SETTINGS_ORIGINAL_STATUS_HEADER)) || res.status;
          var refusedValue = status >= SETTINGS_HTTP_BAD_REQUEST && status < SETTINGS_HTTP_SERVER_ERROR && status !== SETTINGS_HTTP_CONFLICT;
          if (refusedValue) _settingsSave.report.keepEdits = true;
        }
        // A save the hive refused for one of its own reasons is never
        // silent, whatever the caller does with the response.
        if (!footerSection && code && SETTINGS_SERVER_CODES.indexOf(code) !== -1) {
          settingsToastOnce(code === SETTINGS_CODE_NOT_ANSWERED ? 'Not saved: ' + errBody.error : (errBody.error || 'Not saved.'), 'error');
          if (code !== SETTINGS_CODE_NOT_ANSWERED) settingsShowStoredAfterWrite([], '');
        }
        return settingsNamedByLabel(res, errBody);
      }
      if (footerSection) return res;
      // The hive answered 2xx. What follows never invents a failure for a
      // save that was stored: when at least one sent field took, the caller
      // gets the hive's own answer and one message says what was saved and
      // names what was not. Only when nothing that was sent took is the
      // caller handed a "not changed" answer, so its success message cannot
      // run for a write that changed nothing.
      var after = reader ? await reader.read() : null;
      var keys = settingsIsObject(body) ? Object.keys(body) : [];
      var outcome = { saved: [], notSaved: [], notChanged: [], unknown: [] };
      var failedKeys = [];
      keys.forEach(function(k) {
        var isUnknown = unappliedList.some(function(f) { return f === k || f.indexOf(k + '.') === 0; });
        if (isUnknown) { outcome.unknown.push(settingsLabel(SETTINGS_ANY_SECTION, k)); failedKeys.push(k); return; }
        var kind = (after && !SETTINGS_SECRET_KEY_RE.test(k)) ? settingsUnmovedKind(body[k], reader.before[k], after[k]) : '';
        if (kind === SETTINGS_UNMOVED_HARD) { outcome.notSaved.push(settingsLabel(SETTINGS_ANY_SECTION, k)); failedKeys.push(k); }
        else if (kind === SETTINGS_UNMOVED_SOFT) { outcome.notChanged.push([settingsLabel(SETTINGS_ANY_SECTION, k), after[k]]); failedKeys.push(k); }
        else outcome.saved.push(settingsLabel(SETTINGS_ANY_SECTION, k));
      });
      // A field the hive reports as unknown that is nested, or sent in a
      // body that is not an object, is still named.
      unappliedList.forEach(function(f) {
        if (!keys.some(function(k) { return f === k || f.indexOf(k + '.') === 0; })) { outcome.unknown.push(f); failedKeys.push(f); }
      });
      if (!failedKeys.length) {
        if (!isAction) settingsNoteSaveStored();
        return res;
      }
      var outcomeMsg = settingsOutcomeMessage(outcome);
      settingsShowStoredAfterWrite(failedKeys, 'Not changed: the hive still holds the previous value.');
      if (outcome.saved.length) {
        showToast(outcomeMsg, 'warning', true);
        return res;
      }
      settingsToastOnce(outcomeMsg, 'error');
      return settingsFailedResponse(SETTINGS_HTTP_CONFLICT, SETTINGS_CODE_NOT_CHANGED, outcomeMsg, failedKeys);
    }

    // settingsFetch is installed over fetch. Requests that are not settings
    // writes pass straight through. Writes to one path run one after the
    // other, so the read-back of one is not confused by the next.
    var _settingsBaseFetch = globalThis.fetch;
    function settingsFetch(url, opts) {
      var target = settingsWriteTarget(url, opts);
      if (!target) return _settingsBaseFetch.call(globalThis, url, opts);
      var base = function(u, o) { return _settingsBaseFetch.call(globalThis, u, o); };
      var prior = _settingsSave.chains[target.path] || Promise.resolve();
      var run = prior.then(function() { return settingsWriteOnce(base, url, opts, target); },
        function() { return settingsWriteOnce(base, url, opts, target); });
      _settingsSave.chains[target.path] = run.then(function() {}, function() {});
      return run;
    }
    globalThis.fetch = settingsFetch;
