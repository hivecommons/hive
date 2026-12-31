    // Workflow-model bindings (hivecommons/hive#17620, RFC phase 2).
    //
    // Each repo row on Settings → Repos carries a "Workflow" select: hive-default
    // (the built-in lifecycle every unbound repo follows) or any compiled model
    // from the library. Binding persists immediately through
    // PUT /api/workflows/bindings (owner-only, audited) — it is not part of the
    // tab's Save button, because a binding is validated server-side against the
    // store (the model must exist and compile) and the tracker picks the new
    // columns up on its next poll.
    const WORKFLOW_DEFAULT_KEY = 'hive-default@1';
    const _workflowState = { loaded: false, loading: null, enabled: false, workflows: [], bindings: [], dispatch: [], agents: [], retry: null };

    function workflowKey(name, version) { return (name || '') + '@' + (version || ''); }

    function loadWorkflowLibrary(onDone, options) {
      const pending = _workflowState.loading;
      if (pending) {
        // An earlier request may have read the library before the write completed.
        return options?.afterWrite ? pending.then(() => loadWorkflowLibrary(onDone)) : pending;
      }
      _workflowState.loading = fetchWorkflowLibrary().finally(() => { _workflowState.loading = null; });
      return _workflowState.loading.then(onDone);
    }

    async function fetchWorkflowLibrary() {
      try {
        const res = await fetch('/api/workflows', { headers: _inceptionAuthHeaders() });
        if (res.status === 503) { _workflowState.loaded = true; _workflowState.workflows = []; return; }
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _workflowState.workflows = Array.isArray(data.workflows) ? data.workflows : [];
        _workflowState.bindings = Array.isArray(data.bindings) ? data.bindings : [];
        _workflowState.enabled = !!data.enabled;
        workflowDispatchApply(data);
        _workflowState.loaded = true;
      } catch (err) {
        _workflowState.loaded = true;
        showToast('Could not load the workflow library: ' + err.message, 'error');
      }
    }

    function workflowBindingFor(repo) {
      const want = String(repo || '').toLowerCase();
      const org = String((_configState.data && _configState.data.org) || '').toLowerCase();
      return _workflowState.bindings.find(b => {
        const r = String(b.repo || '').toLowerCase();
        return r === want || (org && (r === org + '/' + want || want === org + '/' + r));
      }) || null;
    }

    // renderRepoWorkflowRow returns the per-repo select, or '' when the hive
    // has no workflow store (the row simply does not appear; nothing else on
    // the tab changes).
    function renderRepoWorkflowRow(repo) {
      if (!_workflowState.loaded) {
        loadWorkflowLibrary(() => { if (_configState.tab === 'Repos') renderConfigTab('Repos'); });
        return '';
      }
      if (!_workflowState.workflows.length) return '';
      const bound = workflowBindingFor(repo);
      const current = bound ? workflowKey(bound.name, bound.version) : WORKFLOW_DEFAULT_KEY;
      const locked = !dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const options = _workflowState.workflows.map(w => {
        const key = workflowKey(w.name, w.version);
        const compiled = w.compiled !== false;
        // The label is the key alone: the description can run to hundreds
        // of characters and would widen the select past the dialog
        // (hivecommons/hive#19744); it stays available on hover.
        const label = key + (compiled ? '' : ' (draft, does not compile)');
        const desc = w.description ? ` title="${esc(w.description)}"` : '';
        return `<option value="${esc(key)}"${desc} ${key === current ? 'selected' : ''} ${compiled ? '' : 'disabled'}>${esc(label)}</option>`;
      }).join('');
      const flag = _workflowState.enabled || !bound
        ? ''
        : '<span class="rt-inherit wf-derivation-off" title="workflow.enabled is off, the hive-wide emergency stop: the binding is recorded and the monitor shows the model\'s columns. Stage derivation still runs the built-in engine. Turn on &quot;Derive stages from bound models&quot; on Settings → Workflows to lift the stop.">columns only — turn on derivation in Workflows (emergency stop is on)</span>';
      return `<div class="config-list-item ld-sub" data-wf-repo="${esc(repo)}"><label class="rt-check wf-repo-binding" title="Which workflow model this repository follows (hivecommons/hive#17620). hive-default is the built-in lifecycle. A custom model changes the monitor's columns. When workflow.enabled is on, it also changes how stages are derived.">Workflow <select class="wf-repo-select" ${locked ? 'disabled' : ''} data-change-action="setRepoWorkflow" data-arg0="${esc(repo)}" data-arg-types="s,v">${options}</select></label>${flag}${bound ? `<span class="rt-inherit" title="Bound to ${esc(current)}">bound</span>` : '<span class="rt-inherit">default</span>'}</div>${bound ? renderRepoWorkflowProfileRows(repo, workflowDispatchProfilesFor(bound, _workflowState.dispatch), _workflowState.agents, locked) : ''}${bound && workflowRetryRowRepo(_workflowState.bindings, _workflowState.dispatch) === bound.repo ? renderWorkflowHandoffRetryRow(_workflowState.retry, locked) : ''}${bound && _workflowState.bindings[0] && _workflowState.bindings[0].repo === bound.repo ? renderWorkflowStickyLabelRow(_workflowState.stickyLabelRemoval !== false, locked) : ''}`;
    }

    // Which hive agent fills each profile the bound model hands items to
    // (hivecommons/hive#18690). GET /api/workflows and the pin's own
    // response carry `dispatch` (one entry per bound repository and
    // profile: the resolved agent, how it was resolved, the pin, or the
    // problem when nothing fills it, `candidates` saying which agents may
    // do the profile's work, `not_started` listing the hand-offs an agent
    // declined) and `agents` (who can be pinned).
    function workflowDispatchApply(data) {
      _workflowState.dispatch = Array.isArray(data && data.dispatch) ? data.dispatch : [];
      if (data && Array.isArray(data.agents)) _workflowState.agents = data.agents;
      if (data && data.handoff_retry) _workflowState.retry = data.handoff_retry;
      if (data && typeof data.sticky_label_removal === 'boolean') _workflowState.stickyLabelRemoval = data.sticky_label_removal;
    }

    // Sticky label removal (workflow.sticky_label_removal, hivecommons/hive#20979):
    // a whose-turn label a person removes stays off until the item's state
    // changes or a new commit lands, whichever happens first. Applies to every
    // workflow repository.
    function renderWorkflowStickyLabelRow(on, locked) {
      const tip = 'When someone removes a whose-turn label the workflow model put on an item, the hive leaves it off. It stays off until the item\'s workflow state changes or a new commit is pushed, whichever happens first. The hive then works the label out again. Off: the hive puts a removed label back on its next pass. Stage labels (stage/*) and gates are not affected.';
      return `<div class="config-list-item ld-sub wf-sticky-labels" data-wf-sticky-labels="${on ? 'on' : 'off'}"><label class="rt-check" title="${esc(tip)}"><input type="checkbox" ${on ? 'checked' : ''} ${locked ? 'disabled' : ''} data-change-action="setWorkflowStickyLabelRemoval" data-arg-types="c"> Keep a label a person removed off until the state changes or a new commit lands, whichever comes first ${yamlHint('workflow.sticky_label_removal')}</label></div>`;
    }

    // Saves the switch through PUT /api/workflows/sticky-label-removal
    // (owner-only, audited, applied live).
    async function setWorkflowStickyLabelRemoval(enabled) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) {
        showToast('Owner role is required to change sticky label removal.', 'error');
        renderConfigTab('Repos');
        return;
      }
      try {
        const res = await fetch('/api/workflows/sticky-label-removal', { method: 'PUT', headers: _inceptionAuthHeaders(), body: JSON.stringify({ enabled: !!enabled }) });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _workflowState.stickyLabelRemoval = !!data.sticky_label_removal;
        showToast(_workflowState.stickyLabelRemoval ? 'Removed labels now stay off until the state changes or a new commit lands, whichever comes first' : 'The hive will put a removed label back');
      } catch (err) {
        showToast('Failed to save sticky label removal: ' + err.message, 'error');
      }
      renderConfigTab('Repos');
    }

    // Hand-off retries (workflow.dispatch.handoff_retry, hivecommons/hive#20877)
    // are hive-wide, so the row is shown once: under the profiles of the
    // first bound repository whose model hands items to a profile. Pure.
    function workflowRetryRowRepo(bindings, dispatch) {
      for (const b of (bindings || [])) {
        if (workflowDispatchProfilesFor(b, dispatch).length) return b.repo;
      }
      return '';
    }

    // Pure: the hand-off retry row. retry is GET /api/workflows
    // `handoff_retry`: the configured values (0 = default), `effective`,
    // `defaults` and `limits`, durations in seconds; the row edits the waits
    // in minutes.
    function renderWorkflowHandoffRetryRow(retry, locked) {
      if (!retry) return '';
      const def = retry.defaults || {};
      const lim = retry.limits || {};
      const eff = retry.effective || {};
      const mins = s => (s ? String(Math.round(Number(s) / 60)) : '');
      const field = (key, label, value, placeholder, max, yaml) =>
        `<label class="rt-check">${esc(label)} <input type="number" class="wf-retry-input" min="0" max="${esc(String(max || ''))}" step="1" value="${esc(value)}" placeholder="${esc(placeholder)}" ${locked ? 'disabled' : ''} data-change-action="setWorkflowHandoffRetry" data-arg0="${esc(key)}" data-arg-types="s,v"> ${yamlHint(yaml)}</label>`;
      const tip = 'When a hand-off is not started, the hive hands the item to another agent that may do the work. When no other agent qualifies, it goes back to the same agent after a wait. The wait doubles every attempt. It never retries while the agent is paused. It never retries while the item carries a hold or needs-human label. After the last attempt it labels the item needs-human with one comment and stops. Send to the profile on the item\'s row starts the count over. Empty uses the default.';
      return `<div class="config-list-item ld-sub wf-handoff-retry" data-wf-handoff-retry="1"><span class="rt-inherit">Hand-off retries (every workflow repository) ${settingHelpMark('design/workflow-models', 'hand-off-retries', 'Hand-off retries', esc(tip))}</span>` +
        field('max_attempts', 'Attempts in all', retry.max_attempts ? String(retry.max_attempts) : '', String(def.max_attempts || ''), lim.max_attempts, 'workflow.dispatch.handoff_retry.max_attempts') +
        field('cooldown_s', 'First wait (minutes)', mins(retry.cooldown_s), mins(def.cooldown_s), Math.floor(Number(lim.cooldown_s || 0) / 60), 'workflow.dispatch.handoff_retry.cooldown_s') +
        field('max_cooldown_s', 'Longest wait (minutes)', mins(retry.max_cooldown_s), mins(def.max_cooldown_s), Math.floor(Number(lim.max_cooldown_s || 0) / 60), 'workflow.dispatch.handoff_retry.max_cooldown_s') +
        `<span class="rt-inherit" data-wf-retry-effective="1">in effect: ${esc(String(eff.max_attempts || ''))} attempts, first wait ${esc(mins(eff.cooldown_s))} min, longest ${esc(mins(eff.max_cooldown_s))} min</span></div>`;
    }

    // Saves one hand-off retry field through PUT /api/workflows/dispatch/retry
    // (owner-only, audited). Waits are typed in minutes and stored in seconds;
    // an empty field goes back to the default.
    async function setWorkflowHandoffRetry(field, value) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) {
        showToast('Owner role is required to change hand-off retries.', 'error');
        renderConfigTab('Repos');
        return;
      }
      const cur = _workflowState.retry || {};
      const body = { max_attempts: Number(cur.max_attempts || 0), cooldown_s: Number(cur.cooldown_s || 0), max_cooldown_s: Number(cur.max_cooldown_s || 0) };
      const n = String(value || '').trim() === '' ? 0 : Math.max(0, Math.floor(Number(value)));
      if (!Number.isFinite(n)) { showToast('Enter a whole number, or leave it empty for the default.', 'error'); renderConfigTab('Repos'); return; }
      body[field] = field === 'max_attempts' ? n : n * 60;
      try {
        const res = await fetch('/api/workflows/dispatch/retry', { method: 'PUT', headers: _inceptionAuthHeaders(), body: JSON.stringify(body) });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        workflowDispatchApply(await res.json());
        showToast('Hand-off retries saved');
      } catch (err) {
        showToast('Failed to save hand-off retries: ' + err.message, 'error');
      }
      renderConfigTab('Repos');
    }

    // Pure: the dispatch entries of one binding.
    function workflowDispatchProfilesFor(bound, dispatch) {
      const want = String((bound && bound.repo) || '').toLowerCase();
      return (dispatch || []).filter(d => d && d.profile && String(d.repo || '').toLowerCase() === want);
    }

    const WORKFLOW_DISPATCH_SOURCE_WORD = { named: 'the agent named after the profile', role: 'the first writer, docs or feature agent', fallback: 'the hive\'s standard agent for this kind of work' };

    // Pure: what one profile's row says — the option list of its picker
    // (the default first, then every agent that can be pinned, plus a pin
    // that no longer names an enabled agent so it stays visible), the
    // warning when nothing fills the profile, and the hand-offs an agent
    // declined or did not act on. An agent whose mode does not let it do
    // what the profile needs (`candidates`, hivecommons/hive#18749) is
    // listed but cannot be picked, with the reason on hover.
    function workflowDispatchProfileView(d, agents) {
      const pinned = String(d.pinned || '');
      const agent = String(d.agent || '');
      const auto = pinned ? 'Automatic' : (agent ? 'Automatic (' + agent + ')' : 'Automatic (none available)');
      const options = [{ value: '', label: auto, selected: !pinned }];
      const names = (agents || []).map(String);
      const cand = {};
      for (const c of (Array.isArray(d.candidates) ? d.candidates : [])) if (c && c.agent) cand[String(c.agent)] = c;
      if (pinned && names.indexOf(pinned) < 0) options.push({ value: pinned, label: pinned + ' (not an enabled agent)', selected: true });
      for (const n of names) {
        const c = cand[n];
        const unfit = !!c && c.qualifies === false;
        const mode = c && c.mode ? String(c.mode) : '';
        options.push({ value: n, label: unfit ? n + ' (' + (mode || 'not allowed') + ', cannot do this)' : n, selected: n === pinned, disabled: unfit && n !== pinned, title: unfit ? n + ' ' + String(c.reason || 'may not do what this profile needs') : '' });
      }
      const warning = d.problem ? 'Not handed off: ' + d.problem + '. Items in this profile\'s states wait until an agent that may do the work is picked.' : '';
      const how = pinned ? 'pinned' : (WORKFLOW_DISPATCH_SOURCE_WORD[String(d.source || '')] || '');
      const note = warning ? '' : (agent ? 'handed to ' + agent + (how ? ' (' + how + ')' : '') : '') + (d.disabled ? ' · automatic hand-off off, manual send only' : '');
      const stalled = (Array.isArray(d.not_started) ? d.not_started : []).map(h => workflowHandoffNote(h, d.profile));
      return { profile: String(d.profile), workflow: String(d.workflow || ''), options, warning, note, stalled };
    }

    function renderRepoWorkflowProfileRows(repo, profiles, agents, locked) {
      return (profiles || []).map(d => {
        const v = workflowDispatchProfileView(d, agents);
        const opts = v.options.map(o => `<option value="${esc(o.value)}" ${o.selected ? 'selected' : ''} ${o.disabled ? 'disabled' : ''}${o.title ? ` title="${esc(o.title)}"` : ''}>${esc(o.label)}</option>`).join('');
        const key = v.workflow ? v.workflow + '/' + v.profile : v.profile;
        const tip = `Which hive agent the ${v.profile} profile of this workflow is handed to (workflow.dispatch.profiles.${key}.agent). The key is scoped to the workflow. Another workflow with a profile of the same name keeps its own pick. Automatic picks an agent named after the profile. Then it tries a writer, docs or feature agent. Then it tries the hive\'s standard agent for the work. It only ever picks an agent whose mode lets it do what the profile needs.`;
        const msg = v.warning
          ? `<span class="rt-inherit wf-dispatch-gap" role="alert">${esc(v.warning)}</span>`
          : (v.note ? `<span class="rt-inherit">${esc(v.note)}</span>` : '');
        const stalled = v.stalled.map(line => `<span class="rt-inherit wf-dispatch-gap" data-wf-stalled="1" role="alert">${esc(line)}</span>`).join('');
        return `<div class="config-list-item ld-sub wf-dispatch-profile" data-wf-profile="${esc(v.profile)}"><label class="rt-check" title="${esc(tip)}">${esc(v.profile)} agent <select ${locked ? 'disabled' : ''} data-change-action="setWorkflowProfileAgent" data-arg0="${esc(v.workflow)}" data-arg1="${esc(v.profile)}" data-arg-types="s,s,v">${opts}</select></label>${msg}${stalled}</div>`;
      }).join('');
    }

    // Pins (or, with '', unpins) the agent a profile is handed to through
    // PUT /api/workflows/dispatch/profiles (owner-only, audited). The pin is
    // scoped to the workflow the row names, so two workflows with a profile
    // of the same name keep their own picks. Like the binding it persists
    // immediately; the next scheduler pass uses it.
    async function setWorkflowProfileAgent(workflow, profile, value) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) {
        showToast('Owner role is required to pick a workflow agent.', 'error');
        renderConfigTab('Repos');
        return;
      }
      const agent = String(value || '');
      try {
        const res = await fetch('/api/workflows/dispatch/profiles', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ workflow: workflow, profile: profile, agent: agent }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        workflowDispatchApply(await res.json());
        showToast(agent ? `${profile} is now handed to ${agent}` : `${profile} is back on the automatic pick`);
      } catch (err) {
        showToast('Failed to pick the workflow agent: ' + err.message, 'error');
      }
      renderConfigTab('Repos');
    }

    async function setRepoWorkflow(repo, value) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) {
        showToast('Owner role is required to bind a workflow.', 'error');
        renderConfigTab('Repos');
        return;
      }
      const key = String(value || '');
      const body = { repo: repo };
      if (key && key !== WORKFLOW_DEFAULT_KEY) {
        const at = key.lastIndexOf('@');
        body.name = key.slice(0, at);
        body.version = key.slice(at + 1);
      }
      try {
        const res = await fetch('/api/workflows/bindings', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(body),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _workflowState.bindings = Array.isArray(data.bindings) ? data.bindings : [];
        if (Array.isArray(data.dispatch)) workflowDispatchApply(data);
        showToast(body.name ? `${repo} now follows ${key}` : `${repo} back on hive-default`);
      } catch (err) {
        showToast('Failed to bind workflow: ' + err.message, 'error');
      }
      renderConfigTab('Repos');
    }
