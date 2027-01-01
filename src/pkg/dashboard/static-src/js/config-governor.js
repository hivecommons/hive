    // ── Governor Tab Renderers ──
    function renderGovGeneral() {
      const currentId = (window._lastStatus || {}).hiveId || '';
      // Hive ID edit lock (#7247). The server decides; the browser cannot tell
      // whether this hive is hub-managed. Default to LOCKED when the field is
      // absent so an older spoke that predates this flag fails safe (offering
      // an edit that always 409s is worse than hiding an available one).
      const hiveIdEditable = (window._lastStatus || {}).hiveIdEditable !== false;
      const hiveIdLockReason = (window._lastStatus || {}).hiveIdLockReason || '';
      const currentACMMLevel = (window._lastStatus || {}).acmmLevel || 0;
      const attrib = (_configState.data || {}).attribution || {};
      const genAdv = (_configState.data || {}).general_advanced || {};
      const attribOn = genAdv.attribution_trailer !== undefined ? genAdv.attribution_trailer !== false : attrib.attributionTrailer !== false; // default on
      const plainFooterOn = genAdv.plain_text_agent_footer === true; // default off
      const evalInterval = genAdv.eval_interval_s || 0;
      const explainMode = genAdv.explain_mode || '';
      const descriptionOwner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      return `
        <h3 style="margin:var(--sp-0) var(--sp-0) var(--sp-2);font-size:0.9rem;color:var(--text)">Governor</h3>
        <p style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:14px">The basics of this hive. Everything else is in the tabs above.</p>
        <div class="config-field">
          <label>Hive ID ${settingHelpMark('settings', 'general', 'Hive ID', `This hive's own name. It never changes on its own. Agent instructions can use it as \${HIVE_ID}.`)}</label>
          <div style="display:flex;gap:var(--sp-4);align-items:center">
            <input type="text" id="cfg-hive-id" value="${esc(currentId)}" placeholder="hive-xxxxxxxx" style="flex:1" ${hiveIdEditable ? '' : 'readonly disabled'} data-input-action="markDirty" data-arg0="general" data-arg1="hiveId" data-arg-types="s,s,v">
            ${hiveIdEditable ? '<button class="hv-btn btn-primary btn-sm" data-action="saveHiveId">Save</button>' : '<span class="muted-xs" style="white-space:nowrap">&#128274; Hub-managed</span>'}
          </div>
          <span style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">${hiveIdEditable ? 'Format: hive-adjective-noun (e.g. hive-bold-hawk). Lowercase letters, digits and hyphens only. Changes take effect immediately.' : esc(hiveIdLockReason)}</span>
        </div>
        <div class="config-field" data-setting-key="project.description">
          <label for="cfg-hive-description">Description ${yamlHint('project.description')} ${settingHelpMark('settings', 'general', 'Description', `One line that tells people what this hive works on. It is shown next to the hive's name in the public list. At most 200 characters, no links. Leave it empty to show nothing. Only the owner can change it.`)}</label>
          <div class="cfg-desc-row">
            <input type="text" id="cfg-hive-description" value="${esc(genAdv.description || '')}" maxlength="200" placeholder="What this hive works on" ${descriptionOwner ? '' : 'readonly disabled'}>
            ${descriptionOwner ? '<button class="hv-btn btn-primary btn-sm" data-ux-tier="beginner" data-action="saveHiveDescription">Save</button>' : '<span class="cfg-desc-owner-note">&#128274; Owner only</span>'}
          </div>
          <span id="cfg-hive-description-error" class="cfg-desc-error" role="alert" hidden></span>
        </div>
        <div class="config-field" data-setting-key="acmm_level">
          <label>Maturity Level ${settingHelpMark('agent-configuration', 'acmm-levels-agent-rosters-as-packs', 'Maturity Level', `How much Hive may do without asking you. At L1 agents only give advice. At L6 they also merge changes on their own. ACMM stands for AI Codebase Maturity Model.`)}</label>
          <div style="display:flex;gap:10px;align-items:center">
            <span style="display:inline-block;padding:3px 12px;border-radius:var(--r-pill);font-size:var(--fs-sm);font-weight:700;background:color-mix(in srgb, var(--amber) 14%, transparent);border:1px solid color-mix(in srgb, var(--amber) 45%, transparent);color:var(--amber)">${currentACMMLevel > 0 ? acmmLevelLabel(currentACMMLevel) : 'Not set'}</span>
            <button class="hv-btn btn-secondary btn" data-action="gh41" title="Open the ACMM maturity level selector">Change&hellip;</button>
          </div>
          <span style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">Each level comes with its own set of agents. Press Change&hellip; to compare the levels.</span>
          <div class="mt-4">${securityPostureStripHtml()}</div>
        </div>
        <div class="config-field" style="margin-top:14px">
          <label>Eval interval (seconds) ${yamlHint('governor.eval_interval_s')} ${settingHelpMark('settings', 'general', 'Eval interval (seconds)', `How often Hive looks for new work and starts agents, in seconds. The default is 300 (5 minutes). A lower number reacts faster but uses more of your GitHub API limit.`)}</label>
          <input type="number" min="10" max="86400" value="${evalInterval || ''}" placeholder="300" data-change-action="gh70" style="width:140px">
          <span style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">Applies from the next eval cycle.</span>
        </div>
        ${renderGovApiBudgetPacing(genAdv)}
        <div class="config-field" style="margin-top:14px">
          <label>Default explain mode ${yamlHint('governor.explain_mode')} ${settingHelpMark('agent-configuration', 'fleet-wide-default', 'Default explain mode', `Asks agents to write down why they do each step, on lines that start with EXPLAIN:. This costs extra tokens every time an agent runs, so turn it on only to find out what went wrong. An agent with its own Explain Mode setting keeps it. This setting wins over the HIVE_EXPLAIN_MODE environment variable.`)}</label>
          <select data-change-action="gh75" style="width:320px">
            ${HIVE_EXPLAIN_MODES.map(m => `<option value="${m.value}" ${explainMode === m.value ? 'selected' : ''}>${esc(m.label)}</option>`).join('')}
          </select>
          <span id="gov-explain-default-note" style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">${explainDefaultNoteHtml(genAdv)}</span>
        </div>
        <div class="config-toggle" style="margin-top:14px">
          <div class="config-toggle-switch ${attribOn ? 'on' : ''}" data-action="toggleAttributionTrailer" data-arg-types="t"></div>
          <span class="config-toggle-label">Show attribution trailer on PRs/issues ${settingHelpMark('settings', 'general', 'Show attribution trailer on PRs/issues', `Adds a line to each PR and issue an agent creates, saying which agent and which AI model wrote it. The audit log always records this, even when the line is off. One setting for all agents.`)}</span>
        </div>
        ${renderGovWriteForFloorTier(genAdv)}
        <div class="config-toggle mt-5" data-setting-key="project.plain_text_agent_footer">
          <div class="config-toggle-switch ${plainFooterOn ? 'on' : ''}" data-action="togglePlainTextAgentFooter" data-arg-types="t"></div>
          <span class="config-toggle-label">Plain-text agent footer (no emoji) ${yamlHint('project.plain_text_agent_footer')} ${settingHelpMark('settings', 'general', 'Plain-text agent footer (no emoji)', `Write the footer on agent comments, PRs and issues without the emoji, for projects that ask for plain text. Hive-wide: one setting for all agents. New agent sessions read it at launch, so no restart is needed.`)}</span>
        </div>
        ${renderGovLoopPacing(genAdv)}`;
    }

    // renderGovWriteForFloorTier is the issues.write_for_floor_tier toggle on
    // the General tab, next to the attribution trailer: both are about the
    // issues the hive's agents write. It saves at once through PUT
    // /api/config/governor/general-advanced, like the pacing toggle, and the
    // admin MCP's governor.general_settings writes the same field. Under it,
    // whether the switch is on or off, sit the reminder and the issue-writing
    // agents with the backend and model each runs now; facts only.
    function renderGovWriteForFloorTier(genAdv) {
      const on = genAdv.write_for_floor_tier === true;
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const action = owner ? 'data-action="toggleWriteForFloorTier" data-arg-types="t"' : 'aria-disabled="true"';
      return `
        <div class="config-toggle">
          <div class="config-toggle-switch ${on ? 'on' : ''}" role="switch" aria-checked="${on ? 'true' : 'false'}" ${action}></div>
          <span class="config-toggle-label">Write contributor issues for the weakest model contributors use ${yamlHint('issues.write_for_floor_tier')} ${settingHelpMark('settings', 'general', 'Write contributor issues for the weakest model contributors use', `Off by default. When on, the agents that file work items for contributors are shown the models contributors ran in the last 30 days (backend, model and effort, with run counts, verified-PR rate and failure rate) and asked to write each issue so the weakest of them can finish it on the first try, picking the weakest by the model itself, not by its rates. The rates can only add detail: a high verified-PR rate is never a reason to write less. A model with fewer than 5 runs is marked too few to judge, so the agent judges it by its name. With no contributor runs, or while the list is not available, issues are written for a small, weak model. Role-mode contributors get the same block in their task guidance. The filing kicks also get a checklist (files with file:line, current and wanted behaviour, numbered steps, tests and how to run them, out of scope, one task per issue). The issue relay always files the issue: each new work item records the models it was written for, and one that lacks file references, tests or an out-of-scope section gets a short note naming what is missing for a weaker model. It never blocks or drops an issue, and it never changes who may take an issue. Owner only; applies from the next kick and the next issue request.`)}</span>
        </div>
        <div class="config-help" id="gov-issue-writers">${issueWritersHtml(genAdv.write_for_floor_tier_writers)}</div>`;
    }

    // issueWritersHtml is the reminder and the issue-writing agents
    // (write_for_floor_tier_writers of the general-advanced settings): the
    // enabled agents whose kicks carry the issue-writing block, each with
    // its current backend and model.
    function issueWritersHtml(writers) {
      const reminder = 'The resident agents that write issues should run stronger models than your contributors.';
      const list = Array.isArray(writers) ? writers : [];
      if (list.length === 0) return `${reminder} Issue writers: none found.`;
      const items = list.map(w => {
        const backend = w.backend || 'default backend';
        const model = w.model ? `${backend}/${w.model}` : `${backend}, default model`;
        return `${esc(w.agent)} (${esc(model)})`;
      });
      return `${reminder} Issue writers: ${items.join(', ')}.`;
    }

    // renderGovApiBudgetPacing is the API budget pacing toggle
    // (governor.api_budget_pacing) and its live read-out, under the eval
    // interval on the General tab. The toggle saves at once through PUT
    // /api/config/governor/general-advanced, like the attribution toggle.
    function renderGovApiBudgetPacing(genAdv) {
      const on = genAdv.api_budget_pacing === true;
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const action = owner ? 'data-action="toggleApiBudgetPacing" data-arg-types="t"' : 'aria-disabled="true"';
      return `
        <div class="config-toggle mt-4">
          <div class="config-toggle-switch ${on ? 'on' : ''}" role="switch" aria-checked="${on ? 'true' : 'false'}" ${action}></div>
          <span class="config-toggle-label">Pace GitHub API calls over the rate-limit window ${yamlHint('governor.api_budget_pacing')} ${settingHelpMark('settings', 'general', 'Pace GitHub API calls over the rate-limit window', `GitHub limits how many requests Hive can make each hour. When this is on, Hive checks less often if it is about to run out. It keeps a few requests spare (github.api_reserve). Hive still reacts at once to news from GitHub. Off by default. Only the owner can change it.`)}</span>
        </div>
        <div class="config-help" id="gov-api-budget-pacing-state">${apiBudgetPacingStateHtml(genAdv.api_budget_pacing_state)}</div>`;
    }

    // apiBudgetPacingStateHtml is the live pacing read-out: api_budget_pacing_state
    // of the general-advanced settings (the same block /api/status serves).
    function apiBudgetPacingStateHtml(st) {
      if (!st) return '';
      if (!st.enabled) return 'Off: Hive checks at its usual pace.';
      const head = st.active ? `Pacing now: interval stretched &times;${esc(String(st.factor))}.` : 'Pacing is on and not stretching.';
      const interval = st.effective_interval_s ? ` Eval interval now ${esc(String(st.effective_interval_s))}s.` : '';
      const burn = ` The hive's own loops use about ${esc(String(st.burn_per_min || 0))} GitHub calls a minute.`;
      return `${head}${interval}${burn} ${esc(st.reason || '')}`;
    }

    // renderGovLoopPacing is the governor eval-loop pacing block on the General
    // tab. The fields stage into the general-advanced section, so the footer
    // Save sends them through PUT /api/config/governor/general-advanced. The
    // loop recomputes its interval and sweep cadence every cycle, so a saved
    // change applies from the next eval. 0 or empty restores the default.
    function renderGovLoopPacing(genAdv) {
      const d = genAdv.loop_defaults || {};
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const num = (key, label, path, help, tip) => `
          <div class="config-field">
            <label for="gov-loop-${key}">${esc(label)} ${yamlHint(path)} ${settingHelpMark('settings', 'general', label, tip)}</label>
            <input id="gov-loop-${key}" type="number" min="0" step="1" value="${genAdv[key] ? esc(String(genAdv[key])) : ''}" placeholder="${esc(String(d[key] || ''))}" data-change-action="markDirty" data-arg0="general-advanced" data-arg1="${key}" data-arg-types="s,s,N" ${owner ? '' : 'disabled'}>
            <div class="config-help">${help} Applies from the next eval cycle. 0 restores the default.</div>
          </div>`;
      const src = genAdv.thresholds_source || '';
      const srcText = src === 'pack'
        ? 'pack — seeded by an ACMM pack, so the thresholds still scale with repo count'
        : 'operator — set by hand (or never seeded), so explicit thresholds are used verbatim';
      return `
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Eval loop pacing</div>
          <div class="config-field-row">
            ${num('eval_interval_max_s', 'Max eval interval (seconds)', 'governor.eval_interval_max_s', 'The longest Hive may wait between two checks.', 'Hive sometimes checks less often to save GitHub requests. It never waits longer than this. It must be at least the eval interval. The default is 1800 seconds (30 minutes).')}
            ${num('eval_interval_webhook_s', 'Webhook eval interval (seconds)', 'governor.eval_interval_webhook_s', 'How often Hive checks while GitHub is sending it news.', 'GitHub can tell Hive about changes as they happen (webhooks). While that works, Hive does not need to check as often. The default is 900 seconds (15 minutes).')}
          </div>
          <div class="config-field-row">
            ${num('webhook_wake_debounce_s', 'Webhook wake debounce (seconds)', 'governor.webhook_wake_debounce_s', 'How long Hive collects news from GitHub before it reacts.', 'When a PR or issue changes, Hive waits this long for more changes and then handles them together. The default is 10 seconds.')}
            ${num('webhook_wake_min_gap_s', 'Webhook wake minimum gap (seconds)', 'governor.webhook_wake_min_gap_s', 'The shortest time between two early checks.', 'Stops a burst of changes from making Hive check all the time. The next early check waits until this much time has passed. The default is 30 seconds.')}
          </div>
          <div class="config-field-row">
            ${num('conserve_interval_multiplier', 'Conserve-mode multiplier', 'governor.conserve_interval_multiplier', 'How much slower Hive checks when GitHub requests run low.', 'When few GitHub requests are left, the time between checks is multiplied by this number. The default is 2: Hive checks half as often.')}
            ${num('optional_sweep_every_n_cycles', 'Optional sweeps every N cycles', 'governor.optional_sweep_every_n_cycles', 'Do the optional extra checks every Nth time (1 = every time).', 'Some checks are nice to have but not needed every time. A higher number runs them less often and saves GitHub requests. Hive skips them when requests run low. The default is 1.')}
          </div>
          <div class="config-field-row">
            ${num('provider_budget_probe_interval_s', 'Provider spend-limit probe (seconds)', 'governor.provider_budget.probe_interval_s', 'How long a provider spending-limit refusal suppresses kicks before one cycle probes again.', 'After the inference provider refuses on a spending limit, kicks are withheld; once the last refusal is older than this, one cycle&#39;s kicks go through to test whether the provider serves again. Shorter recovers sooner but burns a run on a still-clipped provider. Default 1800.')}
          </div>
          <div class="config-field">
            <label>Threshold ownership ${yamlHint('governor.thresholds_source')}</label>
            <div class="fs-sm">${esc(srcText)} <span class="text-muted">— read-only; editing any threshold on the Thresholds tab makes them operator-owned, applying a pack re-seeds them.</span></div>
          </div>
          ${owner ? '<div class="config-help">Save with the dialog Save button.</div>' : '<div class="config-help">Owner role required to change these settings.</div>'}
        </div>`;
    }

    // opts.note replaces the default "next restart" wording for a field that
    // does NOT need one — the explain-mode default is re-read on every kick, and
    // telling an operator to restart for it would be wrong. opts.refresh is a
    // callback that repaints whatever derived read-out the field owns, given the
    // server's response.
    async function saveGovGeneralAdvanced(field, value, opts) {
      if (value === null) return; // empty input — leave the setting untouched
      opts = opts || {};
      try {
        const body = {}; body[field] = value;
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(body),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        if (opts.refresh) opts.refresh(data);
        showToast(opts.note || 'Governor settings updated — effective on next restart');
      } catch (err) {
        showToast('Failed to update governor settings: ' + err.message, 'error');
      }
    }

    async function toggleAttributionTrailer(el) {
      const turningOn = !el.classList.contains('on');
      el.classList.toggle('on');
      try {
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ attribution_trailer: turningOn }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        if (!_configState.data.attribution) _configState.data.attribution = {};
        _configState.data.attribution.attributionTrailer = turningOn;
        showToast('Attribution trailer ' + (turningOn ? 'enabled' : 'disabled'));
      } catch (err) {
        el.classList.toggle('on'); // revert on failure
        showToast('Failed to update attribution trailer: ' + err.message, 'error');
      }
    }

    async function toggleWriteForFloorTier(el) {
      const turningOn = !el.classList.contains('on');
      el.classList.toggle('on');
      el.setAttribute('aria-checked', turningOn ? 'true' : 'false');
      try {
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ write_for_floor_tier: turningOn }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        showToast('Writing contributor issues for the weakest model contributors use ' + (turningOn ? 'on' : 'off') + ': applies from the next kick');
      } catch (err) {
        el.classList.toggle('on'); // revert on failure
        el.setAttribute('aria-checked', turningOn ? 'false' : 'true');
        showToast('Failed to update issue writing for the weakest model contributors use: ' + err.message, 'error');
      }
    }

    async function togglePlainTextAgentFooter(el) {
      const turningOn = !el.classList.contains('on');
      el.classList.toggle('on');
      try {
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ plain_text_agent_footer: turningOn }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        showToast('Plain-text agent footer ' + (turningOn ? 'enabled' : 'disabled') + ' for new agent sessions');
      } catch (err) {
        el.classList.toggle('on'); // revert on failure
        showToast('Failed to update plain-text agent footer: ' + err.message, 'error');
      }
    }

    async function toggleApiBudgetPacing(el) {
      const turningOn = !el.classList.contains('on');
      el.classList.toggle('on');
      el.setAttribute('aria-checked', turningOn ? 'true' : 'false');
      try {
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ api_budget_pacing: turningOn }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        const note = document.getElementById('gov-api-budget-pacing-state');
        if (note) note.innerHTML = apiBudgetPacingStateHtml(data.api_budget_pacing_state);
        showToast('GitHub API budget pacing ' + (turningOn ? 'on' : 'off') + ' — applies from the next eval cycle');
      } catch (err) {
        el.classList.toggle('on'); // revert on failure
        el.setAttribute('aria-checked', turningOn ? 'false' : 'true');
        showToast('Failed to update GitHub API budget pacing: ' + err.message, 'error');
      }
    }

    async function toggleTrajectoryReview(el) {
      const turningOn = !el.classList.contains('on');
      el.classList.toggle('on');
      try {
        const res = await fetch('/api/config/governor/trajectory', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ enabled: turningOn }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        if (!_configState.data.trajectory) _configState.data.trajectory = {};
        _configState.data.trajectory.enabled = turningOn;
        showToast('Trajectory review ' + (turningOn ? 'enabled' : 'disabled') + ' — effective on next restart');
      } catch (err) {
        el.classList.toggle('on'); // revert on failure
        showToast('Failed to update trajectory review: ' + err.message, 'error');
      }
    }

    async function saveTrajectoryField(field, value) {
      try {
        const body = {}; body[field] = value;
        const res = await fetch('/api/config/governor/trajectory', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(body),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        if (!_configState.data.trajectory) _configState.data.trajectory = {};
        _configState.data.trajectory[field] = value;
        // Re-render so the status chip / resolved-endpoint line reflect the change.
        renderConfigTab('General');
        showToast('Trajectory review updated — effective on next restart');
      } catch (err) {
        showToast('Failed to update trajectory review: ' + err.message, 'error');
      }
    }

    // saveHiveDescription stores project.description (#24616) through the
    // general-advanced PUT. The server checks it with ValidateHiveDescription;
    // a refusal is shown under the field with the server's reason. Empty
    // clears it, which removes the description from the hub's listing.
    async function saveHiveDescription() {
      const input = document.getElementById('cfg-hive-description');
      const errEl = document.getElementById('cfg-hive-description-error');
      if (!input) return;
      const value = input.value.trim();
      if (errEl) { errEl.textContent = ''; errEl.hidden = true; }
      try {
        const res = await fetch('/api/config/governor/general-advanced', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ description: value }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        const data = await res.json();
        _configState.data.general_advanced = data;
        input.value = data.description || '';
        if (typeof hiveDescriptionSaved === 'function') hiveDescriptionSaved(input.value);
        showToast(value ? 'Description saved' : 'Description removed');
      } catch (err) {
        if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
        showToast('Description not saved: ' + err.message, 'error');
      }
    }

    async function saveHiveId() {
      const input = document.getElementById('cfg-hive-id');
      if (!input) return;
      // Second line of defence (#7247): the control is not rendered when the
      // ID is hub-managed, but a stale DOM or a console call could still reach
      // here. The server refuses with 409 regardless; this just gives the
      // operator the reason instead of a generic failure toast.
      if ((window._lastStatus || {}).hiveIdEditable === false) {
        showToast((window._lastStatus || {}).hiveIdLockReason || 'Hive ID is managed by the hub', 'error');
        return;
      }
      const newId = input.value.trim();
      if (!newId) { showToast('Hive ID cannot be empty', 'error'); return; }
      try {
        const res = await fetch('/api/hive-id', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ id: newId }),
        });
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        showToast('Hive ID updated to ' + newId);
      } catch (err) {
        showToast('Failed to save Hive ID: ' + err.message, 'error');
      }
    }

    // Mode, cadence and queue-effect category (hivecommons/hive#22462) side
    // by side, so the operator sees which agents produce, drain or gate work
    // next to how and how often they run.
    function govAgentModeCadenceHtml(name, cfg, live) {
      const a = Object.assign({ name }, typeof cfg === 'object' && cfg ? cfg : {}, live || {});
      const mode = a.mode ? esc(a.mode) : '—';
      const cadence = a.cadence ? esc(a.cadence) : '—';
      return ` <span class="gov-agent-meta" data-gov-agent-meta="${esc(name)}"><span class="gov-agent-mode" title="Mode">${mode}</span> · <span class="gov-agent-cadence" title="Cadence">${cadence}</span> · ${queueEffectLabelHTML(a)}</span>`;
    }

    function renderGovAgents(agents) {
      const sec = (_configState.data || {}).security || {};
      const backendPolicy = (_configState.data || {}).backends || {};
      const live = window._lastAgents || [];
      const liveMap = {};
      live.forEach(a => { liveMap[a.name] = a; });
      const list = agents.map(a => {
        const name = typeof a === 'string' ? a : (a && a.name) || '';
        const sandboxed = (liveMap[name] && liveMap[name].sandboxed) || false;
        const badge = sandboxed ? ' <span class="status-badge done" title="This agent is opted into the sandbox and the global sandbox gate is on">sandboxed</span>' : '';
        return govBulkRowHtml(name, badge + govAgentModeCadenceHtml(name, a, liveMap[name]));
      }).join('');
      const sandboxNote = sec.agentSandboxEnabled
        ? `${sec.sandboxedAgents || 0}/${sec.totalAgents || agents.length} agents sandboxed`
        : 'Sandboxing is off for the whole hive. Agents set to run in a sandbox (a separate, locked-down space) do not use it yet.';
      return `
        <p class="fs-sm text-muted mb-4">The agents in this hive. Click a name to change its settings.</p>
        ${drainControlHtml()}
        <div class="muted-xs mb-4">${esc(sandboxNote)}</div>
        ${govBulkToolbarHtml()}
        <ul class="config-agent-list">${list}</ul>
        <div class="config-list-add mt-5">
          <input type="text" id="cfg-new-agent" placeholder="agent name" title="Internal name for the new agent. Used as the tmux session name and config file name. Use lowercase with no spaces (e.g. scanner, code-reviewer).">
          <select id="cfg-copy-from" style="margin-left:var(--sp-3);font-size:var(--fs-sm);background:var(--surface);color:var(--text);border:1px solid var(--border);border-radius:var(--r-sm);padding:var(--sp-2) var(--sp-3)" title="Optionally copy configuration from an existing agent. Select 'blank' to start with default settings.">
            <option value="">blank</option>
            ${agents.map(a => { const name = typeof a === 'string' ? a : (a && a.name) || ''; return '<option value="' + esc(name) + '">copy ' + esc(name) + '</option>'; }).join('')}
          </select>
          <button class="hv-btn btn-primary" data-action="addAgent" title="Create the new agent with the specified name and optional copied config">+ Add Agent</button>
        </div>
        <div class="config-section mt-6">
          <h3>Backend placement policy</h3>
          <p class="text-muted fs-base">Choose which AI tools agents may use. If a tool is on both lists, it is blocked. If the allowed list is empty, every tool that is not blocked is allowed.</p>
          <div class="config-field-row">
            <div class="config-field"><label>Allowed backends ${yamlHint('backends.allow[]')}</label><textarea rows="4" placeholder="copilot&#10;claude" data-change-action="markBackendsPolicy" data-arg0="allow" data-arg-types="s,v">${esc((backendPolicy.allow || []).join('\n'))}</textarea></div>
            <div class="config-field"><label>Denied backends ${yamlHint('backends.deny[]')}</label><textarea rows="4" placeholder="codex" data-change-action="markBackendsPolicy" data-arg0="deny" data-arg-types="s,v">${esc((backendPolicy.deny || []).join('\n'))}</textarea></div>
          </div>
          <div class="config-help">Use backend IDs such as <code>copilot</code>, <code>claude</code>, <code>gemini</code>, <code>goose</code>, <code>codex</code>, <code>bob</code>, <code>vllm</code>, <code>llm-d</code>, or a configured gateway name.</div>
        </div>`;
    }

    const GOVERNOR_MODE_COLORS = { idle: 'var(--green)', quiet: 'var(--blue)', busy: 'var(--yellow)', surge: 'var(--red)' };

    function governorTrackMax(effectiveSurge, pressure) {
      const surge = Math.max(0, Number(effectiveSurge) || 0);
      const current = Math.max(0, Number(pressure) || 0);
      return Math.max(surge + 10, current + 5, 1);
    }

    function governorPct(value, max) {
      const n = Math.max(0, Number(value) || 0);
      const cap = Math.max(1, Number(max) || 1);
      return Math.min((n / cap) * 100, 100);
    }

    function governorSegmentBoundaries(quiet, busy, surge, pressure) {
      const max = governorTrackMax(surge, pressure);
      return {
        max,
        quietPct: governorPct(quiet, max),
        busyPct: governorPct(busy, max),
        surgePct: governorPct(surge, max),
        pressurePct: governorPct(pressure, max),
      };
    }

    function governorPressureBarBoundaries(effectiveThresholds, pressure) {
      const t = effectiveThresholds || {};
      return governorSegmentBoundaries(t.quiet || 2, t.busy || 10, t.surge || 20, pressure);
    }

    function governorThresholdSliderBoundaries(effectiveThresholds, pressure) {
      return governorPressureBarBoundaries(effectiveThresholds, pressure);
    }

    function governorModeGradient(bounds) {
      return `linear-gradient(to right,
        ${GOVERNOR_MODE_COLORS.idle} 0%,${GOVERNOR_MODE_COLORS.idle} ${bounds.quietPct}%,
        ${GOVERNOR_MODE_COLORS.quiet} ${bounds.quietPct}%,${GOVERNOR_MODE_COLORS.quiet} ${bounds.busyPct}%,
        ${GOVERNOR_MODE_COLORS.busy} ${bounds.busyPct}%,${GOVERNOR_MODE_COLORS.busy} ${bounds.surgePct}%,
        ${GOVERNOR_MODE_COLORS.surge} ${bounds.surgePct}%,${GOVERNOR_MODE_COLORS.surge} 100%)`;
    }

    function governorScaleThreshold(base, repoCount, scaling) {
      const n = Number(base) || 0;
      if (n <= 0) return n;
      const repos = Math.max(1, Number(repoCount) || 1);
      if (scaling === 'none') return n;
      if (scaling === 'sqrt') return n * Math.ceil(Math.sqrt(repos));
      return n * repos;
    }

    function governorScalingFactor(repoCount, scaling, activeScope) {
      const repos = Math.max(1, Number(repoCount) || 1);
      if (activeScope === 'per_repo' || scaling === 'none' || repos <= 1) return 1;
      if (scaling === 'sqrt') return Math.ceil(Math.sqrt(repos));
      return repos;
    }

    function governorScalingSummary(repoCount, scaling, activeScope) {
      const repos = Math.max(1, Number(repoCount) || 1);
      const factor = governorScalingFactor(repos, scaling, activeScope);
      if (factor <= 1) return '';
      if (scaling === 'sqrt') return `Scaling: Square-root × ceil(sqrt(${repos} watched repos)) = ×${factor}`;
      return `Scaling: Linear × ${repos} watched repos`;
    }

    function governorThresholdIsPinned(d, key) {
      const dirty = (_configState.dirty && _configState.dirty.thresholds) || {};
      if (Object.prototype.hasOwnProperty.call(dirty, key)) return true;
      const pinned = (d && d.pinnedThresholds) || {};
      return !!pinned[key];
    }

    function governorStaggerLabels(labels, minGapPct) {
      const gap = Number(minGapPct) || 8;
      const sorted = (labels || []).map((label, idx) => Object.assign({ idx, pct: 0 }, label)).sort((a, b) => a.pct - b.pct);
      const laneEnds = [];
      for (const label of sorted) {
        let lane = laneEnds.findIndex(end => (label.pct - end) >= gap);
        if (lane < 0) lane = laneEnds.length;
        laneEnds[lane] = label.pct;
        label.lane = lane;
      }
      return sorted.sort((a, b) => a.idx - b.idx).map(({ idx, ...label }) => label);
    }

    function governorPressureFromStatus(status) {
      const gov = (status && status.governor) || {};
      return (Number(gov.issues) || 0) + (Number(gov.prs) || 0);
    }

    function governorEffectiveThresholds(d, base, activeScope, activeScaling) {
      const repoCount = (d && d.repoCount) || 1;
      const dirty = (_configState.dirty && _configState.dirty.thresholds) || {};
      const hasDirtyThreshold = Object.prototype.hasOwnProperty.call(dirty, 'quiet') ||
        Object.prototype.hasOwnProperty.call(dirty, 'busy') ||
        Object.prototype.hasOwnProperty.call(dirty, 'surge');
      const scalingDirty = _configState.dirty && _configState.dirty['threshold-scaling'];
      const scopeDirty = _configState.dirty && _configState.dirty['cadence-scope'];
      const serverEff = (d && d.effectiveThresholds) || {};
      if (!hasDirtyThreshold && !scalingDirty && !scopeDirty && serverEff.quiet && serverEff.busy && serverEff.surge) {
        return { quiet: serverEff.quiet, busy: serverEff.busy, surge: serverEff.surge };
      }
      const scaleRepos = activeScope === 'per_repo' ? 1 : repoCount;
      const out = {
        quiet: governorScaleThreshold(base.quiet, scaleRepos, activeScaling),
        busy: governorScaleThreshold(base.busy, scaleRepos, activeScaling),
        surge: governorScaleThreshold(base.surge, scaleRepos, activeScaling),
      };
      for (const key of GOVERNOR_THRESHOLD_KEYS) {
        if (governorThresholdIsPinned(d, key)) out[key] = base[key];
      }
      return out;
    }

    function governorThresholdLabel(baseValue, effectiveValue, pinned) {
      if (pinned) return `${baseValue} pinned`;
      return Number(baseValue) === Number(effectiveValue) ? String(baseValue) : `${baseValue} → ${effectiveValue}`;
    }

    function governorThresholdHintText(baseValue, effectiveValue, pinned, repoCount, scaling, activeScope) {
      const repos = Math.max(1, Number(repoCount) || 1);
      const factor = governorScalingFactor(repos, scaling, activeScope);
      if (factor <= 1) return '';
      if (pinned) return `${effectiveValue} (pinned, scaling off)`;
      if (scaling === 'sqrt') return `${baseValue} × ceil(sqrt(${repos} repos)) = ${effectiveValue} in force`;
      return `${baseValue} × ${repos} repos = ${effectiveValue} in force`;
    }

    // renderGovSLATargets: the Delivery SLA budgets (hours) the Throughput panel
    // colours against. Saved through PUT /api/config/sla (top-level block).
    function renderGovSLATargets(d) {
      const sla = (d && d.sla) || {};
      const eff = sla.effective_targets || {};
      const defaults = sla.defaults || { start_to_pr_h: 4, pr_to_merge_h: 24, open_to_merge_h: 72 };
      const dirty = _configState.dirty.sla || {};
      const fields = [
        ['start_to_pr_h', 'Start → PR', 'Hours from the stage/030-pr-in-progress start mark to the fixing PR opening.'],
        ['pr_to_merge_h', 'PR → merge', 'Hours from the fixing PR opening to its merge.'],
        ['open_to_merge_h', 'Open → merge', 'Hours from the issue opening on GitHub to the fixing PR merging.'],
      ];
      return `<div class="config-field mb-7">
          <label>Delivery SLA targets (hours) ${settingHelpMark('operator-reference/sweeps-and-operations', 'delivery-sla', 'Delivery SLA targets', `How many hours each step should take. In the Throughput section a step is green when it is on time, amber up to ${PRT_SLA_WARN_RATIO} times the target, and red after that. Enter 0 to go back to the default (${defaults.start_to_pr_h} / ${defaults.pr_to_merge_h} / ${defaults.open_to_merge_h} h).`)}</label>
          <div class="config-field-row">${fields.map(([key, label, tip]) => {
            const v = dirty[key] !== undefined ? dirty[key] : (eff[key] !== undefined ? eff[key] : defaults[key]);
            return `<div class="config-field" data-setting-key="sla.targets.${esc(key)}"><label for="cfg-sla-${esc(key)}" title="${esc(tip)}">${esc(label)}</label><input type="number" min="0" max="8760" step="0.5" id="cfg-sla-${esc(key)}" value="${esc(String(v))}" data-input-action="markDirty" data-arg0="sla" data-arg1="${esc(key)}" data-arg-types="s,s,N" data-setting-path="sla.targets.${esc(key)}" aria-label="${esc(label)} target in hours"></div>`;
          }).join('')}</div>
        </div>`;
    }

    function renderGovThresholds(d) {
      const t = (d && d.thresholds) || {};
      const merged = Object.assign({}, t, _configState.dirty.thresholds || {});
      const q = merged.quiet || 2, b = merged.busy || 10, s = merged.surge || 20;
      const base = { quiet: q, busy: b, surge: s };
      // The handles edit BASE thresholds; the governor ladders on the effective
      // ones, which for an unset mode are the base scaled by repo count (#3498).
      // Show both — a 39-repo hive surges at 780, far past this bar's range, and
      // a slider reading 20 with no further explanation would be a lie.
      const repoCount = (d && d.repoCount) || 1;
      const scope = ((d && d.cadenceScope) || 'aggregate');
      const scopeDirty = (_configState.dirty['cadence-scope'] || {}).cadenceScope;
      const activeScope = scopeDirty !== undefined ? scopeDirty : scope;
      const scaling = ((d && d.thresholdScaling) || 'linear');
      const scalingDirty = (_configState.dirty['threshold-scaling'] || {}).thresholdScaling;
      const activeScaling = scalingDirty !== undefined ? scalingDirty : scaling;
      const coverageTargetDirty = (_configState.dirty['coverage-target'] || {}).coverageTarget;
      const activeCoverageTarget = coverageTargetDirty !== undefined ? coverageTargetDirty : ((d && d.coverageTarget) || 91);
      const scaled = activeScaling !== 'none' && repoCount > 1 && activeScope !== 'per_repo';
      const effective = governorEffectiveThresholds(d, base, activeScope, activeScaling);
      const scalingSummary = governorScalingSummary(repoCount, activeScaling, activeScope);
      const pinned = {
        quiet: governorThresholdIsPinned(d, 'quiet'),
        busy: governorThresholdIsPinned(d, 'busy'),
        surge: governorThresholdIsPinned(d, 'surge'),
      };
      const pressure = governorPressureFromStatus(window._lastStatus || {});
      const bounds = governorThresholdSliderBoundaries(effective, pressure);
      const maxValue = bounds.max;
      const labels = governorStaggerLabels([
        { key: 'quiet', pct: bounds.quietPct, text: governorThresholdLabel(q, effective.quiet, pinned.quiet), color: GOVERNOR_MODE_COLORS.quiet },
        { key: 'busy', pct: bounds.busyPct, text: governorThresholdLabel(b, effective.busy, pinned.busy), color: GOVERNOR_MODE_COLORS.busy },
        { key: 'surge', pct: bounds.surgePct, text: governorThresholdLabel(s, effective.surge, pinned.surge), color: GOVERNOR_MODE_COLORS.surge },
      ], 11);
      const hints = {
        quiet: scaled ? governorThresholdHintText(q, effective.quiet, pinned.quiet, repoCount, activeScaling, activeScope) : '',
        busy: scaled ? governorThresholdHintText(b, effective.busy, pinned.busy, repoCount, activeScaling, activeScope) : '',
        surge: scaled ? governorThresholdHintText(s, effective.surge, pinned.surge, repoCount, activeScaling, activeScope) : '',
      };
      const zoneLabels = governorStaggerLabels([
        { key: 'idle', pct: bounds.quietPct / 2, color: GOVERNOR_MODE_COLORS.idle },
        { key: 'quiet', pct: (bounds.quietPct + bounds.busyPct) / 2, color: GOVERNOR_MODE_COLORS.quiet },
        { key: 'busy', pct: (bounds.busyPct + bounds.surgePct) / 2, color: GOVERNOR_MODE_COLORS.busy },
        { key: 'surge', pct: (bounds.surgePct + 100) / 2, color: GOVERNOR_MODE_COLORS.surge },
      ], 14);
      const effNote = scaled && effective.surge
        ? `<p style="font-size:var(--fs-sm);color:var(--muted);margin:-12px 0 20px">
             In force for <strong>${repoCount}</strong> watched repos:
             quiet <strong>${effective.quiet}</strong> · busy <strong>${effective.busy}</strong> · surge <strong>${effective.surge}</strong>.
             Dragging a handle pins that threshold to an absolute value and opts it out of scaling.
           </p>`
        : activeScope === 'per_repo'
          ? `<p style="font-size:var(--fs-sm);color:var(--muted);margin:-12px 0 20px">
               In force per repo:
               quiet <strong>${q}</strong> · busy <strong>${b}</strong> · surge <strong>${s}</strong>.
               Multi-repo threshold scaling does not apply to per-repo mode resolution.
             </p>`
        : '';
      return `
        <div class="config-field mb-7">
          <label>Cadence mode scope ${settingHelpMark('governor-thresholds', '', 'Cadence mode scope', `Agents run more often when more work is waiting. Aggregate counts the work in all repos together. Per repo counts each repo on its own, so a busy repo does not speed up a quiet one. Agents that serve the whole hive always use the total.`)} ${yamlHint('governor.cadence_scope')}</label>
          <select id="cfg-cadence-scope" data-change-action="markDirty" data-arg0="cadence-scope" data-arg1="cadenceScope" data-arg-types="s,s,v">
            ${[['aggregate', 'Aggregate (default)'], ['per_repo', 'Per repo']]
              .map(([v, label]) => `<option value="${v}" ${activeScope === v ? 'selected' : ''}>${label}</option>`).join('')}
          </select>
        </div>
        <div class="config-field mb-7">
          <label>Multi-repo threshold scaling ${settingHelpMark('governor-thresholds', '', 'Multi-repo threshold scaling', `More repos means more work is normal. This raises the limits below as you add repos. Pick Square-root if you have many repos.`)} ${yamlHint('governor.threshold_scaling')}</label>
          <select id="cfg-threshold-scaling" data-change-action="markDirty" data-arg0="threshold-scaling" data-arg1="thresholdScaling" data-arg-types="s,s,v" ${activeScope === 'per_repo' ? 'disabled style="opacity:0.6"' : ''}>
            ${[['linear', 'Linear'], ['sqrt', 'Square-root (default)'], ['none', 'None']]
              .map(([v, label]) => `<option value="${v}" ${activeScaling === v ? 'selected' : ''}>${label}</option>`).join('')}
          </select>
          ${activeScope === 'per_repo' ? '<p style="font-size:var(--fs-sm);color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Scaling is ignored when cadence mode scope is per repo.</p>' : ''}
        </div>
        <div class="config-field mb-7">
          <label>Coverage goal (%) ${settingHelpMark('governor-thresholds', '', 'Coverage goal', `How much of your code should be covered by tests, in percent. Agents are told to aim for it, and level 6 needs it. The default is 91.`)}</label>
          <input type="number" min="1" max="100" id="cfg-coverage-target" value="${activeCoverageTarget}" data-input-action="markDirty" data-arg0="coverage-target" data-arg1="coverageTarget" data-arg-types="s,s,N">
        </div>
        <p class="fs-sm text-muted mb-7">Hive has four speeds: idle, quiet, busy and surge. Drag a handle to choose how many waiting issues move it to the next speed.</p>
        ${effNote}
        ${scalingSummary ? `<p class="fs-sm text-muted mb-4" id="thresh-scaling-summary"><strong>${scalingSummary}</strong></p>` : ''}
        <div class="thresh-bar-wrap">
          <div class="thresh-bar-track" id="thresh-track"
               data-max="${maxValue}" style="background:${governorModeGradient(bounds)}">
            <div class="thresh-pressure-marker" style="left:${bounds.pressurePct}%" data-val="${pressure}" title="Current pressure: ${pressure}"></div>
            <div class="thresh-handle" id="thresh-quiet" style="left:${bounds.quietPct}%" data-key="quiet" data-val="${q}"></div>
            <div class="thresh-handle" id="thresh-busy" style="left:${bounds.busyPct}%" data-key="busy" data-val="${b}"></div>
            <div class="thresh-handle" id="thresh-surge" style="left:${bounds.surgePct}%" data-key="surge" data-val="${s}"></div>
          </div>
          <div class="thresh-bar-labels">
            <span style="left:0;top:0;transform:none;color:${GOVERNOR_MODE_COLORS.idle}">0</span>
            ${labels.map(l => `<span style="left:${l.pct}%;top:${l.lane * 1.35}em;color:${l.color}" id="thresh-lbl-${l.key}">${l.text}</span>`).join('')}
            <span style="right:0;left:auto;top:0;transform:none;color:var(--muted)">${maxValue}</span>
          </div>
          <div class="thresh-zone-labels">
            ${zoneLabels.map(l => `<span style="left:${l.pct}%;top:${l.lane * 1.15}em;color:${l.color}">${l.key}</span>`).join('')}
          </div>
        </div>
        <div class="config-field-row" style="margin-top:var(--sp-8)">
          <div class="config-field" data-setting-key="governor.modes.quiet.threshold"><label title="Number of actionable issues at which the governor transitions from idle to quiet mode. Below this count, agents run at their idle cadence.">Quiet</label><input type="number" min="${GOVERNOR_THRESHOLD_MIN}" step="1" inputmode="numeric" id="thresh-in-quiet" value="${q}" data-input-action="setThreshFromInput" data-arg0="quiet" data-arg-types="s,v,t" aria-describedby="thresh-input-error">${hints.quiet ? `<span class="muted-xs" id="thresh-hint-quiet">${hints.quiet}</span>` : ''}</div>
          <div class="config-field" data-setting-key="governor.modes.busy.threshold"><label title="Number of actionable issues at which the governor transitions from quiet to busy mode. Agents increase their kick frequency to handle the growing workload.">Busy</label><input type="number" min="${GOVERNOR_THRESHOLD_MIN}" step="1" inputmode="numeric" id="thresh-in-busy" value="${b}" data-input-action="setThreshFromInput" data-arg0="busy" data-arg-types="s,v,t" aria-describedby="thresh-input-error">${hints.busy ? `<span class="muted-xs" id="thresh-hint-busy">${hints.busy}</span>` : ''}</div>
          <div class="config-field" data-setting-key="governor.modes.surge.threshold"><label title="Number of actionable issues at which the governor transitions from busy to surge mode. Maximum agent activity — monitor your token budget closely at this level.">Surge</label><input type="number" min="${GOVERNOR_THRESHOLD_MIN}" step="1" inputmode="numeric" id="thresh-in-surge" value="${s}" data-input-action="setThreshFromInput" data-arg0="surge" data-arg-types="s,v,t" aria-describedby="thresh-input-error">${hints.surge ? `<span class="muted-xs" id="thresh-hint-surge">${hints.surge}</span>` : ''}</div>

        </div>
        <div class="field-error mb-4" id="thresh-input-error" role="alert">${esc(governorThresholdsSaveError())}</div>`;
    }

    // The three threshold text boxes and the gauge handles edit the same values
    // under the same rules: a whole number of at least GOVERNOR_THRESHOLD_MIN,
    // and quiet < busy < surge. The gauge enforces them by clamping the drag;
    // the text boxes report them in words and block the save.
    const GOVERNOR_THRESHOLD_MIN = 1;
    const GOVERNOR_THRESHOLD_KEYS = ['quiet', 'busy', 'surge'];
    const GOVERNOR_THRESHOLD_NAMES = { quiet: 'Quiet', busy: 'Busy', surge: 'Surge' };
    const GOVERNOR_THRESHOLD_DEFAULTS = { quiet: 2, busy: 10, surge: 20 };

    // governorParseThresholdInput turns the text of one threshold box into
    // { value } or { error }. It never clamps: a number the operator typed is
    // either saved as typed or refused with a message naming it. badInput is
    // the browser's flag for text a number field could not read at all.
    function governorParseThresholdInput(key, raw, badInput) {
      const name = GOVERNOR_THRESHOLD_NAMES[key] || String(key);
      const text = String(raw === undefined || raw === null ? '' : raw).trim();
      if (badInput) return { error: `${name} must be a whole number of issues, such as 40.` };
      if (text === '') return { error: `${name} is empty. Enter a whole number of ${GOVERNOR_THRESHOLD_MIN} or more.` };
      if (!/^[+-]?\d+$/.test(text)) return { error: `${name} (${text}) must be a whole number, with no decimals, units or letters.` };
      const value = Number(text);
      if (!Number.isSafeInteger(value)) return { error: `${name} (${text}) is too large.` };
      if (value < GOVERNOR_THRESHOLD_MIN) return { error: `${name} (${value}) must be ${GOVERNOR_THRESHOLD_MIN} or more.` };
      return { value };
    }

    // governorThresholdLadderError names the first pair that breaks
    // quiet < busy < surge, with both numbers, or returns ''.
    function governorThresholdLadderError(t) {
      const quiet = Number(t.quiet), busy = Number(t.busy), surge = Number(t.surge);
      if (!(busy > quiet)) return `Busy (${busy}) must be greater than Quiet (${quiet}).`;
      if (!(surge > busy)) return `Surge (${surge}) must be greater than Busy (${busy}).`;
      return '';
    }

    // governorPendingThresholds is the ladder a save would leave in place: the
    // loaded thresholds with this visit's edits on top.
    function governorPendingThresholds() {
      const stored = (_configState.data && _configState.data.thresholds) || {};
      const merged = Object.assign({}, stored, (_configState.dirty && _configState.dirty.thresholds) || {});
      const out = {};
      for (const key of GOVERNOR_THRESHOLD_KEYS) out[key] = merged[key] || GOVERNOR_THRESHOLD_DEFAULTS[key];
      return out;
    }

    // governorThresholdsSaveError is the one check behind both the inline
    // message and the Save button: '' when the thresholds can be saved. An
    // untouched ladder is never judged, so a hive whose stored thresholds are
    // already odd can still save its other settings.
    function governorThresholdsSaveError() {
      const inputErrors = _configState.thresholdInputErrors || {};
      for (const key of GOVERNOR_THRESHOLD_KEYS) {
        if (inputErrors[key]) return inputErrors[key];
      }
      const dirty = (_configState.dirty && _configState.dirty.thresholds) || {};
      if (!GOVERNOR_THRESHOLD_KEYS.some(key => Object.prototype.hasOwnProperty.call(dirty, key))) return '';
      return governorThresholdLadderError(governorPendingThresholds());
    }

    function governorShowThresholdInputError() {
      const box = document.getElementById('thresh-input-error');
      if (box) box.textContent = governorThresholdsSaveError();
    }

    function setThreshFromInput(key, val, el) {
      const parsed = governorParseThresholdInput(key, val, !!(el && el.validity && el.validity.badInput));
      if (!_configState.thresholdInputErrors) _configState.thresholdInputErrors = {};
      if (parsed.error) {
        _configState.thresholdInputErrors[key] = parsed.error;
      } else {
        delete _configState.thresholdInputErrors[key];
        markDirty('thresholds', key, parsed.value);
        updateThreshBarGradient();
      }
      governorShowThresholdInputError();
    }

    (function initThreshDrag() {
      let active = null, trackRect = null;
      document.addEventListener('pointerdown', (e) => {
        if (!e.target.classList.contains('thresh-handle')) return;
        active = e.target;
        trackRect = document.getElementById('thresh-track').getBoundingClientRect();
        active.setPointerCapture(e.pointerId);
        e.preventDefault();
      });
      document.addEventListener('pointermove', (e) => {
        if (!active || !trackRect) return;
        const pct = Math.max(0, Math.min(100, ((e.clientX - trackRect.left) / trackRect.width) * 100));
        const track = document.getElementById('thresh-track');
        const maxValue = track ? (parseInt(track.dataset.max, 10) || 1) : 1;
        const val = Math.round((pct / 100) * maxValue);
        const key = active.dataset.key;
        const d = _configState.data.thresholds || {};
        const merged = Object.assign({}, d, _configState.dirty.thresholds || {});
        let clamped = val;
        if (key === 'quiet') clamped = Math.max(1, Math.min(clamped, (merged.busy || 10) - 1));
        if (key === 'busy') clamped = Math.max((merged.quiet || 2) + 1, Math.min(clamped, (merged.surge || 20) - 1));
        if (key === 'surge') clamped = Math.max((merged.busy || 10) + 1, Math.min(clamped, maxValue - 1));
        active.dataset.val = clamped;
        const inp = document.getElementById('thresh-in-' + key);
        if (inp) inp.value = clamped;
        if (_configState.thresholdInputErrors) delete _configState.thresholdInputErrors[key];
        markDirty('thresholds', key, clamped);
        updateThreshBarGradient();
        governorShowThresholdInputError();
      });
      document.addEventListener('pointerup', () => { active = null; trackRect = null; });
    })();

    function updateThreshBarGradient() {
      const track = document.getElementById('thresh-track');
      if (!track) return;
      const d = _configState.data.thresholds || {};
      const m = Object.assign({}, d, _configState.dirty.thresholds || {});
      const base = { quiet: m.quiet || 2, busy: m.busy || 10, surge: m.surge || 20 };
      const scope = ((_configState.data && _configState.data.cadenceScope) || 'aggregate');
      const scopeDirty = (_configState.dirty['cadence-scope'] || {}).cadenceScope;
      const activeScope = scopeDirty !== undefined ? scopeDirty : scope;
      const scaling = ((_configState.data && _configState.data.thresholdScaling) || 'linear');
      const scalingDirty = (_configState.dirty['threshold-scaling'] || {}).thresholdScaling;
      const activeScaling = scalingDirty !== undefined ? scalingDirty : scaling;
      const effective = governorEffectiveThresholds(_configState.data || {}, base, activeScope, activeScaling);
      const repoCount = ((_configState.data && _configState.data.repoCount) || 1);
      const factor = governorScalingFactor(repoCount, activeScaling, activeScope);
      const scaled = factor > 1;
      const pinned = {
        quiet: governorThresholdIsPinned(_configState.data || {}, 'quiet'),
        busy: governorThresholdIsPinned(_configState.data || {}, 'busy'),
        surge: governorThresholdIsPinned(_configState.data || {}, 'surge'),
      };
      const bounds = governorThresholdSliderBoundaries(effective, governorPressureFromStatus(window._lastStatus || {}));
      const labels = governorStaggerLabels([
        { key: 'quiet', pct: bounds.quietPct },
        { key: 'busy', pct: bounds.busyPct },
        { key: 'surge', pct: bounds.surgePct },
      ], 11);
      const labelLanes = {};
      labels.forEach(l => { labelLanes[l.key] = l.lane; });
      track.dataset.max = String(bounds.max);
      track.style.background = governorModeGradient(bounds);
      for (const item of [
        ['quiet', base.quiet, effective.quiet, bounds.quietPct],
        ['busy', base.busy, effective.busy, bounds.busyPct],
        ['surge', base.surge, effective.surge, bounds.surgePct],
      ]) {
        const [key, raw, effVal, pct] = item;
        const handle = document.getElementById('thresh-' + key);
        const lbl = document.getElementById('thresh-lbl-' + key);
        const hint = document.getElementById('thresh-hint-' + key);
        if (handle) { handle.style.left = pct + '%'; handle.dataset.val = raw; }
        if (lbl) { lbl.textContent = governorThresholdLabel(raw, effVal, pinned[key]); lbl.style.left = pct + '%'; lbl.style.top = ((labelLanes[key] || 0) * 1.35) + 'em'; }
        if (hint) hint.textContent = scaled ? governorThresholdHintText(raw, effVal, pinned[key], repoCount, activeScaling, activeScope) : '';
      }
      const pressureMarker = track.querySelector('.thresh-pressure-marker');
      if (pressureMarker) pressureMarker.style.left = bounds.pressurePct + '%';
      const zones = track.parentElement.querySelector('.thresh-zone-labels');
      if (zones) {
        const spans = zones.querySelectorAll('span');
        const zoneLabels = governorStaggerLabels([
          { pct: bounds.quietPct / 2 },
          { pct: (bounds.quietPct + bounds.busyPct) / 2 },
          { pct: (bounds.busyPct + bounds.surgePct) / 2 },
          { pct: (bounds.surgePct + 100) / 2 },
        ], 14);
        zoneLabels.forEach((label, i) => {
          if (spans[i]) { spans[i].style.left = label.pct + '%'; spans[i].style.top = (label.lane * 1.15) + 'em'; }
        });
      }
    }

    const OUTSIDE_BUCKET_DEFS = [
      { key: 'needsDirection', saveKey: 'needs_direction', label: 'needs-direction (legacy)', setting: 'project.issue_filter.hard_suppress_labels.needs_direction', fixed: false, definition: 'Legacy spelling of the decision park; the hive migrates these onto stage/045-needs-decision and no longer writes them.' },
      { key: 'needsDecision', saveKey: 'needs_decision', label: 'needs human decision', setting: 'project.issue_filter.hard_suppress_labels.needs_decision', fixed: false, definition: 'Issues parked for a maintainer ruling. stage/045-needs-decision (and the PR-only stage/085-needs-decision) is always recognised; add extra spellings here.' },
      { key: 'needsSpec', saveKey: 'needs_spec', label: 'needs-spec', setting: 'project.issue_filter.hard_suppress_labels.needs_spec', fixed: false, definition: 'Issues waiting for specification or acceptance criteria.' },
      { key: 'labels', saveKey: 'labels', label: 'exempt labels', setting: 'governor.labels.exempt', fixed: false, definition: 'Issues or PRs that must never be agent work; permanent do-not-merge and hold labels also apply.' },
      { key: 'reporterTrust', saveKey: 'reporter_trust', label: 'reporter triage', setting: 'project.issue_filter.reporter_trust', fixed: false, definition: 'When enabled, issues from untrusted reporters wait for a maintainer triage label.' },
      { key: 'requireLabels', saveKey: 'require_labels', label: 'project issue filter', setting: 'project.issue_filter.require_labels', fixed: false, definition: 'When non-empty, issues must carry at least one required label before agents may work them.' },
      { key: 'standingMeta', label: 'standing meta/advisory', setting: 'fixed: advisory title or hive/advisory label', fixed: true, definition: 'Hive advisory reports are standing coordination issues, not agent tasks.' },
      { key: 'dependencyDashboard', label: 'dependency dashboard', setting: 'fixed: bot author + Dependency/Renovate Dashboard title', fixed: true, definition: 'Renovate/Dependabot dashboard issues are bot control panels, not discrete work.' },
      { key: 'holdAdjacent', label: 'hold-adjacent/other', setting: 'fixed: scanner safety remainder', fixed: true, definition: 'Open items not assigned to a named bucket; kept outside until a dedicated classifier exists.' }
    ];

    function hardSuppressState() {
      const hs = _configState.data.hardSuppressLabels || {};
      return {
        needsHuman: Array.isArray(hs.needsHuman) ? hs.needsHuman : ['needs-human'],
        needsDirection: Array.isArray(hs.needsDirection) ? hs.needsDirection : ['needs-direction'],
        needsDecision: Array.isArray(hs.needsDecision) ? hs.needsDecision : ['stage/045-needs-decision'],
        needsSpec: Array.isArray(hs.needsSpec) ? hs.needsSpec : ['needs-spec']
      };
    }

    function stageHardSuppressLabels(next) {
      _configState.data.hardSuppressLabels = Object.assign({}, hardSuppressState(), next);
      const st = hardSuppressState();
      markDirty('labels', 'hard_suppress_labels', {
        needs_human: st.needsHuman,
        needs_direction: st.needsDirection,
        needs_decision: st.needsDecision,
        needs_spec: st.needsSpec
      });
    }

    function renderHardSuppressEditor(key, label, setting) {
      const st = hardSuppressState();
      const list = (st[key] || []).map((l, i) => `<div class="config-list-item"><span>${esc(l)}</span><button class="remove-item" data-action="removeListItem" data-arg0="labels" data-arg1="hard:${key}" data-arg2="${i}" data-arg-types="s,s,j" title="Remove ${esc(l)} from ${esc(label)} labels">✕</button></div>`).join('');
      const inputId = `cfg-hard-${key}-input`;
      return `<div class="config-list mt-2">
        ${list || '<div class="fs-sm text-muted mb-3">No labels — add at least one to keep this bucket active</div>'}
        <div class="config-list-add">
          <input type="text" id="${esc(inputId)}" placeholder="label name" title="Label counted as ${esc(label)} outside work (${esc(setting)}).">
          <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="labels" data-arg1="hard:${key}" data-arg2="${esc(inputId)}" title="Add a ${esc(label)} label">+ Add</button>
        </div>
      </div>`;
    }

    function renderOutsideBucketsPanel(labels, requireLabels) {
      const st = hardSuppressState();
      const rt = reporterTrustState();
      const currentValue = (def) => {
        if (def.key === 'needsDirection') return st.needsDirection.join(', ');
        if (def.key === 'needsDecision') return st.needsDecision.join(', ');
        if (def.key === 'needsSpec') return st.needsSpec.join(', ');
        if (def.key === 'labels') return (labels || []).concat(['do-not-merge']).join(', ') || 'none';
        if (def.key === 'reporterTrust') return rt.enabled ? `enabled; triage labels: ${rt.untrustedRequireLabels.join(', ')}` : 'disabled';
        if (def.key === 'requireLabels') return (requireLabels || []).join(', ') || 'disabled (no required labels)';
        return def.setting;
      };
      const rows = OUTSIDE_BUCKET_DEFS.map(def => `<tr><td><b>${esc(def.label)}</b></td><td>${esc(def.definition)}</td><td><code>${esc(currentValue(def))}</code></td><td>${def.fixed ? 'Fixed scanner rule' : `Edit here in Settings → Labels<br><code>${esc(def.setting)}</code>`}</td></tr>`).join('');
      return `<h4 id="outside-buckets" class="mt-6 mb-3">Triage buckets: what counts as outside</h4>
        <p class="fs-sm text-muted mb-4">The Overview and Governor pages show an <b>outside</b> number. The governor is the policy engine that decides what work the hive does. The outside number counts open work kept out of the actionable band by the owner-controlled rules below. The actionable band is work the hive may pick up. Use this panel to see and change those rules.</p>
        <div class="config-table-wrap mb-4">
          <table class="config-table"><thead><tr><th>Bucket</th><th>Definition</th><th>Current rule</th><th>How to change</th></tr></thead><tbody>${rows}</tbody></table>
        </div>
        <div class="config-grid mb-5">
          <div><div class="fs-sm mb-2"><b>needs-direction labels</b></div><p class="fs-xs text-muted mb-2">Maintainer direction required.</p>${renderHardSuppressEditor('needsDirection', 'needs-direction', 'project.issue_filter.hard_suppress_labels.needs_direction')}</div>
          <div><div class="fs-sm mb-2"><b>needs-decision labels</b></div><p class="fs-xs text-muted mb-2">Maintainer decision required.</p>${renderHardSuppressEditor('needsDecision', 'needs-decision', 'project.issue_filter.hard_suppress_labels.needs_decision')}</div>
          <div><div class="fs-sm mb-2"><b>needs-spec labels</b></div><p class="fs-xs text-muted mb-2">Spec or acceptance criteria required.</p>${renderHardSuppressEditor('needsSpec', 'needs-spec', 'project.issue_filter.hard_suppress_labels.needs_spec')}</div>
        </div>`;
    }

    // Settings → Labels → Close abandoned PRs: stage the whole selection
    // (governor.labels.stage.abandon_close_repos); none clears the opt-in.
    function markDirtyStageAbandonCloseRepos() {
      const el = (this && this.selectedOptions) ? this : document.getElementById('cfg-stage-abandon-close-repos');
      const repos = el ? Array.from(el.selectedOptions).map(o => o.value).filter(Boolean) : [];
      markDirty('labels', 'stage_abandon_close_repos', repos);
    }

    // Settings → Labels → person-PR takeover timer: stage the whole selection
    // (governor.labels.stage.adoption.person_repos / person_human_repos);
    // none clears the opt-in.
    function markDirtyStagePersonRepos() {
      const el = (this && this.selectedOptions) ? this : document.getElementById('cfg-stage-person-repos');
      const repos = el ? Array.from(el.selectedOptions).map(o => o.value).filter(Boolean) : [];
      markDirty('labels', 'stage_adoption_person_repos', repos);
    }
    function markDirtyStagePersonHumanRepos() {
      const el = (this && this.selectedOptions) ? this : document.getElementById('cfg-stage-person-human-repos');
      const repos = el ? Array.from(el.selectedOptions).map(o => o.value).filter(Boolean) : [];
      markDirty('labels', 'stage_adoption_person_human_repos', repos);
    }

    // stageRepoSelectOptions renders project.repos as owner/repo options with
    // the configured ones selected (owner/repo or a bare name), plus any
    // configured entry outside project.repos, kept selected so a save never
    // drops it silently.
    function stageRepoSelectOptions(projectRepos, selectedList) {
      const selected = new Set(selectedList.map(r => String(r).toLowerCase()));
      const known = new Set(projectRepos.map(r => String(r).toLowerCase()));
      return projectRepos.map(r => {
        const full = String(r).toLowerCase();
        const on = selected.has(full) || selected.has(full.slice(full.indexOf('/') + 1));
        return `<option value="${esc(r)}"${on ? ' selected' : ''}>${esc(r)}</option>`;
      }).join('') + selectedList
        .filter(r => { const v = String(r).toLowerCase(); return !known.has(v) && !Array.from(known).some(k => k.slice(k.indexOf('/') + 1) === v); })
        .map(r => `<option value="${esc(r)}" selected>${esc(r)}</option>`).join('');
    }

    // Label-to-priority mapping (hivecommons/hive#22215):
    // governor.labels.priority decides which labels admit a human-filed
    // issue to tier 0 and how they rank inside it. State lives in
    // _configState.data.labelPriority (null = absent: the legacy seeding
    // from HIVE_ACTIONABLE_PRIORITY_LABELS and priority_order) and every
    // edit re-stages the WHOLE array under dirty.labels.label_priority,
    // because the server replaces the list when the key is present.
    const LABEL_PRIORITY_SCALE = ['urgent', 'high', 'medium', 'low', 'none'];

    function labelPriorityDefaults() {
      return ((_configState.data || {}).labelPriorityDefaults || []).map(e => ({ label: e.label || '', priority: e.priority || 'none' }));
    }

    function labelPriorityConfigured() {
      return Array.isArray((_configState.data || {}).labelPriority);
    }

    function labelPriorityState() {
      const dirty = ((_configState.dirty.labels || {}).label_priority);
      if (dirty !== undefined) return Array.isArray(dirty) ? dirty : [];
      if (labelPriorityConfigured()) {
        return _configState.data.labelPriority.map(e => ({ label: e.label || '', priority: e.priority || 'none' }));
      }
      // Absent: show the default mapping the effective ranking is seeded
      // with, so the operator sees the real rows without saving anything.
      return labelPriorityDefaults();
    }

    function stageLabelPriority(entries) {
      if (!_configState.data) _configState.data = {};
      _configState.data.labelPriority = entries;
      markDirty('labels', 'label_priority', entries);
    }

    function labelPriorityEdit(idx, field, value) {
      const entries = labelPriorityState().map(e => Object.assign({}, e));
      if (!entries[idx]) return;
      entries[idx][field] = field === 'priority' ? String(value || 'none').toLowerCase() : String(value || '').trim();
      stageLabelPriority(entries);
    }

    function labelPriorityAdd() {
      stageLabelPriority(labelPriorityState().concat([{ label: '', priority: 'none' }]));
      renderConfigTab(_configState.tab);
    }

    function labelPriorityRemove(idx) {
      stageLabelPriority(labelPriorityState().filter((_, i) => i !== idx));
      renderConfigTab(_configState.tab);
    }

    function labelPriorityRestoreDefaults() {
      stageLabelPriority(labelPriorityDefaults());
      renderConfigTab(_configState.tab);
    }

    // govLabelPriorityErrors validates the staged table before save, the
    // same rules the server enforces: non-empty unique labels, the five
    // scale names, and never `hold` (a hold is hands-off, not a ranking).
    function govLabelPriorityErrors() {
      const seen = new Set();
      for (const e of labelPriorityState()) {
        const label = String(e.label || '').trim();
        if (!label) return 'Every label priority row needs a label name.';
        if (label.toLowerCase() === 'hold') return '"hold" is never a priority label: a hold is hands-off.';
        if (seen.has(label.toLowerCase())) return `Label "${label}" appears more than once in the label priorities.`;
        seen.add(label.toLowerCase());
        if (!LABEL_PRIORITY_SCALE.includes(String(e.priority || '').toLowerCase())) {
          return `Priority for "${label}" must be one of ${LABEL_PRIORITY_SCALE.join(', ')}.`;
        }
      }
      return null;
    }

    function renderLabelPriorityTable() {
      const entries = labelPriorityState();
      const staged = ((_configState.dirty.labels || {}).label_priority) !== undefined;
      const options = (selected) => LABEL_PRIORITY_SCALE.map(p =>
        `<option value="${p}" ${String(selected || 'none') === p ? 'selected' : ''}>${p === 'none' ? 'none (tier 0, unranked)' : p}</option>`).join('');
      const rows = entries.map((e, i) => `<tr>
          <td><input type="text" value="${esc(e.label || '')}" placeholder="label name" title="GitHub label name" data-change-action="labelPriorityEdit" data-arg0="${i}" data-arg1="label" data-arg-types="j,s,w"></td>
          <td><select title="Resolved priority" data-change-action="labelPriorityEdit" data-arg0="${i}" data-arg1="priority" data-arg-types="j,s,v">${options(e.priority)}</select></td>
          <td><button class="remove-item" data-action="labelPriorityRemove" data-arg0="${i}" data-arg-types="j" title="Remove this mapping row">✕</button></td>
        </tr>`).join('');
      return `<div class="config-table-wrap mb-2">
          <table class="config-table"><thead><tr><th>Label ${yamlHint('governor.labels.priority[].label')}</th><th>Priority ${yamlHint('governor.labels.priority[].priority')}</th><th></th></tr></thead><tbody>${rows}</tbody></table>
        </div>
        <div class="config-list-add mb-2">
          <button class="hv-btn btn-primary" data-action="labelPriorityAdd" title="Add a mapping row">+ Add label</button>
          <button class="hv-btn" data-action="labelPriorityRestoreDefaults" title="Replace the table with the default mapping">Restore defaults</button>
        </div>
        ${staged || labelPriorityConfigured() ? '<div class="fs-xs text-muted mb-4">An empty list turns the tier-0 ranking off (membership keeps its legacy source). Applies without restart.</div>' : '<div class="fs-xs text-muted mb-4">Not set in hive.yaml: the table shows the default mapping (seeded from the legacy surfaces below). The first edit writes it explicitly. Applies without restart.</div>'}`;
    }

    function renderGovLabels(labels, holdLabels, requireLabels) {
      const permanentLabels = (holdLabels || []).concat(['do-not-merge']);
      const staticList = permanentLabels.map(l =>
        `<div class="config-list-item" style="opacity:0.7"><span>${esc(l)}</span><span style="font-size:0.65rem;color:var(--muted);margin-left:auto;margin-right:var(--sp-4)">permanent</span></div>`
      ).join('');
      const list = labels.map((l, i) =>
        `<div class="config-list-item"><span>${esc(l)}</span><button class="remove-item" data-action="removeListItem" data-arg0="labels" data-arg1="list" data-arg2="${i}" data-arg-types="s,s,j">✕</button></div>`
      ).join('');
      // Required labels (allow-list) — the OPPOSITE polarity from the exempt
      // list above: exempt = "never touch these", required = "ONLY touch
      // these". Stored as project.issue_filter.require_labels and enforced at
      // the actionable scan, not just in prompts.
      const reqList = (requireLabels || []).map((l, i) =>
        `<div class="config-list-item"><span>${esc(l)}</span><button class="remove-item" data-action="removeListItem" data-arg0="labels" data-arg1="require" data-arg2="${i}" data-arg-types="s,s,j">✕</button></div>`
      ).join('');
      const automergeLabel = (_configState.dirty.labels && _configState.dirty.labels.automerge !== undefined)
        ? _configState.dirty.labels.automerge
        : (_configState.data.automergeLabel || '');
      const writingGuide = (_configState.dirty.labels && _configState.dirty.labels.writing_guide !== undefined)
        ? _configState.dirty.labels.writing_guide
        : (_configState.data.writingGuide || '');
      const stageLabelsOn = (_configState.dirty.labels && _configState.dirty.labels.stage_enabled !== undefined)
        ? _configState.dirty.labels.stage_enabled
        : (_configState.data.stageLabelsEnabled !== false);
      const stageDwell = (_configState.dirty.labels && _configState.dirty.labels.stage_dwell !== undefined)
        ? _configState.dirty.labels.stage_dwell
        : (_configState.data.stageLabelsDwell || '');
      const stageLabelsDebounce = _configState.dirty.labels?.stage_labels_debounce ?? _configState.data.stageLabelsDebounce ?? '';
      const stageNudgeOn = (_configState.dirty.labels && _configState.dirty.labels.stage_nudge_enabled !== undefined)
        ? _configState.dirty.labels.stage_nudge_enabled
        : (_configState.data.stageNudgeEnabled !== false);
      const stageNudgeRenudge = (_configState.dirty.labels && _configState.dirty.labels.stage_nudge_renudge_interval !== undefined)
        ? _configState.dirty.labels.stage_nudge_renudge_interval
        : (_configState.data.stageNudgeRenudge || '');
      const nudgeRepeatAfter = (_configState.dirty.labels && _configState.dirty.labels.nudge_repeat_after !== undefined)
        ? _configState.dirty.labels.nudge_repeat_after
        : (_configState.data.nudgeRepeatAfter || '');
      const filedForHelpReleaseAfter = (_configState.dirty.labels && _configState.dirty.labels.filed_for_help_release_after !== undefined)
        ? _configState.dirty.labels.filed_for_help_release_after
        : (_configState.data.filedForHelpReleaseAfter || '');
      const stageNudgeCICooldown = (_configState.dirty.labels && _configState.dirty.labels.stage_nudge_ci_failure_cooldown !== undefined)
        ? _configState.dirty.labels.stage_nudge_ci_failure_cooldown
        : (_configState.data.stageNudgeCICooldown || '');
      const stagePresenceWindow = (_configState.dirty.labels && _configState.dirty.labels.stage_presence_window !== undefined)
        ? _configState.dirty.labels.stage_presence_window
        : (_configState.data.stagePresenceWindow || '');
      const stageAdoptionOn = (_configState.dirty.labels && _configState.dirty.labels.stage_adoption_enabled !== undefined)
        ? _configState.dirty.labels.stage_adoption_enabled
        : (_configState.data.stageAdoptionEnabled !== false);
      const stageAdoptionMaintainerPolicy = (_configState.dirty.labels && _configState.dirty.labels.stage_adoption_maintainer_policy !== undefined)
        ? _configState.dirty.labels.stage_adoption_maintainer_policy
        : (_configState.data.stageAdoptionMaintainerPolicy || 'adopt');
      const stageAdoptionMaintainerOptions = [
        ['adopt', 'adopt — a clanker PR whose hive disconnected is adopted whoever wrote it, repo role ignored (default)'],
        ['ask', 'ask — never adopt a maintainer\'s PR unseen; mark it for an owner decision, with Adopt in the activity monitor'],
        ['never', 'never — the hive never takes over a maintainer\'s PR and releases any adoption of one'],
      ].map(([v, label]) => `<option value="${v}" ${stageAdoptionMaintainerPolicy === v ? 'selected' : ''}>${esc(label)}</option>`).join('');
      const stageStalledQuietOn = (_configState.dirty.labels && _configState.dirty.labels.stage_stalled_require_quiet !== undefined)
        ? _configState.dirty.labels.stage_stalled_require_quiet
        : (_configState.data.stageStalledRequireQuiet !== false);
      const stageEngineMode = (_configState.dirty.labels && _configState.dirty.labels.stage_engine_mode !== undefined)
        ? _configState.dirty.labels.stage_engine_mode
        : (_configState.data.stageEngineMode || 'enforce');
      const stageEngineModeOptions = [['shadow', 'shadow — engine derives, writes nothing (dry run)'], ['enforce', 'enforce — engine writes (default)']]
        .map(([v, label]) => `<option value="${v}" ${stageEngineMode === v ? 'selected' : ''}>${esc(label)}</option>`).join('');
      const stageGraceOnline = (_configState.dirty.labels && _configState.dirty.labels.stage_grace_online !== undefined)
        ? _configState.dirty.labels.stage_grace_online
        : (_configState.data.stageGraceOnline || '');
      const stageGraceOffline = (_configState.dirty.labels && _configState.dirty.labels.stage_grace_offline !== undefined)
        ? _configState.dirty.labels.stage_grace_offline
        : (_configState.data.stageGraceOffline || '');
      // governor.labels.stage.abandon_after / abandon_close_repos: the stale
      // contributor PR idle clock and the repositories that close abandoned
      // PRs (ACMM L6 only). The repo list offers project.repos as owner/repo
      // and keeps a configured entry outside it selected, so a save never
      // drops it silently.
      const stageAbandonAfter = (_configState.dirty.labels && _configState.dirty.labels.stage_abandon_after !== undefined)
        ? _configState.dirty.labels.stage_abandon_after
        : (_configState.data.stageAbandonAfter || '');
      // governor.labels.stage.abandon_after_trusted: the same clock for a
      // trusted contributor's PR ("" = never flagged).
      const stageAbandonAfterTrusted = (_configState.dirty.labels && _configState.dirty.labels.stage_abandon_after_trusted !== undefined)
        ? _configState.dirty.labels.stage_abandon_after_trusted
        : (_configState.data.stageAbandonAfterTrusted || '');
      const stageAbandonCloseRepos = (_configState.dirty.labels && _configState.dirty.labels.stage_abandon_close_repos !== undefined)
        ? _configState.dirty.labels.stage_abandon_close_repos
        : (Array.isArray(_configState.data.stageAbandonCloseRepos) ? _configState.data.stageAbandonCloseRepos : []);
      const stageAbandonProjectRepos = Array.isArray(_configState.data.repos) ? _configState.data.repos : [];
      const stageAbandonSelected = new Set(stageAbandonCloseRepos.map(r => String(r).toLowerCase()));
      const stageAbandonKnown = new Set(stageAbandonProjectRepos.map(r => String(r).toLowerCase()));
      const stageAbandonRepoOptions = stageAbandonProjectRepos.map(r => {
        const full = String(r).toLowerCase();
        const on = stageAbandonSelected.has(full) || stageAbandonSelected.has(full.slice(full.indexOf('/') + 1));
        return `<option value="${esc(r)}"${on ? ' selected' : ''}>${esc(r)}</option>`;
      }).join('') + stageAbandonCloseRepos
        .filter(r => { const v = String(r).toLowerCase(); return !stageAbandonKnown.has(v) && !Array.from(stageAbandonKnown).some(k => k.slice(k.indexOf('/') + 1) === v); })
        .map(r => `<option value="${esc(r)}" selected>${esc(r)}</option>`).join('');
      const stageAbandonRepoSize = Math.min(Math.max(stageAbandonProjectRepos.length || 3, 3), 8);
      // governor.labels.stage.adoption.person_after / person_grace /
      // person_repos / person_human_repos: the opt-in timer for a person's
      // sent-back PR (hivecommons/hive#19395; ACMM L6 only).
      const stagePersonDirty = (key, fallback) => (_configState.dirty.labels && _configState.dirty.labels[key] !== undefined)
        ? _configState.dirty.labels[key] : fallback;
      const stagePersonAfter = stagePersonDirty('stage_adoption_person_after', _configState.data.stageAdoptionPersonAfter || '');
      const stagePersonGrace = stagePersonDirty('stage_adoption_person_grace', _configState.data.stageAdoptionPersonGrace || '');
      const stagePersonRepos = stagePersonDirty('stage_adoption_person_repos', Array.isArray(_configState.data.stageAdoptionPersonRepos) ? _configState.data.stageAdoptionPersonRepos : []);
      const stagePersonHumanRepos = stagePersonDirty('stage_adoption_person_human_repos', Array.isArray(_configState.data.stageAdoptionPersonHumanRepos) ? _configState.data.stageAdoptionPersonHumanRepos : []);
      const stagePersonRepoOptions = stageRepoSelectOptions(stageAbandonProjectRepos, stagePersonRepos);
      const stagePersonHumanRepoOptions = stageRepoSelectOptions(stageAbandonProjectRepos, stagePersonHumanRepos);
      return `
        ${renderOutsideBucketsPanel(labels, requireLabels)}
        <h4 style="margin:var(--sp-0) var(--sp-0) var(--sp-3)">Exempt labels (deny-list)</h4>
        <p style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:14px">Labels that filter issues <b>out</b> of the actionable issues list, and PRs out of the mergeable PRs list. An issue carrying one of these is never agent work. Agents receive the filtered lists as variables in their kick prompts. A kick is the prompt that starts an agent's work session.</p>
        <p class="muted-xs mb-4" style="font-style:italic">Permanent labels cannot be removed. Hold labels also appear in the On Hold section of the dashboard.</p>
        <div class="config-list">
          ${staticList}
          <div style="border-top:1px solid var(--border);margin:var(--sp-3) var(--sp-0)"></div>
          ${list || '<div class="fs-sm text-muted mb-3">No additional exempt labels</div>'}
          <div class="config-list-add">
            <input type="text" id="cfg-label-input" placeholder="label name" title="GitHub label name to exempt from actionable issues and mergeable PRs.">
            <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="labels" data-arg1="list" data-arg2="cfg-label-input" title="Add this label to the exempt list">+ Add</button>
          </div>
        </div>
        <h4 class="mt-6 mb-3">Required labels (allow-list)</h4>
        <p class="fs-sm text-muted mb-4">The opposite of the exempt list above. When this list is non-empty, agents may <b>only</b> start work on issues carrying at least one of these labels. Think "only work approved issues". Empty means every issue is eligible (the default). Exempt labels above still win on conflict. PRs and the Hold list are unaffected. Matching is exact and case-insensitive.</p>
        <div class="config-list">
          ${reqList || '<div class="fs-sm text-muted mb-3">No required labels — agents may work every actionable issue</div>'}
          <div class="config-list-add">
            <input type="text" id="cfg-require-label-input" placeholder="label name" title="GitHub label an issue must carry before agents may work it (e.g. an approval/queue label).">
            <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="labels" data-arg1="require" data-arg2="cfg-require-label-input" title="Add this label to the required (allow) list">+ Add</button>
          </div>
        </div>
        <h4 class="mt-6 mb-3">Label priorities</h4>
        <p class="fs-sm text-muted mb-2">Maps GitHub labels to the normalised priority scale shared with Jira and Projects ${yamlHint('governor.labels.priority')} ${settingHelpMark('settings', 'labels', 'Label priorities', `Which labels move a human-filed issue to the front of the kick list, and how they rank there. The front of the list is tier 0. urgent ranks first, then high, medium and low. Rows with the same priority keep their table order. Everything else in tier 0 is oldest first. none keeps a label in tier 0 without ranking it. This key replaces the legacy governor.labels.priority_order[] key and the HIVE_ACTIONABLE_PRIORITY_LABELS env var. Both still work when this key is absent; a conflict logs a boot warning. A bead is a record in the hive's work ledger. Beads filed for issues with a mapped label get the mapped priority.`)}</p>
        ${renderLabelPriorityTable()}
        <h4 class="mt-6 mb-3">Auto-merge queue label</h4>
        <div class="config-field">
          <label for="cfg-automerge-label">Queue label ${yamlHint('governor.labels.automerge')} ${settingHelpMark('settings', 'labels', 'Auto-merge queue label', `The label a merger or owner queue action applies to a PR to queue it for auto-merge. Configurable because the label lives in the managed repository, where a convention may already exist (Prow-style projects use lgtm). Empty uses the default.`)}</label>
          <input type="text" id="cfg-automerge-label" value="${esc(automergeLabel)}" placeholder="${esc(_configState.data.automergeLabelDefault || 'lgtm')}" data-change-action="markDirty" data-arg0="labels" data-arg1="automerge" data-arg-types="s,s,w">
          <div class="config-help">Label applied by the merger queue; default is ${esc(_configState.data.automergeLabelDefault || 'lgtm')}. Requires restart.</div>
        </div>
        <h4 class="mt-6 mb-3">Stage labels</h4>
        <div class="config-toggle"><div class="config-toggle-switch ${stageLabelsOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="labels" data-key="stage_enabled"></div><span class="config-toggle-label">Hive-owned stage/NN labels ${yamlHint('governor.labels.stage.enabled')} ${settingHelpMark('settings', 'labels', 'Stage labels', `Each eval cycle the hive writes exactly one stage/NN-* label on every open issue and PR. The eval cycle is the governor's regular planning pass. The stage names are review-pending, reviewed, fixing, returned-to-contributor, adopted-by-hive, awaiting-merge-admission, needs-decision, ready-for-human-merge, pre-merge-soak and merge-queue. The hive also writes a role/* admission-tier label and an author/* label. The author label says who wrote the PR: human, clanker (a contributor's own agent) or hive (this hive). The hive adds stage/stalled when nobody has touched the item for the stage's dwell. Dwell is how long an item may sit in a stage. A backward move is a one-line stage comment and an entry in the dashboard's transition history, not a label. Labels are written only on change. See docs/labels-and-control-signals.md.`)}</span></div>
        <div class="config-toggle"><div class="config-toggle-switch ${stageStalledQuietOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="labels" data-key="stage_stalled_require_quiet"></div><span class="config-toggle-label">stage/stalled means no activity ${yamlHint('governor.labels.stage.stalled.require_quiet')} ${settingHelpMark('settings', 'labels', 'Stalled requires quiet', `On (default): stage/stalled is applied only when nobody but the hive has touched the item for the stage's dwell. Touch means a head push, comment, review, CI state or label. The label is never applied while required checks are running. It also waits while the reviewer verdict for the current head is pending. Those waits are on the hive. Any activity clears stage/stalled at once. Off: the dwell is measured from entering the stage. See docs/labels-and-control-signals.md.`)}</span></div>
        <div class="config-field">
          <label for="cfg-stage-engine-mode">Central stage engine mode ${yamlHint('governor.labels.stage.engine.mode')} ${settingHelpMark('settings', 'labels', 'Central stage engine', `ADR-0025: one reconciler derives every stage/NN label through one writer. enforce (default): the engine's derivation is written. Its admission table counts out-of-order transitions (/api/status.stageEngine). shadow: a pause. The engine derives and counts but writes nothing. Stage labels stay exactly as found until the mode returns to enforce. The sweep is the hive's regular pass over open work. Takes effect on the next sweep, no restart.`)}</label>
          <select id="cfg-stage-engine-mode" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_engine_mode" data-arg-types="s,s,v">${stageEngineModeOptions}</select>
          <div class="config-help"><code>enforce</code> is the default. <code>shadow</code> pauses every stage write (dry run). No restart needed.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-labels-debounce">Stage label debounce ${yamlHint('governor.labels.stage.debounce')}</label>
          <input type="text" id="cfg-stage-labels-debounce" value="${esc(stageLabelsDebounce)}" placeholder="Off" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_labels_debounce" data-arg-types="s,s,w">
          <div class="config-help">Wait for a PR's next stage to stay stable before changing its GitHub stage label. Brief flips then don't repeatedly trigger label-based workflows. The stage itself still changes immediately. Enter a Go duration such as <code>15m</code> (maximum <code>1h</code>); blank or <code>0</code> turns the delay off.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-dwell">Dwell overrides ${yamlHint('governor.labels.stage.dwell.<key>')}</label>
          <input type="text" id="cfg-stage-dwell" value="${esc(stageDwell)}" placeholder="review-pending=1h, awaiting-merge-admission=30m, needs-author=24h, returned-to-contributor=24h" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_dwell" data-arg-types="s,s,w">
          <div class="config-help">How long an item may sit in a stage before it gets <code>stage/stalled</code>; comma-separated <code>slug=duration</code>, <code>0</code> = never. Unset stages use the built-in table.</div>
        </div>
        <div class="config-toggle"><div class="config-toggle-switch ${stageNudgeOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="labels" data-key="stage_nudge_enabled"></div><span class="config-toggle-label">Contributor nudge on returned-to-contributor ${yamlHint('governor.labels.stage.contributor_nudge.enabled')} ${settingHelpMark('settings', 'labels', 'Contributor nudge', `A contributor's PR enters stage/072-returned-to-contributor when CI is red, changes are requested, or it conflicts. The hive then posts ONE @-mention comment per head. The comment lists the failing checks and review asks. The relay is the connection a contributor's agent uses to get work from the hive. For a relay contributor the hive also pushes a fix-pr task to their relay session. The task runs as a parallel sub-session when the relay advertises parallel_sessions; otherwise it preempts the current task. The PR is re-nudged once at the stall threshold. Cap: 2 per head. See docs/labels-and-control-signals.md.`)}</span></div>
        <div class="config-field">
          <label for="cfg-stage-nudge-renudge">Re-nudge interval ${yamlHint('governor.labels.stage.contributor_nudge.renudge_interval')}</label>
          <input type="text" id="cfg-stage-nudge-renudge" value="${esc(stageNudgeRenudge)}" placeholder="unset (uses re-nudge after)" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_nudge_renudge_interval" data-arg-types="s,s,w">
          <div class="config-help">Legacy override: Go duration before the single re-nudge; empty defers to the re-nudge-after setting below.</div>
        </div>
        <div class="config-field">
          <label for="cfg-nudge-repeat-after">Re-nudge after ${yamlHint('auto_merge.nudge_repeat_after')}</label>
          <input type="text" id="cfg-nudge-repeat-after" value="${esc(nudgeRepeatAfter)}" placeholder="72h" data-change-action="markDirty" data-arg0="labels" data-arg1="nudge_repeat_after" data-arg-types="s,s,w">
          <div class="config-help">How long a contributor PR must stay red, for the same reason, before its nudge comment is rewritten once more. The rewrite is the last; the comment is <code>hive:contributor-nudge</code>. Empty = 72h.</div>
        </div>
        <div class="config-field">
          <label for="cfg-filed-for-help-release-after">Release filed-for-help issues after ${yamlHint('project.filed_for_help_release_after')}</label>
          <input type="text" id="cfg-filed-for-help-release-after" value="${esc(filedForHelpReleaseAfter)}" placeholder="unset (keep the marker)" data-change-action="markDirty" data-arg0="labels" data-arg1="filed_for_help_release_after" data-arg-types="s,s,w">
          <div class="config-help">An issue an agent filed without a claim is left for outside help. The filing agent may not claim it. Set a Go duration such as <code>24h</code> to hand it back to the filer once the issue is that old. The value <code>off</code> never marks self-filed issues. Empty keeps the marker until a maintainer removes it.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-nudge-ci-cooldown">CI-failure nudge cooldown ${yamlHint('governor.labels.stage.contributor_nudge.ci_failure_cooldown')}</label>
          <input type="text" id="cfg-stage-nudge-ci-cooldown" value="${esc(stageNudgeCICooldown)}" placeholder="6h" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_nudge_ci_failure_cooldown" data-arg-types="s,s,w">
          <div class="config-help">After a CI-failure nudge, a new head may fail a different set of checks within this window. That failure is folded into the PR's existing <code>hive:contributor-nudge</code> comment. It does not count as a fresh nudge. Empty = 6h.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-presence-window">Contributor presence window ${yamlHint('governor.labels.stage.presence_window')}</label>
          <input type="text" id="cfg-stage-presence-window" value="${esc(stagePresenceWindow)}" placeholder="15m" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_presence_window" data-arg-types="s,s,w">
          <div class="config-help">A contributor counts as online when their relay heartbeat is within this window. Online contributors get the fix-pr interrupt immediately. Offline ones get only the comment; their fix waits in the queue.</div>
        </div>
        <div class="config-toggle"><div class="config-toggle-switch ${stageAdoptionOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="labels" data-key="stage_adoption_enabled"></div><span class="config-toggle-label">Adopt red contributor PRs after the grace ${yamlHint('governor.labels.stage.adoption.enabled')} ${settingHelpMark('settings', 'labels', 'Adopt red contributor PRs', `A nudged contributor PR that is still red after its grace is adopted. The grace is 2h for an online contributor and 1h offline (both set below). The hive moves the PR to stage/074-adopted-by-hive. It pushes hive/adopt-N at the contributor's head, keeping the commits and sign-off. It opens a superseding App PR that carries the original Closes lines, and comments once on the original. The scanner's red-PR fix-first kick then rebases and fixes CI on that branch. The original closes automatically when the superseding PR merges. Off: the PR stays in 072 and just stalls. See docs/labels-and-control-signals.md.`)}</span></div>
        <div class="config-field">
          <label for="cfg-stage-adoption-maintainer-policy">When the PR author maintains the repository ${yamlHint('governor.labels.stage.adoption.maintainer_policy')} ${settingHelpMark('settings', 'labels', 'Adoption of a maintainer\'s PR', `What adoption does when the author of a nudged author/clanker PR holds admin or maintain on the repository. The adopt mode (default) ignores the role. A clanker PR is adoptable on disconnect like any other. Before this default, a maintainer's own hive PR sat at 072 for 26h with its hive offline (hivecommons/hive#14524). The ask mode makes the hive ask first. The activity monitor row reads "waiting on @author (maintainer, offline Nh) — adopt?" and its menu offers Adopt now. Adopt now queues the same adoption as a contributor going offline. If nobody answers for as long as the author was given, the hive adopts the PR (hivecommons/hive#27329). Release to the fix queue, Reroute or a hold label stops that. The never mode is the pre-#14524 rule. A maintainer's PR is never taken over, and an existing adoption of one is released. Human-authored PRs are never adopted under any setting.`)}</label>
          <select id="cfg-stage-adoption-maintainer-policy" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_adoption_maintainer_policy" data-arg-types="s,s,v">${stageAdoptionMaintainerOptions}</select>
          <div class="config-help">Adopt ignores the repo role and adopts on disconnect like any clanker PR. Ask asks the owner first, with an Adopt now action, and adopts when the question goes unanswered. Never is hands-off, and releases an existing adoption.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-grace-online">Online contributor grace ${yamlHint('governor.labels.stage.contributor_grace_online')}</label>
          <input type="text" id="cfg-stage-grace-online" value="${esc(stageGraceOnline)}" placeholder="2h" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_grace_online" data-arg-types="s,s,w">
          <div class="config-help">Go duration after the nudge before an online contributor's red PR is adopted. The relay interrupt went unanswered and no new head was pushed.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-grace-offline">Offline contributor grace ${yamlHint('governor.labels.stage.contributor_grace_offline')}</label>
          <input type="text" id="cfg-stage-grace-offline" value="${esc(stageGraceOffline)}" placeholder="1h" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_grace_offline" data-arg-types="s,s,w">
          <div class="config-help">Go duration after the comment-only nudge before an offline or external author's red PR is adopted. With live hub presence the hive instead waits ${yamlHint('governor.labels.stage.adoption.after_offline')} (default 15m) after a registered relay's last heartbeat. The hub is the coordinator this hive reports to. For an author with no profile here it waits ${yamlHint('governor.labels.stage.adoption.after_unregistered')} (default 15m). With ${yamlHint('governor.labels.stage.adoption.in_place')} (default on) the hive adopts in place on the PR's own branch when GitHub permits. It does not open a superseding PR. An in-place adoption keeps a changed head only when GitHub links the commit to the App bot ${yamlHint('governor.labels.stage.adoption.strict_attribution')} (default on). Otherwise the hive hands the PR back to the contributor. Once the hive owns the head, the contributor lane merges it under the hive's own authority. The contributor lane is the path for work by outside contributors. The merge needs the hive-authored gates to pass. The gates are CI green on the adopted head, reviewer verdict, DCO, diff fences and soak. Soak is an admitted PR's waiting period before merge. The original author's trust tier is not required ${yamlHint('governor.labels.stage.adoption.auto_merge')} (default on). When the hive supersedes instead, it closes the original in the same pass that opens its copy. The close leaves one note naming the copy, <code>hive/superseded</code>. The hive reopens the original if the copy is closed unmerged or red at two heads. ${yamlHint('governor.labels.stage.adoption.supersede.close_first')} (default on). Off keeps the original open at stage 074 until the copy merges. A clanker- or hive-authored original closes in that pass by policy, even without the repo's write-back opt-in label. The copy carries its commits and sign-off. ${yamlHint('governor.labels.stage.adoption.close_superseded')} (default <code>on_adopt</code>). <code>on_merge</code> waits for the copy to merge. A person's PR always waits unless the label is present. A copy that conflicts with the base is handed to the fixer's rebase-resolve episode: two attempts, then stage 085 <code>rebase-failed-twice</code>. A fixer rebase attempt that sees no push within ${yamlHint('governor.labels.stage.adoption.rebase_attempt_timeout')} (default 15m) counts as failed. An in-place adoption whose attempts are spent re-homes to a superseding PR at once. An adoption attempt that opened nothing is retried once the author's clanker has stayed offline for ${yamlHint('governor.labels.stage.adoption.offline_grace')} (default 30m).</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-abandon-after">Abandon idle contributor PRs after ${yamlHint('governor.labels.stage.abandon_after')} ${settingHelpMark('settings', 'labels', 'Abandoned contributor PRs', `The stale contributor PR idle clock. A contributor PR is flagged abandoned when it sits idle for this long. Idle means no push, comment or review from anyone but the hive. The PR must be parked at stage/071-needs-author, or at stage/085-needs-decision with an adoption-stalled reason. That reason means the hive adopted it but has nothing it can push. The stage does not change. The row reads "abandoned Nd: &lt;the original blocker&gt;". The PR moves to the inbox's "Stale: close or take over" group, the review_queue to_close count. The delegate recommends closing it as stale, or a person taking it over; it never does either itself. An issue it locks shows withheld covering_pr_stalled instead of open_pr_claim or open_pr_linked. The issue stays locked: whether to close or take over another author's PR is the owner's call. Only a head push the hive did not make restarts the clock and clears the flag. A new comment or review by a person does the same. Label, CI and verdict changes and the hive's own comments do not. Comments other hive processes post, the review swarm's, do count. The review swarm is several reviewers working on the same review. Maintainers' PRs are never flagged: this hive's owners (dashboard.authorized_users), OWNER, MEMBER and COLLABORATOR authors, and trusted bots. A trusted contributor's PR (role/trusted, none of those) follows the trusted contributor timer below instead. Empty or 0 is off (the default).`)}</label>
          <input type="text" id="cfg-stage-abandon-after" value="${esc(stageAbandonAfter)}" placeholder="off (e.g. 168h)" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_abandon_after" data-arg-types="s,s,w">
          <div class="config-help">Go duration such as <code>168h</code> (7 days); empty or <code>0</code> = off, nothing changes. Applies to contributor PRs only.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-abandon-after-trusted">Abandon idle trusted contributor PRs after ${yamlHint('governor.labels.stage.abandon_after_trusted')} ${settingHelpMark('settings', 'labels', 'Trusted contributor idle timer', `The idle clock above, with a longer threshold for a trusted contributor. A trusted contributor is an author the hive trusts only through the contributor tier. The trust comes from role/trusted in the contributor registry, or from a claim. They are not one of this hive's owners, not an OWNER, MEMBER or COLLABORATOR author, and not a trusted bot. Such a PR gets more time because its author is trusted, but it does not sit forever. Idle this long, it is flagged abandoned exactly like any contributor PR. Its row says "(trusted contributor timer)". In a repository selected under Close abandoned PRs it gets the same notice, 24-hour grace and close. Must be at least the threshold above, and works only while that is set. Maintainers' PRs are never flagged. Empty or 0 never flags a trusted contributor's PR (the default, as before).`)}</label>
          <input type="text" id="cfg-stage-abandon-after-trusted" value="${esc(stageAbandonAfterTrusted)}" placeholder="never (e.g. 336h)" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_abandon_after_trusted" data-arg-types="s,s,w">
          <div class="config-help">Go duration such as <code>336h</code> (14 days), at least the idle time above; empty or <code>0</code> = never, nothing changes.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-abandon-close-repos">Close abandoned PRs in ${yamlHint('governor.labels.stage.abandon_close_repos[]')} ${settingHelpMark('settings', 'labels', 'Close abandoned PRs', `Per-repository opt-in, off for every repository by default, and only at ACMM L6 (Autonomous), like supersession_sweep.close_contributor_prs. ACMM levels say how much the hive may do on its own; L6 is the highest. In a selected repository the hive posts one polite notice on an abandoned contributor PR. It waits 24 hours, then closes the PR with a comment saying how to reopen. It closes only if no one but the hive pushed, commented or reviewed since the notice. The PR must also carry no hold label and no hive/keep-open label. Either label added during the grace cancels the countdown. Once removed, the hive warns again and waits a full grace. Needs the idle clock above set.`)}</label>
          <select id="cfg-stage-abandon-close-repos" multiple size="${stageAbandonRepoSize}" data-change-action="markDirtyStageAbandonCloseRepos">${stageAbandonRepoOptions}</select>
          <div class="config-help">Ctrl/Cmd-click to select. No selection = the hive never closes an abandoned PR. Only at ACMM L6.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-person-after">Take over a person's idle PR after ${yamlHint('governor.labels.stage.adoption.person_after')} ${settingHelpMark('settings', 'labels', 'Person PR takeover timer', `Opt-in timer for a person's sent-back PR. That is an owner's agent-written PR, or one labelled author/human, waiting on its author at stage/071-needs-author or stage/072-returned-to-contributor. Without it the hive never takes such a PR over on its own; only an operator's Adopt now does. With it set, the timer applies in a repository selected below for the PR's kind (ACMM L6 only). The PR must have had no push, comment or review from anyone but the hive for this long. It must have been sent back for work the hive can do. That is a merge conflict, a failed check, or a change request from the review swarm or a review bot. It then gets one notice. The hive takes the PR over when the grace below has passed with no push, comment or review. There must also be no hold, do-not-merge, needs-human or hive/keep-open label, and no change request from a person. The takeover uses the same path as Adopt now: a hive copy that keeps the author's commits and sign-off. The original is left open until the copy merges. A PR from a fork is never taken over. A person's change request means a person is engaged, so the hive keeps waiting. The hive's own comments, label changes and CI results do not restart the clock. Let hive decide never takes over a person's PR either way. Empty or 0 is off (the default).`)}</label>
          <input type="text" id="cfg-stage-person-after" value="${esc(stagePersonAfter)}" placeholder="off (e.g. 24h)" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_adoption_person_after" data-arg-types="s,s,w">
          <div class="config-help">Go duration such as <code>24h</code>; empty or <code>0</code> = off, nothing changes. Applies only in the repositories selected below.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-person-grace">Takeover grace after the notice ${yamlHint('governor.labels.stage.adoption.person_grace')} ${settingHelpMark('settings', 'labels', 'Person PR takeover grace', `How long the hive waits after posting its takeover notice on a person's idle PR. Only then does it take the PR over. A push, comment or review in that time cancels the countdown. So does a hold, do-not-merge, needs-human or hive/keep-open label. Once the PR is idle again the hive warns again and waits a full grace. Before the takeover the hive reads the PR's comments and reviews once more. Empty or 0 means the default, 24h: there is no takeover without a grace.`)}</label>
          <input type="text" id="cfg-stage-person-grace" value="${esc(stagePersonGrace)}" placeholder="24h" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_adoption_person_grace" data-arg-types="s,s,w">
          <div class="config-help">Go duration; empty or <code>0</code> = 24h (the default).</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-person-repos">Take over owners' agent PRs in ${yamlHint('governor.labels.stage.adoption.person_repos[]')} ${settingHelpMark('settings', 'labels', 'Take over owners agent PRs', `Repositories where the takeover timer above applies to the agent-written PRs of this hive's owners. Those are PRs by an author in dashboard.authorized_users that are not labelled author/human. Off for every repository by default, and only at ACMM L6 (Autonomous). Needs the timer above set.`)}</label>
          <select id="cfg-stage-person-repos" multiple size="${stageAbandonRepoSize}" data-change-action="markDirtyStagePersonRepos">${stagePersonRepoOptions}</select>
          <div class="config-help">Ctrl/Cmd-click to select. No selection = the hive never takes over an owner's PR on its own. Only at ACMM L6.</div>
        </div>
        <div class="config-field">
          <label for="cfg-stage-person-human-repos">Take over hand-written PRs in ${yamlHint('governor.labels.stage.adoption.person_human_repos[]')} ${settingHelpMark('settings', 'labels', 'Take over hand-written PRs', `Repositories where the takeover timer above applies to hand-written PRs labelled author/human, an owner's or anyone else's. A separate switch from the owners' agent PRs: a person's own PR is further from the offline-agent case. Off for every repository by default, and only at ACMM L6 (Autonomous). Needs the timer above set.`)}</label>
          <select id="cfg-stage-person-human-repos" multiple size="${stageAbandonRepoSize}" data-change-action="markDirtyStagePersonHumanRepos">${stagePersonHumanRepoOptions}</select>
          <div class="config-help">Ctrl/Cmd-click to select. No selection = the hive never takes over a hand-written PR on its own. Only at ACMM L6.</div>
        </div>
        ${renderReporterTrustBlock()}
        <h4>Writing guide</h4>
        <div class="config-field">
          <label for="cfg-writing-guide">Project writing guide</label>
          <textarea id="cfg-writing-guide" rows="7" placeholder="No writing guide is set." data-input-action="markDirty" data-change-action="markDirty" data-arg0="labels" data-arg1="writing_guide" data-arg-types="s,s,v">${esc(writingGuide)}</textarea>
          <div class="fs-xs text-muted mt-2">
            Lands as <code>${'${WRITING_GUIDE}'}</code> before the body template in every issue/PR-filing kick and now in review-swarm comments.
            See <a class="text-accent" href="https://github.com/hivecommons/hive/blob/v5/src/docs/agent-configuration.md#writing-guide-how-issues-and-prs-should-read-projectwriting_guide" target="_blank" rel="noopener">Writing guide docs ↗</a>.
          </div>
        </div>`;
    }

    // Reporter trust (hivecommons/hive#9665): gate agent work on WHO filed the
    // issue. Trusted reporters (by GitHub association or explicit login) are
    // admitted by the ordinary rules; anyone else's issue needs a triage label
    // first. The merge-side hold for the same reporters lives on the Repos tab.
    // State: _configState.data.reporterTrust as served by GET /api/config/governor;
    // every edit re-stages the WHOLE block under dirty.labels.reporter_trust,
    // because the server merges absent fields as "unchanged" and we want one
    // coherent save.
    const REPORTER_ASSOCIATION_HELP = {
      OWNER: 'Repository or organization owner',
      MEMBER: 'Member of the organization that owns the repo',
      COLLABORATOR: 'Invited as a collaborator on the repo',
      CONTRIBUTOR: 'Has had a commit merged before — one typo fix counts, so this is NOT trusted by default',
      FIRST_TIME_CONTRIBUTOR: 'Opening their first contribution to this repo',
      FIRST_TIMER: 'Opening their first contribution on GitHub at all',
      NONE: 'No relationship to the repo'
    };

    function reporterTrustState() {
      const d = _configState.data.reporterTrust || {};
      return {
        enabled: !!d.enabled,
        trustedAssociations: Array.isArray(d.trustedAssociations) ? d.trustedAssociations : ['OWNER', 'MEMBER', 'COLLABORATOR'],
        trustedLogins: Array.isArray(d.trustedLogins) ? d.trustedLogins : [],
        untrustedRequireLabels: Array.isArray(d.untrustedRequireLabels) ? d.untrustedRequireLabels : ['triage/accepted'],
        knownAssociations: Array.isArray(d.knownAssociations) && d.knownAssociations.length
          ? d.knownAssociations
          : ['OWNER', 'MEMBER', 'COLLABORATOR', 'CONTRIBUTOR', 'FIRST_TIME_CONTRIBUTOR', 'FIRST_TIMER', 'NONE'],
        clankerRequested: !!d.clankerRequested,
        clankerRequestedLabel: typeof d.clankerRequestedLabel === 'string' ? d.clankerRequestedLabel : 'clanker-requested',
        clankerRequestedAddendum: typeof d.clankerRequestedAddendum === 'string' ? d.clankerRequestedAddendum : '',
        clankerRequestedAction: typeof d.clankerRequestedAction === 'string' ? d.clankerRequestedAction : 'park',
        clankerRequestedApprovedTiers: Array.isArray(d.clankerRequestedApprovedTiers)
          ? d.clankerRequestedApprovedTiers
          : ['trusted', 'merger', 'advisor'],
        clankerRequestedApprovedTiersSet: !!d.clankerRequestedApprovedTiersSet,
        clankerRequestedApprovedUsers: Array.isArray(d.clankerRequestedApprovedUsers) ? d.clankerRequestedApprovedUsers : [],
        clankerRequestedCloseMessage: typeof d.clankerRequestedCloseMessage === 'string' ? d.clankerRequestedCloseMessage : '',
        clankerRequestedParkMessage: typeof d.clankerRequestedParkMessage === 'string' ? d.clankerRequestedParkMessage : '',
        knownClankerActions: Array.isArray(d.knownClankerActions) && d.knownClankerActions.length ? d.knownClankerActions : ['park', 'close', 'report'],
        knownContributorTiers: Array.isArray(d.knownContributorTiers) && d.knownContributorTiers.length
          ? d.knownContributorTiers : ['newcomer', 'contributor', 'trusted', 'merger', 'advisor'],
        defaultClankerCloseMessage: typeof d.defaultClankerCloseMessage === 'string' ? d.defaultClankerCloseMessage : '',
        defaultClankerParkMessage: typeof d.defaultClankerParkMessage === 'string' ? d.defaultClankerParkMessage : '',
        clankerStaged: !!d.clankerStaged
      };
    }

    // Per-repository activity of the clanker-requested policy (#23935), from
    // /api/status clankerRequested: one table per repository, a column per
    // window.
    function clankerRequestedActivityHtml(block) {
      const repos = (block && block.repos) || [];
      if (!repos.length) return '<div class="fs-xs text-muted mb-3">No repository has the policy active.</div>';
      const wins = ['24h', '7d', '30d'];
      const rows = [
        ['Closed', a => a.closed], ['Re-closed', a => a.reclosed], ['Parked', a => a.parked],
        ['Would close', a => a.wouldClose], ['Reopened by a maintainer', a => `${a.reopened} (${a.reopenedPercent}%)`],
        ['Skipped', a => a.skipped], ['Last close', a => a.lastClosedAt || '—'],
      ];
      return repos.map(r => `<div class="fs-xs mb-3" data-clanker-activity="${esc(r.repo)}"><strong>${esc(r.repo)}</strong> <code>${esc(r.action)}</code>
        <table class="fs-xs"><tr><th></th>${wins.map(w => `<th>${w}</th>`).join('')}</tr>
        ${rows.map(([label, fn]) => `<tr><td>${label}</td>${wins.map(w => `<td>${esc(String(fn((r.windows || {})[w] || {}) ?? 0))}</td>`).join('')}</tr>`).join('')}
        </table>${(r.warnings || []).map(w => `<div class="text-warning">⚠ ${esc(w.message)}</div>`).join('')}</div>`).join('');
    }

    // Live preview of the clanker-requested explanation, shared by the render
    // and the input handlers so typing updates it without re-rendering.
    function clankerRequestedPreviewText(label, addendum) {
      const name = (label || '').trim() || 'clanker-requested';
      let text = 'This PR carries the `' + name + '` label, so Hive is holding it for a maintainer.';
      const extra = (addendum || '').trim();
      if (extra) text += '\n\n' + extra;
      return text;
    }

    function updateClankerRequestedPreview() {
      const lbl = document.getElementById('cfg-clanker-label');
      const add = document.getElementById('cfg-clanker-addendum');
      const prev = document.getElementById('cfg-clanker-preview');
      if (prev) prev.textContent = clankerRequestedPreviewText(lbl ? lbl.value : '', add ? add.value : '');
    }

    function setClankerRequestedField(key, value) {
      stageReporterTrust({ [key]: value });
      updateClankerRequestedPreview();
    }

    // Clanker-requested PR policy controls (hivecommons/hive#23935). The
    // hive-wide fields ride the Labels save; the per-repository overrides ride
    // the Repos save. Accounts are added by login and stored with the account
    // ID the server resolves, so a rename keeps them approved.
    function setClankerRequestedActionField(value) {
      stageReporterTrust({ clankerRequestedAction: value });
      renderConfigTab('Labels');
    }
    function toggleClankerApprovedTier(tier, checked) {
      const st = reporterTrustState();
      const set = new Set(st.clankerRequestedApprovedTiers.map(t => String(t).toLowerCase()));
      if (checked) set.add(String(tier).toLowerCase()); else set.delete(String(tier).toLowerCase());
      stageReporterTrust({ clankerRequestedApprovedTiers: st.knownContributorTiers.filter(t => set.has(t.toLowerCase())) });
      renderConfigTab('Labels');
    }
    function removeClankerAccount(id) {
      const st = reporterTrustState();
      stageReporterTrust({ clankerRequestedApprovedUsers: st.clankerRequestedApprovedUsers.filter(u => String(u.id) !== String(id)) });
      renderConfigTab('Labels');
    }
    async function addClankerAccount() {
      const el = document.getElementById('cfg-clanker-account-input');
      const login = ((el && el.value) || '').trim();
      if (!login) return;
      try {
        const r = await fetch('/api/clanker-requested/accounts/resolve', {
          method: 'POST', headers: _inceptionAuthHeaders(), body: JSON.stringify({ login })
        });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Unknown GitHub login: ' + login), 'error'); return; }
        const st = reporterTrustState();
        const users = st.clankerRequestedApprovedUsers.filter(u => u.id !== d.id).concat([{ id: d.id, login: d.login }]);
        stageReporterTrust({ clankerRequestedApprovedUsers: users });
        renderConfigTab('Labels');
      } catch (e) {
        showToast('Could not resolve login: ' + e.message, 'error');
      }
    }
    function clankerNoticeDraft(kind) {
      const st = reporterTrustState();
      const id = kind === 'close' ? 'cfg-clanker-close-message' : 'cfg-clanker-park-message';
      const ta = document.getElementById(id);
      if (ta) return ta.value;
      return kind === 'close' ? st.clankerRequestedCloseMessage : st.clankerRequestedParkMessage;
    }
    async function previewClankerNotice(kind) {
      const pre = document.getElementById(kind === 'close' ? 'cfg-clanker-close-preview' : 'cfg-clanker-park-preview');
      if (pre) pre.textContent = 'Rendering…';
      try {
        const r = await fetch('/api/clanker-requested/notice/preview', {
          method: 'POST', headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ kind, message: clankerNoticeDraft(kind), addendum: reporterTrustState().clankerRequestedAddendum })
        });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { if (pre) pre.textContent = ''; showToast(d.error || 'Preview failed', 'error'); return; }
        if (pre) {
          // The built-in wording splits on whether the PR links an issue
          // (hivecommons/hive#28580); the preview answers both cases, and
          // shows one rendering when they do not differ.
          const linked = d.rendered || '';
          const unlinked = d.renderedWithoutLinkedIssues || '';
          pre.textContent = linked === unlinked
            ? linked
            : 'When the PR links an issue:\n\n' + linked + '\n\nWhen the PR links no issue:\n\n' + unlinked;
        }
      } catch (e) {
        if (pre) pre.textContent = '';
        showToast('Preview failed: ' + e.message, 'error');
      }
    }
    function resetClankerNotice(kind) {
      // Empty message means "use the built-in wording", which is what reset restores.
      stageReporterTrust(kind === 'close' ? { clankerRequestedCloseMessage: '' } : { clankerRequestedParkMessage: '' });
      renderConfigTab('Labels');
    }

    function toggleClankerRequested(el) {
      const isOn = el.classList.toggle('on');
      stageReporterTrust({ clankerRequested: isOn });
      renderConfigTab('Labels');
    }

    function stageReporterTrust(next) {
      _configState.data.reporterTrust = Object.assign({}, _configState.data.reporterTrust || {}, next);
      const st = reporterTrustState();
      const block = {
        enabled: st.enabled,
        trusted_associations: st.trustedAssociations,
        trusted_logins: st.trustedLogins,
        untrusted_require_labels: st.untrustedRequireLabels
      };
      // Only send the clanker-requested keys once the operator touched them, so
      // an unrelated edit never writes the defaults into config.
      if ('clankerRequested' in next || 'clankerRequestedLabel' in next || 'clankerRequestedAddendum' in next || st.clankerStaged ||
          'clankerRequestedAction' in next || 'clankerRequestedApprovedTiers' in next || 'clankerRequestedApprovedUsers' in next ||
          'clankerRequestedCloseMessage' in next || 'clankerRequestedParkMessage' in next) {
        _configState.data.reporterTrust.clankerStaged = true;
        block.clanker_requested = st.clankerRequested;
        block.clanker_requested_label = st.clankerRequestedLabel;
        block.clanker_requested_addendum = st.clankerRequestedAddendum;
        block.clanker_requested_action = st.clankerRequestedAction;
        block.clanker_requested_approved_tiers = st.clankerRequestedApprovedTiers;
        block.clanker_requested_approved_users = st.clankerRequestedApprovedUsers;
        block.clanker_requested_close_message = st.clankerRequestedCloseMessage;
        block.clanker_requested_park_message = st.clankerRequestedParkMessage;
      }
      markDirty('labels', 'reporter_trust', block);
    }

    function toggleReporterTrustEnabled(el) {
      const isOn = el.classList.toggle('on');
      stageReporterTrust({ enabled: isOn });
      renderConfigTab('Labels');
    }

    function toggleReporterTrustAssociation(assoc, checked) {
      const st = reporterTrustState();
      const set = new Set(st.trustedAssociations.map(a => String(a).toUpperCase()));
      if (checked) set.add(String(assoc).toUpperCase()); else set.delete(String(assoc).toUpperCase());
      // Keep GitHub's order so the saved list is stable across edits.
      stageReporterTrust({ trustedAssociations: st.knownAssociations.filter(a => set.has(a)) });
      renderConfigTab('Labels');
    }

    function renderReporterTrustBlock() {
      const st = reporterTrustState();
      const trusted = new Set(st.trustedAssociations.map(a => String(a).toUpperCase()));
      const assocRows = st.knownAssociations.map(a => `
            <label class="rt-assoc" title="${esc(REPORTER_ASSOCIATION_HELP[a] || a)}">
              <input type="checkbox" ${trusted.has(a) ? 'checked' : ''} ${st.enabled ? '' : 'disabled'} data-change-action="toggleReporterTrustAssociation" data-arg0="${esc(a)}" data-arg-types="s,c"> <code>${esc(a)}</code>
            </label>`).join('');
      const loginList = st.trustedLogins.map((l, i) =>
        `<div class="config-list-item"><span>@${esc(l)}</span><button class="remove-item" data-action="removeListItem" data-arg0="labels" data-arg1="reporter_login" data-arg2="${i}" data-arg-types="s,s,j">✕</button></div>`
      ).join('');
      const labelList = st.untrustedRequireLabels.map((l, i) =>
        `<div class="config-list-item"><span>${esc(l)}</span><button class="remove-item" data-action="removeListItem" data-arg0="labels" data-arg1="reporter_label" data-arg2="${i}" data-arg-types="s,s,j">✕</button></div>`
      ).join('');
      const dim = st.enabled ? '' : ' rt-dim';
      return `
        <h4 class="rt-h4">Reporter trust</h4>
        <p class="fs-sm text-muted mb-4">Gate work on <b>who filed the issue</b>, not only on its labels. Issues from trusted reporters are worked under the rules above. Issues from anyone else wait until a maintainer adds one of the triage labels below. The PR that follows is held for a maintainer at every autonomy level (see the Repos tab).</p>
        <div class="config-toggle rt-toggle">
          <div class="config-toggle-switch ${st.enabled ? 'on' : ''}" data-action="toggleReporterTrustEnabled" data-arg-types="t" title="Require maintainer triage for issues from untrusted reporters"></div>
          <span class="config-toggle-label">Require triage for issues from untrusted reporters</span>
        </div>
        <div class="rt-body${dim}">
          <div class="fs-sm mb-2 rt-subhead">Trusted GitHub associations</div>
          <p class="fs-xs text-muted mb-3">GitHub reports one of these for every issue author. Checked = trusted. <code>CONTRIBUTOR</code>, <code>FIRST_TIME_CONTRIBUTOR</code> and <code>FIRST_TIMER</code> are assigned automatically from commit history. One commit to this repo makes anyone a <code>CONTRIBUTOR</code>. <code>NONE</code> means no relationship at all. Check any of those and people become trusted without your say. <code>OWNER</code>, <code>MEMBER</code> and <code>COLLABORATOR</code> change only when someone is given org membership or repo access. With the default (those three checked), nobody gains trust just by getting PRs merged. <code>MEMBER</code> includes any member of the owning org, even one with no access to this repo. To trust a specific outside person, add their login under Always-trusted logins below. That trusts them without giving them repo access.</p>
          <div class="rt-assoc-grid">${assocRows}</div>
          <div class="fs-sm mb-2 rt-subhead">Always-trusted logins</div>
          <p class="fs-xs text-muted mb-3">People to trust whatever GitHub says about them — an external maintainer of a dependency, for example.</p>
          <div class="config-list">
            ${loginList || '<div class="fs-sm text-muted mb-3">No extra logins</div>'}
            <div class="config-list-add">
              <input type="text" id="cfg-reporter-login-input" placeholder="github login" ${st.enabled ? '' : 'disabled'} title="GitHub login to trust as a reporter regardless of association">
              <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="labels" data-arg1="reporter_login" data-arg2="cfg-reporter-login-input" ${st.enabled ? '' : 'disabled'} title="Trust this login">+ Add</button>
            </div>
          </div>
          <div class="fs-sm mb-2 rt-subhead">Triage labels for everyone else</div>
          <p class="fs-xs text-muted mb-3">An issue from an untrusted reporter becomes actionable once it carries at least one of these. Exact, case-insensitive match. The ordinary required-labels list above still applies afterwards.</p>
          <div class="config-list">
            ${labelList || '<div class="fs-sm text-muted mb-3">No triage labels — untrusted reporters can never be admitted</div>'}
            <div class="config-list-add">
              <input type="text" id="cfg-reporter-label-input" placeholder="label name" ${st.enabled ? '' : 'disabled'} title="Label a maintainer adds to admit an untrusted reporter's issue">
              <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="labels" data-arg1="reporter_label" data-arg2="cfg-reporter-label-input" ${st.enabled ? '' : 'disabled'} title="Add this triage label">+ Add</button>
            </div>
          </div>
        </div>
        <h4 class="rt-h4">Clanker-requested PRs</h4>
        <div class="config-toggle rt-toggle">
          <div class="config-toggle-switch ${st.clankerRequested ? 'on' : ''}" data-action="toggleClankerRequested" data-arg-types="t" title="Hold PRs that carry the clanker-requested label"></div>
          <span class="config-toggle-label">Hold PRs carrying the clanker-requested label ${settingHelpMark('agent-configuration', 'reporter-trust-who-filed-it-not-only-what-it-is-labelled', 'Hold PRs carrying the clanker-requested label', `Off by default. While on, a PR carrying this label is treated as held for a maintainer; Hive never removes the hold.`)}</span>
        </div>
        <div class="rt-body${st.clankerRequested ? '' : ' rt-dim'}">
          <span hidden data-setting-keys="project.issue_filter.reporter_trust.clanker_requested_action project.issue_filter.reporter_trust.clanker_requested_approved_tiers[] project.issue_filter.reporter_trust.clanker_requested_approved_users[].id project.issue_filter.reporter_trust.clanker_requested_approved_users[].login project.issue_filter.reporter_trust.clanker_requested_close_message project.issue_filter.reporter_trust.clanker_requested_park_message"></span>
          <div class="config-field">
            <label for="cfg-clanker-label">Label name</label>
            <input type="text" id="cfg-clanker-label" value="${esc(st.clankerRequestedLabel)}" placeholder="clanker-requested" ${st.clankerRequested ? '' : 'disabled'} data-input-action="setClankerRequestedField" data-arg0="clankerRequestedLabel" data-arg-types="s,v" title="Label that marks a PR as clanker-requested; must not be blank">
          </div>
          <div class="config-field">
            <label for="cfg-clanker-addendum">Comment addendum</label>
            <textarea id="cfg-clanker-addendum" rows="3" maxlength="1000" placeholder="Optional text appended to the explanation (max 1000 bytes)" ${st.clankerRequested ? '' : 'disabled'} data-input-action="setClankerRequestedField" data-arg0="clankerRequestedAddendum" data-arg-types="s,v" title="Optional free text appended to the explanation comment">${esc(st.clankerRequestedAddendum)}</textarea>
          </div>
          <div class="config-field">
            <label for="cfg-clanker-action">Action for unapproved PRs</label>
            <select id="cfg-clanker-action" ${st.clankerRequested ? '' : 'disabled'} data-ux-tier="advanced" data-change-action="setClankerRequestedActionField" data-arg-types="v" title="park (label and hold), close (close unapproved PRs), or report (record what close would do, change nothing)">
              ${st.knownClankerActions.map(a => `<option value="${esc(a)}" ${a === st.clankerRequestedAction ? 'selected' : ''}>${esc(a)}</option>`).join('')}
            </select>
            <div class="fs-xs text-muted">park (default), close, or report. A per-repository override on the Repos tab can narrow this, widen it, or switch the policy off for one repository.</div>
          </div>
          <div class="fs-sm mb-2 rt-subhead">Approved contributor tiers</div>
          <p class="fs-xs text-muted mb-3">A verified contributor in a checked tier is left alone. A <code>revoked</code> tier never approves. An unverified login never approves by tier.</p>
          <div class="rt-assoc-grid">
            ${st.knownContributorTiers.map(t => `<label class="rt-assoc"><input type="checkbox" ${st.clankerRequestedApprovedTiers.includes(t) ? 'checked' : ''} ${st.clankerRequested ? '' : 'disabled'} data-ux-tier="advanced" data-change-action="toggleClankerApprovedTier" data-arg0="${esc(t)}" data-arg-types="s,c"> <code>${esc(t)}</code></label>`).join('')}
          </div>
          <div class="fs-sm mb-2 rt-subhead">Approved accounts</div>
          <p class="fs-xs text-muted mb-3">Approved whatever their association or tier. Matched on the GitHub account ID, so a rename keeps them approved.</p>
          <div class="config-list">
            ${st.clankerRequestedApprovedUsers.length
              ? st.clankerRequestedApprovedUsers.map(u => `<div class="config-list-item"><span>@${esc(u.login)} <span class="fs-xs text-muted">id ${esc(String(u.id))}</span></span><button class="remove-item" data-ux-tier="advanced" data-action="removeClankerAccount" data-arg0="${esc(String(u.id))}" data-arg-types="s">✕</button></div>`).join('')
              : '<div class="fs-sm text-muted mb-3">No approved accounts</div>'}
            <div class="config-list-add">
              <input type="text" id="cfg-clanker-account-input" placeholder="github login" ${st.clankerRequested ? '' : 'disabled'} title="GitHub login to approve; its account ID is looked up">
              <button class="hv-btn btn-primary" data-ux-tier="advanced" data-action="addClankerAccount" ${st.clankerRequested ? '' : 'disabled'} title="Approve this account">+ Add</button>
            </div>
          </div>
          <div class="config-field">
            <label for="cfg-clanker-close-message">Close notice ${settingHelpMark('agent-configuration', 'reporter-trust-who-filed-it-not-only-what-it-is-labelled', 'Close notice', 'Posted before an unapproved PR is closed. Placeholders: {linked_issues}, {relay_setup_url} and {contribute_url}. Empty uses the built-in wording.')}</label>
            <textarea id="cfg-clanker-close-message" rows="4" maxlength="4000" placeholder="Empty uses the built-in wording. Placeholders: {linked_issues}, {relay_setup_url}, {contribute_url}" ${st.clankerRequested ? '' : 'disabled'} data-input-action="setClankerRequestedField" data-arg0="clankerRequestedCloseMessage" data-arg-types="s,v">${esc(st.clankerRequestedCloseMessage)}</textarea>
            <div><button class="hv-btn btn-secondary" data-ux-tier="advanced" data-action="previewClankerNotice" data-arg0="close" data-arg-types="s" ${st.clankerRequested ? '' : 'disabled'}>Preview</button> <button class="hv-btn btn-secondary" data-ux-tier="advanced" data-action="resetClankerNotice" data-arg0="close" data-arg-types="s" ${st.clankerRequested ? '' : 'disabled'}>Reset to default</button></div>
            <pre id="cfg-clanker-close-preview" class="fs-xs"></pre>
          </div>
          <div class="config-field">
            <label for="cfg-clanker-park-message">Park notice ${settingHelpMark('agent-configuration', 'reporter-trust-who-filed-it-not-only-what-it-is-labelled', 'Park notice', 'Posted when an unapproved PR is parked. Placeholders: {linked_issues}, {relay_setup_url} and {contribute_url}. Empty uses the built-in wording.')}</label>
            <textarea id="cfg-clanker-park-message" rows="4" maxlength="4000" placeholder="Empty uses the built-in wording. Placeholders: {linked_issues}, {relay_setup_url}, {contribute_url}" ${st.clankerRequested ? '' : 'disabled'} data-input-action="setClankerRequestedField" data-arg0="clankerRequestedParkMessage" data-arg-types="s,v">${esc(st.clankerRequestedParkMessage)}</textarea>
            <div><button class="hv-btn btn-secondary" data-ux-tier="advanced" data-action="previewClankerNotice" data-arg0="park" data-arg-types="s" ${st.clankerRequested ? '' : 'disabled'}>Preview</button> <button class="hv-btn btn-secondary" data-ux-tier="advanced" data-action="resetClankerNotice" data-arg0="park" data-arg-types="s" ${st.clankerRequested ? '' : 'disabled'}>Reset to default</button></div>
            <pre id="cfg-clanker-park-preview" class="fs-xs"></pre>
          </div>
          <div class="fs-sm mb-2 rt-subhead">Activity</div>
          ${clankerRequestedActivityHtml(window._lastStatus && window._lastStatus.clankerRequested)}
          <div class="fs-sm mb-2 rt-subhead">Comment preview</div>
          <pre id="cfg-clanker-preview" class="fs-xs" style="white-space:pre-wrap">${esc(clankerRequestedPreviewText(st.clankerRequestedLabel, st.clankerRequestedAddendum))}</pre>
        </div>`;
    }

    // Kick-list cap bounds, mirroring MinKickListCap / MaxKickListCap /
    // DefaultMaxIssuesPerKick / DefaultMaxPRsPerKick in pkg/config/kick_limits.go.
    // The server re-validates, so these only shape the input and the help text.
    const KICK_LIST_CAP_MAX = 500;
    const KICK_LIST_CAP_ISSUE_DEFAULT = 100;
    const KICK_LIST_CAP_PR_DEFAULT = 50;

    function renderGovRepos(repos) {
      /* Reference repos (#18136): painted asynchronously from their own
         owner-only endpoint, like the Security tab's write allowlist. */
      loadReferenceRepos();
      /* Parent auto-close (#19070): per-repo policy, same async pattern. */
      loadParentAutoClose();
      const primary = _configState.data.primaryRepo || '';
      const selfAuthDefault = _configState.data.selfAuthorizationHold !== false;
      const selfAuthEnvLocked = !!_configState.data.selfAuthorizationHoldEnvLocked;
      const repoSelfAuth = _configState.data.repoSelfAuthorizationHold || {};
      // #9665 reporter-trust merge hold: same three-way shape as #5117
      // (all-repos default, per-repo override, env lock).
      const rtHoldDefault = !!_configState.data.reporterTrustHold;
      const rtHoldEnvLocked = !!_configState.data.reporterTrustHoldEnvLocked;
      const repoRtHold = _configState.data.repoReporterTrustHold || {};
      const rtGateOn = !!((_configState.data.reporterTrust || {}).enabled);
      // #15335 current-base merge gate: hive-wide default lives on the
      // Features tab ("Merge only on current base"); each repo row carries
      // the inherit / on / off override.
      const cbDefault = !!_configState.data.currentBaseDefault;
      const repoCurrentBase = _configState.data.repoCurrentBase || {};
      // #11313 label-driven approval: per-repo opt-in plus project-wide trust.
      const repoLabelDriven = _configState.data.repoLabelDriven || {};
      // hivecommons/hive#23935 per-repo clanker-requested overrides.
      const repoClankerRequested = _configState.data.repoClankerRequested || {};
      const ldApproval = _configState.data.labelDrivenApproval || {};
      const ldDefaultLabels = Array.isArray(ldApproval.approvalLabels) ? ldApproval.approvalLabels : ['triage/accepted'];
      const ldLocked = !dashboardRoleAtLeast(window._hiveRole || 'read', 'write');
      const anyLabelDriven = repos.some(r => !!(repoLabelDriven[r] || {}).enabled);
      // The API sends EFFECTIVE caps (defaults already resolved), so these
      // boxes always show the number actually in force rather than a blank.
      // Dirty edits win so a value the operator just typed survives a re-render
      // (adding a repo re-renders this whole tab before Save).
      const dirtyCaps = _configState.dirty.repos || {};
      const caps = {
        issues: dirtyCaps.maxIssuesPerKick !== undefined
          ? dirtyCaps.maxIssuesPerKick
          : (_configState.data.maxIssuesPerKick || KICK_LIST_CAP_ISSUE_DEFAULT),
        prs: dirtyCaps.maxPRsPerKick !== undefined
          ? dirtyCaps.maxPRsPerKick
          : (_configState.data.maxPRsPerKick || KICK_LIST_CAP_PR_DEFAULT),
      };
      // ghHost is the hive's forge, derived server-side by ResolvedBaseURL()
      // (base_url, or the api_url host for pooled GHE hives that carry
      // base_url: ""). A hive is single-forge — validateSingleRepoHost rejects
      // off-host repos — so every repo below lives on THIS host. We surface it
      // both in the header and as a per-row pill so an org/repo can never be
      // mistaken for github.com when it actually lives on github.ibm.com.
      const ghBase = window._githubBaseUrl || 'https://github.com';
      const ghHost = ghBase.replace(/^https?:\/\//, '').replace(/\/$/, '');
      const isGHE = ghHost !== 'github.com';
      // GHE hosts get an indigo "Enterprise" pill so an operator instantly sees
      // this is an Enterprise hive; public github.com gets a muted host pill.
      // Inline styles mirror the pill recipe (--pill-c tint + border) and the
      // ACMM badge pattern — self-contained, no external resources (CSP-safe).
      const pillColor = isGHE ? 'var(--indigo)' : 'var(--muted)';
      const pillBase = 'display:inline-flex;align-items:center;gap:var(--sp-2);flex-shrink:0;'
        + 'font-size:var(--fs-2xs);font-weight:700;letter-spacing:0.02em;padding:1px 7px;'
        + 'border-radius:var(--r-pill);white-space:nowrap;'
        + 'background:color-mix(in srgb, ' + pillColor + ' 12%, transparent);'
        + 'border:1px solid color-mix(in srgb, ' + pillColor + ' 40%, transparent);'
        + 'color:' + pillColor;
      const pillLabel = isGHE ? esc(ghHost) + ' · Enterprise' : esc(ghHost);
      const pillTitle = isGHE
        ? 'This repo lives on the GitHub Enterprise host ' + esc(ghHost) + ' — NOT public github.com'
        : 'This repo lives on public github.com';
      const list = repos.map((r, i) => {
        const isDefault = r === primary;
        const starStyle = isDefault
          ? 'color:var(--amber);cursor:pointer;font-size:1rem;margin-right:6px'
          : 'color:var(--muted);cursor:pointer;font-size:1rem;margin-right:var(--sp-3);opacity:0.4';
        const starTitle = isDefault
          ? 'Default repo (advisory issue lives here)'
          : 'Set as default repo for advisory issue';
        const policy = repoSelfAuth[r] || {};
        const hasOverride = Object.prototype.hasOwnProperty.call(policy, 'value');
        const effectiveHold = selfAuthEnvLocked && Object.prototype.hasOwnProperty.call(policy, 'effective') ? !!policy.effective : (hasOverride ? !!policy.value : selfAuthDefault);
        const holdTitle = hasOverride
          ? 'This repo has an explicit #5117 self-authorization hold override.'
          : 'Inherits the all-repos #5117 self-authorization hold default.';
        const inheritButton = hasOverride
          ? '<button class="remove-item" data-action="clearRepoSelfAuthHoldOverride" data-arg0="' + esc(r) + '" data-arg-types="s" title="Clear this repo override and inherit the all-repos default">inherit</button>'
          : '<span style="font-size:var(--fs-xs);color:var(--muted);white-space:nowrap">inherits</span>';
        const rtPolicy = repoRtHold[r] || {};
        const rtHasOverride = Object.prototype.hasOwnProperty.call(rtPolicy, 'value');
        const rtEffective = rtHoldEnvLocked && Object.prototype.hasOwnProperty.call(rtPolicy, 'effective') ? !!rtPolicy.effective : (rtHasOverride ? !!rtPolicy.value : rtHoldDefault);
        const rtTitle = rtHasOverride
          ? 'This repo has an explicit #9665 reporter-trust hold override.'
          : 'Inherits the all-repos #9665 reporter-trust hold default.';
        const rtInherit = rtHasOverride
          ? '<button class="remove-item" data-action="clearRepoReporterTrustHoldOverride" data-arg0="' + esc(r) + '" data-arg-types="s" title="Clear this repo override and inherit the all-repos default">inherit</button>'
          : '<span class="rt-inherit">inherits</span>';
        const rtRow = '<label title="' + rtTitle + '" class="rt-check"><input type="checkbox" ' + (rtEffective ? 'checked' : '') + ' ' + (rtHoldEnvLocked ? 'disabled' : '') + ' data-change-action="toggleRepoReporterTrustHold" data-arg0="' + esc(r) + '" data-arg-types="s,c"> Hold PRs for untrusted reporters (#9665)</label>' + rtInherit;
        const cbPolicy = repoCurrentBase[r] || {};
        const cbHasOverride = Object.prototype.hasOwnProperty.call(cbPolicy, 'value');
        const cbEffective = cbHasOverride ? !!cbPolicy.value : (Object.prototype.hasOwnProperty.call(cbPolicy, 'effective') ? !!cbPolicy.effective : cbDefault);
        const cbTitle = cbHasOverride
          ? 'This repo has an explicit "merge only on current base" override (auto_merge.' + (cbPolicy.value ? 'require_current_base' : 'skip_current_base') + ').'
          : 'Inherits the Features tab\'s "Merge only on current base" default (currently ' + (cbDefault ? 'on' : 'off') + ').';
        const cbInherit = cbHasOverride
          ? '<button class="remove-item" data-action="clearRepoCurrentBaseOverride" data-arg0="' + esc(r) + '" data-arg-types="s" title="Clear this repo override and inherit the Features default">inherit</button>'
          : '<span class="rt-inherit">inherits</span>';
        // Per-repo open-PRs mode (repo_policies[].open_prs), saved at once
        // like the repo card's auto-merge switch (POST /api/repos/open-prs).
        const opPolicy = (_configState.data.repoOpenPRs || {})[r] || {};
        const opSetting = opPolicy.value || 'on';
        const opRow = repoOpenPRsSelectHtml(r, opSetting, _configState.data.openPRsHiveWide === false, dashboardRoleAtLeast(window._hiveRole || 'read', 'read-write'), 'rt-check');
        const cbRow = '<label title="' + cbTitle + '" class="rt-check"><input type="checkbox" ' + (cbEffective ? 'checked' : '') + ' data-change-action="toggleRepoCurrentBase" data-arg0="' + esc(r) + '" data-arg-types="s,c"> Merge only on current base</label>' + cbInherit;
        // #11313 label-driven approvals (Prow-style): opt-in per repo, with the
        // sub-row (approval labels + help) only while the toggle is on.
        const ld = repoLabelDriven[r] || {};
        const ldOn = !!ld.enabled;
        const ldRow = `<label class="rt-check" title="Opt-in. On this repo, Hive leaves triage labels alone. A trusted triager applying ${esc(ldDefaultLabels.join(', ') || 'the approval label')} releases parked issues. That counts as human sign-off (#11313)"><input type="checkbox" ${ldOn ? 'checked' : ''} ${ldLocked ? 'disabled' : ''} data-change-action="toggleRepoLabelDriven" data-arg0="${esc(r)}" data-arg-types="s,c"> Label-driven approvals (Prow-style)</label>`;
        const ldSub = `<div class="config-list-item ld-sub" data-ld-repo="${esc(r)}">${ldRow}${ldOn ? `
            <div class="config-field"><label>Approval labels ${settingHelpMark('maintainer-commands', 'label-driven-repositories', 'Approval labels', 'Comma-separated labels whose trusted addition approves an issue on this repo. Empty inherits the all-repos default (' + esc(ldDefaultLabels.join(', ')) + ').')}</label><input type="text" ${ldLocked ? 'disabled' : ''} value="${esc((ld.approvalLabels || []).join(', '))}" placeholder="${esc(ldDefaultLabels.join(', '))}" data-change-action="setRepoLabelDrivenLabels" data-arg0="${esc(r)}" data-arg-types="s,v"></div>
            <p class="config-help">Opt-in: <code>${esc((ld.effectiveLabels || ldDefaultLabels).join('</code>, <code>'))}</code> applied by a trusted triager/org member releases parked issues and counts as human sign-off. <a href="${esc(dashboardDocsHref('maintainer-commands', 'label-driven-repositories'))}" target="_blank" rel="noopener noreferrer" data-docs-page="maintainer-commands" data-docs-anchor="label-driven-repositories" data-action="gh3" data-stop="1">How label-driven repositories work</a></p>` : ''}
          </div>`;
        // Per-repo clanker-requested overrides (hivecommons/hive#23935). The
        // row shows the effective action and whether each field is inherited.
        const rcx = (repoClankerRequested[r] || {});
        const rcEff = rcx.effective || {};
        const rcVal = rcx.value || {};
        const rcHas = Object.prototype.hasOwnProperty.call(rcx, 'value');
        const rcActionVal = rcHas && rcVal.action ? rcVal.action : 'inherit';
        const rcActions = [['inherit', 'inherit'], ['off', 'off'], ['park', 'park'], ['close', 'close'], ['report', 'report']];
        const rcActionOptions = rcActions.map(pair => `<option value="${pair[0]}" ${pair[0] === rcActionVal ? 'selected' : ''}>${pair[1]}</option>`).join('');
        let rcTiersVal = '';
        if (rcHas && Array.isArray(rcVal.approvedTiers)) rcTiersVal = rcVal.approvedTiers.length ? rcVal.approvedTiers.join(', ') : 'none';
        const rcAccounts = Array.isArray(rcVal.approvedUsers) ? rcVal.approvedUsers : [];
        const rcAccountRows = rcAccounts.map(u => `<div class="config-list-item"><span>@${esc(u.login)} <span class="fs-xs text-muted">id ${esc(String(u.id))}</span></span><button class="remove-item" data-ux-tier="advanced" data-action="removeRepoClankerAccount" data-arg0="${esc(r)}" data-arg1="${esc(String(u.id))}" data-arg-types="s,s">✕</button></div>`).join('');
        const rcSub = `<div class="config-list-item ld-sub" data-clanker-repo="${esc(r)}">
            <span hidden data-setting-keys="project.repo_policies[].clanker_requested_action project.repo_policies[].clanker_requested_approved_tiers[] project.repo_policies[].clanker_requested_approved_users[].id project.repo_policies[].clanker_requested_approved_users[].login project.repo_policies[].clanker_requested_close_message project.repo_policies[].clanker_requested_park_message"></span>
            <div class="config-help">A clanker-requested PR is opened directly on GitHub by an author the hive has not approved. PRs sent through the ClankeR relay (contributor agents) are not affected. These overrides narrow, widen or switch off the Labels tab policy for this repo.</div>
            <div class="config-field"><label>Clanker-requested action ${yamlHint('repo_policies[].clanker_requested_action')}</label>
              <select data-ux-tier="advanced" data-change-action="setRepoClankerAction" data-arg0="${esc(r)}" data-arg-types="s,v">${rcActionOptions}</select>
              <div class="config-help">Effective: <code>${esc(rcEff.action || 'off')}</code>${rcHas && rcVal.action ? ' (override)' : ' (inherited)'}</div></div>
            <div class="config-field"><label>Approved tiers</label>
              <input type="text" value="${esc(rcTiersVal)}" placeholder="inherit: ${esc((rcEff.approvedTiers || []).join(', '))}" data-ux-tier="advanced" data-change-action="setRepoClankerTiers" data-arg0="${esc(r)}" data-arg-types="s,v" title="Blank inherits the hive set. Type none for an explicitly empty set. Otherwise a comma-separated list of tiers.">
              <div class="config-help">Effective: <code>${esc((rcEff.approvedTiers || []).join(', ') || 'none')}</code></div></div>
            <div class="config-field"><label>Extra approved accounts</label>
              ${rcAccountRows || '<div class="fs-xs text-muted">None beyond the hive-wide list</div>'}
              <div class="config-list-add">
                <input type="text" id="cfg-clanker-repo-account-${i}" placeholder="github login" title="Approve this account for this repo only">
                <button class="hv-btn btn-primary" data-ux-tier="advanced" data-action="addRepoClankerAccount" data-arg0="${esc(r)}" data-arg1="cfg-clanker-repo-account-${i}" data-arg-types="s,s">+ Add</button>
              </div></div>
            <div class="config-field"><label>Close notice override</label>
              <input type="text" value="${esc(rcVal.closeMessage || '')}" placeholder="inherit the hive notice" data-ux-tier="advanced" data-change-action="setRepoClankerMessage" data-arg0="${esc(r)}" data-arg1="close" data-arg-types="s,s,v"></div>
            <div class="config-field"><label>Park notice override</label>
              <input type="text" value="${esc(rcVal.parkMessage || '')}" placeholder="inherit the hive notice" data-ux-tier="advanced" data-change-action="setRepoClankerMessage" data-arg0="${esc(r)}" data-arg1="park" data-arg-types="s,s,v"></div>
            <button class="remove-item" data-ux-tier="advanced" data-action="clearRepoClankerOverrides" data-arg0="${esc(r)}" data-arg-types="s" title="Clear every clanker-requested override for this repo and inherit the hive policy">Clear all overrides</button>
            ${clankerBacklogButtonHtml(r, rcEff.action)}
          </div>`;
        // Per-repo path ignore list (#21574). One gitignore-style pattern per
        // line; empty means every path in the repo is in scope, which is the
        // default and the empty state the box names.
        const ipEntry = (_configState.data.repoIgnorePaths || {})[r] || {};
        const ipPatterns = ipEntry.patterns || [];
        const ipLocked = !dashboardRoleAtLeast(window._hiveRole || 'read', 'read-write');
        const baseChecks = (_configState.data.repoWaitForBaseChecks || {})[r] || [];
        const dependencyRow = `<p class="config-help">Depends-on after merge ${yamlHint('repos.<key>.dependencies.wait_for_base_checks[]')}: ${baseChecks.length ? 'wait for ' + esc(baseChecks.join(', ')) : 'no base-branch workflows required'}</p>`;
        const ipSub = repoIgnorePathsEditorHtml(r, ipPatterns, ipLocked, ipEntry.filePatterns || []);
        // Fully forge-qualified so the row is unambiguous: github.ibm.com/org/repo.
        const displayName = ghHost + '/' + r;
        return `<div class="config-list-item config-repo-row" style="align-items:center;gap:var(--sp-3)"><span data-action="setDefaultRepo" data-arg0="${esc(r)}" style="${starStyle}" title="${starTitle}">${isDefault ? '★' : '☆'}</span><span class="config-repo-name" title="${esc(displayName)}">${esc(displayName)}</span><label class="rt-check" title="${holdTitle}"><input type="checkbox" ${effectiveHold ? 'checked' : ''} ${selfAuthEnvLocked ? 'disabled' : ''} data-change-action="toggleRepoSelfAuthHold" data-arg0="${esc(r)}" data-arg-types="s,c"> Hold hive-authored PRs for human sign-off (#5117)</label>${inheritButton}${rtRow}${cbRow}${opRow}<span style="${pillBase}" title="${pillTitle}">${pillLabel}</span><button class="remove-item" data-action="removeListItem" data-arg0="repos" data-arg1="list" data-arg2="${i}" data-arg-types="s,s,j">&#x2715;</button></div>` + dependencyRow + ipSub + ldSub + rcSub + renderRepoWorkflowRow(r);
      }).join('');
      const hostNote = isGHE
        ? ` on <strong style="color:var(--indigo)">${esc(ghHost)}</strong> (GitHub Enterprise)`
        : ` on <strong>${esc(ghHost)}</strong>`;
      // The forge is shown as a fixed, non-editable prefix before the input so
      // the user only types org/repo and the GitHub host can never be
      // mistaken (requirement #1). The prefix color matches the per-row pill
      // (indigo for GHE, muted for public github.com). All host machinery is
      // client-side + CSP-safe (inline styles, no external resources).
      const prefixColor = isGHE ? 'var(--indigo)' : 'var(--muted)';
      // needDefault is true when repos exist but none is the current default —
      // the Save-guard state. renderGovRepos surfaces it inline; syncRepoSaveGuard
      // (called on every tab render) is what actually disables the Save button.
      const needDefault = repos.length > 0 && !repos.includes(primary);
      const defaultWarn = needDefault
        ? '<div id="cfg-repo-default-warn" style="font-size:0.72rem;color:var(--amber);margin-top:var(--sp-3)">⚠ Set a default repo before saving — click a ☆ star to choose the repo where the advisory issue is maintained.</div>'
        : '';
      return `
        <p style="font-size:var(--fs-sm);color:var(--muted);margin-bottom:14px">GitHub repositories monitored by this hive${hostNote}. Click the star to set the default repo. The advisory issue lives there; it carries the hive's regular digest of findings.</p>
        <div class="config-toggle" style="margin:var(--sp-0) var(--sp-0) var(--sp-5)">
          <div class="config-toggle-switch ${selfAuthDefault ? 'on' : ''} ${selfAuthEnvLocked ? 'disabled' : ''}" data-action="${selfAuthEnvLocked ? '' : 'toggleSelfAuthDefault'}" data-arg-types="t" title="${selfAuthEnvLocked ? 'HIVE_SELF_AUTHORIZATION_HOLD is set, so the process environment controls this value.' : 'All-repos default for the #5117 self-authorization hold.'}"></div>
          <span class="config-toggle-label">All repos: hold hive-authored PRs for human sign-off (#5117) <span style="color:var(--muted);font-weight:400">— repo rows can override or inherit this default</span></span>
        </div>
        <div class="config-toggle rt-toggle-lg">
          <div class="config-toggle-switch ${rtHoldDefault ? 'on' : ''} ${rtHoldEnvLocked ? 'disabled' : ''}" data-action="${rtHoldEnvLocked ? '' : 'toggleReporterTrustHoldDefault'}" data-arg-types="t" title="${rtHoldEnvLocked ? 'HIVE_REPORTER_TRUST_HOLD is set; the environment controls this value.' : 'Hold any PR, at every ACMM level, whose rationale traces to an issue from an untrusted reporter'}"></div>
          <span class="config-toggle-label">All repos: hold PRs for untrusted reporters (#9665) ${yamlHint('github.reporter_trust_hold')} <span class="rt-sub">— follows the Labels tab's reporter-trust switch${rtGateOn ? '' : ' (currently off)'} unless set here. A human removes the hold, never Hive</span></span>
        </div>
        <div class="config-list">
          ${list || '<div class="fs-sm text-muted mb-3">No repos configured</div>'}
          <div class="config-list-add" style="align-items:stretch">
            <div style="display:flex;flex:1;min-width:0;align-items:stretch;border:1px solid var(--border);border-radius:var(--r);overflow:hidden">
              <span style="display:inline-flex;align-items:center;padding:var(--sp-0) var(--sp-4);background:color-mix(in srgb, ${prefixColor} 12%, var(--surface));color:${prefixColor};font-size:0.78rem;font-weight:600;white-space:nowrap;border-right:1px solid var(--border)" title="This hive's forge — every repo must live on ${esc(ghHost)}">${esc(ghHost)}/</span>
              <input type="text" id="cfg-repo-input" style="flex:1;min-width:0;border:none;border-radius:0" placeholder="org/repo or GitHub URL" data-keydown-action="addListItem" data-arg0="repos" data-arg1="list" data-arg2="cfg-repo-input" data-prevent="1" data-keys="Enter" title="GitHub repository in org/repo format (e.g. hivecommons/hive) or a full GitHub URL. It must live on this hive's forge (the Git host it watches), ${esc(ghHost)}. Saving a repo from a different org migrates this hive to that org. It will be monitored for issues, PRs, and CI status.">
            </div>
            <button class="hv-btn btn-primary" data-action="addListItem" data-arg0="repos" data-arg1="list" data-arg2="cfg-repo-input" title="Add this repository to the monitored list">+ Add</button>
          </div>
          <div id="cfg-repo-add-status" style="font-size:0.72rem;margin-top:var(--sp-3)"></div>
          ${defaultWarn}
        </div>
        <div class="settings-subsection-title mt-4">Reference repos ${yamlHint('project.reference_repos[]')} ${settingHelpMark('settings', 'repos', 'Reference repos', 'Repositories outside this project that agents may clone and read but never manage. There is no queue, no kick and no work items there. A kick is the work list an agent receives on its turn. Read-only by default. A write opt-in allows opening issues and/or PRs there. The hive verifies the credential on save. Post on other projects as (project.remote_write_identity) picks whether those posts appear as the hive bot or as you. A repo is either monitored above or a reference repo, never both.')}</div>
        <div id="cfg-reference-repos-host"><div class="fs-sm text-muted">Loading…</div></div>
        <div class="settings-subsection-title mt-4">Parent auto-close ${yamlHint('repos.<key>.parent_autoclose')} ${settingHelpMark('settings', 'repos', 'Parent auto-close', 'Per repo: whether the hive closes a split-up parent issue once all of its children are closed. Close finished parents (default) skips parents labelled epic or hold. Also close epics and holds includes them. Never auto-close parents leaves every parent to a person. A parent a person reopened is never closed again, and issues marked as tracking issues are never auto-closed.')}</div>
        <div id="cfg-parent-autoclose-host"><div class="fs-sm text-muted">Loading…</div></div>
        ${anyLabelDriven ? `<div class="ld-defaults" id="cfg-label-driven-defaults">
          <div class="config-toggle">
            <div class="config-toggle-switch ${ldApproval.trustOrgMembers !== false ? 'on' : ''} ${ldLocked ? 'disabled' : ''}" data-action="${ldLocked ? '' : 'toggleLabelDrivenTrustOrgMembers'}" data-arg-types="t" title="Prow's own rule: public members of the repo's org may apply the approval label. Off: only triage/write/maintain/admin collaborators and trusted bots."></div>
            <span class="config-toggle-label">Label-driven repos: trust public org members to apply approval labels ${settingHelpMark('operator-reference/README', 'label-driven-approval', 'Trust org members', 'When on (default), a public member of the repository owner org who applies the approval label is trusted, matching Prow. Collaborators with the triage role or higher are always trusted.')}</span>
          </div>
          <div class="config-field-row">
            <div class="config-field">
              <label>Default approval labels ${settingHelpMark('operator-reference/README', 'label-driven-approval', 'Default approval labels', 'Comma-separated. Applies to every label-driven repo without its own list. Empty restores triage/accepted.')}</label>
              <input type="text" id="cfg-label-driven-approval-labels" ${ldLocked ? 'disabled' : ''} value="${esc(ldDefaultLabels.join(', '))}" placeholder="triage/accepted" data-change-action="setLabelDrivenApprovalDefault" data-arg-types="v">
            </div>
            <div class="config-field">
              <label>Trusted bots ${settingHelpMark('operator-reference/README', 'label-driven-approval', 'Trusted bots', 'Comma-separated bot logins (for example kubestellar-prow[bot]) whose label additions count as a trusted triager. Empty restores the built-in list.')}</label>
              <input type="text" id="cfg-label-driven-trusted-bots" ${ldLocked ? 'disabled' : ''} value="${esc((ldApproval.trustedBots || []).join(', '))}" placeholder="kubestellar-prow[bot]" data-change-action="setLabelDrivenTrustedBots" data-arg-types="v">
            </div>
          </div>
          <p class="config-help">Only the last <em>labeled</em> event counts; an unreadable timeline fails closed. <code>hold</code> and <code>do-not-merge</code> still park. Nothing changes for repos without the toggle.</p>
        </div>` : ''}
        <div style="margin-top:22px;padding-top:var(--sp-6);border-top:1px solid var(--border)">
          <div style="font-size:0.8rem;font-weight:600;margin-bottom:var(--sp-2)">Kick prompt list caps</div>
          <p class="fs-sm text-muted mb-5">
            These caps limit how many issues and pull requests are listed in an agent's kick
            dialog. The lists are pasted into the prompt as-is. Without a cap, the prompt
            grows with your backlog. The <strong>scanner</strong> agent receives both lists
            in full. A hive with 302 open PRs once produced a 69.5&nbsp;KiB kick against a
            budget of about 25&nbsp;KiB. A kick is typed into a terminal, so an oversized
            prompt also takes minutes to deliver. Lower the caps if your backlog is large.
            Raise them if your hive is small and you want agents to see everything.
          </p>
          <div class="config-field-row">
            <div class="config-field">
              <label>Max issues per kick ${settingHelpMark('settings', 'repos', 'Max issues per kick', `How many issues at most are listed in a kick dialog. Issues are listed oldest first. The cap keeps the oldest, most overdue work and drops the newest. The agent is told how many were omitted. Range 1-${KICK_LIST_CAP_MAX}. Default ${KICK_LIST_CAP_ISSUE_DEFAULT}.`)}</label>
              <input type="number" min="1" max="${KICK_LIST_CAP_MAX}" value="${caps.issues}" data-change-action="gh79">
            </div>
            <div class="config-field">
              <label>Max PRs per kick ${settingHelpMark('settings', 'repos', 'Max PRs per kick', `How many pull requests at most are listed in a kick dialog. PRs are listed in review-priority order. Fixes come before refactors, and docs before tests. Oldest first within each class. The cap keeps the highest-priority PRs and drops the rest. The agent is told how many were omitted. Range 1-${KICK_LIST_CAP_MAX}. Default ${KICK_LIST_CAP_PR_DEFAULT}.`)}</label>
              <input type="number" min="1" max="${KICK_LIST_CAP_MAX}" value="${caps.prs}" data-change-action="gh80">
            </div>
          </div>
        </div>`;
    }

    /* Per-repo path ignore list (#21574): a textarea under the repo row, one
       gitignore-style pattern per line. Empty is the default and the empty
       state says so in words, not just a placeholder. Everything from config
       is escaped. filePatterns are the extra patterns the repo's committed
       .hiveignore adds (#22189); they are listed read-only because only a
       commit to the repo changes them. */
    function repoIgnorePathsEditorHtml(repo, patterns, locked, filePatterns) {
      const list = Array.isArray(patterns) ? patterns : [];
      const fileList = Array.isArray(filePatterns) ? filePatterns : [];
      const fileHtml = fileList.length
        ? `<p class="config-help">Also out of scope from the repo's committed <code>.hiveignore</code> (read-only, edit the file in the repo): ${fileList.map(p => '<code>' + esc(p) + '</code>').join(', ')}</p>`
        : '';
      const help = list.length
        ? list.length + ' pattern(s) out of scope - .github/** and root metadata stay in scope.'
        : 'No patterns: every path in this repo is in scope.';
      return `<div class="config-list-item repo-ignore-paths" data-ignore-repo="${esc(repo)}">
            <div class="config-field">
              <label>Ignore paths ${yamlHint('project.repo_policies[].ignore_paths[]')} ${settingHelpMark('settings', 'repos', 'Ignore paths', `Paths this hive treats as out of scope in this repo even though the repo is watched. One gitignore-style pattern per line. A bare name matches at any depth. A pattern with a slash is relative to the repo root. ** crosses directories. A trailing slash names a directory. A lane is a named worker path, such as an agent or an auto-merge lane. Lanes skip ignored paths when listing files and building context. They do not file issues about them. They do not open a PR whose diff touches only them. The .github/** tree and root metadata (README, LICENSE, SECURITY, CODEOWNERS, ...) are never ignored. A pattern that would match the whole tree is refused. Leave empty and every path in the repo is in scope.`)}</label>
              <textarea rows="${Math.min(Math.max(list.length, 2), 8)}" spellcheck="false" ${locked ? 'disabled' : ''} placeholder="None - every path in this repo is in scope" data-change-action="setRepoIgnorePaths" data-arg0="${esc(repo)}" data-arg-types="s,v">${esc(list.join('\n'))}</textarea>
              <p class="config-help">${esc(help)} Saving applies on the next kick or sweep (the hive's regular pass), without a restart.</p>${fileHtml}
            </div>
          </div>`;
    }

    /* Per-repo path ignore list (#21574). The textarea saves on change with
       its complete new list; the server re-validates every pattern and
       refuses an overbroad or protected one, and its message is shown
       as-is. An error repaints the tab so the box shows what was actually
       stored. */
    async function setRepoIgnorePaths(repo, value) {
      const paths = String(value || '').split('\n').map(s => s.trim()).filter(Boolean);
      try {
        const resp = await fetch('/api/repos/ignore-paths', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ repo: repo, paths: paths })
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) throw new Error(data.error || ('HTTP ' + resp.status));
        if (_configState.data.repoIgnorePaths) {
          _configState.data.repoIgnorePaths[repo] = { patterns: data.patterns || [], filePatterns: data.filePatterns || [] };
        }
        showToast(paths.length
          ? ('Out of scope in ' + repo + ': ' + (data.patterns || []).length + ' pattern(s)')
          : ('Every path in ' + repo + ' is in scope again'), 'success');
        noteStatusMutation(data.minStatusSeq);
      } catch (e) {
        showToast('Ignore paths not saved: ' + (e && e.message ? e.message : 'network error'), 'error', true);
        renderConfigTab('Repos');
      }
    }

    /* Reference repos editor (#18136): project.reference_repos, loaded from
       and saved to the owner-only /api/config/reference-repos endpoint.
       Rendered with DOM nodes and textContent only, so a repo name or token
       path from hive.yaml is never parsed as markup. The server applies the
       config loader's checks and the boot-time write-credential check, and
       its error message is shown as-is; nothing is saved on an error. */
    async function loadReferenceRepos() {
      let host = null;
      try {
        const r = await fetch('/api/config/reference-repos');
        host = document.getElementById('cfg-reference-repos-host');
        if (!host) return;
        if (r.status === 403) {
          host.textContent = '';
          host.appendChild(referenceRepoNode('div', 'fs-sm text-muted', 'Only the hive owner can view and edit reference repos.'));
          return;
        }
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        /* The owner identity (#18197) is the credential behind every write
           tier; a hive without the store answers 503 and the panel says so. */
        let identity = null;
        try {
          const ir = await fetch('/api/github-owner-identity');
          identity = ir.ok ? await ir.json() : { unavailable: 'HTTP ' + ir.status };
        } catch (ie) {
          identity = { unavailable: ie.message };
        }
        renderReferenceReposPanel(host, d.reference_repos || [], d.write_kinds || ['issues', 'prs'], identity, referenceRepoWriteMeta(d));
      } catch (e) {
        host = host || document.getElementById('cfg-reference-repos-host');
        if (!host) return;
        host.textContent = '';
        host.appendChild(referenceRepoNode('div', 'fs-sm text-danger', 'Failed to load reference repos: ' + e.message));
      }
    }

    /* referenceRepoNode builds one element whose content is plain text. */
    function referenceRepoNode(tag, className, text) {
      const node = document.createElement(tag);
      if (className) node.className = className;
      if (text !== undefined) node.textContent = text;
      return node;
    }

    /* referenceRepoDerivedLink is the "from owner/repo#N" link to the request
       issue a derived entry came from (#18161), on the hive's GitHub host. A
       ref that does not parse is shown as text. */
    function referenceRepoDerivedLink(ref) {
      const m = /^([^\/#\s]+\/[^\/#\s]+)#(\d+)$/.exec(String(ref || '').trim());
      if (!m) return referenceRepoNode('span', 'text-muted fs-sm cfg-reference-repo-source', 'from ' + ref);
      const base = ((typeof window !== 'undefined' && window._githubBaseUrl) || 'https://github.com').replace(/\/+$/, '');
      const a = referenceRepoNode('a', 'fs-sm cfg-reference-repo-source', 'from ' + m[1] + '#' + m[2]);
      a.href = base + '/' + m[1] + '/issues/' + m[2];
      a.target = '_blank';
      a.rel = 'noopener';
      a.title = 'The accepted request issue this entry is derived from';
      return a;
    }

    /* referenceRepoYamlHint is yamlHint() as a DOM node. */
    function referenceRepoYamlHint(path) {
      const hint = referenceRepoNode('span', 'settings-yaml-hint', 'YAML ');
      hint.appendChild(referenceRepoNode('code', '', path));
      return hint;
    }

    /* referenceRepoWriteMeta picks project.remote_write_identity (#18516)
       out of a GET/PUT /api/config/reference-repos response. */
    function referenceRepoWriteMeta(d) {
      d = d || {};
      return {
        write_identity: d.write_identity || 'bot',
        write_identities: (d.write_identities && d.write_identities.length) ? d.write_identities : ['bot', 'bot_only', 'owner'],
        bot_login: d.bot_login || ''
      };
    }

    /* referenceRepoIdentityLine says, for one write entry, which identity the
       hive will actually post as there and why (#18516): "posts as <login>:
       App installed on <org>", "posts as <login>: App not installed on
       <org>", or why it is read-only. Empty for a plain read-only entry. */
    function referenceRepoIdentityLine(entry, setting) {
      const org = String(entry.repo || '').split('/')[0];
      const state = entry.credential_state || '';
      if (state === 'write-tier') {
        const who = entry.credential_login || 'the connected account';
        if (entry.credential_identity === 'bot') return 'posts as ' + who + ': App installed on ' + org;
        if (entry.credential_identity === 'token_file') return 'posts as ' + who + ': write_token_file';
        if (setting === 'owner') return 'posts as ' + who + ': set to post as you';
        return 'posts as ' + who + ': App not installed on ' + org;
      }
      if (state === 'unresolved') return 'read-only this pass: could not check the App on ' + org;
      if (state === 'read-only') {
        if (setting === 'bot_only') return 'read-only: bot only, App not installed on ' + org;
        return 'read-only: connect your GitHub account';
      }
      return '';
    }

    /* renderWriteIdentityPanel is the "Post on other projects as" control
       (#18516, project.remote_write_identity): three choices, owner-only on
       the server, saved at once and re-resolved before the section reloads. */
    function renderWriteIdentityPanel(host, meta, onDone) {
      const labels = { bot: 'Hive bot, falling back to me', bot_only: 'Hive bot only', owner: 'Me' };
      const titles = {
        bot: 'Post as the hive\'s GitHub App where the project installed it. Post as your connected account elsewhere. Read-only where you have not connected one.',
        bot_only: 'Post only as the hive\'s GitHub App, and only where the project installed it. Read-only everywhere else, even with your account connected.',
        owner: 'Post as your connected GitHub account on every project.'
      };
      const panel = referenceRepoNode('div', 'config-list-item cfg-write-identity');
      panel.appendChild(referenceRepoNode('span', 'config-repo-name', 'Post on other projects as:'));
      const group = referenceRepoNode('div', 'cfg-write-identity-choices');
      group.setAttribute && group.setAttribute('role', 'radiogroup');
      const status = referenceRepoNode('span', 'fs-sm text-muted cfg-write-identity-status');
      const choices = [];
      (meta.write_identities || []).forEach(value => {
        const on = value === meta.write_identity;
        const btn = referenceRepoNode('button', 'hv-btn btn-sm' + (on ? ' btn-primary' : ''), labels[value] || value);
        btn.title = titles[value] || '';
        if (btn.setAttribute) { btn.setAttribute('role', 'radio'); btn.setAttribute('aria-checked', on ? 'true' : 'false'); }
        btn.addEventListener('click', async () => {
          if (on) return;
          choices.forEach(b => { b.disabled = true; });
          status.textContent = 'Saving…';
          try {
            const res = await fetch('/api/config/reference-repos/write-identity', {
              method: 'PUT',
              headers: _inceptionAuthHeaders(),
              body: JSON.stringify({ write_identity: value })
            });
            if (!res.ok) throw new Error(await saveErrorMessage(res));
            showToast('Now posting on other projects as: ' + (labels[value] || value), 'success');
            onDone();
          } catch (e) {
            choices.forEach(b => { b.disabled = false; });
            status.textContent = e.message;
            status.className = 'fs-sm text-danger cfg-write-identity-status';
          }
        });
        choices.push(btn);
        group.appendChild(btn);
      });
      panel.appendChild(group);
      panel.appendChild(status);
      host.appendChild(panel);
      host.appendChild(referenceRepoNode('p', 'config-help',
        'The hive bot' + (meta.bot_login ? ' (' + meta.bot_login + ')' : '') + ' makes clear the work came from the hive you commissioned, not from you personally. It is used only on projects that installed the hive\'s GitHub App themselves. The hive never asks anyone to install it.'));
    }

    /* referenceRepoCredentialChip is the per-entry credential state for a
       write entry (#18197): "<tier> · <state>" with the login the writes
       appear under, and the reason when the state is not write-tier. */
    function referenceRepoCredentialChip(entry) {
      const state = entry.credential_state || 'read-only';
      const tier = entry.write.length ? entry.write.join('+') : 'read-only';
      const chip = referenceRepoNode('span', 'rt-inherit cfg-reference-repo-state cfg-reference-repo-state-' + state,
        tier + ' · ' + state + (entry.credential_login ? ' as ' + entry.credential_login : ''));
      chip.title = entry.credential_reason || (state === 'write-tier'
        ? 'Issues and PRs there appear under ' + (entry.credential_login || 'the connected account') + '.'
        : 'No credential covers this repo; served read-only. Connect the hive owner\'s GitHub account above.');
      return chip;
    }

    /* renderOwnerIdentityPanel paints who the hive writes to remote repos as
       (#18197): the connected login with Disconnect, or a Connect control
       that runs the GitHub device flow (shows the code and URL, polls, and
       reloads the section when GitHub answers). onDone reloads the section. */
    function renderOwnerIdentityPanel(host, identity, onDone) {
      const panel = referenceRepoNode('div', 'config-list-item cfg-owner-identity');
      const title = referenceRepoNode('span', 'config-repo-name', 'Remote-repo identity');
      panel.appendChild(title);
      if (!identity || identity.unavailable) {
        panel.appendChild(referenceRepoNode('span', 'text-muted fs-sm', 'Unavailable on this hive' + (identity && identity.unavailable ? ' (' + identity.unavailable + ')' : '') + '. Entries that would post as you are served read-only.'));
        host.appendChild(panel);
        return;
      }
      const status = referenceRepoNode('div', 'fs-sm cfg-owner-identity-status');
      const setStatus = (msg, cls) => { status.textContent = msg; status.className = 'fs-sm cfg-owner-identity-status ' + (cls || 'text-muted'); };
      if (identity.connected) {
        const who = referenceRepoNode('span', 'rt-inherit cfg-reference-repo-state cfg-reference-repo-state-' + (identity.usable ? 'write-tier' : 'read-only'),
          (identity.usable ? 'writing as ' : 'disconnected token for ') + identity.login);
        who.title = identity.usable
          ? 'Issues, PRs and comments on remote repos appear under this GitHub account (scope ' + (identity.scope || 'public_repo') + ').'
          : (identity.reason || 'The stored token no longer works.');
        panel.appendChild(who);
        if (!identity.usable && identity.reason) panel.appendChild(referenceRepoNode('span', 'text-muted fs-sm cfg-reference-repo-reason', identity.reason));
        const disconnect = referenceRepoNode('button', 'hv-btn btn-sm', identity.usable ? 'Disconnect' : 'Remove token');
        disconnect.title = 'Remove the token from this hive. Every reference repo that posts as you drops to read-only.';
        disconnect.addEventListener('click', async () => {
          disconnect.disabled = true;
          setStatus('Disconnecting…');
          try {
            const res = await fetch('/api/github-owner-identity', { method: 'DELETE', headers: _inceptionAuthHeaders() });
            if (!res.ok) throw new Error(await saveErrorMessage(res));
            showToast('GitHub account disconnected; repos that posted as you are read-only until one is connected', 'success');
            onDone();
          } catch (e) {
            disconnect.disabled = false;
            setStatus(e.message, 'text-danger');
          }
        });
        panel.appendChild(disconnect);
        if (!identity.usable) panel.appendChild(connectButton());
      } else {
        panel.appendChild(referenceRepoNode('span', 'text-muted fs-sm', 'Not connected: entries that would post as you are served read-only.'));
        panel.appendChild(connectButton());
      }
      panel.appendChild(status);
      host.appendChild(panel);
      const help = referenceRepoNode('p', 'config-help',
        'Where the choice above posts as you, the hive uses your GitHub account. Issues and PRs it opens in repos it does not manage appear under your name. ' +
        'Connecting asks GitHub for the public_repo scope (public repositories only) through a one-time device flow. The token stays on this hive as an owner-only file. It is never sent to the hub (the coordination service this hive reports to). ' +
        'Disconnecting here removes it from the hive. To revoke it on GitHub too, remove the authorization under Settings → Applications on github.com.');
      host.appendChild(help);

      function connectButton() {
        const btn = referenceRepoNode('button', 'hv-btn btn-primary btn-sm', identity.connected ? 'Reconnect GitHub account' : 'Connect GitHub account');
        btn.title = 'Run a GitHub device flow for the public_repo scope and store the token on this hive.';
        btn.addEventListener('click', async () => {
          btn.disabled = true;
          setStatus('Asking GitHub for a device code…');
          try {
            const start = await fetch('/api/github-owner-identity/start', { method: 'POST', headers: _inceptionAuthHeaders() });
            if (!start.ok) throw new Error(await saveErrorMessage(start));
            const flow = await start.json();
            status.textContent = '';
            status.className = 'fs-sm cfg-owner-identity-status';
            status.appendChild(document.createTextNode('Open '));
            const link = referenceRepoNode('a', '', flow.verification_uri);
            link.href = flow.verification_uri;
            link.target = '_blank';
            link.rel = 'noopener';
            status.appendChild(link);
            status.appendChild(document.createTextNode(' and enter the code '));
            status.appendChild(referenceRepoNode('code', 'cfg-owner-identity-code', flow.user_code));
            status.appendChild(document.createTextNode('. Waiting for GitHub…'));
            const interval = Math.max(5, Number(flow.interval) || 5) * 1000;
            const deadline = Date.now() + (Number(flow.expires_in) || 900) * 1000;
            const poll = async () => {
              if (Date.now() > deadline) { setStatus('The code expired before GitHub answered. Try again.', 'text-danger'); btn.disabled = false; return; }
              let d;
              try {
                const res = await fetch('/api/github-owner-identity/poll', { method: 'POST', headers: _inceptionAuthHeaders(), body: JSON.stringify({ flow_id: flow.flow_id }) });
                if (!res.ok) throw new Error(await saveErrorMessage(res));
                d = await res.json();
              } catch (e) {
                setStatus(e.message, 'text-danger');
                btn.disabled = false;
                return;
              }
              if (d.status === 'complete') {
                showToast('GitHub account ' + d.login + ' connected; write-tier reference repos are live', 'success');
                onDone();
                return;
              }
              if (d.status === 'error') { setStatus(d.error || 'GitHub refused the authorization', 'text-danger'); btn.disabled = false; return; }
              setTimeout(poll, d.status === 'slow_down' ? interval * 2 : interval);
            };
            setTimeout(poll, interval);
          } catch (e) {
            setStatus(e.message, 'text-danger');
            btn.disabled = false;
          }
        });
        return btn;
      }
    }

    /* renderReferenceReposPanel paints the identity panel, the editable list
       and wires Save. entries is edited in place until Save; a failed Save
       keeps the edits. */
    function renderReferenceReposPanel(host, entries, kinds, identity, meta) {
      if (!host) return;
      meta = meta || referenceRepoWriteMeta(null);
      /* derived_from is carried through so the server can tell a derived
         entry (rebuilt from its request issue, never saved) from an
         operator's. */
      entries = entries.map(e => ({ repo: e.repo || '', write: (e.write || []).slice(), write_token_file: e.write_token_file || '', derived_from: e.derived_from || '', credential_state: e.credential_state || '', credential_reason: e.credential_reason || '', credential_login: e.credential_login || '', credential_identity: e.credential_identity || '' }));
      host.textContent = '';
      renderWriteIdentityPanel(host, meta, () => loadReferenceRepos());
      renderOwnerIdentityPanel(host, identity, () => loadReferenceRepos());
      host.appendChild(referenceRepoNode('p', 'config-help',
        'Read-only by default: agents clone and read these repos and are never told they are out of scope. Every write is refused. ' +
        'Tick issues and/or prs to let agents open issues or PRs there. They post as the identity chosen above. When posting as you, PRs go through your fork. ' +
        'A write_token_file is a path on the hive host. Only the operator can set it, in the config file. One that is set is shown here and kept. ' +
        'Saving checks the credential and applies the change without a restart.'));
      const list = referenceRepoNode('div', 'config-list');
      host.appendChild(list);
      const statusEl = referenceRepoNode('div', 'fs-sm');
      const setStatus = (msg, cls) => { statusEl.textContent = msg; statusEl.className = 'fs-sm ' + (cls || 'text-muted'); };

      const paintRows = () => {
        list.textContent = '';
        if (!entries.length) list.appendChild(referenceRepoNode('div', 'fs-sm text-muted mb-3', 'No reference repos configured'));
        entries.forEach((entry, i) => {
          const row = referenceRepoNode('div', 'config-list-item config-repo-row');
          if (entry.derived_from) {
            /* Derived entry (#18161): the request issue's grant, shown but
               never edited here. A lock, the source issue link, the credential
               state chip and its reason; no checkboxes, no remove button. */
            row.className += ' cfg-reference-repo-derived';
            const lock = referenceRepoNode('span', 'cfg-reference-repo-lock', '🔒');
            lock.title = 'Derived from ' + entry.derived_from + ': edit or close that issue to change it.';
            row.appendChild(lock);
            row.appendChild(referenceRepoNode('span', 'config-repo-name', entry.repo));
            row.appendChild(referenceRepoDerivedLink(entry.derived_from));
            row.appendChild(referenceRepoCredentialChip(entry));
            const derivedLine = referenceRepoIdentityLine(entry, meta.write_identity);
            if (derivedLine) row.appendChild(referenceRepoNode('span', 'fs-sm cfg-reference-repo-identity', derivedLine));
            if (entry.credential_reason) row.appendChild(referenceRepoNode('span', 'text-muted fs-sm cfg-reference-repo-reason', entry.credential_reason));
            list.appendChild(row);
            return;
          }
          row.appendChild(referenceRepoNode('span', 'config-repo-name', entry.repo));
          kinds.forEach(kind => {
            const label = referenceRepoNode('label', 'rt-check');
            const box = document.createElement('input');
            box.type = 'checkbox';
            box.checked = entry.write.includes(kind);
            box.addEventListener('change', () => {
              entry.write = kinds.filter(k => k === kind ? box.checked : entry.write.includes(k));
              paintRows();
            });
            label.appendChild(box);
            label.appendChild(document.createTextNode(' write: ' + kind));
            row.appendChild(label);
          });
          /* The token file is operator-only (set in the config file, never
             from here): shown read-only when the file set one, so a save
             round-trips it instead of dropping it. */
          if (entry.write_token_file) {
            const token = referenceRepoNode('span', 'text-muted fs-sm cfg-reference-repo-token', 'token file: ' + entry.write_token_file);
            token.title = 'write_token_file set in the config file for ' + entry.repo + '. Only the hive operator can change it.';
            row.appendChild(token);
          }
          /* A hand-written write entry shows its credential too (#18197):
             the login it writes as, or why it has none yet. */
          if (entry.write.length && entry.credential_state) row.appendChild(referenceRepoCredentialChip(entry));
          else row.appendChild(referenceRepoNode('span', 'rt-inherit', entry.write.length ? entry.write.join('+') : 'read-only'));
          const line = entry.write.length ? referenceRepoIdentityLine(entry, meta.write_identity) : '';
          if (line) row.appendChild(referenceRepoNode('span', 'fs-sm cfg-reference-repo-identity', line));
          const remove = referenceRepoNode('button', 'remove-item', '\u2715');
          remove.title = 'Remove ' + entry.repo + ' from the reference repos';
          remove.addEventListener('click', () => { entries.splice(i, 1); paintRows(); });
          row.appendChild(remove);
          list.appendChild(row);
        });
      };

      const add = referenceRepoNode('div', 'config-list-add');
      const input = document.createElement('input');
      input.type = 'text';
      input.id = 'cfg-reference-repo-input';
      input.placeholder = 'owner/repo';
      input.title = 'An explicit owner/repo outside this project. It must not also be a monitored repo.';
      const addBtn = referenceRepoNode('button', 'hv-btn btn-primary', '+ Add');
      const doAdd = () => {
        const repo = input.value.trim().replace(/^https?:\/\/[^/]+\//, '').replace(/\.git$/, '').replace(/\/+$/, '');
        if (!repo) return;
        if (entries.some(e => e.repo.toLowerCase() === repo.toLowerCase())) {
          setStatus(repo + ' is already listed', 'text-danger');
          return;
        }
        entries.push({ repo, write: [], write_token_file: '' });
        input.value = '';
        setStatus('');
        paintRows();
      };
      addBtn.addEventListener('click', doAdd);
      input.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); doAdd(); } });
      add.appendChild(input);
      add.appendChild(addBtn);
      host.appendChild(add);

      const hints = referenceRepoNode('div', 'config-help');
      hints.appendChild(referenceRepoYamlHint('project.reference_repos[].repo'));
      hints.appendChild(document.createTextNode(' '));
      hints.appendChild(referenceRepoYamlHint('project.reference_repos[].write[]'));
      hints.appendChild(document.createTextNode(' '));
      hints.appendChild(referenceRepoYamlHint('project.reference_repos[].write_token_file'));
      host.appendChild(hints);

      const actions = referenceRepoNode('div', 'config-list-add');
      const saveBtn = referenceRepoNode('button', 'hv-btn btn-primary btn-sm', 'Save reference repos');
      actions.appendChild(saveBtn);
      actions.appendChild(statusEl);
      host.appendChild(actions);
      paintRows();

      saveBtn.addEventListener('click', async () => {
        saveBtn.disabled = true;
        setStatus('Saving…');
        try {
          const body = entries.map(e => {
            const out = { repo: e.repo };
            if (e.write.length) out.write = e.write;
            if (e.write.length && e.write_token_file) out.write_token_file = e.write_token_file;
            if (e.derived_from) out.derived_from = e.derived_from;
            return out;
          });
          const res = await fetch('/api/config/reference-repos', {
            method: 'PUT',
            headers: _inceptionAuthHeaders(),
            body: JSON.stringify({ reference_repos: body })
          });
          if (!res.ok) {
            const msg = await saveErrorMessage(res);
            /* 409: the list touched a derived entry (#18161); the message
               names the request issue to change instead. */
            if (res.status === 409) showToast(msg, 'error');
            throw new Error(msg);
          }
          const d = await res.json();
          renderReferenceReposPanel(host, d.reference_repos || [], d.write_kinds || kinds, identity, d.write_identity ? referenceRepoWriteMeta(d) : meta);
          showToast('Reference repos saved', 'success');
        } catch (e) {
          saveBtn.disabled = false;
          setStatus(e.message, 'text-danger');
        }
      });
    }

    function setDefaultRepo(repo) {
      _configState.data.primaryRepo = repo;
      markDirty('repos', 'primaryRepo', repo);
      markDirty('repos', 'repos', _configState.data.repos || []);
      renderConfigTab('Repos');
    }

    function toggleSelfAuthDefault(el) {
      if (_configState.data.selfAuthorizationHoldEnvLocked) {
        showToast('HIVE_SELF_AUTHORIZATION_HOLD is set; the environment controls this value.', 'error');
        return;
      }
      const isOn = el.classList.toggle('on');
      _configState.data.selfAuthorizationHold = isOn;
      markDirty('repos', 'selfAuthorizationHold', isOn);
      renderConfigTab('Repos');
    }

    function toggleRepoSelfAuthHold(repo, checked) {
      if (_configState.data.selfAuthorizationHoldEnvLocked) {
        showToast('HIVE_SELF_AUTHORIZATION_HOLD is set; repo overrides are disabled.', 'error');
        renderConfigTab('Repos');
        return;
      }
      if (!_configState.data.repoSelfAuthorizationHold) _configState.data.repoSelfAuthorizationHold = {};
      _configState.data.repoSelfAuthorizationHold[repo] = { value: !!checked, effective: !!checked };
      markDirty('repos', 'repoSelfAuthorizationHold', Object.fromEntries(Object.entries(_configState.data.repoSelfAuthorizationHold).map(([k, v]) => [k, Object.prototype.hasOwnProperty.call(v, 'value') ? v.value : null])));
      renderConfigTab('Repos');
    }

    function toggleReporterTrustHoldDefault(el) {
      if (_configState.data.reporterTrustHoldEnvLocked) {
        showToast('HIVE_REPORTER_TRUST_HOLD is set; the environment controls this value.', 'error');
        return;
      }
      const isOn = el.classList.toggle('on');
      _configState.data.reporterTrustHold = isOn;
      markDirty('repos', 'reporterTrustHold', isOn);
      renderConfigTab('Repos');
    }

    function repoReporterTrustHoldPayload() {
      return Object.fromEntries(Object.entries(_configState.data.repoReporterTrustHold || {}).map(([k, v]) => [k, Object.prototype.hasOwnProperty.call(v, 'value') ? v.value : null]));
    }

    function toggleRepoReporterTrustHold(repo, checked) {
      if (_configState.data.reporterTrustHoldEnvLocked) {
        showToast('HIVE_REPORTER_TRUST_HOLD is set; repo overrides are disabled.', 'error');
        renderConfigTab('Repos');
        return;
      }
      if (!_configState.data.repoReporterTrustHold) _configState.data.repoReporterTrustHold = {};
      _configState.data.repoReporterTrustHold[repo] = { value: !!checked, effective: !!checked };
      markDirty('repos', 'repoReporterTrustHold', repoReporterTrustHoldPayload());
      renderConfigTab('Repos');
    }

    function clearRepoReporterTrustHoldOverride(repo) {
      if (_configState.data.reporterTrustHoldEnvLocked) {
        showToast('HIVE_REPORTER_TRUST_HOLD is set; repo overrides are disabled.', 'error');
        return;
      }
      if (!_configState.data.repoReporterTrustHold) _configState.data.repoReporterTrustHold = {};
      _configState.data.repoReporterTrustHold[repo] = { effective: !!_configState.data.reporterTrustHold };
      const payload = repoReporterTrustHoldPayload();
      payload[repo] = null;
      markDirty('repos', 'repoReporterTrustHold', payload);
      renderConfigTab('Repos');
    }

    // #15335 current-base gate per-repo override (Repos tab): true writes the
    // repo into auto_merge.require_current_base, false into
    // auto_merge.skip_current_base, null clears it from both.
    function repoCurrentBasePayload() {
      return Object.fromEntries(Object.entries(_configState.data.repoCurrentBase || {}).map(([k, v]) => [k, Object.prototype.hasOwnProperty.call(v, 'value') ? v.value : null]));
    }

    function toggleRepoCurrentBase(repo, checked) {
      if (!_configState.data.repoCurrentBase) _configState.data.repoCurrentBase = {};
      _configState.data.repoCurrentBase[repo] = { value: !!checked, effective: !!checked };
      markDirty('repos', 'repoCurrentBase', repoCurrentBasePayload());
      renderConfigTab('Repos');
    }

    function clearRepoCurrentBaseOverride(repo) {
      if (!_configState.data.repoCurrentBase) _configState.data.repoCurrentBase = {};
      _configState.data.repoCurrentBase[repo] = { effective: !!_configState.data.currentBaseDefault };
      const payload = repoCurrentBasePayload();
      payload[repo] = null;
      markDirty('repos', 'repoCurrentBase', payload);
      renderConfigTab('Repos');
    }

    // #11313 label-driven approval controls (Repos tab). Per-repo entries are
    // sent whole so the server can clear or set the opt-in and its labels in
    // one PUT; project-wide knobs travel in their own bag.
    function hiveSplitLabelList(value) {
      return String(value || '').split(',').map(v => v.trim()).filter(Boolean);
    }
    function repoLabelDrivenPayload() {
      return Object.fromEntries(Object.entries(_configState.data.repoLabelDriven || {}).map(([k, v]) => [k, v && v.enabled ? { enabled: true, approvalLabels: v.approvalLabels || [] } : null]));
    }

    // ── Per-repo clanker-requested overrides (hivecommons/hive#23935) ──
    // Only repositories the operator actually edited are sent, so an
    // untouched repository's override is never cleared by an unrelated save.
    function repoClankerRequestedPayload() {
      const staged = _configState.data.repoClankerDirty || {};
      const out = {};
      Object.keys(staged).forEach(k => { out[k] = staged[k]; });
      return out;
    }
    function stageRepoClanker(repo, patch) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'write')) {
        showToast('Write or owner role is required to change the clanker-requested policy.', 'error');
        renderConfigTab('Repos');
        return;
      }
      if (!_configState.data.repoClankerDirty) _configState.data.repoClankerDirty = {};
      if (!_configState.data.repoClankerRequested) _configState.data.repoClankerRequested = {};
      const entry = _configState.data.repoClankerRequested[repo] || {};
      const stagedEntry = _configState.data.repoClankerDirty[repo];
      const base = stagedEntry ? Object.assign({}, stagedEntry) : Object.assign({}, entry.value || {});
      const next = Object.assign({}, base, patch);
      Object.keys(next).forEach(k => { if (next[k] === undefined) delete next[k]; });
      _configState.data.repoClankerDirty[repo] = next;
      _configState.data.repoClankerRequested[repo] = Object.assign({}, entry, { value: next });
      markDirty('repos', 'repoClankerRequested', repoClankerRequestedPayload());
      renderConfigTab('Repos');
    }
    function setRepoClankerAction(repo, value) {
      stageRepoClanker(repo, { action: value === 'inherit' ? undefined : value });
    }
    function setRepoClankerTiers(repo, value) {
      const v = String(value || '').trim();
      if (!v) { stageRepoClanker(repo, { approvedTiers: undefined }); return; }
      if (v.toLowerCase() === 'none') { stageRepoClanker(repo, { approvedTiers: [] }); return; }
      stageRepoClanker(repo, { approvedTiers: hiveSplitLabelList(v) });
    }
    function setRepoClankerMessage(repo, kind, value) {
      const v = String(value || '');
      stageRepoClanker(repo, kind === 'close' ? { closeMessage: v || undefined } : { parkMessage: v || undefined });
    }
    function clearRepoClankerOverrides(repo) {
      if (!_configState.data.repoClankerDirty) _configState.data.repoClankerDirty = {};
      _configState.data.repoClankerDirty[repo] = null;
      if (_configState.data.repoClankerRequested && _configState.data.repoClankerRequested[repo]) {
        delete _configState.data.repoClankerRequested[repo].value;
      }
      markDirty('repos', 'repoClankerRequested', repoClankerRequestedPayload());
      renderConfigTab('Repos');
    }
    // Close the parked clanker-requested backlog on demand (hivecommons/hive#24140).
    // Offered only to owners on a repository whose effective action is park or
    // close. The dialog shows the eligible PRs first; the confirm carries the
    // previewed fingerprint, and a 409 (the list changed) closes nothing and
    // shows the new list for another decision.
    const CLANKER_BACKLOG_ACTIONS = ['park', 'close'];
    function clankerBacklogOffered(action) {
      return CLANKER_BACKLOG_ACTIONS.includes(String(action || '').toLowerCase());
    }
    function clankerBacklogButtonHtml(repo, action) {
      if (!clankerBacklogOffered(action)) return '';
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return '';
      return `<button class="hv-btn btn-secondary" data-action="openClankerBacklogDialog" data-arg0="${esc(repo)}" data-arg-types="s" title="List this repository's parked clanker-requested PRs and close them after you confirm">Close parked backlog…</button>`;
    }
    function clankerBacklogListText(prs) {
      return prs.map(p => `#${p.number} ${p.title || ''}${p.authorLogin ? ' (@' + p.authorLogin + ')' : ''}`).join('\n');
    }
    async function postClankerBacklog(kind, body) {
      const r = await fetch('/api/clanker-requested/backlog/' + kind, {
        method: 'POST', headers: _inceptionAuthHeaders(), body: JSON.stringify(body)
      });
      const d = await r.json().catch(() => ({}));
      return { status: r.status, ok: r.ok, data: d };
    }
    async function openClankerBacklogDialog(repo) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) {
        showToast('Owner role is required to close the parked backlog.', 'error');
        return { closed: false, reason: 'role' };
      }
      try {
        const pv = await postClankerBacklog('preview', { repo });
        if (!pv.ok) { showToast(pv.data.error || ('Backlog preview failed (' + pv.status + ')'), 'error'); return { closed: false, reason: 'preview' }; }
        let prs = Array.isArray(pv.data.prs) ? pv.data.prs : [];
        let fingerprint = pv.data.fingerprint || '';
        let changed = false;
        for (;;) {
          if (!prs.length) {
            showToast(changed ? `The backlog on ${repo} is now empty; nothing to close.` : `No parked clanker-requested PRs to close on ${repo}.`, 'info');
            return { closed: false, reason: 'empty' };
          }
          const n = prs.length;
          const lead = changed ? 'The list changed since it was shown, and nothing was closed. Review the new list.\n\n' : '';
          const ok = await hiveConfirm({
            title: `Close ${n} parked PR${n === 1 ? '' : 's'} on ${repo}?`,
            message: lead + clankerBacklogListText(prs) + '\n\nEach PR is re-checked just before it closes and receives the close notice. PRs close at most 10 per poll, after new PRs are handled. The run is recorded as your action.',
            confirmLabel: `Close ${n} PR${n === 1 ? '' : 's'}`,
            danger: true,
            scrollBody: true,
          });
          if (!ok) return { closed: false, reason: 'cancelled' };
          const cf = await postClankerBacklog('confirm', { repo, fingerprint });
          if (cf.status === 409) {
            prs = Array.isArray(cf.data.prs) ? cf.data.prs : [];
            fingerprint = cf.data.fingerprint || '';
            changed = true;
            continue;
          }
          if (!cf.ok) { showToast(cf.data.error || ('Backlog close failed (' + cf.status + ')'), 'error'); return { closed: false, reason: 'confirm' }; }
          const q = Number(cf.data.queued) || 0;
          showToast(`Queued ${q} parked PR${q === 1 ? '' : 's'} on ${repo} to close, at most 10 per poll.`, 'success');
          return { closed: true, queued: q };
        }
      } catch (e) {
        showToast('Backlog close failed: ' + e.message, 'error');
        return { closed: false, reason: 'error' };
      }
    }
    async function addRepoClankerAccount(repo, inputId) {
      const el = document.getElementById(inputId);
      const login = ((el && el.value) || '').trim();
      if (!login) return;
      try {
        const r = await fetch('/api/clanker-requested/accounts/resolve', {
          method: 'POST', headers: _inceptionAuthHeaders(), body: JSON.stringify({ login })
        });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Unknown GitHub login: ' + login), 'error'); return; }
        if (!_configState.data.repoClankerDirty) _configState.data.repoClankerDirty = {};
        const entry = (_configState.data.repoClankerRequested || {})[repo] || {};
        const cur = _configState.data.repoClankerDirty[repo] || Object.assign({}, entry.value || {});
        const users = (Array.isArray(cur.approvedUsers) ? cur.approvedUsers : []).filter(u => u.id !== d.id).concat([{ id: d.id, login: d.login }]);
        stageRepoClanker(repo, { approvedUsers: users });
      } catch (e) {
        showToast('Could not resolve login: ' + e.message, 'error');
      }
    }
    function removeRepoClankerAccount(repo, id) {
      const entry = (_configState.data.repoClankerRequested || {})[repo] || {};
      const cur = _configState.data.repoClankerDirty[repo] || Object.assign({}, entry.value || {});
      const users = (Array.isArray(cur.approvedUsers) ? cur.approvedUsers : []).filter(u => String(u.id) !== String(id));
      stageRepoClanker(repo, { approvedUsers: users });
    }
    function toggleRepoLabelDriven(repo, checked) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'write')) {
        showToast('Write or owner role is required to change label-driven approvals.', 'error');
        renderConfigTab('Repos');
        return;
      }
      if (!_configState.data.repoLabelDriven) _configState.data.repoLabelDriven = {};
      const prev = _configState.data.repoLabelDriven[repo] || {};
      _configState.data.repoLabelDriven[repo] = checked ? { enabled: true, approvalLabels: prev.approvalLabels || [] } : { enabled: false };
      markDirty('repos', 'repoLabelDriven', repoLabelDrivenPayload());
      renderConfigTab('Repos');
    }
    function setRepoLabelDrivenLabels(repo, value) {
      if (!_configState.data.repoLabelDriven) _configState.data.repoLabelDriven = {};
      const prev = _configState.data.repoLabelDriven[repo] || {};
      const labels = hiveSplitLabelList(value);
      _configState.data.repoLabelDriven[repo] = { enabled: true, approvalLabels: labels, effectiveLabels: labels.length ? labels : undefined };
      markDirty('repos', 'repoLabelDriven', repoLabelDrivenPayload());
      renderConfigTab('Repos');
    }
    function labelDrivenApprovalDirty() {
      const d = _configState.dirty.repos || {};
      return Object.assign({}, d.labelDrivenApproval || {});
    }
    function toggleLabelDrivenTrustOrgMembers(el) {
      const isOn = el.classList.toggle('on');
      if (!_configState.data.labelDrivenApproval) _configState.data.labelDrivenApproval = {};
      _configState.data.labelDrivenApproval.trustOrgMembers = isOn;
      markDirty('repos', 'labelDrivenApproval', Object.assign(labelDrivenApprovalDirty(), { trustOrgMembers: isOn }));
    }
    function setLabelDrivenApprovalDefault(value) {
      if (!_configState.data.labelDrivenApproval) _configState.data.labelDrivenApproval = {};
      const labels = hiveSplitLabelList(value);
      _configState.data.labelDrivenApproval.approvalLabels = labels.length ? labels : ['triage/accepted'];
      markDirty('repos', 'labelDrivenApproval', Object.assign(labelDrivenApprovalDirty(), { approvalLabels: labels }));
      renderConfigTab('Repos');
    }
    function setLabelDrivenTrustedBots(value) {
      if (!_configState.data.labelDrivenApproval) _configState.data.labelDrivenApproval = {};
      const bots = hiveSplitLabelList(value);
      _configState.data.labelDrivenApproval.trustedBots = bots;
      markDirty('repos', 'labelDrivenApproval', Object.assign(labelDrivenApprovalDirty(), { trustedBots: bots }));
    }

    function clearRepoSelfAuthHoldOverride(repo) {
      if (_configState.data.selfAuthorizationHoldEnvLocked) {
        showToast('HIVE_SELF_AUTHORIZATION_HOLD is set; repo overrides are disabled.', 'error');
        return;
      }
      const effective = _configState.data.selfAuthorizationHold !== false;
      if (!_configState.data.repoSelfAuthorizationHold) _configState.data.repoSelfAuthorizationHold = {};
      _configState.data.repoSelfAuthorizationHold[repo] = { effective: effective };
      const payload = Object.fromEntries(Object.entries(_configState.data.repoSelfAuthorizationHold).map(([k, v]) => [k, Object.prototype.hasOwnProperty.call(v, 'value') ? v.value : null]));
      payload[repo] = null;
      markDirty('repos', 'repoSelfAuthorizationHold', payload);
      renderConfigTab('Repos');
    }

    // renderGovTokenSourceSection renders the token-metering source settings
    // (tokens.source, #26111) at the end of the Budget tab: the mode, the
    // backends ccusage covers, the backends run side by side with Hive's own
    // scanners, and the bounds of one ccusage scan. Values are marked dirty
    // under 'tokens-source', which saveConfig PUTs to
    // /api/config/tokens/source (owner only). The binary path and version are
    // shown read-only: the endpoint fills in the bundled binary and accepts
    // no other.
    function renderGovTokenSourceSection(ts) {
      ts = ts || {};
      const cc = ts.ccusage || {};
      const staged = (_configState.dirty || {})['tokens-source'] || {};
      const mode = staged.mode !== undefined ? staged.mode : (ts.mode || 'current');
      const modes = Array.isArray(ts.modes) && ts.modes.length ? ts.modes : ['current', 'ccusage', 'hybrid'];
      const listText = (key, saved) => staged[key] !== undefined ? String(staged[key]) : (Array.isArray(saved) ? saved.join(', ') : '');
      const numText = (key, saved) => staged[key] !== undefined ? String(staged[key]) : (saved ? String(saved) : '');
      const covered = Array.isArray(ts.covered_backends) ? ts.covered_backends.join(', ') : '';
      const binary = cc.path
        ? `${esc(cc.path)}, version ${esc(cc.version || 'not set')}`
        : `not set yet; switching the mode on fills in the bundled binary (${esc(ts.bundled_path || '')}, version ${esc(ts.bundled_version || '')})`;
      const activeNote = ts.parallel_run_active
        ? 'The side-by-side comparison is running now. Its report is at /api/cost/source-diff.'
        : 'The side-by-side comparison is not running.';
      return `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Token usage source ${settingHelpMark('settings', 'budget', 'Token usage source', `Where token usage is read from. Today every mode reports the same totals: the ccusage side only produces a side-by-side comparison report, and changes no total and no budget input.`)}</div>
          <div class="config-field">
            <label for="gov-token-source-mode">Mode ${yamlHint('tokens.source.mode')} ${settingHelpMark('settings', 'budget', 'Token source mode', `current (the default) reads usage with the hive's own scanners only. ccusage and hybrid also run the pinned, bundled ccusage tool, offline, for the backends listed under Compare side by side, and report the differences. Applies without a restart.`)}</label>
            <select id="gov-token-source-mode" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="mode" data-arg-types="s,s,v">${modes.map(m => `<option value="${esc(m)}" ${mode === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}</select>
          </div>
          <div class="config-field">
            <label for="gov-token-source-backends">Backends ccusage covers ${yamlHint('tokens.source.ccusage.backends[]')} ${settingHelpMark('settings', 'budget', 'Backends ccusage covers', `Comma-separated backend names. Each must be one the bundled ccusage can read: ${covered || 'see the documentation'}.`)}</label>
            <input id="gov-token-source-backends" type="text" value="${esc(listText('backends', cc.backends))}" placeholder="claude, copilot" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="backends" data-arg-types="s,s,w">
          </div>
          <div class="config-field">
            <label for="gov-token-source-parallel-diff">Compare side by side ${yamlHint('tokens.source.ccusage.parallel_diff[]')} ${settingHelpMark('settings', 'budget', 'Compare side by side', `Comma-separated backend names, each also listed under Backends ccusage covers. These are read by both ccusage and the hive's scanners, at most every five minutes, and the differences are reported. A scan re-reads every transcript of the last 30 days, so expect extra disk reads on a busy hive.`)}</label>
            <input id="gov-token-source-parallel-diff" type="text" value="${esc(listText('parallel_diff', cc.parallel_diff))}" placeholder="claude, copilot" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="parallel_diff" data-arg-types="s,s,w">
          </div>
          <div class="config-field-row">
            <div class="config-field"><label for="gov-token-source-timeout">Scan timeout (seconds) ${yamlHint('tokens.source.ccusage.timeout_seconds')} ${settingHelpMark('settings', 'budget', 'Scan timeout (seconds)', `How long one ccusage scan of one backend may run. Empty uses the default. A scan that runs longer is reported as a failure, never as partial usage.`)}</label><input id="gov-token-source-timeout" type="number" min="0" value="${esc(numText('timeout_seconds', cc.timeout_seconds))}" placeholder="${esc(String(cc.timeout_seconds_effective || ''))}" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="timeout_seconds" data-arg-types="s,s,w"></div>
            <div class="config-field"><label for="gov-token-source-max-output">Largest report (MiB) ${yamlHint('tokens.source.ccusage.max_output_mib')} ${settingHelpMark('settings', 'budget', 'Largest report (MiB)', `The most output one ccusage scan may print. Empty uses the default. A larger report is a failure, never partial usage.`)}</label><input id="gov-token-source-max-output" type="number" min="0" value="${esc(numText('max_output_mib', cc.max_output_mib))}" placeholder="${esc(String(cc.max_output_mib_effective || ''))}" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="max_output_mib" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-help">ccusage binary ${yamlHint('tokens.source.ccusage.path')} ${yamlHint('tokens.source.ccusage.version')}: ${binary}. It is not editable here.</div>
          <div class="config-help">${activeNote}</div>
        </div>`;
    }

    // tokensSourceSaveBody turns the staged 'tokens-source' values into the
    // PUT /api/config/tokens/source body: only what was edited is sent, lists
    // are split on commas, and an emptied number means the default (0).
    function tokensSourceSaveBody(values) {
      values = values || {};
      const body = {};
      const list = v => String(v || '').split(',').map(x => x.trim()).filter(Boolean);
      const num = v => {
        const n = parseInt(String(v || '').trim(), 10);
        return Number.isFinite(n) ? n : 0;
      };
      if (values.mode !== undefined) body.mode = String(values.mode);
      if (values.backends !== undefined) body.backends = list(values.backends);
      if (values.parallel_diff !== undefined) body.parallel_diff = list(values.parallel_diff);
      if (values.timeout_seconds !== undefined) body.timeout_seconds = num(values.timeout_seconds);
      if (values.max_output_mib !== undefined) body.max_output_mib = num(values.max_output_mib);
      return body;
    }

    function renderGovBudget(b, h) {
      loadBudgetExemptions();
      h = h || {};
      const bobCoin = ((b.coins || {}).bob) || {};
      const coinLabel = bobCoin.label || 'BC';
      return `
        <div class="config-field-row">
          <div class="config-field"><label>Total Tokens ${settingHelpMark('settings', 'budget', 'Total Tokens', `Maximum token budget for the period. When usage approaches this limit, the governor will downgrade models or skip low-priority kicks. Set to 0 to disable budget tracking.`)}</label><input type="number" value="${b.totalTokens || 0}" data-change-action="gh43"></div>
          <div class="config-field"><label>Period (days) ${settingHelpMark('settings', 'budget', 'Period (days)', `Rolling window length in days for token budget accounting. Default is 7 (weekly). The budget resets at the end of each period.`)}</label><input type="number" value="${b.periodDays || 7}" data-change-action="gh44"></div>
        </div>
        <div class="config-field-row">
          <div class="config-field"><label>USD Budget ${yamlHint('governor.budget.usd')} ${settingHelpMark('settings', 'budget', 'USD Budget', `Optional Bob budget cap in dollars for the period. Set to 0 to disable this dollar cap.`)}</label><input id="gov-budget-usd" type="number" step="0.01" min="0" value="${b.usd || 0}" data-change-action="gh85"></div>
          <div class="config-field"><label>${esc(coinLabel)} Budget ${settingHelpMark('settings', 'budget', coinLabel + ' Budget', `Optional Bob coin cap for the period. Uses the configured Bob coin conversion; confirm the conversion with your Bob team.`)}</label><input id="gov-budget-coin" type="number" step="0.01" min="0" value="${bobCoin.budget || 0}" data-change-action="gh86"></div>
        </div>
        <div class="config-field">
          <label>Bob budget entry unit</label>
          <select data-change-action="gh87"><option value="usd">USD</option><option value="coins">${esc(coinLabel)}</option></select>
          <div style="font-size:var(--fs-xs);color:var(--muted);margin-top:4px">USD and ${esc(coinLabel)} caps are both first-class; set either or both. The governor stops kicks when the first configured cap is exhausted.</div>
        </div>
        <div class="config-field">
          <label>Critical Percent ${settingHelpMark('settings', 'budget', 'Critical Percent', `When token usage exceeds this percentage of the total budget, the governor enters budget-critical mode: downgrading models to cheaper alternatives and potentially skipping non-essential kicks. Default is 90%.`)}</label>
          <input type="number" value="${b.criticalPct || 90}" data-change-action="gh45">
        </div>
        <div class="config-field">
          <label>Budget pace advice ${yamlHint('governor.budget.pace_offload')}</label>
          <select data-ux-tier="intermediate" data-change-action="budgetPaceMode"><option value="recommend" ${b.paceOffload === 'off' ? '' : 'selected'}>Show</option><option value="off" ${b.paceOffload === 'off' ? 'selected' : ''}>Off</option></select>
          <div class="config-help">Suggests a role a contributor could take when the budget will run out early. The hive never moves a role by itself.</div>
        </div>
        <div class="config-field-row">
          <div class="config-field"><label>Suggest above pace ${yamlHint('governor.budget.pace_offload_policy.upper_ratio')}</label><input type="number" step="0.05" min="0" value="${b.paceUpperRatio || 1.2}" data-ux-tier="advanced" data-change-action="budgetPaceUpper"></div>
          <div class="config-field"><label>Back on pace below ${yamlHint('governor.budget.pace_offload_policy.lower_ratio')}</label><input type="number" step="0.05" min="0" value="${b.paceLowerRatio || 1}" data-ux-tier="advanced" data-change-action="budgetPaceLower"></div>
        </div>
        <div class="config-field">
          <label>Never suggest these roles ${yamlHint('governor.budget.pace_offload_policy.never_offload[]')}</label>
          <input type="text" value="${esc((b.paceNeverOffload || []).join(', '))}" data-ux-tier="advanced" data-change-action="budgetPaceNever">
        </div>
        <div class="config-field" style="margin-top:14px">
          <label>Per-Agent Exemptions ${settingHelpMark('settings', 'budget', 'Per-Agent Exemptions', `Exempt agents keep getting kicked even while an exhausted budget suppresses everyone else. Toggles apply immediately (no Save needed). The governor panel's global "ignore budget" checkbox bypasses enforcement for ALL agents; these exemptions are per-agent.`)}</label>
          <div id="budget-exempt-list"><div class="var-empty">Loading exemptions...</div></div>
        </div>
        <div class="config-toggle" style="margin-top:14px">
          <div class="config-toggle-switch ${h.modelLock ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="health" data-key="modelLock"></div>
          <span class="config-toggle-label">Model Lock ${yamlHint('governor.health.model_lock')} ${settingHelpMark('settings', 'budget', 'Model Lock', `When enabled, the governor will not automatically change any agent's model (e.g. downgrading from Opus to Sonnet during budget pressure). Agents keep their configured model regardless of budget status. Does NOT prevent manual model changes or agent kicks.`)}</span>
        </div>`;
    }

    // ── Budget per-agent exemptions (governor IgnoredAgents) ──
    // Toggles POST the array form of /api/budget-ignore ({ignored: [names]}),
    // which sets the per-agent list; the bool form remains the global toggle.
    let _budgetExemptAgents = new Set();

    async function loadBudgetExemptions() {
      try {
        const r = await fetch('/api/budget-ignore');
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        _budgetExemptAgents = new Set(d.agents || []);
        renderBudgetExemptList(d.by_agent || {});
      } catch (e) {
        const el = document.getElementById('budget-exempt-list');
        if (el) el.innerHTML = '<div class="text-muted fs-sm">Could not load exemptions.</div>';
      }
    }

    function renderBudgetExemptList(byAgent) {
      const el = document.getElementById('budget-exempt-list');
      if (!el) return;
      const agents = [...(window._lastAgents || [])].sort((a, b) => (a.sortOrder || 100) - (b.sortOrder || 100));
      if (agents.length === 0) {
        el.innerHTML = '<div class="text-muted fs-sm">No agents configured.</div>';
        return;
      }
      const rows = agents.map(a => {
        const burn = byAgent[a.name] || 0;
        const exempt = _budgetExemptAgents.has(a.name);
        return `<div class="config-list-item var-row">
          <span style="flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${a.emoji ? a.emoji + ' ' : ''}${esc(a.displayName || a.name)}</span>
          <span style="color:var(--muted);font-size:0.7rem;white-space:nowrap" title="Tokens recorded for this agent by the governor's budget tracker">${burn > 0 ? formatNumber(burn) + ' tok' : '—'}</span>
          <label style="display:flex;align-items:center;gap:var(--sp-2);font-size:0.72rem;color:var(--muted);cursor:pointer;white-space:nowrap">
            <input type="checkbox" ${exempt ? 'checked' : ''} data-change-action="toggleBudgetExempt" data-arg0="${esc(a.name)}" data-arg-types="s,c" style="cursor:pointer"> exempt
          </label>
        </div>`;
      }).join('');
      el.innerHTML = rows;
    }

    async function toggleBudgetExempt(name, checked) {
      if (checked) _budgetExemptAgents.add(name);
      else _budgetExemptAgents.delete(name);
      try {
        const r = await fetch('/api/budget-ignore', {
          method: 'POST',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({ ignored: [..._budgetExemptAgents] })
        });
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        _budgetExemptAgents = new Set(d.agents || []);
        showToast(checked ? `${name} exempted from budget suppression` : `${name} no longer exempt`, 'success');
      } catch (e) {
        // Revert the optimistic flip and re-render so the checkbox matches reality.
        if (checked) _budgetExemptAgents.delete(name);
        else _budgetExemptAgents.add(name);
        showToast('Failed to update budget exemptions: ' + e.message, 'error');
        loadBudgetExemptions();
      }
    }

    const HIVE_NOTIFICATION_EVENTS = [
      ['sweep_completed', 'Sweep completed'],
      ['escalation_red', 'Escalation red'],
      ['stage_completed', 'Run stage completed'],
      ['issue_claimed', 'Issue claimed'],
      ['issue_released', 'Issue released']
    ];

    // notifications.flow_summary (hivecommons/hive#28750).
    const FLOW_SUMMARY_MODES = [
      ['off', 'Off'],
      ['every_hour', 'Every hour'],
      ['under_target', 'Only an hour under the merge target']
    ];

    function selectedNotificationEvents() {
      return Array.from(document.querySelectorAll('.notification-event-checkbox:checked')).map(el => el.value);
    }

    function markNotificationEventsDirty() {
      markDirty('notifications', 'events', selectedNotificationEvents());
    }

    function renderGovNotifications(n) {
      const ntfyHint = n.hasNtfy ? '(configured — enter new value to change)' : '';
      const discordHint = n.hasDiscord ? '(configured — enter new value to change)' : '';
      const slackHint = n.hasSlack ? '(configured — enter new value to change)' : '';
      const selected = new Set(n.events || []);
      const eventBoxes = HIVE_NOTIFICATION_EVENTS.map(([value, label]) => `
        <label class="config-toggle-label">
          <input type="checkbox" class="notification-event-checkbox" value="${esc(value)}" ${selected.has(value) ? 'checked' : ''} data-change-action="gh96"> ${esc(label)}
        </label>`).join('');
      return `
        <div class="config-field">
          <label>Ntfy Server ${ntfyHint} ${yamlHint('notifications.ntfy.server')} ${settingHelpMark('notifications', 'configuration', 'Ntfy Server', `URL of the ntfy.sh server for push notifications. The governor sends alerts for mode changes, budget warnings, agent crashes, and rate limits. Leave empty to disable ntfy notifications. Default: https://ntfy.sh`)}</label>
          <input type="text" value="${esc(n.ntfyServer || '')}" data-change-action="markDirty" data-arg0="notifications" data-arg1="ntfyServer" data-arg-types="s,s,v" placeholder="https://ntfy.sh">
        </div>
        <div class="config-field">
          <label>Ntfy Topic ${yamlHint('notifications.ntfy.topic')} ${settingHelpMark('notifications', 'configuration', 'Ntfy Topic', `Topic name on the ntfy server. Subscribe to this topic in the ntfy app or web UI to receive governor notifications on your phone or desktop.`)}</label>
          <input type="text" value="${esc(n.ntfyTopic || '')}" data-change-action="markDirty" data-arg0="notifications" data-arg1="ntfyTopic" data-arg-types="s,s,v" placeholder="my-topic">
        </div>
        <div class="config-field">
          <label>Discord Webhook ${discordHint} ${yamlHint('notifications.discord.webhook')} ${settingHelpMark('notifications', 'configuration', 'Discord Webhook', `Discord webhook URL for posting selected hive notifications to a channel. Create a webhook in your Discord server settings under Integrations.`)}</label>
          <input type="text" value="${n.hasDiscord ? '••••••••' : ''}" data-change-action="markDirty" data-arg0="notifications" data-arg1="discordWebhook" data-arg-types="s,s,v" placeholder="https://discord.com/api/webhooks/...">
        </div>
        <div class="config-field">
          <label>Slack Webhook ${slackHint} ${yamlHint('notifications.slack.webhook')} ${settingHelpMark('notifications', 'configuration', 'Slack Webhook', `Slack incoming webhook URL. It uses the same notify hook fanout as Discord and ntfy.`)}</label>
          <input type="text" value="${n.hasSlack ? '••••••••' : ''}" data-change-action="markDirty" data-arg0="notifications" data-arg1="slackWebhook" data-arg-types="s,s,v" placeholder="https://hooks.slack.com/services/...">
        </div>
        <div class="config-field">
          <label>Hive notification events ${yamlHint('notifications.events[]')} ${settingHelpMark('notifications', 'configuration', 'Hive notification events', `Select which hive transitions are fanned out through the notify hooks to Discord, Slack, and ntfy.`)}</label>
          <div class="config-grid notification-event-checkboxes">${eventBoxes}</div>
        </div>
        <div class="config-field">
          <label>Hourly flow summary ${yamlHint('notifications.flow_summary')} ${settingHelpMark('notifications', 'configuration', 'Hourly flow summary', `Sends the Flow panel's hourly summary (merges against the target, open work, the limiting stage) through the channels above. Off by default. The summary is always kept under Details on the Flow panel.`)}</label>
          <select data-ux-tier="intermediate" data-change-action="markDirty" data-arg0="notifications" data-arg1="flowSummary" data-arg-types="s,s,v">${FLOW_SUMMARY_MODES.map(([value, label]) => `<option value="${value}" ${(n.flowSummary || 'off') === value ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select>
        </div>
        ${renderGovNotificationsDiscordBot(n)}
        ${renderGovNotificationsGithubActivity(n)}
        ${renderPRNotificationsPanel()}`;
    }

    function markNotificationsList(key, value) {
      markDirty('notifications', key, splitConfigLines(value));
    }

    function githubActivityState() {
      const n = ((_configState.data || {}).notifications) || {};
      n.githubActivity = n.githubActivity || {};
      return n.githubActivity;
    }

    function markGithubActivity(key, value) {
      githubActivityState()[key] = value;
      const prev = (_configState.dirty.notifications || {}).githubActivity || {};
      markDirty('notifications', 'githubActivity', Object.assign({}, prev, { [key]: value }));
    }

    function markGithubActivityList(key, value) {
      markGithubActivity(key, splitConfigLines(value));
    }

    function toggleGithubActivityFlag(el, key) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      el.setAttribute('aria-checked', isOn ? 'true' : 'false');
      markGithubActivity(key, isOn);
    }

    function renderGovNotificationsDiscordBot(n) {
      const factoryText = n.hasDiscordFactoryWebhook ? 'Configured — enter a new URL to change, or save an empty value to clear.' : 'https://discord.com/api/webhooks/...';
      const requestsText = n.hasDiscordRequestsWebhook ? 'Configured — enter a new URL to change, or save an empty value to clear.' : 'https://discord.com/api/webhooks/...';
      return `
        <div class="config-subgroup">Discord hub webhooks ${settingHelpMark('notifications', 'discord-webhook-vs-discord-bot', 'Discord hub webhooks', `One-way Discord webhooks used by the hub process. The interactive Discord bot (token, channel, allowed users) is configured on the Channels tab.`)}</div>
        <div class="config-help">The two-way Discord bot ${n.hasDiscordBotToken ? 'is configured' : 'is not configured'} — manage its token, channel and allowed users under <a class="text-accent" href="#" data-action="switchConfigTab" data-arg0="Channels" data-prevent="1">Channels</a>.</div>
        <div class="config-field">
          <label>Factory webhook ${yamlHint('notifications.discord.factory_webhook')} ${settingHelpMark('notifications', 'configuration', 'Discord factory webhook', `Discord webhook the hub posts the org-wide GitHub activity feed to. Required when the GitHub activity feed is enabled.`)}</label>
          <input type="password" autocomplete="new-password" placeholder="${esc(factoryText)}" data-change-action="markDirty" data-arg0="notifications" data-arg1="discordFactoryWebhook" data-arg-types="s,s,v">
          <div class="config-help">Write-only; the current URL is never echoed. Used by the hub process.</div>
        </div>
        <div class="config-field">
          <label>Hosted-hive requests webhook ${yamlHint('notifications.discord.requests_webhook_url')} ${settingHelpMark('notifications', 'configuration', 'Discord requests webhook', `Discord webhook the hub posts new hosted-hive provision requests to (the community request channel). A hub-level requests webhook takes precedence when set.`)}</label>
          <input type="password" autocomplete="new-password" placeholder="${esc(requestsText)}" data-change-action="markDirty" data-arg0="notifications" data-arg1="discordRequestsWebhookUrl" data-arg-types="s,s,v">
          <div class="config-help">Write-only; the current URL is never echoed. Used by the hub process; may require restart.</div>
        </div>
        <div class="config-subgroup">Discord RFC notices ${settingHelpMark('notifications', 'configuration', 'Discord RFC notices', `One-way RFC lifecycle notices posted with the Discord bot token (set on the Channels tab) to their own channel.`)}</div>
        <div class="config-field">
          <label>RFC channel id ${yamlHint('notifications.discord.rfc_channel_id')} ${settingHelpMark('notifications', 'configuration', 'Discord RFC channel id', `Discord channel that receives RFC lifecycle notices: an RFC issue (rfc label or RFC-prefixed title) opened, closed, or taken off hold so it can be implemented. Posts with the bot token only; the command bot and its channel id are not required. Empty turns the notices off.`)}</label>
          <input type="text" value="${esc(n.discordRfcChannelId || '')}" placeholder="1234567890" data-change-action="markDirty" data-arg0="notifications" data-arg1="discordRfcChannelId" data-arg-types="s,s,w">
          <div class="config-help">Empty disables RFC notices. Env HIVE_DISCORD_RFC_CHANNEL_ID overrides.</div>
        </div>`;
    }

    function renderGovNotificationsGithubActivity(n) {
      const ga = n.githubActivity || {};
      const toggle = (key, on, label, yamlKey, tip) => `<div class="config-toggle mt-3">
          <div class="config-toggle-switch ${on ? 'on' : ''}" data-action="toggleGithubActivityFlag" data-arg0="${key}" data-arg-types="t,s" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
          <span class="config-toggle-label">${label} ${yamlHint(yamlKey)} ${settingHelpMark('notifications', 'configuration', label, tip)}</span>
        </div>`;
      const list = (key, label, yamlKey, placeholder, tip) => `<div class="config-field">
          <label>${label} ${yamlHint(yamlKey)} ${settingHelpMark('notifications', 'configuration', label, tip)}</label>
          <textarea rows="3" placeholder="${esc(placeholder)}" data-change-action="markGithubActivityList" data-arg0="${key}" data-arg-types="s,v">${esc((ga[key] || []).join('\n'))}</textarea>
        </div>`;
      return `
        <div class="config-subgroup">GitHub activity feed ${settingHelpMark('notifications', 'configuration', 'GitHub activity feed', `Default off. When enabled, the hub polls org repos, diffs issue and PR state, and posts concise lines to the Discord factory webhook. Runs in the hub process; changes apply after a hub restart.`)}</div>
        ${toggle('enabled', !!ga.enabled, 'Enable GitHub activity feed', 'notifications.github_activity.enabled', 'Requires a Discord factory webhook and an org (or project.org). Requires restart.')}
        <div class="config-field-row">
          <div class="config-field">
            <label>Org ${yamlHint('notifications.github_activity.org')} ${settingHelpMark('notifications', 'configuration', 'GitHub activity org', `GitHub org to watch. Empty falls back to project.org.`)}</label>
            <input type="text" value="${esc(ga.org || '')}" placeholder="${esc(ga.effectiveOrg || 'project.org')}" data-change-action="markGithubActivity" data-arg0="org" data-arg-types="s,w">
          </div>
          <div class="config-field">
            <label>Poll interval (seconds) ${yamlHint('notifications.github_activity.poll_interval_s')} ${settingHelpMark('notifications', 'configuration', 'GitHub activity poll interval', `Seconds between polls. 0 uses the built-in default.`)}</label>
            <input type="number" min="0" value="${esc(String(ga.pollIntervalS || 0))}" data-change-action="markGithubActivity" data-arg0="pollIntervalS" data-arg-types="s,N">
          </div>
        </div>
        <div class="config-field">
          <label>API URL ${yamlHint('notifications.github_activity.api_url')} ${settingHelpMark('notifications', 'configuration', 'GitHub activity API URL', `GitHub API base URL for GitHub Enterprise. Empty uses https://api.github.com.`)}</label>
          <input type="text" value="${esc(ga.apiUrl || '')}" placeholder="https://api.github.com" data-change-action="markGithubActivity" data-arg0="apiUrl" data-arg-types="s,w">
          <div class="config-help">Requires restart.</div>
        </div>
        ${list('repos', 'Repos', 'notifications.github_activity.repos[]', 'One repo per line; empty watches every org repo', 'Limit the feed to these repos. Empty watches every repo in the org.')}
        ${list('events', 'Events', 'notifications.github_activity.events[]', 'issue_opened', 'Activity events to post, for example issue_opened, issue_closed, issue_reopened. Empty posts every event.')}
        <div class="config-field-row">
          ${list('allowAuthors', 'Allow authors', 'notifications.github_activity.allow_authors[]', 'One login per line', 'When set, only activity by these authors is posted.')}
          ${list('denyAuthors', 'Deny authors', 'notifications.github_activity.deny_authors[]', 'One login per line', 'Activity by these authors is never posted.')}
        </div>
        ${toggle('filterBots', ga.filterBots !== false, 'Filter bot authors', 'notifications.github_activity.filter_bots', 'Default on: skip activity authored by bot accounts.')}
        ${toggle('filterDependabot', ga.filterDependabot !== false, 'Filter Dependabot', 'notifications.github_activity.filter_dependabot', 'Default on: skip Dependabot activity.')}`;
    }

    // ---- Settings → Channels (inbound trigger surfaces) ----
    // Loaded from and saved to /api/config/channels (channels_settings.go).
    // Dirty state is one bag per surface: _configState.dirty.channels = {
    // githubMentions: {...}, discord: {...}, ... } and saveConfig PUTs that
    // object verbatim, so absent fields stay unchanged on the server.
    const CHANNELS_MASKED = '••••••••';
    const CHANNELS_MENTION_ROLES = ['read', 'read-write', 'merger', 'owner'];
    const CHANNELS_PUSH_SEVERITIES = ['decision', 'page'];

    async function loadChannelsConfig() {
      if (_configState.data.channels) return;
      try {
        const res = await fetch('/api/config/channels');
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        _configState.data.channels = await res.json();
        if (_configState.tab === 'Channels') renderConfigTab('Channels');
      } catch (err) { /* tab stays in loading state */ }
    }

    function channelsGroupState(group) {
      const ch = (_configState.data || {}).channels;
      if (!ch) return null;
      ch[group] = ch[group] || {};
      return ch[group];
    }

    function markChannels(group, key, value, opts) {
      const st = channelsGroupState(group);
      if (st && !(opts && opts.secret)) st[key] = value;
      const prev = (_configState.dirty.channels || {})[group] || {};
      markDirty('channels', group, Object.assign({}, prev, { [key]: value }));
    }

    function markChannelsSecret(group, key, value) {
      // Masked echo means "keep"; the server treats the bullet prefix the same way.
      markChannels(group, key, value, { secret: true });
    }

    function markChannelsList(group, key, value) {
      markChannels(group, key, splitConfigLines(value));
    }

    // Identity map textarea: one `comment-author = github-login` per line.
    function markChannelsIdentityMap(value) {
      const map = {};
      splitConfigLines(value).forEach(line => {
        const idx = line.search(/[=:]/);
        if (idx <= 0) return;
        const k = line.slice(0, idx).trim();
        const v = line.slice(idx + 1).trim();
        if (k && v) map[k] = v;
      });
      markChannels('githubActions', 'identityMap', map);
    }

    function toggleChannelsFlag(el, group, key) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      el.setAttribute('aria-checked', isOn ? 'true' : 'false');
      markChannels(group, key, isOn);
    }

    function channelsSecretPlaceholder(has, what) {
      return has ? `Configured — enter a new ${what} to change, or save an empty value to clear.` : 'Not configured.';
    }

    // Field helpers take the rendered help mark so every settingHelpMark call
    // below names its docs page and anchor literally (settings_help test).
    function channelsToggle(group, key, on, label, yamlKey, mark) {
      return `<div class="config-toggle mt-3">
          <div class="config-toggle-switch ${on ? 'on' : ''}" data-action="toggleChannelsFlag" data-arg1="${group}" data-arg2="${key}" data-arg-types="t,s,s" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
          <span class="config-toggle-label">${label} ${yamlHint(yamlKey)} ${mark}</span>
        </div>`;
    }

    function channelsText(group, key, value, label, yamlKey, placeholder, mark, help) {
      return `<div class="config-field">
          <label>${label} ${yamlHint(yamlKey)} ${mark}</label>
          <input type="text" value="${esc(value || '')}" placeholder="${esc(placeholder || '')}" data-change-action="markChannels" data-arg0="${group}" data-arg1="${key}" data-arg-types="s,s,w">
          ${help ? `<div class="config-help">${help}</div>` : ''}
        </div>`;
    }

    function channelsNumber(group, key, value, label, yamlKey, placeholder, mark) {
      return `<div class="config-field">
          <label>${label} ${yamlHint(yamlKey)} ${mark}</label>
          <input type="number" min="0" value="${esc(String(value || 0))}" placeholder="${esc(placeholder || '')}" data-change-action="markChannels" data-arg0="${group}" data-arg1="${key}" data-arg-types="s,s,N">
        </div>`;
    }

    function channelsSecret(group, key, has, label, yamlKey, what, mark, help) {
      return `<div class="config-field">
          <label>${label} ${has ? '(configured — enter new value to change)' : ''} ${yamlHint(yamlKey)} ${mark}</label>
          <input type="password" autocomplete="new-password" value="${has ? CHANNELS_MASKED : ''}" placeholder="${esc(channelsSecretPlaceholder(has, what))}" data-change-action="markChannelsSecret" data-arg0="${group}" data-arg1="${key}" data-arg-types="s,s,v">
          <div class="config-help">Write-only; the current value is never echoed. ${help || ''}</div>
        </div>`;
    }

    function channelsList(group, key, values, label, yamlKey, placeholder, mark, help) {
      return `<div class="config-field">
          <label>${label} ${yamlHint(yamlKey)} ${mark}</label>
          <textarea rows="3" placeholder="${esc(placeholder)}" data-change-action="markChannelsList" data-arg0="${group}" data-arg1="${key}" data-arg-types="s,s,v">${esc((values || []).join('\n'))}</textarea>
          ${help ? `<div class="config-help">${help}</div>` : ''}
        </div>`;
    }

    function channelsSelect(group, key, value, options, label, yamlKey, mark) {
      const opts = options.map(o => `<option value="${esc(o)}" ${o === value ? 'selected' : ''}>${esc(o)}</option>`).join('');
      return `<div class="config-field">
          <label>${label} ${yamlHint(yamlKey)} ${mark}</label>
          <select data-change-action="markChannels" data-arg0="${group}" data-arg1="${key}" data-arg-types="s,s,v">${opts}</select>
        </div>`;
    }

    function renderGovChannels(ch) {
      if (!ch) return '<div class="fs-sm text-muted">Loading channel settings…</div>';
      return `
        <p class="fs-sm text-muted mb-3">Every inbound surface that can start or steer agent work from outside the dashboard: GitHub @-mentions and Actions, chat bots, escalation targets, and the admin MCP endpoint. Webhook notification destinations stay on the Notifications tab.</p>
        ${renderGovChannelsGitHub(ch.githubMentions || {}, ch.githubActions || {}, ch.mentionAgents || [])}
        ${renderGovChannelsChat(ch)}
        ${renderGovChannelsDashboardChat(ch.dashboardChat || {})}
        ${renderGovChannelsEscalation(ch.escalationEmail || {}, ch.escalationPush || {})}
        ${renderGovChannelsAdminMcp(ch.adminMcp || {})}`;
    }

    function renderGovChannelsGitHub(m, a, agents) {
      const live = 'Applies on save — the mention poller and Actions trigger hot-reload.';
      const commandBoxes = (a.knownCommands || []).map(cmd => `
        <label class="config-toggle-label">
          <input type="checkbox" class="channels-command-checkbox" value="${esc(cmd)}" ${(a.allowedCommands || []).includes(cmd) ? 'checked' : ''} data-change-action="markChannelsAllowedCommands"> ${esc(cmd)}
        </label>`).join('');
      const identityLines = Object.keys(a.identityMap || {}).sort().map(k => `${k} = ${a.identityMap[k]}`);
      const eligible = agents.filter(x => x.eligible);
      const rest = agents.filter(x => !x.eligible);
      const agentLink = (x) => `<button class="hv-btn btn-secondary" data-action="openConfigDialog" data-config-type="agent" data-agent="${esc(x.name)}" data-tab="Channels" title="Open this agent's Channels tab">${esc(x.name)}</button>`;
      const why = (x) => [!x.enabled && 'disabled', !x.converse && 'converse off', !x.mention && 'no mention channel', !x.governorKick && 'not governor-kicked'].filter(Boolean).join(', ');
      return `
        <div class="config-subgroup">GitHub @-mentions ${settingHelpMark('settings', 'channels', 'GitHub @-mentions', `Lets allow-listed GitHub users summon an agent by @-mentioning the hive's GitHub App handle in an issue or PR comment. The poller watches tracked repos; the webhook path is optional.`)}</div>
        ${channelsToggle('githubMentions', 'enabled', !!m.enabled, 'Enable @-mention trigger', 'github.mentions.enabled', settingHelpMark('settings', 'channels', 'Enable @-mention trigger', `Turn the @-mention poller on. ${live}`))}
        <div class="config-field-row">
          ${channelsText('githubMentions', 'pollInterval', m.pollInterval, 'Poll interval', 'github.mentions.poll_interval', m.effectivePollInterval || '1m', settingHelpMark('settings', 'channels', 'Poll interval', `How often tracked repos are polled for new mentions. Go duration (30s, 2m) or bare seconds; capped at 24h. ${live}`))}
          <div class="config-field">
            <label>Default agent ${yamlHint('github.mentions.default_agent')} ${settingHelpMark('settings', 'channels', 'Default agent', `Agent that answers a bare @-mention with no agent name. Must be an agent listed below as mention-eligible.`)}</label>
            <select data-change-action="markChannels" data-arg0="githubMentions" data-arg1="defaultAgent" data-arg-types="s,s,v">
              <option value="" ${!m.defaultAgent ? 'selected' : ''}>(none — require explicit agent)</option>
              ${agents.map(x => `<option value="${esc(x.name)}" ${x.name === m.defaultAgent ? 'selected' : ''}>${esc(x.name)}${x.eligible ? '' : ' (not eligible)'}</option>`).join('')}
            </select>
          </div>
        </div>
        ${channelsList('githubMentions', 'summoners', m.summoners, 'Summoners', 'github.mentions.summoners[]', 'One GitHub login per line', settingHelpMark('settings', 'channels', 'Summoners', `GitHub logins allowed to summon agents. Empty means nobody can (fail closed). Logins are validated on save.`), 'Leading @ is stripped; duplicates are dropped case-insensitively.')}
        <div class="config-field-row">
          ${channelsSelect('githubMentions', 'minRole', m.effectiveMinRole || 'read-write', CHANNELS_MENTION_ROLES, 'Minimum dashboard role', 'github.mentions.min_role', settingHelpMark('settings', 'channels', 'Minimum dashboard role', `Summoners must also hold at least this dashboard role (from dashboard.authorized_users).`))}
          ${channelsText('githubMentions', 'ackReaction', m.ackReaction, 'Ack reaction', 'github.mentions.ack_reaction', 'eyes', settingHelpMark('settings', 'channels', 'Ack reaction', `GitHub reaction added to the comment when the mention is accepted (eyes, rocket, +1…).`))}
        </div>
        <div class="config-field-row">
          ${channelsNumber('githubMentions', 'perUserPerHour', m.perUserPerHour, 'Per user / hour', 'github.mentions.per_user_per_hour', String(m.effectivePerUserPerHour || ''), settingHelpMark('settings', 'channels', 'Per user / hour', `Mentions one summoner may trigger per hour. 0 uses the default (${esc(String(m.effectivePerUserPerHour || ''))}).`))}
          ${channelsNumber('githubMentions', 'perRepoPerHour', m.perRepoPerHour, 'Per repo / hour', 'github.mentions.per_repo_per_hour', String(m.effectivePerRepoPerHour || ''), settingHelpMark('settings', 'channels', 'Per repo / hour', `Mentions one repository may trigger per hour. 0 uses the default.`))}
          ${channelsNumber('githubMentions', 'perThreadMax', m.perThreadMax, 'Per thread max', 'github.mentions.per_thread_max', String(m.effectivePerThreadMax || ''), settingHelpMark('settings', 'channels', 'Per thread max', `Lifetime cap of mentions handled in one issue or PR thread. 0 uses the default.`))}
        </div>
        ${channelsToggle('githubMentions', 'webhookEnabled', !!m.webhookEnabled, 'Accept mention webhooks', 'github.mentions.webhook_enabled', settingHelpMark('settings', 'channels', 'Accept mention webhooks', `Also accept GitHub issue_comment webhooks instead of waiting for the next poll. Requires the webhook secret env var to be set in the hive process.`))}
        <div class="config-field-row">
          ${channelsText('githubMentions', 'webhookSecretEnv', m.webhookSecretEnv, 'Webhook secret env var', 'github.mentions.webhook_secret_env', 'HIVE_GITHUB_WEBHOOK_SECRET', settingHelpMark('settings', 'channels', 'Webhook secret env var', `Name of the environment variable holding the GitHub webhook secret. ${m.hasWebhookSecret ? 'Currently set in this process.' : 'Not set in this process.'}`))}
          ${channelsText('githubMentions', 'webhookMinGap', m.webhookMinGap, 'Webhook min gap', 'github.mentions.webhook_min_gap', m.effectiveWebhookMinGap || '', settingHelpMark('settings', 'channels', 'Webhook min gap', `Minimum spacing between webhook-triggered polls so a comment burst cannot stampede the API.`))}
        </div>
        <div class="config-field">
          <label>Mention-eligible agents ${settingHelpMark('settings', 'channels', 'Mention-eligible agents', `An agent can be summoned when it is enabled, has converse on, lists a mention channel, and is governor-kicked. Per-agent channels live in the agent dialog's Channels tab — click a name to open it.`)}</label>
          <div class="config-help">${eligible.length ? eligible.map(agentLink).join(' ') : 'No agent is currently mention-eligible.'}</div>
          ${rest.length ? `<div class="config-help mt-3">Not eligible: ${rest.map(x => `${agentLink(x)} <span class="text-muted">(${esc(why(x))})</span>`).join(' ')}</div>` : ''}
        </div>

        <div class="config-subgroup">GitHub Actions trigger ${settingHelpMark('github-actions-trigger', 'hive-configuration', 'GitHub Actions trigger', `Lets a GitHub Actions workflow (or any trusted bot author) post a slash command comment that hive executes. Commands are a closed vocabulary.`)}</div>
        ${channelsToggle('githubActions', 'enabled', !!a.enabled, 'Enable Actions trigger', 'github.actions.enabled', settingHelpMark('github-actions-trigger', 'hive-configuration', 'Enable Actions trigger', `Accept slash commands from trusted comment authors. ${live}`))}
        <div class="config-field">
          <label>Allowed commands ${yamlHint('github.actions.allowed_commands[]')} ${settingHelpMark('github-actions-trigger', 'hive-configuration', 'Allowed commands', `Which slash commands the trigger will run. Unknown commands are rejected on save.`)}</label>
          <div class="config-grid channels-command-checkboxes">${commandBoxes}</div>
        </div>
        ${channelsToggle('githubActions', 'allowApply', !!a.allowApply, 'Allow apply commands', 'github.actions.allow_apply', settingHelpMark('github-actions-trigger', 'hive-configuration', 'Allow apply commands', `Permit commands that mutate repository state (as opposed to read-only status/review).`))}
        <div class="config-field-row">
          ${channelsText('githubActions', 'sourceLabel', a.sourceLabel, 'Source label', 'github.actions.source_label', a.effectiveSourceLabel || '', settingHelpMark('github-actions-trigger', 'hive-configuration', 'Source label', `Label stamped on work the Actions trigger creates so it is attributable.`))}
        </div>
        ${channelsList('githubActions', 'trustedCommentAuthors', a.trustedCommentAuthors, 'Trusted comment authors', 'github.actions.trusted_comment_authors[]', 'github-actions[bot]', settingHelpMark('github-actions-trigger', 'hive-configuration', 'Trusted comment authors', `Comment authors whose slash commands are honoured. Bot logins keep their [bot] suffix.`))}
        <div class="config-field">
          <label>Identity map ${yamlHint('github.actions.identity_map.<key>')} ${settingHelpMark('github-actions-trigger', 'hive-configuration', 'Identity map', `Maps a trusted comment author to the GitHub login whose dashboard role governs what it may do. One <code>author = login</code> per line.`)}</label>
          <textarea rows="3" placeholder="github-actions[bot] = your-login" data-change-action="markChannelsIdentityMap" data-arg-types="v">${esc(identityLines.join('\n'))}</textarea>
        </div>
        ${channelsToggle('githubActions', 'oidcEnabled', !!a.oidcEnabled, 'Accept OIDC dispatch', 'github.actions.oidc.enabled', settingHelpMark('github-actions-trigger', 'oidc-dispatch', 'Accept OIDC dispatch', `Accept workflow dispatches authenticated with a GitHub Actions OIDC token instead of a comment. Requires an audience.`))}
        <div class="config-field-row">
          ${channelsText('githubActions', 'oidcAudience', a.oidcAudience, 'OIDC audience', 'github.actions.oidc.audience', 'hive', settingHelpMark('github-actions-trigger', 'oidc-dispatch', 'OIDC audience', `Expected aud claim of the OIDC token. Required when OIDC dispatch is on.`))}
          ${channelsText('githubActions', 'oidcMaxSkew', a.oidcMaxSkew, 'OIDC max clock skew', 'github.actions.oidc.max_skew', a.effectiveOidcMaxSkew || '', settingHelpMark('github-actions-trigger', 'oidc-dispatch', 'OIDC max clock skew', `Tolerated clock skew when checking token timestamps (Go duration).`))}
        </div>
        ${channelsText('githubActions', 'oidcJwksUrl', a.oidcJwksUrl, 'OIDC JWKS URL', 'github.actions.oidc.jwks_url', a.effectiveOidcJwksUrl || '', settingHelpMark('github-actions-trigger', 'oidc-dispatch', 'OIDC JWKS URL', `Key set used to verify tokens. Empty uses GitHub's public JWKS.`))}`;
    }

    function markChannelsAllowedCommands() {
      const picked = Array.from(document.querySelectorAll('.channels-command-checkbox:checked')).map(el => el.value);
      markChannels('githubActions', 'allowedCommands', picked);
    }

    function renderGovChannelsChat(ch) {
      const d = ch.discord || {}, sl = ch.slack || {}, mx = ch.matrix || {}, tg = ch.telegram || {}, ms = ch.msteams || {};
      const restart = 'Requires restart.';
      return `
        <div class="config-subgroup">Chat surfaces ${settingHelpMark('notifications', 'discord-webhook-vs-discord-bot', 'Chat surfaces', `Bots that let allow-listed users talk to the hive from a chat room. These are two-way; the one-way webhook destinations stay on the Notifications tab. Bots connect at startup, so changes here apply after a restart.`)}</div>

        <div class="config-field"><label>Discord bot</label></div>
        ${channelsSecret('discord', 'botToken', !!d.hasBotToken, 'Bot token', 'notifications.discord.bot_token', 'token', settingHelpMark('notifications', 'configuration', 'Bot token', `Discord bot token. The bot starts only when both the token and the channel id are set.`), restart)}
        ${channelsText('discord', 'channelId', d.channelId, 'Channel id', 'notifications.discord.channel_id', '1234567890', settingHelpMark('notifications', 'configuration', 'Channel id', `Discord channel the bot posts to and listens on.`), restart)}
        ${channelsList('discord', 'allowedUsers', d.allowedUsers, 'Allowed users', 'notifications.discord.allowed_users[]', 'One Discord user id per line', settingHelpMark('notifications', 'configuration', 'Allowed users', `Discord user IDs permitted to issue bot commands. Empty disables command handling (fail closed).`), `Empty disables bot commands. ${restart}`)}

        <div class="config-field"><label>Slack app</label></div>
        ${channelsToggle('slack', 'enabled', !!sl.enabled, 'Enable Slack bot', 'notifications.slack.enabled', settingHelpMark('notifications', 'configuration', 'Enable Slack bot', `Connect the Slack Socket Mode app. Needs both an app-level token and a bot token. ${restart}`))}
        <div class="config-field-row">
          ${channelsSecret('slack', 'appToken', !!sl.hasAppToken, 'App token', 'notifications.slack.app_token', 'token', settingHelpMark('notifications', 'configuration', 'App token', `Slack app-level token (xapp-…) used for Socket Mode.`), restart)}
          ${channelsSecret('slack', 'botToken', !!sl.hasBotToken, 'Bot token', 'notifications.slack.bot_token', 'token', settingHelpMark('notifications', 'configuration', 'Bot token', `Slack bot user OAuth token (xoxb-…).`), restart)}
        </div>
        ${channelsText('slack', 'channelId', sl.channelId, 'Channel id', 'notifications.slack.channel_id', 'C0123456789', settingHelpMark('notifications', 'configuration', 'Channel id', `Slack channel the bot posts to and listens on.`), restart)}
        ${channelsList('slack', 'allowedUsers', sl.allowedUsers, 'Allowed users', 'notifications.slack.allowed_users[]', 'U0123456789 or U0123456789:owner', settingHelpMark('notifications', 'configuration', 'Allowed users', `Slack member IDs permitted to command the bot, optionally with a role suffix. Empty disables commands.`), restart)}

        <div class="config-field"><label>Matrix</label></div>
        ${channelsToggle('matrix', 'enabled', !!mx.enabled, 'Enable Matrix bot', 'notifications.matrix.enabled', settingHelpMark('notifications', 'configuration', 'Enable Matrix bot', `Connect to a Matrix homeserver. Needs an https homeserver URL, an access token, and a room id. ${restart}`))}
        <div class="config-field-row">
          ${channelsText('matrix', 'homeserverUrl', mx.homeserverUrl, 'Homeserver URL', 'notifications.matrix.homeserver_url', 'https://matrix.example.org', settingHelpMark('notifications', 'configuration', 'Homeserver URL', `Matrix homeserver base URL (https only).`), restart)}
          ${channelsText('matrix', 'roomId', mx.roomId, 'Room id', 'notifications.matrix.room_id', '!room:example.org', settingHelpMark('notifications', 'configuration', 'Room id', `Matrix room the bot joins.`), restart)}
        </div>
        ${channelsSecret('matrix', 'accessToken', !!mx.hasAccessToken, 'Access token', 'notifications.matrix.access_token', 'token', settingHelpMark('notifications', 'configuration', 'Access token', `Access token for the bot's Matrix account.`), restart)}
        ${channelsList('matrix', 'allowedUsers', mx.allowedUsers, 'Allowed users', 'notifications.matrix.allowed_users[]', '@user:example.org', settingHelpMark('notifications', 'configuration', 'Allowed users', `Matrix user IDs permitted to command the bot. Empty disables commands.`), restart)}

        <div class="config-field"><label>Telegram</label></div>
        ${channelsToggle('telegram', 'enabled', !!tg.enabled, 'Enable Telegram bot', 'notifications.telegram.enabled', settingHelpMark('notifications', 'configuration', 'Enable Telegram bot', `Connect the Telegram bot. Needs a bot token and a chat id. ${restart}`))}
        <div class="config-field-row">
          ${channelsSecret('telegram', 'botToken', !!tg.hasBotToken, 'Bot token', 'notifications.telegram.bot_token', 'token', settingHelpMark('notifications', 'configuration', 'Bot token', `Telegram bot token from @BotFather.`), restart)}
          ${channelsText('telegram', 'chatId', tg.chatId, 'Chat id', 'notifications.telegram.chat_id', '-1001234567890', settingHelpMark('notifications', 'configuration', 'Chat id', `Telegram chat or group id the bot posts to and listens on.`), restart)}
        </div>
        ${channelsList('telegram', 'allowedUsers', tg.allowedUsers, 'Allowed users', 'notifications.telegram.allowed_users[]', 'One Telegram user id per line', settingHelpMark('notifications', 'configuration', 'Allowed users', `Telegram user IDs permitted to command the bot. Empty disables commands.`), restart)}

        <div class="config-field"><label>Microsoft Teams</label></div>
        ${channelsToggle('msteams', 'enabled', !!ms.enabled, 'Enable Teams bot', 'notifications.msteams.enabled', settingHelpMark('notifications', 'configuration', 'Enable Teams bot', `Connect the Teams integration. Needs a tenant id, client id, client secret, team id and channel id. ${restart}`))}
        <div class="config-field-row">
          ${channelsText('msteams', 'tenantId', ms.tenantId, 'Tenant id', 'notifications.msteams.tenant_id', '', settingHelpMark('notifications', 'configuration', 'Tenant id', `Azure AD tenant id of the Teams organisation.`), restart)}
          ${channelsText('msteams', 'clientId', ms.clientId, 'Client id', 'notifications.msteams.client_id', '', settingHelpMark('notifications', 'configuration', 'Client id', `Application (client) id of the registered Teams app.`), restart)}
        </div>
        ${channelsSecret('msteams', 'clientSecret', !!ms.hasClientSecret, 'Client secret', 'notifications.msteams.client_secret', 'secret', settingHelpMark('notifications', 'configuration', 'Client secret', `Client secret of the registered Teams app.`), restart)}
        <div class="config-field-row">
          ${channelsText('msteams', 'teamId', ms.teamId, 'Team id', 'notifications.msteams.team_id', '', settingHelpMark('notifications', 'configuration', 'Team id', `Teams team the bot posts in.`), restart)}
          ${channelsText('msteams', 'channelId', ms.channelId, 'Channel id', 'notifications.msteams.channel_id', '', settingHelpMark('notifications', 'configuration', 'Channel id', `Teams channel the bot posts to and listens on.`), restart)}
        </div>
        ${channelsSecret('msteams', 'webhookUrl', !!ms.hasWebhookUrl, 'Incoming webhook URL', 'notifications.msteams.webhook_url', 'URL', settingHelpMark('notifications', 'configuration', 'Incoming webhook URL', `Optional Teams incoming webhook used for posting when the Graph bot is not available (https only).`), restart)}
        ${channelsList('msteams', 'allowedUsers', ms.allowedUsers, 'Allowed users', 'notifications.msteams.allowed_users[]', 'One Teams user id per line', settingHelpMark('notifications', 'configuration', 'Allowed users', `Teams user IDs permitted to command the bot. Empty disables commands.`), restart)}`;
    }

    function renderGovChannelsDashboardChat(dc) {
      return `
        <div class="config-subgroup">Dashboard chat ${settingHelpMark('dashboard-chat', 'one-shared-channel', 'Dashboard chat', `The in-dashboard chat panel and inception-via-chat have no server-side settings of their own: who may post is derived from dashboard.authorized_users (Security tab) and each agent's converse flag.`)}</div>
        <div class="config-field">
          <label>Status</label>
          <div class="config-help">Endpoint <code>${esc(dc.endpoint || '/api/chat')}</code> · ${esc(String(dc.authorizedUsers || 0))} authorized dashboard user(s) may chat. Manage the allow-list under <strong>Security</strong> → Authorized users ${yamlHint('dashboard.authorized_users[]')}; enable <em>converse</em> per agent in the agent dialog.</div>
        </div>`;
    }

    function renderGovChannelsEscalation(em, pu) {
      const live = 'Applies on save — the escalation dispatcher rebuilds its sinks.';
      return `
        <div class="config-subgroup">Escalation &amp; on-call ${settingHelpMark('settings', 'channels', 'Escalation and on-call', `Where human-escalation events (decisions and pages) are delivered beyond the dashboard: email digests and push/on-call providers. The breaker thresholds themselves live on the Health tab.`)}</div>
        <div class="config-field"><label>Email</label></div>
        ${channelsToggle('escalationEmail', 'enabled', !!em.enabled, 'Enable email escalation', 'escalation.email.enabled', settingHelpMark('settings', 'channels', 'Enable email escalation', `Send escalation emails via SMTP. Needs host, from and at least one recipient. ${live}`))}
        <div class="config-field-row">
          ${channelsText('escalationEmail', 'smtpHost', em.smtpHost, 'SMTP host', 'escalation.email.smtp.host', 'smtp.example.org', settingHelpMark('settings', 'channels', 'SMTP host', `SMTP server hostname.`))}
          ${channelsNumber('escalationEmail', 'smtpPort', em.smtpPort, 'SMTP port', 'escalation.email.smtp.port', '587', settingHelpMark('settings', 'channels', 'SMTP port', `SMTP port (1–65535). 0 uses the default.`))}
        </div>
        <div class="config-field-row">
          ${channelsText('escalationEmail', 'smtpUsername', em.smtpUsername, 'SMTP username', 'escalation.email.smtp.username', '', settingHelpMark('settings', 'channels', 'SMTP username', `SMTP auth username. Empty sends unauthenticated.`))}
          ${channelsSecret('escalationEmail', 'smtpPassword', !!em.hasSmtpPassword, 'SMTP password', 'escalation.email.smtp.password', 'password', settingHelpMark('settings', 'channels', 'SMTP password', `SMTP auth password.`))}
        </div>
        ${channelsText('escalationEmail', 'from', em.from, 'From address', 'escalation.email.from', 'hive@example.org', settingHelpMark('settings', 'channels', 'From address', `Sender address for escalation mail.`))}
        <div class="config-field-row">
          ${channelsList('escalationEmail', 'to', em.to, 'Recipients', 'escalation.email.to[]', 'One address per line', settingHelpMark('settings', 'channels', 'Recipients', `Addresses that receive every escalation immediately.`))}
          ${channelsList('escalationEmail', 'digestTo', em.digestTo, 'Digest recipients', 'escalation.email.digest.to[]', 'One address per line', settingHelpMark('settings', 'channels', 'Digest recipients', `Addresses that receive the daily digest instead of individual mails.`))}
        </div>
        ${channelsText('escalationEmail', 'digestAt', em.digestAt, 'Digest time', 'escalation.email.digest.at', '09:00', settingHelpMark('settings', 'channels', 'Digest time', `Local time (HH:MM) the daily digest is sent.`))}

        <div class="config-field"><label>Push / on-call</label></div>
        ${channelsToggle('escalationPush', 'enabled', !!pu.enabled, 'Enable push escalation', 'escalation.push.enabled', settingHelpMark('settings', 'channels', 'Enable push escalation', `Page an on-call target through ntfy, Pushover or PagerDuty. Needs at least one provider. ${live}`))}
        ${channelsSelect('escalationPush', 'minSeverity', pu.minSeverity || 'page', CHANNELS_PUSH_SEVERITIES, 'Minimum severity', 'escalation.push.min_severity', settingHelpMark('settings', 'channels', 'Minimum severity', `Lowest severity that pushes: decision (every human decision) or page (only pages).`))}
        <div class="config-field-row">
          ${channelsText('escalationPush', 'ntfyUrl', pu.ntfyUrl, 'ntfy topic URL', 'escalation.push.ntfy.url', 'https://ntfy.sh/your-topic', settingHelpMark('settings', 'channels', 'ntfy topic URL', `Full https URL of the ntfy topic to publish to.`))}
          ${channelsSecret('escalationPush', 'ntfyToken', !!pu.hasNtfyToken, 'ntfy access token', 'escalation.push.ntfy.token', 'token', settingHelpMark('settings', 'channels', 'ntfy access token', `Optional bearer token for protected ntfy topics.`))}
        </div>
        <div class="config-field-row">
          ${channelsSecret('escalationPush', 'pushoverAppToken', !!pu.hasPushoverAppToken, 'Pushover app token', 'escalation.push.pushover.app_token', 'token', settingHelpMark('settings', 'channels', 'Pushover app token', `Pushover application token. Set together with the user key.`))}
          ${channelsSecret('escalationPush', 'pushoverUserKey', !!pu.hasPushoverUserKey, 'Pushover user key', 'escalation.push.pushover.user_key', 'key', settingHelpMark('settings', 'channels', 'Pushover user key', `Pushover user or group key. Set together with the app token.`))}
        </div>
        ${channelsSecret('escalationPush', 'pagerdutyRoutingKey', !!pu.hasPagerdutyRoutingKey, 'PagerDuty routing key', 'escalation.push.pagerduty.routing_key', 'key', settingHelpMark('settings', 'channels', 'PagerDuty routing key', `Events API v2 integration (routing) key for the on-call service.`))}`;
    }

    // The admin_mcp.writes_enabled switch. Once used it decides in both
    // directions; while unset, HIVE_ADMIN_MCP_ENABLE_WRITES on the hive
    // process decides (writesSource says which). "Use environment default"
    // sends writesFollowEnv to clear it again. The two are mutually exclusive
    // on the server, so each replaces the other in the dirty bag. The PUT is
    // owner-only on the server; a viewer known not to be the owner sees the
    // controls disabled.
    function toggleAdminMcpWrites(el) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      el.setAttribute('aria-checked', isOn ? 'true' : 'false');
      const st = channelsGroupState('adminMcp');
      if (st) st.writesEnabled = isOn;
      markDirty('channels', 'adminMcp', { writesEnabled: isOn });
    }

    function resetAdminMcpWritesToEnv(el) {
      if (el && el.disabled) return;
      const st = channelsGroupState('adminMcp');
      if (st) {
        st.writesEnabled = !!st.envWritesOn;
        st.writesSource = st.envWritesSet ? 'env' : 'default';
      }
      markDirty('channels', 'adminMcp', { writesFollowEnv: true });
      if (_configState.tab === 'Channels') renderConfigTab('Channels');
    }

    function renderGovChannelsAdminMcp(mcp) {
      const on = !!mcp.writesEnabled;
      const envName = esc(mcp.writesEnv || 'HIVE_ADMIN_MCP_ENABLE_WRITES');
      const readOnly = !!window._hiveRole && window._hiveRole !== 'owner';
      const writes = on ? statusBadgeHTML('ready', 'writes enabled', 'Writes enabled', 'done') : statusBadgeHTML('idle', 'read-only', 'Read-only', 'idle');
      const fallback = mcp.envWritesSet ? `env: ${mcp.envWritesOn ? 'on' : 'off'}` : 'default: off';
      let source;
      if (mcp.writesSource === 'config') {
        source = `Set by this switch, which overrides <code>${envName}</code>. Without it: ${fallback}. <button type="button" class="hv-btn btn-secondary" data-action="resetAdminMcpWritesToEnv" data-arg-types="t" ${readOnly ? 'disabled' : ''}>Use environment default</button>`;
      } else if (mcp.writesSource === 'env') {
        source = `Currently ${on ? 'on' : 'off'} from <code>${envName}</code> on the hive process; using this switch overrides it.`;
      } else {
        source = `Off by default: <code>${envName}</code> is not set and this switch has not been used.`;
      }
      return `
        <div class="config-subgroup">Admin MCP ${settingHelpMark('admin-mcp', 'http-endpoint', 'Admin MCP', `The admin MCP endpoint lets an external agent (Claude Code, Bob CLI…) operate this hive. It is always registered. Its write tools are off until the owner turns them on here or with an environment variable on the hive process.`)}</div>
        <div class="config-toggle mt-3">
          <div class="config-toggle-switch ${on ? 'on' : ''} ${readOnly ? 'disabled' : ''}" data-action="${readOnly ? '' : 'toggleAdminMcpWrites'}" data-arg-types="t" data-disabled="${readOnly ? 'true' : 'false'}" role="switch" aria-checked="${on ? 'true' : 'false'}" aria-disabled="${readOnly ? 'true' : 'false'}"></div>
          <span class="config-toggle-label">Allow admin MCP writes ${yamlHint('admin_mcp.writes_enabled')} ${settingHelpMark('admin-mcp', 'writes', 'Allow admin MCP writes', `Turns the write tools (write_preview, write_confirm) of this hive's /api/admin/mcp endpoint on or off. Owner only and audited. It takes effect on the next MCP call with no restart, and turning it off refuses any pending confirmation. Once used it overrides HIVE_ADMIN_MCP_ENABLE_WRITES in both directions; until then that variable decides, and Use environment default hands the decision back to it (or to the default, off). A caller with a read-only role still cannot write. The stdio hive-admin-mcp binary keeps its own variable.`)}</span>
        </div>
        <div class="config-help">Endpoint <code>${esc(mcp.endpoint || '/api/admin/mcp')}</code> · ${writes} · ${source}${readOnly ? ' Only the owner can change this.' : ''}</div>`;
    }

    // ── Stats tab for per-agent stat config ──
    let _statSources = null;
    async function ensureStatSources() {
      if (_statSources) return _statSources;
      try {
        const r = await fetch('/api/config/stat-sources');
        _statSources = await r.json();
      } catch (_) {
        _statSources = { sources: {}, styles: [] };
      }
      return _statSources;
    }
    dashboardScheduleWork('stat-sources', ensureStatSources).catch(console.error);

    /* statSourcesForDialog returns the source catalogue for the agent the
       config dialog is showing. The agent config response carries a catalogue
       scoped to that agent (#7411: an ADVISORY/on-demand agent is never
       offered the CI "health" strip — those checks describe the primary
       repo's pipelines, not the agent); the page-wide unscoped catalogue is
       the fallback for older servers and the create dialog. */
    function statSourcesForDialog() {
      const scoped = _configState.data && _configState.data.statSources;
      if (scoped && scoped.sources) return scoped;
      return _statSources || { sources: {}, styles: [] };
    }

    function renderAgentStatsTab(stats) {
      const catalogue = statSourcesForDialog();
      const sources = catalogue.sources || {};
      const styles = catalogue.styles && catalogue.styles.length ? catalogue.styles : ['number', 'dot', 'pct', 'pct-bar', 'spark'];
      const sourceKeys = Object.keys(sources);

      const rows = (stats || []).map((s, i) => {
        const fieldOptions = (sources[s.source] || {}).fields || [];
        // A row whose source is no longer offered to this agent (e.g. a
        // health stat left on an advisory agent) still shows its own source,
        // so the operator can see what it is and remove it.
        const rowSourceKeys = s.source && !sourceKeys.includes(s.source) ? sourceKeys.concat([s.source]) : sourceKeys;
        return `<div class="config-stat-row" data-idx="${i}">
          <div class="config-field-row" style="margin-bottom:var(--sp-2);align-items:center">
            <div class="config-field" style="flex:0.7"><label title="Display name shown on the agent card for this metric">Label</label><input type="text" value="${esc(s.label || '')}" data-change-action="updateStat" data-arg0="${i}" data-arg1="label" data-arg-types="j,s,v"></div>
            <div class="config-field" style="flex:0.8"><label title="Data source to pull this metric from (e.g. agentMetrics, github, budget)">Source</label>
              <select data-change-action="updateStatSource" data-arg0="${i}" data-arg-types="j,v" title="Changing the source resets the field to the first available option">
                ${rowSourceKeys.map(k => `<option value="${esc(k)}" ${s.source === k ? 'selected' : ''}>${esc((sources[k] || {}).label || k)}${sources[k] ? '' : ' (not offered to this agent)'}</option>`).join('')}
              </select>
            </div>
            <div class="config-field" style="flex:0.8"><label title="Specific data field from the selected source to display">Field</label>
              <select id="stat-field-${i}" data-change-action="updateStat" data-arg0="${i}" data-arg1="field" data-arg-types="j,s,v">
                ${fieldOptions.map(f => `<option value="${f}" ${s.field === f ? 'selected' : ''}>${f}</option>`).join('')}
              </select>
            </div>
            <div class="config-field" style="flex:0.6"><label title="Visual display style: number (raw value), dot (colored indicator), pct (percentage), pct-bar (progress bar), spark (sparkline chart)">Style</label>
              <select data-change-action="updateStat" data-arg0="${i}" data-arg1="style" data-arg-types="j,s,v">
                ${styles.map(st => `<option value="${st}" ${s.style === st ? 'selected' : ''}>${st}</option>`).join('')}
              </select>
            </div>
            <div class="config-field" style="flex:0.4"><label title="Emoji or symbol shown next to this stat on the agent card">Icon</label><input type="text" value="${esc(s.icon || '')}" data-change-action="updateStat" data-arg0="${i}" data-arg1="icon" data-arg-types="j,s,v" style="width:40px"></div>
            <div class="config-field" style="flex:0.4"><label title="Target value for percentage and progress bar styles. The stat is shown as (value/target). Leave empty for raw values.">Target</label><input type="number" value="${s.target || ''}" data-change-action="updateStat" data-arg0="${i}" data-arg1="target" data-arg-types="j,s,V" style="width:50px"></div>
            <div style="display:flex;gap:var(--sp-1);align-items:flex-end;padding-bottom:var(--sp-1)">
              <button class="hv-btn btn-secondary btn-sm" data-action="moveStatUp" data-arg0="${i}" data-arg-types="j" title="Move up" ${i === 0 ? 'disabled' : ''}>▲</button>
              <button class="hv-btn btn-secondary btn-sm" data-action="moveStatDown" data-arg0="${i}" data-arg-types="j" title="Move down" ${i === stats.length - 1 ? 'disabled' : ''}>▼</button>
              <button class="hv-btn btn-danger btn-sm" data-action="removeStat" data-arg0="${i}" data-arg-types="j" title="Remove">✕</button>
            </div>
          </div>
        </div>`;
      }).join('');

      return `<div class="config-callout">
          <b>What this is.</b> Custom metrics shown on this agent's dashboard card, each pulling a <code>field</code> from a named <code>source</code> such as the agent's metrics collector or stats.json.
          <b>Why use it.</b> It surfaces the agent-specific KPIs you care about right on the card, without opening the full detail view.
          <b>Where it shows up.</b> Each configured entry renders as a metric on this agent's card in the chosen style.
          <b>How to configure.</b> Add a row and set its label, source, field, and style (plus an optional icon and target); reorder or remove rows as needed.
        </div>
        <div class="config-stats-list">${rows}</div>
        <button class="hv-btn btn-secondary btn-add btn-primary" data-action="addStat">+ Add Stat</button>
        <p class="text-muted fs-sm mt-4">Configure which metrics appear on this agent's card. Changes take effect after saving.</p>`;
    }

    function updateStat(idx, key, value) {
      const stats = _configState.data.stats || [];
      if (!stats[idx]) return;
      if (value === undefined) { delete stats[idx][key]; } else { stats[idx][key] = value; }
      markDirty('stats', 'stats', stats);
    }

    function updateStatSource(idx, newSource) {
      const stats = _configState.data.stats || [];
      if (!stats[idx]) return;
      stats[idx].source = newSource;
      const sources = statSourcesForDialog().sources || {};
      const fields = (sources[newSource] || {}).fields || [];
      stats[idx].field = fields[0] || '';
      markDirty('stats', 'stats', stats);
      renderConfigTab('Stats');
    }

    function moveStatUp(idx) {
      const stats = _configState.data.stats || [];
      if (idx <= 0) return;
      [stats[idx - 1], stats[idx]] = [stats[idx], stats[idx - 1]];
      markDirty('stats', 'stats', stats);
      renderConfigTab('Stats');
    }

    function moveStatDown(idx) {
      const stats = _configState.data.stats || [];
      if (idx >= stats.length - 1) return;
      [stats[idx], stats[idx + 1]] = [stats[idx + 1], stats[idx]];
      markDirty('stats', 'stats', stats);
      renderConfigTab('Stats');
    }

    function removeStat(idx) {
      const stats = _configState.data.stats || [];
      stats.splice(idx, 1);
      _configState.data.stats = stats;
      markDirty('stats', 'stats', stats);
      renderConfigTab('Stats');
    }

    function addStat() {
      if (!_configState.data.stats) _configState.data.stats = [];
      const sources = statSourcesForDialog().sources || {};
      const firstSource = Object.keys(sources)[0] || 'agentMetrics';
      const firstField = ((sources[firstSource] || {}).fields || [])[0] || '';
      const newKey = 'stat_' + Date.now();
      _configState.data.stats.push({ key: newKey, label: firstField || 'New Stat', source: firstSource, field: firstField, style: 'number' });
      markDirty('stats', 'stats', _configState.data.stats);
      renderConfigTab('Stats');
    }

    // Health tab (#7251). "Healthcheck Interval" and "Restart Cooldown" used to
    // head this tab; both were DEAD -- fully plumbed through config, validation
    // and persistence, but read by no runtime loop. An operator lowering the
    // interval to 60s got no change, while the cadence that actually governs
    // liveness sweeps sat further down the same tab under Agent Watchdog.
    // They are gone, and the watchdog -- the system that really runs -- now
    // leads the tab, with the escalation breaker after it.
    //
    // Model Lock moved to the Budget tab: it disables budget-pressure model
    // downgrades, which is a budget behaviour, not a health one.
    function renderGovHealth(h) {
      return `
        ${renderWatchdogSection(h.watchdog)}
        ${renderEscalationSection(_configState.data.escalation)}`;
    }

    // Watchdog section on the Health tab (RFC #4665). It lives beside the
    // escalation breaker deliberately: both answer the same operator question —
    // what happens when an agent misbehaves, and when does the system stop
    // trying? Splitting them across two tabs would split one question.
    //
    // The backoff ladder is rendered read-only: it is a derived progression,
    // and letting an operator type an arbitrary one invites a 1-second cap.
    function renderWatchdogSection(w) {
      if (!w) return '';
      const modes = [
        ['observe', 'Observe', 'Only watches. It writes down what it would have done, but never restarts or pauses an agent.'],
        ['heal', 'Heal', 'Fixes stuck agents. It restarts them, waiting longer after each try, and pauses an agent that does not recover.'],
        ['off', 'Off', 'The watchdog does not run at all.'],
      ];
      const mode = w.mode || 'observe';
      const opts = modes.map(([v, label]) =>
        `<option value="${esc(v)}"${v === mode ? ' selected' : ''}>${esc(label)}</option>`).join('');
      const modeHelp = modes.map(([v, label, desc]) =>
        `<div style="margin-bottom:3px${v === mode ? ';color:var(--text)' : ''}"><strong>${esc(label)}</strong> — ${esc(desc)}</div>`).join('');

      // The kill switch is fleet-wide and outranks this hive's saved mode, so
      // the banner must say the stored value is not the value in force.
      const pausedBanner = w.paused ? `
        <div style="border:1px solid var(--line);border-left:3px solid var(--accent);padding:8px 10px;margin-bottom:10px;font-size:var(--fs-sm);color:var(--muted)">
          <strong class="text-default">Fleet-wide pause active.</strong>
          ${esc(w.pausedEnv || 'HIVE_WATCHDOG_PAUSE')} is set on this deployment, so healing is downgraded to observe no matter what is saved here.
        </div>` : '';

      const healBanner = mode === 'heal' && !w.paused ? `
        <div style="border:1px solid var(--line);border-left:3px solid var(--accent);padding:8px 10px;margin-bottom:10px;font-size:var(--fs-sm);color:var(--muted)">
          <strong class="text-default">Healing is active.</strong>
          This watchdog can restart agents and pause one that will not recover. Every action it takes is recorded in the Audit Log.
        </div>` : '';

      const observeBanner = mode === 'observe' && !w.paused ? `
        <div style="border:1px solid var(--line);border-left:3px solid var(--accent);padding:8px 10px;margin-bottom:10px;font-size:var(--fs-sm);color:var(--muted)">
          <strong class="text-default">Watching only. No agent is restarted or paused.</strong>
          Conditions below and <code>watchdog-*-observed</code> entries in the Audit Log show what healing WOULD have done. Review those, then switch to Heal.
        </div>` : '';

      const ladder = (w.backoff || []).map(b => esc(b)).join(' → ') || '—';

      return `
        <h4 style="margin:18px 0 8px">Agent Watchdog</h4>
        <p style="font-size:var(--fs-sm);color:var(--muted);margin:0 0 10px">
          The watchdog looks at each agent's terminal to see if it is really working. It can restart an agent that is stuck.
        </p>
        <p class="config-help">YAML keys: <code>governor.watchdog.enabled</code>, <code>governor.watchdog.mode</code>, <code>governor.watchdog.auth_probe</code>, <code>governor.watchdog.probe_interval_s</code>, <code>governor.watchdog.liveness.login_streak</code>, <code>governor.watchdog.liveness.shell_prompt_after</code>, <code>governor.watchdog.liveness.stuck_overlay_after</code>, <code>governor.watchdog.readiness.no_production_for</code>, <code>governor.watchdog.restart.backoff[]</code>, <code>governor.watchdog.restart.crash_loop_after</code>, <code>governor.watchdog.restart.healthy_reset</code>.</p>
        ${pausedBanner}${healBanner}${observeBanner}
        ${renderWatchdogActivityShell()}
        <div class="config-field-row">
          <div class="config-field" data-setting-key="governor.watchdog.mode">
            <label>Mode ${settingHelpMark('agent-watchdog', 'configuration', 'Mode', `What the watchdog may do. Start with Observe and read the Audit Log for a few days. If you agree with what it reports, switch to Heal.`)}</label>
            <select data-change-action="markDirty" data-arg0="health" data-arg1="watchdogMode" data-arg-types="s,s,s">${opts}</select>
            <div id="watchdog-promotion-hint" style="font-size:0.7rem;margin-top:var(--sp-2);min-height:1em"></div>
          </div>
          <div class="config-field" data-setting-key="governor.watchdog.probe_interval_s">
            <label>Probe interval (sec) ${settingHelpMark('agent-watchdog', 'configuration', 'Probe interval (sec)', `How many seconds the watchdog waits between two looks at your agents. A lower number notices problems sooner but uses more computing power.`)}</label>
            <input type="number" min="30" max="86400" value="${esc(String(w.probeIntervalS || 300))}" data-change-action="markDirty" data-arg0="health" data-arg1="watchdogProbeIntervalS" data-arg-types="s,s,N">
          </div>
        </div>
        <div class="muted-xs" style="margin:-4px 0 12px;line-height:1.5">${modeHelp}</div>
        <div class="config-field-row">
          <div class="config-field">
            <label>Give up after (failed restarts) ${settingHelpMark('agent-watchdog', 'configuration', 'Give up after (failed restarts)', `After this many failed restarts in a row, the watchdog pauses the agent and waits for you.`)}</label>
            <input type="number" min="1" max="50" value="${esc(String(w.crashLoopAfter || 5))}" data-change-action="markDirty" data-arg0="health" data-arg1="watchdogCrashLoopAfter" data-arg-types="s,s,N">
          </div>
          <div class="config-field">
            <label>Healthy reset window ${settingHelpMark('agent-watchdog', 'configuration', 'Healthy reset window', `How long an agent must work without a problem before its failed restarts are forgotten.`)}</label>
            <input type="text" placeholder="30m" value="${esc(w.healthyReset || '30m')}" data-change-action="markDirty" data-arg0="health" data-arg1="watchdogHealthyReset" data-arg-types="s,s,s">
          </div>
        </div>
        <div class="muted-xs mb-3">
          Restart backoff ladder: <code style="font-family:var(--font-mono)">${ladder}</code>
          <span style="opacity:0.8">— fixed progression; the last step is the cap.</span>
        </div>`;
    }
