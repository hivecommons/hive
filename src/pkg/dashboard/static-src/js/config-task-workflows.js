    // Settings → Workflows → Task workflows (hivecommons/hive#20642).
    //
    // Executable DAGs of agent steps. This view holds the workflow.tasks
    // knobs (GET/PUT /api/task-workflows/settings, which work while the
    // feature is off so an owner can turn it on), and, while the runner is
    // on, the task workflow list, a YAML editor with live validation, the
    // runs of a workflow, a run's DAG with step states, attempts, durations
    // and results, run-trigger tokens, and Run, Cancel, Re-run and Approve.
    // Every write is owner-only and audited server-side.
    const TWF_STEP_STATES = ['pending', 'awaiting-approval', 'queued', 'running', 'retry-wait', 'succeeded', 'failed', 'skipped', 'cancelled'];
    const TWF_TEMPLATE = 'apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata:\n  name: my-workflow\nspec:\n  params:\n    - { name: build, required: true }\n  steps:\n    - id: deploy\n      agent: AGENT\n      prompt: Deploy build {{params.build}}. Report the deployed URL as the result.\n      retry: { max_attempts: 3, backoff: 2m }\n    - id: test\n      agent: AGENT\n      depends_on: [deploy]\n      prompt: Run the tests against {{steps.deploy.result}}.\n';
    const _twf = { view: 'list', settings: null, settingsBusy: false, list: null, error: '', name: '', def: null, yaml: '', diags: [], runs: [], run: null, tokens: [], newToken: '', busy: false };

    function twfOwner() { return dashboardRoleAtLeast(window._hiveRole || 'read', 'owner'); }

    async function twfFetch(path, opts) {
      const o = Object.assign({ headers: _inceptionAuthHeaders() }, opts || {});
      const res = await fetch(path, o);
      if (!res.ok) throw new Error(await saveErrorMessage(res));
      return res.json();
    }

    async function twfLoadSettings() {
      try { _twf.settings = await twfFetch('/api/task-workflows/settings'); }
      catch (err) { _twf.error = 'Could not load task workflow settings: ' + err.message; }
      if (_twf.settings && _twf.settings.running && _twf.list === null) await twfLoadList();
      wfLibRerender();
    }

    async function twfLoadList() {
      try { const d = await twfFetch('/api/task-workflows'); _twf.list = Array.isArray(d.workflows) ? d.workflows : []; }
      catch (err) { _twf.list = []; _twf.error = err.message; }
    }

    function twfDuration(from, to) {
      if (!from) return '';
      const ms = (to ? new Date(to) : new Date()) - new Date(from);
      if (!(ms >= 0)) return '';
      const s = Math.round(ms / 1000);
      if (s < 60) return s + 's';
      if (s < 3600) return Math.floor(s / 60) + 'm ' + (s % 60) + 's';
      return Math.floor(s / 3600) + 'h ' + Math.floor((s % 3600) / 60) + 'm';
    }

    function twfState(status) {
      const st = TWF_STEP_STATES.indexOf(status) >= 0 || ['paused'].indexOf(status) >= 0 ? status : 'pending';
      return `<span class="twf-state twf-state-${esc(st)}">${esc(status || 'pending')}</span>`;
    }

    function renderTaskWorkflowsView(owner) {
      if (!_twf.settings && !_twf.error) {
        twfLoadSettings();
        return '<div class="config-section"><p class="text-muted">Loading task workflows…</p></div>';
      }
      const err = _twf.error ? `<p class="wf-ingest-error">${esc(_twf.error)}</p>` : '';
      let body = '';
      if (_twf.settings && _twf.settings.running) {
        if (_twf.view === 'edit') body = twfRenderEditor(owner);
        else if (_twf.view === 'runs') body = twfRenderRuns(owner);
        else if (_twf.view === 'run') body = twfRenderRun(owner);
        else body = twfRenderList(owner);
      }
      return err + body + twfRenderSettings(owner);
    }

    // ---- Settings ----
    function twfRenderSettings(owner) {
      const st = _twf.settings || {};
      const saved = st.saved || {};
      const eff = st.effective || {};
      const env = st.env_overrides || {};
      const locked = !owner || _twf.settingsBusy;
      const envNote = (k) => env[k] ? ` <span class="rt-inherit" title="The ${esc(env[k])} environment variable overrides this value.">env: ${esc(env[k])}</span>` : '';
      const check = (k, label, on, help) => `<label class="config-field twf-check" title="${esc(help)}"><input type="checkbox" id="twf-set-${k}" ${on ? 'checked' : ''} ${locked ? 'disabled' : ''}> ${esc(label)} <span class="text-muted">(workflow.tasks.${k})</span>${envNote(k)}</label>`;
      const num = (k, label, v, ph, help) => `<label class="config-field" title="${esc(help)}">${esc(label)} <span class="text-muted">(workflow.tasks.${k})</span>${envNote(k)}<input type="number" min="0" id="twf-set-${k}" value="${v ? esc(String(v)) : ''}" placeholder="${esc(String(ph))}" ${locked ? 'disabled' : ''}></label>`;
      const dur = (k, label, v, ph, help) => `<label class="config-field" title="${esc(help)}">${esc(label)} <span class="text-muted">(workflow.tasks.${k})</span>${envNote(k)}<input type="text" id="twf-set-${k}" value="${esc(v || '')}" placeholder="${esc(ph)}" ${locked ? 'disabled' : ''}></label>`;
      const savedOn = (v, def) => (v === undefined || v === null ? def : !!v);
      const restart = st.restart_required ? '<p class="twf-warn">workflow.tasks.enabled changed: restart the hive for the runner to ' + (eff.enabled ? 'start' : 'stop') + '.</p>' : '';
      return '<div class="config-section" data-section="task-workflows-settings">' +
        '<h3>Task workflow settings</h3>' +
        '<p class="text-muted fs-base">Task workflows run declared DAGs of agent steps: each step is a kick, the agent reports with <code>hive-step-done</code>, and later steps start only when their dependencies succeeded. Off by default. Steps add no permission: what an agent may do is still decided by its mode, the ACMM level and the egress proxy.</p>' +
        (owner ? '' : '<p class="text-muted fs-sm">Owner role is required to change these settings.</p>') + restart +
        '<div class="twf-settings">' +
        check('enabled', 'Enable task workflows', savedOn(saved.enabled, false), 'Starts the task workflow runner and the hive-step-done drop box. Takes effect after a restart.') +
        num('max_concurrent_steps', 'Max steps running at once (hive-wide)', saved.max_concurrent_steps, eff.max_concurrent_steps || 4, 'Hive-wide cap on running task workflow steps; each workflow can set a lower spec.concurrency.') +
        dur('default_step_timeout', 'Default step timeout', saved.default_step_timeout, eff.default_step_timeout || '60m', 'Per-attempt timeout for a step that sets none.') +
        dur('report_grace', 'Report grace after a turn ends', saved.report_grace, eff.report_grace || '30s', 'How long after a step\'s agent turn ends the runner waits for its hive-step-done report before failing the attempt.') +
        check('schedules_enabled', 'Run cron schedules', savedOn(saved.schedules_enabled, true), 'When off, no spec schedule fires; manual and API runs still work.') +
        check('trigger_tokens_enabled', 'Accept run-trigger tokens', savedOn(saved.trigger_tokens_enabled, true), 'Scoped tokens let an external scheduler start runs of one workflow. When off, only the owner can start runs.') +
        num('retention_runs', 'Finished runs kept per workflow', saved.retention_runs, eff.retention_runs || 50, 'Older finished runs are pruned; active runs never are.') +
        num('retention_days', 'Keep finished runs for (days)', saved.retention_days, eff.retention_days || 30, 'Finished runs older than this are pruned.') +
        '</div>' +
        `<div class="kc-actions"><button type="button" class="hv-btn btn-primary btn-sm" data-action="twfSaveSettings" ${locked ? 'disabled' : ''}>${_twf.settingsBusy ? 'Saving…' : 'Save task workflow settings'}</button></div>` +
        '</div>';
    }

    async function twfSaveSettings() {
      if (!twfOwner()) { showToast('Owner role is required.', 'error'); return; }
      const val = (k) => { const el = document.getElementById('twf-set-' + k); return el ? el.value.trim() : ''; };
      const on = (k) => { const el = document.getElementById('twf-set-' + k); return !!(el && el.checked); };
      const int = (k) => { const n = parseInt(val(k), 10); return Number.isFinite(n) && n > 0 ? n : 0; };
      const body = {
        enabled: on('enabled'), schedules_enabled: on('schedules_enabled'), trigger_tokens_enabled: on('trigger_tokens_enabled'),
        max_concurrent_steps: int('max_concurrent_steps'), retention_runs: int('retention_runs'), retention_days: int('retention_days'),
        default_step_timeout: val('default_step_timeout'), report_grace: val('report_grace'),
      };
      _twf.settingsBusy = true; wfLibRerender();
      try {
        _twf.settings = await twfFetch('/api/task-workflows/settings', { method: 'PUT', body: JSON.stringify(body) });
        showToast(_twf.settings.restart_required ? 'Saved. Restart the hive to ' + (body.enabled ? 'start' : 'stop') + ' the task workflow runner.' : 'Task workflow settings saved.');
      } catch (err) {
        showToast('Could not save task workflow settings: ' + err.message, 'error');
      } finally {
        _twf.settingsBusy = false; wfLibRerender();
      }
    }

    // ---- List ----
    function twfRenderList(owner) {
      const list = _twf.list || [];
      const rows = list.map(w => {
        const last = w.last_run ? twfState(w.last_run.status) + ` <span class="text-muted fs-xs">${esc(new Date(w.last_run.created_at).toLocaleString())}</span>` : '<span class="text-muted">never run</span>';
        const sched = w.schedule ? `<code>${esc(w.schedule.cron)}</code> <span class="text-muted">${esc(w.schedule.tz)}</span>` : '<span class="text-muted">manual</span>';
        return `<tr><td><a href="#" class="wf-key" data-action="twfOpenRuns" data-arg0="${esc(w.name)}" data-prevent="1">${esc(w.name)}</a>${w.description ? `<div class="wf-desc text-muted">${esc(w.description)}</div>` : ''}</td>` +
          `<td class="wf-num">${esc(String(w.revision))}</td><td>${w.enabled ? '<span class="wf-compiled wf-compiled-ok">enabled</span>' : '<span class="wf-compiled wf-compiled-warn">disabled</span>'}</td>` +
          `<td class="wf-num">${esc(String(w.steps))}</td><td>${sched}</td><td>${last}</td>` +
          `<td><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfOpenEditor" data-arg0="${esc(w.name)}">Edit</button></td></tr>`;
      }).join('');
      return '<div class="config-section" data-section="task-workflows">' +
        '<div class="wf-detail-head"><h3>Task workflows</h3>' +
        (owner ? '<button type="button" class="hv-btn btn-primary btn-sm" data-action="twfOpenEditor" data-arg0="">New task workflow</button>' : '') + '</div>' +
        (list.length ? `<table class="wf-table"><thead><tr><th>Name</th><th>Rev</th><th>State</th><th>Steps</th><th>Schedule</th><th>Last run</th><th></th></tr></thead><tbody>${rows}</tbody></table>` : '<p class="text-muted">No task workflows yet.</p>') +
        '</div>';
    }

    // ---- Editor ----
    async function twfOpenEditor(name) {
      _twf.view = 'edit'; _twf.name = name || ''; _twf.def = null; _twf.diags = []; _twf.error = '';
      _twf.yaml = TWF_TEMPLATE;
      if (name) {
        try {
          const d = await twfFetch('/api/task-workflows/' + encodeURIComponent(name));
          _twf.def = d.definition; _twf.yaml = d.yaml || ''; _twf.diags = d.diagnostics || [];
        } catch (err) { _twf.error = err.message; }
      }
      wfLibRerender();
    }

    function twfRenderDiags(diags) {
      if (!diags || !diags.length) return '<p class="twf-ok">No problems found.</p>';
      return '<ul class="twf-diags">' + diags.map(d => `<li class="twf-diag-${esc(d.severity)}"><strong>${esc(d.severity)}</strong> <code>${esc(d.code)}</code> ${d.subject ? `<span class="text-muted">${esc(d.subject)}</span> ` : ''}${esc(d.detail)}</li>`).join('') + '</ul>';
    }

    function twfRenderEditor(owner) {
      const enabled = _twf.def ? !!_twf.def.enabled : false;
      const locked = !owner || _twf.busy;
      return '<div class="config-section" data-section="task-workflow-editor">' +
        `<div class="wf-detail-head"><h3>${_twf.name ? 'Edit ' + esc(_twf.name) : 'New task workflow'}</h3><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfShow" data-arg0="list">← Task workflows</button></div>` +
        '<p class="text-muted fs-sm">YAML or JSON. Steps run when every <code>depends_on</code> step succeeded; parallel steps need a pool or separate agents. Values in prompts come from <code>{{params.x}}</code> and <code>{{steps.id.result}}</code>. A workflow with errors can be saved only disabled.</p>' +
        `<textarea id="twf-yaml" class="twf-yaml" spellcheck="false" ${locked ? 'readonly' : ''}>${esc(_twf.yaml)}</textarea>` +
        `<label class="config-field twf-check"><input type="checkbox" id="twf-enabled" ${enabled ? 'checked' : ''} ${locked ? 'disabled' : ''}> Enabled (may run)</label>` +
        `<div class="kc-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfValidate" ${_twf.busy ? 'disabled' : ''}>Validate</button>` +
        (owner ? `<button type="button" class="hv-btn btn-primary btn-sm" data-action="twfSave" ${locked ? 'disabled' : ''}>Save</button>` : '') +
        (owner && _twf.name ? `<button type="button" class="hv-btn btn-danger btn-sm" data-action="twfDelete" data-arg0="${esc(_twf.name)}" ${locked ? 'disabled' : ''}>Delete</button>` : '') + '</div>' +
        '<h4>Diagnostics</h4>' + twfRenderDiags(_twf.diags) + '</div>';
    }

    function twfEditorText() { const el = document.getElementById('twf-yaml'); if (el) _twf.yaml = el.value; return _twf.yaml; }

    async function twfValidate() {
      const yaml = twfEditorText();
      _twf.busy = true; wfLibRerender();
      try { const d = await twfFetch('/api/task-workflows/validate', { method: 'POST', body: JSON.stringify({ yaml }) }); _twf.diags = d.diagnostics || []; _twf.error = d.error || ''; }
      catch (err) { _twf.error = err.message; }
      finally { _twf.busy = false; wfLibRerender(); }
    }

    async function twfSave() {
      if (!twfOwner()) { showToast('Owner role is required to save a task workflow.', 'error'); return; }
      const yaml = twfEditorText();
      const en = document.getElementById('twf-enabled');
      const m = /^\s*name:\s*([a-z0-9][a-z0-9-]*)\s*$/m.exec(yaml) || /"name"\s*:\s*"([a-z0-9][a-z0-9-]*)"/.exec(yaml);
      const name = m ? m[1] : '';
      if (!name) { showToast('metadata.name is required.', 'error'); return; }
      _twf.busy = true; wfLibRerender();
      try {
        const d = await twfFetch('/api/task-workflows/' + encodeURIComponent(name), { method: 'PUT', body: JSON.stringify({ yaml, enabled: !!(en && en.checked) }) });
        _twf.def = d.definition; _twf.name = name; _twf.diags = d.diagnostics || []; _twf.error = '';
        _twf.list = null; await twfLoadList();
        showToast('Saved ' + name + ' (revision ' + d.definition.revision + ').');
      } catch (err) {
        _twf.error = err.message;
        showToast('Could not save: ' + err.message, 'error');
      } finally { _twf.busy = false; wfLibRerender(); }
    }

    async function twfDelete(name) {
      const ok = await hiveConfirm({ title: 'Delete ' + name + '?', message: 'The workflow and its run-trigger tokens are removed. Past runs stay until retention prunes them.', confirmLabel: 'Delete' });
      if (!ok) return;
      try { await twfFetch('/api/task-workflows/' + encodeURIComponent(name), { method: 'DELETE' }); _twf.list = null; await twfLoadList(); twfShow('list'); showToast('Deleted ' + name + '.'); }
      catch (err) { showToast('Could not delete: ' + err.message, 'error'); }
    }

    function twfShow(view) { _twf.view = view; _twf.error = ''; _twf.newToken = ''; if (view === 'list') { _twf.list = null; twfLoadList().then(wfLibRerender); } wfLibRerender(); }

    // ---- Runs ----
    async function twfOpenRuns(name) {
      _twf.view = 'runs'; _twf.name = name; _twf.error = ''; _twf.newToken = '';
      try {
        const [d, r] = await Promise.all([twfFetch('/api/task-workflows/' + encodeURIComponent(name)), twfFetch('/api/task-workflows/' + encodeURIComponent(name) + '/runs')]);
        _twf.def = d.definition; _twf.runs = r.runs || [];
        _twf.tokens = [];
        if (twfOwner() && _twf.settings && _twf.settings.effective && _twf.settings.effective.trigger_tokens_enabled) {
          try { const t = await twfFetch('/api/task-workflows/' + encodeURIComponent(name) + '/tokens'); _twf.tokens = t.tokens || []; } catch (_) { _twf.tokens = []; }
        }
      } catch (err) { _twf.error = err.message; }
      wfLibRerender();
    }

    function twfRenderRuns(owner) {
      const d = _twf.def;
      const params = (d && d.workflow && d.workflow.spec && d.workflow.spec.params) || [];
      const paramInputs = params.map(p => `<label class="config-field">${esc(p.name)}${p.required ? ' *' : ''}<input type="text" class="twf-param" data-param="${esc(p.name)}" placeholder="${esc(p.default || '')}" title="${esc(p.description || '')}"></label>`).join('');
      const rows = (_twf.runs || []).map(r => `<tr><td><a href="#" class="wf-key" data-action="twfOpenRun" data-arg0="${esc(r.id)}" data-prevent="1">${esc(r.id)}</a></td><td>${twfState(r.status)}</td><td>${esc(r.trigger && r.trigger.kind || '')}${r.trigger && r.trigger.by ? ' <span class="text-muted">' + esc(r.trigger.by) + '</span>' : ''}</td><td>${esc(new Date(r.created_at).toLocaleString())}</td><td class="wf-num">${esc(twfDuration(r.created_at, r.finished_at))}</td></tr>`).join('');
      return '<div class="config-section" data-section="task-workflow-runs">' +
        `<div class="wf-detail-head"><h3>${esc(_twf.name)}: runs</h3><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfShow" data-arg0="list">← Task workflows</button></div>` +
        (owner && d && d.enabled ? `<div class="twf-run-form">${paramInputs}<div class="kc-actions"><button type="button" class="hv-btn btn-primary btn-sm" data-action="twfStartRun" ${_twf.busy ? 'disabled' : ''}>Run now</button></div></div>` : (d && !d.enabled ? '<p class="text-muted">This workflow is disabled; enable it in the editor to run it.</p>' : '')) +
        (rows ? `<table class="wf-table"><thead><tr><th>Run</th><th>Status</th><th>Trigger</th><th>Started</th><th>Duration</th></tr></thead><tbody>${rows}</tbody></table>` : '<p class="text-muted">No runs yet.</p>') +
        (owner ? twfRenderTokens() : '') + '</div>';
    }

    function twfRenderTokens() {
      const st = _twf.settings && _twf.settings.effective;
      if (!st || !st.trigger_tokens_enabled) return '';
      const fresh = _twf.newToken ? `<div class="twf-token-new"><p><strong>Copy this token now; it is shown once.</strong></p><code class="twf-token-secret">${esc(_twf.newToken)}</code><p class="text-muted fs-sm">POST /api/task-workflows/hooks/${esc(_twf.name)}/runs with <code>Authorization: Bearer &lt;token&gt;</code> and <code>{"params":{...}}</code>.</p></div>` : '';
      const rows = (_twf.tokens || []).map(t => `<tr><td>${esc(t.name)}</td><td><code>${esc(t.id)}</code></td><td>${esc(new Date(t.created_at).toLocaleDateString())}</td><td>${t.expires_at ? esc(new Date(t.expires_at).toLocaleDateString()) : 'never'}</td><td>${t.revoked_at ? 'revoked' : esc(String(t.uses)) + ' uses'}</td><td>${t.revoked_at ? '' : `<button type="button" class="hv-btn btn-danger btn-sm" data-action="twfRevokeToken" data-arg0="${esc(t.id)}">Revoke</button>`}</td></tr>`).join('');
      return '<h4>Run-trigger tokens</h4><p class="text-muted fs-sm">A token lets an external scheduler start runs of this one workflow and read their status, nothing else. Hive keeps only its hash; every use is audited.</p>' + fresh +
        (rows ? `<table class="wf-table"><thead><tr><th>Name</th><th>ID</th><th>Created</th><th>Expires</th><th>Use</th><th></th></tr></thead><tbody>${rows}</tbody></table>` : '') +
        '<div class="twf-run-form"><label class="config-field">Token name<input type="text" id="twf-token-name" placeholder="ci-nightly"></label><label class="config-field">Expires after (days, 0 = never)<input type="number" min="0" max="366" id="twf-token-ttl" value="90"></label>' +
        '<div class="kc-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfCreateToken">Create token</button></div></div>';
    }

    async function twfStartRun() {
      const params = {};
      document.querySelectorAll('.twf-param').forEach(el => { if (el.value.trim() !== '') params[el.getAttribute('data-param')] = el.value; });
      _twf.busy = true; wfLibRerender();
      try {
        const d = await twfFetch('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/runs', { method: 'POST', body: JSON.stringify({ params }) });
        showToast('Started run ' + d.run_id + '.');
        await twfOpenRun(d.run_id);
      } catch (err) { showToast('Could not start the run: ' + err.message, 'error'); }
      finally { _twf.busy = false; wfLibRerender(); }
    }

    async function twfCreateToken() {
      const name = (document.getElementById('twf-token-name') || {}).value || '';
      const ttl = parseInt((document.getElementById('twf-token-ttl') || {}).value || '0', 10) || 0;
      try {
        const d = await twfFetch('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/tokens', { method: 'POST', body: JSON.stringify({ name, ttl_days: ttl }) });
        const keep = d.token;
        await twfOpenRuns(_twf.name);
        _twf.newToken = keep;
        wfLibRerender();
      } catch (err) { showToast('Could not create the token: ' + err.message, 'error'); }
    }

    async function twfRevokeToken(id) {
      const ok = await hiveConfirm({ title: 'Revoke token ' + id + '?', message: 'Any scheduler using it is refused from now on.', confirmLabel: 'Revoke' });
      if (!ok) return;
      try { await twfFetch('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/tokens/' + encodeURIComponent(id), { method: 'DELETE' }); await twfOpenRuns(_twf.name); showToast('Token revoked.'); }
      catch (err) { showToast('Could not revoke: ' + err.message, 'error'); }
    }

    // ---- Run detail ----
    async function twfOpenRun(id) {
      _twf.view = 'run'; _twf.error = '';
      try { const d = await twfFetch('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/runs/' + encodeURIComponent(id)); _twf.run = d.run; }
      catch (err) { _twf.error = err.message; }
      wfLibRerender();
    }

    // twfLevels groups step ids by topological level, for the DAG columns.
    function twfLevels(steps) {
      const level = {};
      const byId = {};
      steps.forEach(s => { byId[s.id] = s; });
      const visit = (id, seen) => {
        if (level[id] !== undefined) return level[id];
        if (seen[id]) return 0;
        seen[id] = true;
        const deps = (byId[id] && byId[id].depends_on) || [];
        level[id] = deps.length ? 1 + Math.max.apply(null, deps.map(d => byId[d] ? visit(d, seen) : 0)) : 0;
        return level[id];
      };
      steps.forEach(s => visit(s.id, {}));
      const cols = [];
      steps.forEach(s => { const l = level[s.id] || 0; (cols[l] = cols[l] || []).push(s); });
      return cols.filter(Boolean);
    }

    function twfRenderRun(owner) {
      const r = _twf.run;
      if (!r) return '<div class="config-section"><p class="text-muted">Loading run…</p></div>';
      const specSteps = (r.spec && r.spec.spec && r.spec.spec.steps) || [];
      const state = {};
      (r.steps || []).forEach(s => { state[s.id] = s; });
      const active = ['pending', 'running', 'paused'].indexOf(r.status) >= 0;
      const cols = twfLevels(specSteps).map((col, i) => '<div class="twf-col"><div class="twf-col-head">stage ' + (i + 1) + '</div>' + col.map(sp => {
        const s = state[sp.id] || { status: 'pending', attempts: [] };
        const attempts = (s.attempts || []).map(a => `<li><span class="text-muted">#${esc(String(a.n))}</span> <a href="${esc(kickHistoryUrl(a.agent))}" target="_blank" rel="noopener" data-action="openAuthenticatedLink" title="Past kicks of ${esc(a.agent)}">${esc(a.agent)}</a> ${twfState(a.status)} <span class="text-muted">${esc(twfDuration(a.kicked_at || a.dispatched_at, a.finished_at))}</span>${a.reason ? ` <span class="text-muted">${esc(a.reason)}</span>` : ''}</li>`).join('');
        const deps = sp.depends_on && sp.depends_on.length ? `<div class="text-muted fs-xs">after ${esc(sp.depends_on.join(', '))}</div>` : '';
        const approve = owner && s.status === 'awaiting-approval' && active ? `<button type="button" class="hv-btn btn-primary btn-sm" data-action="twfApprove" data-arg0="${esc(sp.id)}">Approve</button>` : '';
        const result = s.result ? `<details class="twf-result"><summary>result${s.result_truncated ? ' (truncated)' : ''}</summary><pre>${esc(s.result)}</pre></details>` : '';
        return `<div class="twf-node twf-node-${esc(s.status)}"><div class="twf-node-head"><strong>${esc(sp.id)}</strong> ${twfState(s.status)}</div>${deps}${s.reason ? `<div class="text-muted fs-xs">${esc(s.reason)}</div>` : ''}${attempts ? `<ul class="twf-attempts">${attempts}</ul>` : ''}${result}${approve}</div>`;
      }).join('') + '</div>').join('');
      const params = Object.keys(r.params || {}).map(k => `<code>${esc(k)}=${esc(r.params[k])}</code>`).join(' ');
      return '<div class="config-section" data-section="task-workflow-run">' +
        `<div class="wf-detail-head"><h3>${esc(r.workflow)} · ${esc(r.id)}</h3><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfOpenRuns" data-arg0="${esc(r.workflow)}">← Runs</button></div>` +
        `<dl class="wf-facts"><dt>Status</dt><dd>${twfState(r.status)}${r.paused_reason ? ' <span class="text-muted">' + esc(r.paused_reason) + '</span>' : ''}${r.reason ? ' <span class="text-muted">' + esc(r.reason) + '</span>' : ''}</dd>` +
        `<dt>Trigger</dt><dd>${esc(r.trigger && r.trigger.kind || '')} ${esc(r.trigger && r.trigger.by || '')}</dd><dt>Params</dt><dd>${params || '<span class="text-muted">none</span>'}</dd>` +
        `<dt>Duration</dt><dd>${esc(twfDuration(r.started_at || r.created_at, r.finished_at))}</dd><dt>Spec revision</dt><dd>${esc(String(r.revision))}</dd></dl>` +
        `<div class="kc-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-action="twfOpenRun" data-arg0="${esc(r.id)}">Refresh</button>` +
        (owner && active ? `<button type="button" class="hv-btn btn-danger btn-sm" data-action="twfCancel" data-arg0="${esc(r.id)}">Cancel run</button>` : '') +
        (owner && !active ? `<button type="button" class="hv-btn btn-primary btn-sm" data-action="twfRerun" data-arg0="${esc(r.id)}">Re-run</button>` : '') + '</div>' +
        `<div class="twf-dag">${cols}</div></div>`;
    }

    async function twfRunAction(path, done) {
      try { const d = await twfFetch(path, { method: 'POST' }); showToast(done); return d; }
      catch (err) { showToast(err.message, 'error'); return null; }
    }

    async function twfCancel(id) {
      const ok = await hiveConfirm({ title: 'Cancel run ' + id + '?', message: 'No new step starts. Agents already working on a step are not interrupted.', confirmLabel: 'Cancel run' });
      if (!ok) return;
      await twfRunAction('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/runs/' + encodeURIComponent(id) + '/cancel', 'Run cancelled.');
      await twfOpenRun(id);
    }

    async function twfRerun(id) {
      const d = await twfRunAction('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/runs/' + encodeURIComponent(id) + '/rerun', 'Started a new run with the same params.');
      if (d && d.run_id) await twfOpenRun(d.run_id);
    }

    async function twfApprove(step) {
      const id = _twf.run && _twf.run.id;
      if (!id) return;
      await twfRunAction('/api/task-workflows/' + encodeURIComponent(_twf.name) + '/runs/' + encodeURIComponent(id) + '/steps/' + encodeURIComponent(step) + '/approve', 'Step ' + step + ' approved.');
      await twfOpenRun(id);
    }
