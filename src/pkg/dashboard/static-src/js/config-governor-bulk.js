    // ── Governor bulk agent switch ──
    // Settings → Governor → Agents: select agents, then switch their backend or
    // model together, or undo the last switch. Every change is previewed with
    // the server's own dry run (POST /api/config/agents/bulk-models), so the
    // verdict shown per agent is exactly what Apply will do.
    const GOV_BULK_ENDPOINT = '/api/config/agents/bulk-models';
    const GOV_BULK_BACKENDS_TTL_MS = 15000;
    const GOV_BULK_KEEP_MODEL_LABEL = 'Keep current model (use its equivalent where one exists)';
    const _govBulk = { selected: new Set(), filter: '', backends: null, backendsAt: 0, last: null, seq: 0 };

    function govBulkCanEdit() {
      return typeof dashboardRoleAtLeast !== 'function' || dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
    }

    function govBulkCurrent(name) {
      const a = (window._lastAgents || []).find(x => x && x.name === name) || {};
      return { backend: a.cli || '', model: a.model || '' };
    }

    function govBulkAgentNames(agents) {
      return (agents || []).map(a => (typeof a === 'string' ? a : (a && a.name) || '')).filter(Boolean);
    }

    function govBulkVisibleNames() {
      return Array.from(document.querySelectorAll('[data-gov-bulk-row]'))
        .filter(li => !li.hidden).map(li => li.dataset.govBulkRow);
    }

    // govBulkRowHtml is one agent row: checkbox, name link, current backend · model.
    function govBulkRowHtml(name, badge) {
      const cur = govBulkCurrent(name);
      const sel = _govBulk.selected.has(name);
      const shown = !_govBulk.filter || name.toLowerCase().includes(_govBulk.filter.toLowerCase());
      const disabled = govBulkCanEdit() ? '' : ' disabled';
      return `<li data-gov-bulk-row="${esc(name)}"${shown ? '' : ' hidden'}>
        <input type="checkbox" class="gov-bulk-check" aria-label="Select ${esc(name)}" data-change-action="govBulkToggle" data-arg0="${esc(name)}" data-arg-types="s,c"${sel ? ' checked' : ''}${disabled}>
        <span class="agent-link" data-action="openConfigDialog" data-config-type="agent" data-agent="${esc(name)}">${esc(name)}</span>${badge}
        <span class="gov-bulk-current" title="Current backend and model">${esc(cur.backend || '—')} · ${esc(cur.model || '—')}</span>
        <button class="remove-agent" data-action="removeAgent" data-agent="${esc(name)}">✕</button></li>`;
    }

    // govBulkToolbarHtml is the filter box, select-all and the action bar.
    function govBulkToolbarHtml() {
      if (!govBulkCanEdit()) return '';
      return `<div class="gov-bulk-toolbar">
        <label class="gov-bulk-all"><input type="checkbox" id="gov-bulk-all" data-change-action="govBulkToggleAll" data-arg-types="c"> Select all</label>
        <input type="search" id="gov-bulk-filter" class="gov-bulk-filter" placeholder="Filter agents" aria-label="Filter agents" value="${esc(_govBulk.filter)}" data-input-action="govBulkFilter" data-arg-types="v">
        <span class="gov-bulk-bar" id="gov-bulk-bar">
          <span id="gov-bulk-count" class="gov-bulk-count" aria-live="polite"></span>
          <button class="hv-btn btn-secondary" data-action="govBulkOpen" data-arg0="backend" id="gov-bulk-backend-btn">Switch backend…</button>
          <button class="hv-btn btn-secondary" data-action="govBulkOpen" data-arg0="model" id="gov-bulk-model-btn">Switch model…</button>
        </span>
        <button class="hv-btn btn-secondary" data-action="govBulkOpen" data-arg0="undo" id="gov-bulk-undo-btn" disabled>Undo last switch</button>
      </div>`;
    }

    // govBulkSyncUi refreshes the bar and select-all in place, so toggling a
    // row never re-renders the tab (which would drop the filter's focus).
    function govBulkSyncUi() {
      const names = govBulkVisibleNames();
      const n = _govBulk.selected.size;
      const bar = document.getElementById('gov-bulk-bar');
      if (bar) bar.hidden = n === 0;
      const count = document.getElementById('gov-bulk-count');
      if (count) count.textContent = n + ' selected';
      const all = document.getElementById('gov-bulk-all');
      if (all) {
        const picked = names.filter(x => _govBulk.selected.has(x)).length;
        all.checked = names.length > 0 && picked === names.length;
        all.indeterminate = picked > 0 && picked < names.length;
      }
      const undo = document.getElementById('gov-bulk-undo-btn');
      if (undo) {
        const last = _govBulk.last;
        undo.disabled = !(last && last.available);
        undo.title = last && last.available
          ? 'Restore ' + Object.keys(last.agents || {}).length + ' agent(s) to their assignment before the last switch'
          : 'No previous bulk switch to undo';
      }
    }

    function govBulkToggle(name, checked) {
      if (checked) _govBulk.selected.add(name); else _govBulk.selected.delete(name);
      govBulkSyncUi();
    }

    // govBulkToggleAll selects (or clears) only the rows the filter shows.
    function govBulkToggleAll(checked) {
      govBulkVisibleNames().forEach(name => {
        if (checked) _govBulk.selected.add(name); else _govBulk.selected.delete(name);
        const cb = document.querySelector('[data-gov-bulk-row="' + CSS.escape(name) + '"] .gov-bulk-check');
        if (cb) cb.checked = checked;
      });
      govBulkSyncUi();
    }

    function govBulkFilter(value) {
      _govBulk.filter = String(value || '').trim();
      const needle = _govBulk.filter.toLowerCase();
      document.querySelectorAll('[data-gov-bulk-row]').forEach(li => {
        li.hidden = !!needle && !li.dataset.govBulkRow.toLowerCase().includes(needle);
      });
      govBulkSyncUi();
    }

    // govBulkInit runs after the Agents tab paints: drops selections of agents
    // that no longer exist and loads the undo availability.
    function govBulkInit(agents) {
      const known = new Set(govBulkAgentNames(agents));
      Array.from(_govBulk.selected).forEach(n => { if (!known.has(n)) _govBulk.selected.delete(n); });
      govBulkSyncUi();
      govBulkLoadLast();
    }

    async function govBulkLoadLast() {
      try {
        const res = await fetch(GOV_BULK_ENDPOINT + '/last');
        _govBulk.last = res.ok ? await res.json() : null;
      } catch (e) {
        _govBulk.last = null;
      }
      govBulkSyncUi();
    }

    // govBulkBackendReason is why a backend cannot be chosen ('' when it can).
    // The server re-checks every row; this only keeps the picker honest.
    function govBulkBackendReason(b) {
      const policy = (_configState.data || {}).backends || {};
      const lc = x => String(x || '').toLowerCase();
      if ((policy.deny || []).some(x => lc(x) === lc(b.id))) return 'denied by the backends policy';
      if ((policy.allow || []).length && !(policy.allow || []).some(x => lc(x) === lc(b.id))) return 'not in the backends allow list';
      if (b.notice && (b.notice.label || b.notice.detail)) return b.notice.label || b.notice.detail;
      const err = b.discovery && b.discovery.ok === false ? String(b.discovery.error || '') : '';
      if (/not authenticated|unauthori[sz]ed|not licensed|login/i.test(err)) return 'not authenticated';
      return '';
    }

    async function govBulkLoadBackends() {
      const now = Date.now();
      if (_govBulk.backends && now - _govBulk.backendsAt < GOV_BULK_BACKENDS_TTL_MS) return _govBulk.backends;
      const res = await fetch('/api/config/backends');
      if (!res.ok) throw new Error('could not load backends (HTTP ' + res.status + ')');
      const list = await res.json();
      _govBulk.backends = (Array.isArray(list) ? list : []).filter(b => b && b.id).map(b => ({
        id: b.id, name: b.name || b.id, models: Array.isArray(b.models) ? b.models : [], reason: govBulkBackendReason(b),
      }));
      _govBulk.backendsAt = now;
      return _govBulk.backends;
    }

    function govBulkBackendOptionsHtml(backends) {
      return backends.map(b => `<option value="${esc(b.id)}"${b.reason ? ' disabled' : ''}>${esc(b.name)}${b.reason ? ' — ' + esc(b.reason) : ''}</option>`).join('');
    }

    function govBulkModelOptionsHtml(models, allowKeep) {
      const keep = allowKeep ? `<option value="">${esc(GOV_BULK_KEEP_MODEL_LABEL)}</option>` : '';
      return keep + models.map(m => `<option value="${esc(m)}">${esc(m)}</option>`).join('');
    }

    // govBulkPreviewHtml renders per-agent results; used for the dry run and
    // again for the applied outcome.
    function govBulkPreviewHtml(results, applied) {
      const asg = a => esc((a && a.backend) || '—') + ' / ' + esc((a && a.model) || '—');
      const rows = (results || []).map(r => {
        let verdict;
        if (!r.ok) verdict = '<span class="gov-bulk-bad">✗ ' + esc(r.error || 'rejected') + '</span>';
        else if (!r.changed) verdict = '<span class="text-muted">no change</span>';
        else if (r.restart_error) verdict = '<span class="gov-bulk-bad">saved; restart failed: ' + esc(r.restart_error) + '</span>';
        else verdict = '<span class="gov-bulk-ok">' + (applied ? '✓ switched' : '✓ ok') + '</span>' + (r.warning ? ' <span class="text-muted">' + esc(r.warning) + '</span>' : '');
        return `<tr><td>${esc(r.name)}</td><td>${asg(r.from)} → ${asg(r.to)}</td><td>${verdict}</td></tr>`;
      }).join('');
      return `<table class="gov-bulk-table"><thead><tr><th>Agent</th><th>Current → new (backend / model)</th><th>Result</th></tr></thead><tbody>${rows}</tbody></table>`;
    }

    async function govBulkPost(body) {
      const res = await fetch(GOV_BULK_ENDPOINT, { method: 'POST', headers: _inceptionAuthHeaders(), body: JSON.stringify(body) });
      if (!res.ok) throw new Error(await saveErrorMessage(res));
      return res.json();
    }

    function govBulkSummaryText(results) {
      const list = results || [];
      const change = list.filter(r => r.ok && r.changed).length;
      const same = list.filter(r => r.ok && !r.changed).length;
      const bad = list.filter(r => !r.ok).length;
      return change + ' will change · ' + same + ' unchanged · ' + bad + ' rejected';
    }

    // govBulkOpen opens the in-app dialog for mode 'backend' | 'model' | 'undo'.
    async function govBulkOpen(mode) {
      const names = Array.from(_govBulk.selected);
      if (mode !== 'undo' && !names.length) { showToast('Select at least one agent first', 'info'); return; }
      let backends;
      try { backends = await govBulkLoadBackends(); } catch (e) { showToast('Failed: ' + e.message, 'error'); return; }
      if (mode === 'undo') await govBulkLoadLast();
      if (mode === 'undo' && !(_govBulk.last && _govBulk.last.available)) { showToast('No previous bulk switch to undo', 'info'); return; }
      const title = mode === 'undo' ? 'Undo last switch' : (mode === 'backend' ? 'Switch backend' : 'Switch model');
      const subject = mode === 'undo' ? Object.keys(_govBulk.last.agents || {}).length : names.length;
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      const usable = backends.filter(b => !b.reason);
      let fields = '';
      if (mode === 'backend') {
        fields = `<label class="hive-dialog-label" for="gov-bulk-backend">New backend</label>
          <select id="gov-bulk-backend" class="hive-dialog-input" data-initial-focus>${govBulkBackendOptionsHtml(backends)}</select>
          <label class="hive-dialog-label" for="gov-bulk-model">Model</label>
          <select id="gov-bulk-model" class="hive-dialog-input"></select>`;
      } else if (mode === 'model') {
        fields = `<label class="hive-dialog-label" for="gov-bulk-model">New model</label>
          <select id="gov-bulk-model" class="hive-dialog-input" data-initial-focus></select>`;
      } else {
        fields = '<p class="text-muted fs-sm">Restores each agent to the backend and model it had before the last switch. Undoing again switches forward again.</p>';
      }
      overlay.innerHTML = `<div class="hive-dialog gov-bulk-dialog" role="dialog" aria-modal="true" aria-labelledby="gov-bulk-title">
        <div id="gov-bulk-title" class="hive-dialog-title">${esc(title)} · ${subject} agent${subject === 1 ? '' : 's'}</div>
        ${fields}
        <div id="gov-bulk-summary" class="gov-bulk-summary" aria-live="polite"></div>
        <div id="gov-bulk-preview" class="gov-bulk-preview modal-scroll"></div>
        <div id="gov-bulk-error" class="hive-dialog-error" role="alert"></div>
        <div class="hive-dialog-buttons">
          <button type="button" class="hv-btn btn-secondary hive-dialog-btn cancel">Cancel</button>
          <button type="button" class="hv-btn btn-primary hive-dialog-btn primary" disabled>Apply</button>
        </div></div>`;
      document.body.appendChild(overlay);
      const backendSel = overlay.querySelector('#gov-bulk-backend');
      const modelSel = overlay.querySelector('#gov-bulk-model');
      const preview = overlay.querySelector('#gov-bulk-preview');
      const summary = overlay.querySelector('#gov-bulk-summary');
      const errBox = overlay.querySelector('#gov-bulk-error');
      const applyBtn = overlay.querySelector('.primary');
      let finished = false;

      const requestBody = () => {
        if (mode === 'undo') return { undo: true };
        return { agents: names, backend: backendSel ? backendSel.value : '', model: modelSel ? modelSel.value : '' };
      };
      const fillModels = () => {
        if (!modelSel) return;
        if (mode === 'backend') {
          const b = backends.find(x => x.id === backendSel.value);
          modelSel.innerHTML = govBulkModelOptionsHtml((b && b.models) || [], true);
        } else {
          const seen = new Set();
          const models = [];
          names.forEach(n => {
            const b = backends.find(x => x.id === govBulkCurrent(n).backend);
            ((b && b.models) || []).forEach(m => { if (!seen.has(m)) { seen.add(m); models.push(m); } });
          });
          modelSel.innerHTML = govBulkModelOptionsHtml(models, false);
        }
      };
      const refreshPreview = async () => {
        const seq = ++_govBulk.seq;
        applyBtn.disabled = true;
        errBox.textContent = '';
        summary.textContent = 'Checking…';
        if (mode === 'model' && !modelSel.value) { summary.textContent = ''; preview.innerHTML = ''; return; }
        try {
          const data = await govBulkPost(Object.assign(requestBody(), { dry_run: true }));
          if (seq !== _govBulk.seq || finished) return;
          preview.innerHTML = govBulkPreviewHtml(data.results, false);
          summary.textContent = govBulkSummaryText(data.results);
          applyBtn.disabled = !(data.results || []).some(r => r.ok && r.changed);
        } catch (e) {
          if (seq !== _govBulk.seq || finished) return;
          summary.textContent = '';
          errBox.textContent = 'Preview failed: ' + e.message;
        }
      };

      if (backendSel) {
        const first = usable.find(b => !(names.length && names.every(n => govBulkCurrent(n).backend === b.id))) || usable[0];
        if (first) backendSel.value = first.id;
        backendSel.addEventListener('change', () => { fillModels(); refreshPreview(); });
      }
      fillModels();
      if (modelSel) modelSel.addEventListener('change', refreshPreview);

      const apply = async (close) => {
        if (finished) { close(true); return; }
        applyBtn.disabled = true;
        errBox.textContent = '';
        summary.textContent = 'Applying…';
        try {
          const data = await govBulkPost(requestBody());
          finished = true;
          preview.innerHTML = govBulkPreviewHtml(data.results, true);
          const failed = (data.results || []).filter(r => !r.ok).length;
          summary.textContent = (data.applied || 0) + ' switched' + (failed ? ' · ' + failed + ' failed — see the list' : '');
          if (data.snapshot_error) errBox.textContent = 'Switched, but the undo snapshot could not be saved: ' + data.snapshot_error;
          govBulkAfterApply(data.results || []);
          showToast(summary.textContent, failed ? 'error' : 'success');
          applyBtn.hidden = true;
          overlay.querySelector('.cancel').textContent = 'Close';
        } catch (e) {
          errBox.textContent = 'Not applied: ' + e.message;
          applyBtn.disabled = false;
          summary.textContent = '';
        }
      };
      hiveWireDialog(overlay, () => {}, false, '.primary', '.cancel', apply, false);
      refreshPreview();
    }

    function govBulkUndo() { return govBulkOpen('undo'); }

    // govBulkAfterApply folds the applied rows into the dashboard's agent list
    // and repaints, so the new backend/model shows before the next status poll.
    function govBulkAfterApply(results) {
      results.forEach(r => {
        if (!r.ok || !r.changed) return;
        const a = (window._lastAgents || []).find(x => x && x.name === r.name);
        if (a) { a.cli = r.to.backend; a.model = r.to.model; }
      });
      // Which providers the agents spend just changed: re-read the gauges now.
      if (typeof subscriptionGaugeFetch === 'function') subscriptionGaugeFetch();
      govBulkLoadLast();
      if (typeof renderConfigTab === 'function' && _configState.tab === 'Agents') renderConfigTab('Agents');
      fetch('/api/status').then(r => r.json()).then(render).catch(() => {});
    }
