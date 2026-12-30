    function featuresSectionDomId(id) { return 'features-section-' + id; }

    function featuresSectionHtml(id, inner) {
      const s = FEATURES_SECTIONS.find(x => x.id === id);
      if (!s) throw new Error('unknown Features section ' + id);
      return `<section class="config-section features-section" id="${featuresSectionDomId(s.id)}" data-settings-section="${esc(s.id)}">
          <h3 class="features-section-title">${esc(s.title)}</h3>
          <p class="features-section-desc text-muted fs-base">${esc(s.desc)}</p>
          ${inner}
        </section>`;
    }

    function featuresSectionTocHtml() {
      return `<nav class="features-toc" aria-label="Features sections">${FEATURES_SECTIONS.map(s =>
        `<a href="#${featuresSectionDomId(s.id)}" class="features-toc-chip" data-action="settingsScrollToSection" data-prevent="1" data-arg0="${esc(s.id)}" data-arg-types="s">${esc(s.title)}</a>`).join('')}</nav>`;
    }

    const FEATURES_SECTION_SCROLL_PAD_PX = 8;

    // settingsScrollToSection scrolls the Settings dialog body (the scroll
    // container — not the window) to a [data-settings-section] heading.
    function settingsScrollToSection(id) {
      const body = document.getElementById('config-body');
      if (!body) return false;
      const target = body.querySelector('[data-settings-section="' + String(id).replace(/"/g, '\\"') + '"]');
      return configScrollBodyTo(body, target);
    }

    // configScrollBodyTo scrolls the dialog body (not the page) so `target`
    // sits just under the body's top edge.
    function configScrollBodyTo(body, target) {
      if (!body || !target) return false;
      const top = target.getBoundingClientRect().top - body.getBoundingClientRect().top + body.scrollTop;
      body.scrollTo({ top: Math.max(0, top - FEATURES_SECTION_SCROLL_PAD_PX), behavior: 'smooth' });
      return true;
    }

    // Section rail (#12169): the column left of the dialog body lists the active
    // tab's `.config-section > h3` headings (the same ones the sticky
    // section bar shows) and tracks which one is in view. It is derived from
    // the rendered DOM — a MutationObserver re-syncs it after every tab
    // render, async panel fill-in and search-results swap — so hidden
    // headings (search results, owner-only panels) drop out automatically.
    const CONFIG_RAIL_HEADING_SELECTOR = '.config-section > h3';
    const CONFIG_RAIL_MIN_SECTIONS = 2;
    // A section counts as "current" once its top is within this many px of
    // the body's top edge — just under the sticky heading band.
    const CONFIG_RAIL_ACTIVE_OFFSET_PX = 48;
    let _configRail = { bound: false, seq: 0, syncRaf: 0, scrollRaf: 0 };

    function configRailHeadingText(h) {
      let txt = settingsSearchText(h);
      h.querySelectorAll('.settings-yaml-hint, .config-info').forEach(extra => { txt = txt.replace(settingsSearchText(extra), ''); });
      return txt.replace(/\s+/g, ' ').trim();
    }

    function configRailHeadings() {
      const body = document.getElementById('config-body');
      if (!body) return [];
      return Array.from(body.querySelectorAll(CONFIG_RAIL_HEADING_SELECTOR))
        .filter(h => h.getClientRects().length > 0 && configRailHeadingText(h));
    }

    function configRailSync() {
      const rail = document.getElementById('config-rail');
      if (!rail) return;
      const heads = configRailHeadings();
      if (heads.length < CONFIG_RAIL_MIN_SECTIONS) {
        rail.hidden = true;
        rail.innerHTML = '';
        rail.dataset.sig = '';
        return;
      }
      const items = heads.map(h => {
        const section = h.parentElement;
        if (!section.id) section.id = 'config-rail-section-' + (++_configRail.seq);
        return { id: section.id, title: configRailHeadingText(h) };
      });
      const sig = items.map(x => x.id + '\n' + x.title).join('\u0000');
      if (rail.dataset.sig !== sig) {
        rail.dataset.sig = sig;
        rail.innerHTML = '<div class="config-rail-title">On this tab</div><ul class="config-rail-list">' +
          items.map(x => '<li><button type="button" class="config-rail-link" data-action="configRailGo" data-arg0="' + esc(x.id) + '">' + esc(x.title) + '</button></li>').join('') +
          '</ul>';
      }
      rail.hidden = false;
      configRailHighlight();
    }

    function configRailHighlight() {
      const rail = document.getElementById('config-rail');
      const body = document.getElementById('config-body');
      if (!rail || rail.hidden || !body) return;
      const links = Array.from(rail.querySelectorAll('.config-rail-link'));
      if (!links.length) return;
      const bodyTop = body.getBoundingClientRect().top;
      let current = null;
      links.forEach(link => {
        const section = document.getElementById(link.dataset.arg0);
        if (section && section.getBoundingClientRect().top - bodyTop <= CONFIG_RAIL_ACTIVE_OFFSET_PX) current = link;
      });
      // Scrolled to the end: the last section may be too short to ever reach
      // the top edge, so it is the current one.
      if (body.scrollTop + body.clientHeight >= body.scrollHeight - 1) current = links[links.length - 1];
      if (!current) current = links[0];
      links.forEach(link => {
        if (link === current) link.setAttribute('aria-current', 'true');
        else link.removeAttribute('aria-current');
      });
    }

    function configRailGo(id) {
      const body = document.getElementById('config-body');
      const target = document.getElementById(id);
      if (!body || !target || !body.contains(target)) return false;
      return configScrollBodyTo(body, target);
    }

    function configRailBind() {
      if (_configRail.bound) return;
      const body = document.getElementById('config-body');
      if (!body || typeof MutationObserver === 'undefined') return;
      _configRail.bound = true;
      const scheduleSync = () => {
        if (_configRail.syncRaf) return;
        _configRail.syncRaf = requestAnimationFrame(() => { _configRail.syncRaf = 0; configRailSync(); });
      };
      new MutationObserver(scheduleSync).observe(body, { childList: true, subtree: true, attributes: true, attributeFilter: ['hidden', 'open'] });
      body.addEventListener('scroll', () => {
        if (_configRail.scrollRaf) return;
        _configRail.scrollRaf = requestAnimationFrame(() => { _configRail.scrollRaf = 0; configRailHighlight(); });
      }, { passive: true });
      scheduleSync();
    }

    function extensionRelayURL() {
      const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
      return proto + '//' + location.host + '/contribute';
    }

    function extensionToggleHTML(enabled, key, label) {
      return `<div class="config-toggle extension-toggle">
        <div class="config-toggle-switch ${enabled ? 'on' : ''}" role="switch" aria-checked="${enabled ? 'true' : 'false'}" tabindex="0" aria-label="${esc(label)}" data-action="toggleConfigSwitch" data-section="features" data-key="${esc(key)}" data-keydown-action="toggleConfigSwitch" data-arg-types="t,s,s" data-arg1="features" data-arg2="${esc(key)}" data-keys="Enter, " data-prevent="1"></div>
        <span class="config-toggle-label">${esc(label)}</span>
      </div>`;
    }

    function extensionStatusBadge(enabled) {
      return enabled ? '<span class="status-badge done">Enabled</span>' : '<span class="status-badge disabled">Disabled</span>';
    }

    function extensionCard(id, title, subtitle, opts, body) {
      opts = opts || {};
      const enabled = !!opts.enabled;
      const badges = (opts.badges || []).join('');
      const docs = opts.docs ? `<a class="hv-btn btn-secondary btn-sm" href="${esc(opts.docs)}" target="_blank" rel="noopener">Docs ↗</a>` : '';
      const toggle = opts.toggleKey ? extensionToggleHTML(enabled, opts.toggleKey, opts.toggleLabel || `${title} enabled`) : '';
      const detailsOpen = opts.forceOpen || enabled ? ' open' : '';
      const detailsLabel = enabled ? `Configure ${title}` : `${title} details`;
      const notice = opts.notice || '';
      return `<section class="extension-card${enabled ? '' : ' is-disabled'}" id="${esc(id)}">
        <div class="extension-card-header">
          <div class="extension-card-copy">
            <div class="extension-title-row"><h3>${esc(title)}</h3>${extensionStatusBadge(enabled)}${badges}</div>
            <p>${esc(subtitle)}</p>
          </div>
          <div class="extension-card-actions">${docs}${toggle}</div>
        </div>
        ${notice}
        <details class="extension-details"${detailsOpen}>
          <summary>${esc(detailsLabel)}</summary>
          <div class="extension-details-body">${body}</div>
        </details>
      </section>`;
    }

    function extensionSubsection(title, body, extraClass) {
      return `<div class="extension-section ${extraClass || ''}"><h4>${esc(title)}</h4>${body}</div>`;
    }

    function renderRelayConnectionBlock(capability) {
      const relayURL = extensionRelayURL();
      const peerId = `ext-peers-${esc(capability).replace(/[^a-zA-Z0-9_-]/g,'-')}`;
      return `<div class="extension-relay-block">
        <div class="config-field-row">
          <div class="config-field"><label for="relay-url-${peerId}">Relay URL</label><input id="relay-url-${peerId}" type="text" readonly value="${esc(relayURL)}"></div>
          <div class="config-field"><label for="relay-cap-${peerId}">Required capability</label><input id="relay-cap-${peerId}" type="text" readonly value="${esc(capability)}"></div>
        </div>
        <div class="extension-relay-actions"><a class="hv-btn btn-secondary btn-sm" href="/contribute" target="_blank" rel="noopener">Mint / rotate registration token</a><span>Uses the existing /contribute registration-token flow; paste the token into the external relay.</span></div>
        <div class="extension-peer-list"><b>Connected peers declaring <code>${esc(capability)}</code></b><div id="${peerId}">Loading…</div></div>
      </div>`;
    }

    // Maps the features save response's spektacularApply field (#9172) to an
    // operator-facing toast; null when the save did not touch runs config or
    // the change is already live.
    function spektacularApplyMessage(apply) {
      if (apply === 'deferred') return { level: 'warning', msg: 'Spektacular settings saved — they apply once the hub executor finishes its running stage.' };
      if (apply === 'restart') return { level: 'warning', msg: 'Spektacular settings saved — restart the hive for the runner to pick them up.' };
      return null;
    }

    // ── Spektacular hub executor backend/model/effort pickers ──
    // Catalog dropdowns like the agents' pickers, with the reasoning-effort
    // dropdown beside the model (hivecommons/hive#23861). Changing the
    // backend rebuilds the model options in place and clears model/effort;
    // changing the model clears an effort it does not offer. The effort
    // field is patched in place so the rest of the dirty form is untouched.
    function spekHubBackendOptions(current) {
      const list = (typeof backendOptionList === 'function' ? backendOptionList() : []).slice();
      if (current && list.indexOf(current) < 0) list.unshift(current);
      return list.map(b => `<option value="${esc(b)}"${b === current ? ' selected' : ''}>${esc(typeof backendLabel === 'function' ? backendLabel(b) : b)}</option>`).join('');
    }
    function spekHubModelOptions(backend, current) {
      const models = typeof modelsForBackend === 'function' ? modelsForBackend(backend) : [];
      let opts = `<option value=""${current ? '' : ' selected'}>backend default</option>`;
      let found = false;
      opts += (models || []).map(m => { const sel = m.value === current; if (sel) found = true; return `<option value="${esc(m.value)}"${sel ? ' selected' : ''}>${esc(m.label || m.value)}</option>`; }).join('');
      if (current && !found) opts += `<option value="${esc(current)}" selected>${esc(current + ' (current)')}</option>`;
      return opts;
    }
    function spekHubEffortFieldHtml(f) {
      if (typeof spekEffortOptionsHtml !== 'function') return '';
      const backend = f.spektacularHubExecutorBackend || 'copilot';
      const opts = spekEffortOptionsHtml(backend, f.spektacularHubExecutorModel || '', f.spektacularHubExecutorReasoningEffort || '');
      if (!opts) return '';
      return `<label for="ext-spektacular-hub-effort">Reasoning effort ${yamlHint('runs.spektacular.hub_executor.reasoning_effort')}</label><select id="ext-spektacular-hub-effort" data-ux-tier="beginner" data-change-action="spekHubInput" data-arg0="reasoning_effort" data-arg-types="s,v">${opts}</select>`;
    }
    function spekHubInput(key, value) {
      const fields = { backend: 'spektacularHubExecutorBackend', model: 'spektacularHubExecutorModel', reasoning_effort: 'spektacularHubExecutorReasoningEffort' };
      if (!fields[key]) return;
      markDirty('features', fields[key], value || '');
      const state = typeof _configState !== 'undefined' ? _configState : {};
      const f = Object.assign({}, (state.data || {}).features || {}, (state.dirty || {}).features || {});
      if (key === 'backend') {
        markDirty('features', fields.model, '');
        markDirty('features', fields.reasoning_effort, '');
        f.spektacularHubExecutorModel = ''; f.spektacularHubExecutorReasoningEffort = '';
        const ms = document.getElementById('ext-spektacular-hub-model');
        if (ms) ms.innerHTML = spekHubModelOptions(value || '', '');
      }
      if (key === 'model' && f.spektacularHubExecutorReasoningEffort && typeof spekEffortsFor === 'function') {
        if (spekEffortsFor(f.spektacularHubExecutorBackend || 'copilot', value || '').indexOf(f.spektacularHubExecutorReasoningEffort) < 0) {
          markDirty('features', fields.reasoning_effort, '');
          f.spektacularHubExecutorReasoningEffort = '';
        }
      }
      const wrap = document.getElementById('ext-spektacular-hub-effort-wrap');
      if (wrap) wrap.innerHTML = spekHubEffortFieldHtml(f);
    }

    function renderGovExtensions(f) {
      const status = window._lastStatus || {};
      const spek = status.spektacular || status.spektacular_status || (((status.health || {}).spektacular) || {});
      const spekVersion = spek.version || spek.binary_version || 'unknown';
      const runStagesAuto = !!f.spektacularEnabled;
      const flueBuilt = !!f.extFlueLinked;
      const wavefrontEnabled = !!f.wavefrontEnabled;
      const extensions = [
        { id: 'ext-spektacular', name: 'Spektacular', enabled: !!f.spektacularEnabled, meta: spekVersion !== 'unknown' ? `v${spekVersion}` : 'version unknown' },
        { id: 'ext-flue', name: 'Flue', enabled: !!f.extFlueEnabled, meta: flueBuilt ? (f.extFlueMode || 'shadow') : 'not built in' },
        { id: 'ext-omp', name: 'OMP', enabled: !!f.extOmpEnabled, meta: f.extOmpMode || 'off' },
        { id: 'ext-wavefront', name: 'Crustify / Wavefront', enabled: wavefrontEnabled, meta: 'run-stage relay' },
        { id: 'ext-relays', name: 'Relays', enabled: true, meta: 'connection details' },
      ];
      const summary = extensions.map(ext => `<a class="extension-summary-item" href="#${esc(ext.id)}">
        <span><strong>${esc(ext.name)}</strong><small>${esc(ext.meta)}</small></span>${extensionStatusBadge(ext.enabled)}
      </a>`).join('');
      return `<div class="extensions-tab">
        <p class="extensions-intro">Configure built-in and relay-backed extensions from the dashboard. Spektacular runner and hub-executor settings apply on Save (a hub executor mid-stage picks them up once that stage finishes); relay lists update live when peers connect.</p>
        <nav class="extension-summary" aria-label="Extension summary">${summary}</nav>
        ${extensionCard('ext-spektacular', 'Spektacular', 'Built-in long-running spec → plan → implement runner', {
          enabled: !!f.spektacularEnabled,
          toggleKey: 'spektacularEnabled',
          toggleLabel: 'Spektacular enabled',
          docs: 'https://docs.hivecommons.dev/docs/hive/spektacular-runs',
          badges: [`<span class="status-badge">${esc(spekVersion)}</span>`],
        }, `
          ${extensionSubsection('Runner', `
            <div class="config-field-row">
              <div class="config-field"><label for="ext-spektacular-binary">Binary</label><input id="ext-spektacular-binary" type="text" value="${esc(f.spektacularBinary || '')}" placeholder="spektacular" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularBinary" data-arg-types="s,s,w"></div>
              <div class="config-field"><label for="ext-spektacular-version">Detected version</label><input id="ext-spektacular-version" type="text" readonly value="${esc(spekVersion)}"></div>
            </div>
            <div class="config-field-row">
              <div class="config-field"><label for="ext-spektacular-poll">Poll interval seconds</label><input id="ext-spektacular-poll" type="number" min="1" step="1" value="${esc(String(f.spektacularPollS || 30))}" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularPollS" data-arg-types="s,s,N"></div>
              <div class="config-field"><label for="ext-spektacular-retries">Max stage retries</label><input id="ext-spektacular-retries" type="number" min="0" step="1" value="${esc(String(f.maxStageRetries || 2))}" data-change-action="markDirty" data-arg0="features" data-arg1="maxStageRetries" data-arg-types="s,s,N"></div>
            </div>
            <div class="config-field"><label for="ext-spektacular-interview">Interview mode ${settingHelpMark('settings', 'features', 'Help', `human pauses interview/clarification steps for dashboard answers. auto preserves the previous headless self-answering behavior.`)}</label><select id="ext-spektacular-interview" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularInterview" data-arg-types="s,s,v"><option value="human" ${(f.spektacularInterview || 'human') === 'human' ? 'selected' : ''}>human</option><option value="auto" ${f.spektacularInterview === 'auto' ? 'selected' : ''}>auto</option></select></div>
            <div class="extension-callout ${runStagesAuto ? 'success' : 'muted'}"><b>Run stages:</b> ${runStagesAuto ? '<span class="status-badge done">AUTO ON</span> Spektacular requires Governor work_source.run_stages, so Hive sets it automatically when enabled.' : '<span class="status-badge disabled">manual/off</span> Enable Spektacular to turn run-stage work on automatically.'}</div>
          `)}
          ${extensionSubsection('Hub executor', `
            ${extensionToggleHTML(!!f.spektacularHubExecutor, 'spektacularHubExecutor', 'Hub executes unclaimed spec/plan stages (no ClankeR needed)')}
            <div class="config-field-row">
              <div class="config-field"><label for="ext-spektacular-hub-backend">Backend ${yamlHint('runs.spektacular.hub_executor.backend')}</label><select id="ext-spektacular-hub-backend" data-change-action="spekHubInput" data-arg0="backend" data-arg-types="s,v">${spekHubBackendOptions(f.spektacularHubExecutorBackend || 'copilot')}</select></div>
              <div class="config-field"><label for="ext-spektacular-hub-model">Model ${yamlHint('runs.spektacular.hub_executor.model')}</label><select id="ext-spektacular-hub-model" data-change-action="spekHubInput" data-arg0="model" data-arg-types="s,v">${spekHubModelOptions(f.spektacularHubExecutorBackend || 'copilot', f.spektacularHubExecutorModel || '')}</select></div>
              <div class="config-field" id="ext-spektacular-hub-effort-wrap">${spekHubEffortFieldHtml(f)}</div>
              <div class="config-field"><label for="ext-spektacular-hub-timeout">Timeout seconds</label><input id="ext-spektacular-hub-timeout" type="number" min="1" step="1" value="${esc(String(f.spektacularHubExecutorTimeoutS || 1800))}" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularHubExecutorTimeoutS" data-arg-types="s,s,N"></div>
            </div>
            <div class="config-field-row">
              <div class="config-field"><label for="ext-spektacular-hub-max">Max concurrent stages</label><input id="ext-spektacular-hub-max" type="number" min="1" step="1" value="${esc(String(f.spektacularHubExecutorMaxConcurrent || 1))}" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularHubExecutorMaxConcurrent" data-arg-types="s,s,N"></div>
            </div>
            <div class="extension-callout muted">When on, the hub claims admitted runs no relay has taken, prepares a worktree, and drives the Spektacular spec/plan stage itself. A ClankeR that claims first still wins.</div>
          `)}
          ${extensionSubsection('Checkpoints', `<div class="extension-chip-row">${['Spec','Plan','Implement'].map(n => `<label class="extension-chip" for="ext-checkpoint-${n.toLowerCase()}"><input id="ext-checkpoint-${n.toLowerCase()}" type="checkbox" ${f['checkpoint'+n+'Enabled'] ? 'checked' : ''} data-change-action="markDirty" data-arg0="features" data-arg1="checkpoint${n}Enabled" data-arg-types="s,s,c"> ${n}</label>`).join('')}</div>`)}
          ${extensionSubsection('Triage', `
            ${extensionToggleHTML(!!f.triageEnabled, 'triageEnabled', 'Triage enabled')}
            <div class="config-field-row">
              <div class="config-field"><label for="ext-triage-spec-labels">Spec labels</label><input id="ext-triage-spec-labels" type="text" value="${esc((f.triageSpecLabels || []).join(', '))}" data-change-action="markCSVDirty" data-arg0="features" data-arg1="triageSpecLabels" data-arg-types="s,s,w"></div>
              <div class="config-field"><label for="ext-triage-fix-labels">Fix labels</label><input id="ext-triage-fix-labels" type="text" value="${esc((f.triageFixLabels || []).join(', '))}" data-change-action="markCSVDirty" data-arg0="features" data-arg1="triageFixLabels" data-arg-types="s,s,w"></div>
            </div>
            <div class="config-field-row">
              <div class="config-field"><label for="ext-triage-min-body">Min body chars</label><input id="ext-triage-min-body" type="number" min="0" step="1" value="${esc(String(f.triageMinBodyChars || 80))}" data-change-action="markDirty" data-arg0="features" data-arg1="triageMinBodyChars" data-arg-types="s,s,N"></div>
              <div class="config-field extension-toggle-field"><label id="ext-triage-clarify-label">Clarify comment</label>${extensionToggleHTML(f.triageClarifyComment !== false, 'triageClarifyComment', 'Post clarify comment')}</div>
            </div>
          `)}
        `)}
        ${extensionCard('ext-flue', 'Flue', 'External workflow admission binding', {
          enabled: !!f.extFlueEnabled,
          toggleKey: 'extFlueEnabled',
          toggleLabel: 'Flue binding enabled',
          docs: 'https://github.com/hivecommons/hive/blob/v6/src/docs/design/external-workflow-admission.md',
          badges: flueBuilt ? [`<span class="status-badge">${esc(f.extFlueMode || 'shadow')}</span>`] : ['<span class="status-badge needs-context">not built into this binary</span>'],
          notice: flueBuilt ? '' : '<div class="extension-callout warning"><b>Build tag required.</b> This binary was built without the <code>extwork_flue</code> tag; settings can be staged but no Flue peer will dispatch until a tagged build is deployed.</div>',
        }, `
          ${extensionSubsection('Admission', `
            <div class="config-field-row">
              <div class="config-field"><label for="ext-flue-mode">Mode</label><select id="ext-flue-mode" data-change-action="markDirty" data-arg0="features" data-arg1="extFlueMode" data-arg-types="s,s,v">${(f.extFlueModes || ['shadow','report-only']).map(m => `<option value="${esc(m)}" ${(f.extFlueMode || 'shadow') === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}</select></div>
              <div class="config-field"><label for="ext-flue-version">Workflow version</label><input id="ext-flue-version" type="text" value="${esc(f.extFlueWorkflowVersion || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="extFlueWorkflowVersion" data-arg-types="s,s,w"></div>
            </div>
            <div class="config-field"><label for="ext-flue-endpoint">Endpoint</label><input id="ext-flue-endpoint" type="text" value="${esc(f.extFlueEndpoint || '')}" placeholder="https://flue.example" data-change-action="markDirty" data-arg0="features" data-arg1="extFlueEndpoint" data-arg-types="s,s,w"></div>
          `)}
          <details class="extension-advanced"><summary>Advanced relay connection</summary>${renderRelayConnectionBlock('ext-exec/flue')}</details>
        `)}
        ${extensionCard('ext-omp', 'OMP', 'Workbench host for externally admitted run-stage work', {
          enabled: !!f.extOmpEnabled,
          toggleKey: 'extOmpEnabled',
          toggleLabel: 'OMP workbench host enabled',
          docs: 'https://github.com/hivecommons/hive/blob/v6/src/docs/design/external-workflow-admission.md',
          badges: [`<span class="status-badge">${esc(f.extOmpMode || 'off')}</span>`, `<span class="status-badge">${f.extOmpVersionSet ? 'workflow pinned' : 'version auto'}</span>`],
          notice: f.extOmpLinked ? '' : '<div class="extension-callout warning"><b>Build tag required.</b> This binary was built without the <code>extwork_omp</code> tag; settings can be staged but no OMP workbench host will dispatch until a tagged build is deployed.</div>',
        }, `
          ${extensionSubsection('Admission', `
            <div class="config-field-row">
              <div class="config-field"><label for="ext-omp-mode">Mode</label><select id="ext-omp-mode" data-change-action="markDirty" data-arg0="features" data-arg1="extOmpMode" data-arg-types="s,s,v">${(f.extOmpModes || ['shadow','report-only']).map(m => `<option value="${esc(m)}" ${(f.extOmpMode || 'shadow') === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}</select></div>
              <div class="config-field"><label for="ext-omp-version-status">Workflow version</label><input id="ext-omp-version-status" type="text" readonly value="${f.extOmpVersionSet ? 'Pinned in config' : 'Not pinned'}"></div>
            </div>
            <div class="extension-callout"><b>Report-only host:</b> OMP uses an already-connected relay peer declaring <code>ext-exec/omp</code>; it receives bounded context and returns receipts without repository credentials.</div>
          `)}
          <details class="extension-advanced"><summary>Advanced relay connection</summary>${renderRelayConnectionBlock('ext-exec/omp')}</details>
        `)}
        ${extensionCard('ext-wavefront', 'Crustify / Wavefront', 'External migration graph work source over run-stage relays', {
          enabled: wavefrontEnabled,
          toggleKey: 'wavefrontEnabled',
          toggleLabel: 'Wavefront enabled',
          docs: 'https://github.com/hivecommons/hive/blob/v6/src/docs/work-sources.md#wavefront',
          badges: ['<span class="status-badge">run-stage</span>'],
        }, `
          ${extensionSubsection('Graph source', `
            <div class="config-field-row">
              <div class="config-field"><label for="ext-wavefront-path">Graph path</label><input id="ext-wavefront-path" type="text" value="${esc(f.wavefrontPath || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="wavefrontPath" data-arg-types="s,s,w"></div>
              <div class="config-field"><label for="ext-wavefront-url">Graph URL</label><input id="ext-wavefront-url" type="text" value="${esc(f.wavefrontUrl || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="wavefrontUrl" data-arg-types="s,s,w"></div>
            </div>
            <div class="config-field-row">
              <div class="config-field"><label for="ext-wavefront-repo">Repo</label><input id="ext-wavefront-repo" type="text" value="${esc(f.wavefrontRepo || '')}" placeholder="owner/repo" data-change-action="markDirty" data-arg0="features" data-arg1="wavefrontRepo" data-arg-types="s,s,w"></div>
              <div class="config-field"><label for="ext-wavefront-receipts">Receipts dir</label><input id="ext-wavefront-receipts" type="text" value="${esc(f.wavefrontReceiptsDir || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="wavefrontReceiptsDir" data-arg-types="s,s,w"></div>
            </div>
          `)}
          <details class="extension-advanced"><summary>Advanced relay connection</summary>${renderRelayConnectionBlock('run-stage')}</details>
        `)}
        ${extensionCard('ext-relays', 'Relays', 'Generic contributor relay connection details', {
          enabled: true,
          forceOpen: true,
          docs: 'https://github.com/hivecommons/hive/blob/v6/src/docs/contributor-relay.md#pointing-external-extensions-at-hive',
          badges: ['<span class="status-badge">shared</span>'],
        }, `${renderRelayConnectionBlock('*')}<p class="extension-footnote">Full fleet controls remain in <a href="#config/governor/Hub">Settings → Hub</a> and <a href="/contribute" target="_blank" rel="noopener">/contribute</a>.</p>`)}
      </div>`;
    }

    async function loadExtensionRelayStatus() {
      try {
        const res = await fetch('/api/contribute/fleet');
        const data = await res.json();
        const peers = Array.isArray(data.clankers) ? data.clankers : [];
        ['ext-exec/flue','ext-exec/omp','run-stage','*'].forEach(cap => {
          const id = 'ext-peers-' + cap.replace(/[^a-zA-Z0-9_-]/g,'-');
          const el = document.getElementById(id);
          if (!el) return;
          const rows = peers.filter(p => cap === '*' || (((p.capabilities || {}).relay_capabilities || []).includes(cap)));
          el.innerHTML = rows.length ? rows.map(p => `${esc(p.github_username || p.contributor_id || 'peer')} <span class="status-badge">${esc(((p.capabilities || {}).relay_capabilities || []).join(', ') || 'no capabilities')}</span>`).join('<br>') : 'None connected.';
        });
      } catch (e) {
        document.querySelectorAll('[id^="ext-peers-"]').forEach(el => el.textContent = 'Unable to load relay fleet.');
      }
    }

    // ── Review Gate → External review verdicts (review.external_verdicts) ──
    // The route by which a reviewer outside the hive records a verdict. The
    // block is owner-only and off by default; an empty grant list admits nobody
    // even while it is on. The editor stages the whole block (enabled, the two
    // admission limits and every grant) because the server replaces it whole
    // on each PUT, so dropping a key would clear it.
    //
    // externalVerdictLimitNumber returns the whole number an admission-limit
    // input holds, or null when it is empty (meaning "use the server default").
    // A value that is not a number is passed through as typed so the server
    // refuses it by field name rather than the editor silently substituting
    // a different limit.
    function externalVerdictLimitNumber(value) {
      if (value === null || value === undefined || String(value).trim() === '') return null;
      const n = Number(value);
      return Number.isFinite(n) ? n : String(value).trim();
    }

    function externalVerdictsNormalized(value) {
      const ev = value || {};
      const grants = Array.isArray(ev.grants) ? ev.grants : [];
      return {
        enabled: ev.enabled === true,
        // The admission limits are a backstop against a runaway client, not a
        // budget. They belong to the block and travel with every edit, or a
        // grant change would clear a raised limit.
        reviewer_limit_per_hour: externalVerdictLimitNumber(ev.reviewer_limit_per_hour),
        pr_limit_per_hour: externalVerdictLimitNumber(ev.pr_limit_per_hour),
        // The two review rates scale those limits: per granted reviewer
        // runner for a login's fleet, and per PR.
        reviews_per_runner_per_hour: externalVerdictLimitNumber(ev.reviews_per_runner_per_hour),
        pr_reviews_per_hour: externalVerdictLimitNumber(ev.pr_reviews_per_hour),
        grants: grants.filter(g => g && typeof g === 'object').map(g => ({
          login: String(g.login || '').trim(),
          // The stored role is preserved, never forced to reviewer: the
          // server refuses anything it will not accept, so the editor must
          // not rewrite a stored value behind the operator's back.
          role: String(g.role == null ? '' : g.role).trim(),
          repos: (Array.isArray(g.repos) ? g.repos : []).map(r => String(r == null ? '' : r).trim()).filter(Boolean)
        }))
      };
    }

    // externalVerdictRepoName returns the trimmed grant scope: an owner/name
    // repository, or the @managed sentinel for every repository this hive
    // manages. Anything else returns ''.
    function externalVerdictRepoName(value) {
      const repo = String(value || '').trim();
      if (repo.toLowerCase() === '@managed') return '@managed';
      return /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo) ? repo : '';
    }

    // externalVerdictUncoveredByLogin maps each saved grant's login to the
    // managed repositories the server reports it does not reach
    // (external_verdicts.grant_coverage[].uncovered_managed_repos).
    function externalVerdictUncoveredByLogin(saved) {
      const out = {};
      const coverage = (saved && Array.isArray(saved.grant_coverage)) ? saved.grant_coverage : [];
      coverage.forEach(c => {
        const login = String((c && c.login) || '').trim().toLowerCase();
        const repos = (c && Array.isArray(c.uncovered_managed_repos)) ? c.uncovered_managed_repos.map(r => String(r == null ? '' : r).trim()).filter(Boolean) : [];
        if (login && repos.length) out[login] = repos;
      });
      return out;
    }

    function externalVerdictsWithGrant(value, login, repos) {
      const ev = externalVerdictsNormalized(value);
      ev.grants.push({ login: String(login || '').trim(), role: 'reviewer', repos: (Array.isArray(repos) ? repos : []).map(r => String(r || '').trim()).filter(Boolean) });
      return ev;
    }

    function externalVerdictsWithoutGrant(value, index) {
      const ev = externalVerdictsNormalized(value);
      if (index >= 0 && index < ev.grants.length) ev.grants.splice(index, 1);
      return ev;
    }

    // externalVerdictsWithRepo returns null when repo is not owner/name, so the
    // caller can say so instead of staging an ungrantable value.
    function externalVerdictsWithRepo(value, index, repo) {
      const ev = externalVerdictsNormalized(value);
      const name = externalVerdictRepoName(repo);
      if (!name || !ev.grants[index]) return null;
      if (!ev.grants[index].repos.some(r => r.toLowerCase() === name.toLowerCase())) ev.grants[index].repos.push(name);
      return ev;
    }

    function externalVerdictsWithoutRepo(value, index, repo) {
      const ev = externalVerdictsNormalized(value);
      if (!ev.grants[index]) return ev;
      const key = String(repo || '').trim().toLowerCase();
      ev.grants[index].repos = ev.grants[index].repos.filter(r => r.toLowerCase() !== key);
      return ev;
    }

    function externalVerdictsCurrent() {
      const staged = ((_configState.dirty || {}).review || {}).external_verdicts;
      if (staged) return externalVerdictsNormalized(staged);
      return externalVerdictsNormalized((((_configState.data || {}).review) || {}).external_verdicts);
    }

    function externalVerdictsFromDOM() {
      const sw = document.getElementById('rv-external-verdicts-switch');
      const reviewerLimit = document.getElementById('rv-external-verdicts-reviewer-limit');
      const prLimit = document.getElementById('rv-external-verdicts-pr-limit');
      const runnerReviews = document.getElementById('rv-external-verdicts-runner-reviews');
      const prReviews = document.getElementById('rv-external-verdicts-pr-reviews');
      const grants = Array.from(document.querySelectorAll('#rv-external-verdicts .ev-grant-row')).map(row => ({
        login: (row.querySelector('.ev-grant-login') || {}).value || '',
        role: (() => { const el = row.querySelector('.ev-grant-role'); return el ? (el.dataset.role || '') : 'reviewer'; })(),
        repos: Array.from(row.querySelectorAll('.ev-repo-chip')).map(chip => chip.dataset.repo || '')
      }));
      return externalVerdictsNormalized({
        enabled: !!(sw && sw.classList.contains('on')),
        reviewer_limit_per_hour: reviewerLimit ? reviewerLimit.value : null,
        pr_limit_per_hour: prLimit ? prLimit.value : null,
        reviews_per_runner_per_hour: runnerReviews ? runnerReviews.value : null,
        pr_reviews_per_hour: prReviews ? prReviews.value : null,
        grants
      });
    }

    function externalVerdictsStage(next, opts) {
      markDirty('review', 'external_verdicts', externalVerdictsNormalized(next));
      const host = document.getElementById('rv-external-verdicts');
      if (host) {
        const holder = document.createElement('div');
        holder.innerHTML = renderExternalVerdictsSection({ external_verdicts: next }, true);
        const replacement = holder.firstElementChild;
        if (replacement) host.replaceWith(replacement);
      }
      if (opts && opts.focus) {
        const el = document.querySelector(opts.focus);
        if (el) el.focus({ preventScroll: true });
      }
    }

    function externalVerdictRepoChipHtml(repo, index) {
      return `<span class="ev-repo-chip" data-repo="${esc(repo)}"><code>${esc(repo)}</code><button type="button" class="ev-repo-chip-x" data-ux-tier="advanced" data-action="gh109" data-arg0="${esc(String(index))}" data-arg1="${esc(repo)}" data-arg-types="s,s" aria-label="Remove repository ${esc(repo)} from this grant">&times;</button></span>`;
    }

    // A grant with no repositories covers every repository the hive manages,
    // so the empty cell says so. uncovered is the managed repositories the
    // saved grant does not reach: an explicit list is never widened by the
    // hive, so the gap is shown with the two ways to close it.
    function externalVerdictGrantRowHtml(grant, index, uncovered) {
      const g = grant || {};
      const repos = Array.isArray(g.repos) ? g.repos : [];
      const missing = Array.isArray(uncovered) ? uncovered : [];
      const allManaged = repos.length ? '' : '<span class="text-muted ev-grant-all-managed">Every repository this hive manages</span>';
      const drift = missing.length ? `<p class="config-help ev-grant-drift" role="note">Not covered: ${missing.map(r => `<code>${esc(r)}</code>`).join(', ')}. This hive manages ${missing.length === 1 ? 'this repository' : 'these repositories'}, but the grant does not name ${missing.length === 1 ? 'it' : 'them'}, so reviews there are withheld. Add ${missing.length === 1 ? 'it' : 'them'}, or add <code>@managed</code> to follow every repository this hive manages.</p>` : '';
      return `<tr class="ev-grant-row" data-index="${esc(String(index))}">
              <td><input type="text" class="ev-grant-login" data-ux-tier="advanced" value="${esc(g.login || '')}" placeholder="lower-case GitHub login" spellcheck="false" autocomplete="off" aria-label="Granted GitHub login, lower-case" data-change-action="gh107"></td>
              <td><div class="ev-repo-chips">${repos.map(r => externalVerdictRepoChipHtml(r, index)).join('')}${allManaged}</div>${drift}
                <div class="ev-repo-add">
                  <input type="text" id="ev-grant-repo-${esc(String(index))}" class="ev-grant-repo-input" data-ux-tier="advanced" placeholder="owner/name or @managed" spellcheck="false" autocomplete="off" aria-label="Add a repository to this grant, as owner/name, or @managed for every repository this hive manages" data-keydown-action="gh111" data-keys="Enter" data-prevent="1" data-arg0="${esc(String(index))}" data-arg-types="s">
                  <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-ux-tier="advanced" data-action="gh111" data-arg0="${esc(String(index))}" data-arg-types="s">add repo</button>
                </div></td>
              <td class="ev-grant-role" data-role="${esc(g.role || '')}"><code>${esc(g.role || '(none)')}</code></td>
              <td><button type="button" class="hv-btn btn-secondary btn-sm btn-small btn-primary" data-ux-tier="advanced" data-action="gh108" data-arg0="${esc(String(index))}" data-arg-types="s" aria-label="Remove the grant for ${esc(g.login || 'this row')}">remove</button></td>
            </tr>`;
    }

    // renderExternalVerdictsSection renders the owner-only switch and grant
    // editor. A non-owner gets nothing: the PUT is owner-gated server-side, so
    // showing the controls would only invite a refused save.
    function renderExternalVerdictsSection(rv, canEdit) {
      if (!canEdit) return '';
      const saved = (rv && rv.external_verdicts) || {};
      const staged = ((_configState.dirty || {}).review || {}).external_verdicts;
      const ev = externalVerdictsNormalized(staged || saved);
      // The coverage report describes the saved grants, so it is shown only
      // while nothing is staged: a staged edit may already have closed the gap.
      const uncovered = staged ? {} : externalVerdictUncoveredByLogin(saved);
      const rows = ev.grants.map((g, i) => externalVerdictGrantRowHtml(g, i, uncovered[String(g.login || '').trim().toLowerCase()])).join('');
      return `<div class="settings-subsection" id="rv-external-verdicts">
          <div class="settings-subsection-title">External review verdicts ${yamlHint('review.external_verdicts.enabled')} ${settingHelpMark('review-swarm', 'configuration', 'External review verdicts', `Lets a reviewer that runs outside the hive record a review verdict, so the Review n/5 counter can advance for it. Off by default. A granted login may record a verdict only for the repositories its grant covers. A grant with no repositories covers every repository this hive manages.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${ev.enabled ? 'on' : ''}" id="rv-external-verdicts-switch" data-ux-tier="advanced" data-action="gh106" role="switch" aria-checked="${ev.enabled ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">Allow granted outside reviewers to record a verdict ${settingHelpMark('review-swarm', 'configuration', 'Allow granted outside reviewers to record a verdict', `Turn on to let a login on the grant list record a review verdict. The default stays off, and an empty grant list admits nobody even while this is on.`)}</span>
          </div>
          <div class="config-field">
            <label for="rv-external-verdicts-reviewer-limit">Reviewer limit per hour ${yamlHint('review.external_verdicts.reviewer_limit_per_hour')} ${settingHelpMark('review-swarm', 'configuration', 'External verdict reviewer limit per hour', `How many external verdicts one reviewer may submit in an hour, across every PR. Default 30. This is a backstop against a runaway client, not a review budget: raise it to whatever an owner-run Clanker fleet needs. Each perspective verdict is one admission, so the value must be at least the number of configured perspectives or a PR could never be fully reviewed.`)}</label>
            <input id="rv-external-verdicts-reviewer-limit" type="number" min="1" step="1" data-ux-tier="advanced" value="${esc(String(ev.reviewer_limit_per_hour == null ? '' : ev.reviewer_limit_per_hour))}" placeholder="30" data-change-action="gh112">
          </div>
          <div class="config-field">
            <label for="rv-external-verdicts-pr-limit">Per-PR limit per hour ${yamlHint('review.external_verdicts.pr_limit_per_hour')} ${settingHelpMark('review-swarm', 'configuration', 'External verdict per-PR limit per hour', `How many external verdicts all external reviewers together may submit for one PR in an hour. Default 10. Same backstop as the reviewer limit: it protects the forge and the PR thread from a runaway client, not a review budget. Each perspective verdict is one admission, so the value must be at least the number of configured perspectives.`)}</label>
            <input id="rv-external-verdicts-pr-limit" type="number" min="1" step="1" data-ux-tier="advanced" value="${esc(String(ev.pr_limit_per_hour == null ? '' : ev.pr_limit_per_hour))}" placeholder="10" data-change-action="gh112">
          </div>
          <div class="config-field">
            <label for="rv-external-verdicts-runner-reviews">Reviews per granted runner per hour ${yamlHint('review.external_verdicts.reviews_per_runner_per_hour')} ${settingHelpMark('review-swarm', 'configuration', 'External verdict reviews per granted runner per hour', `How many complete reviews (one verdict per perspective) each granted reviewer runner may deliver in an hour. Default 6. A login whose Clanker reviewer grant sets a runner cap may submit that cap times the perspective count times this many verdicts an hour, so a reviewer farm behind one login is not held to the pace of one worker. The reviewer limit above stays the floor, and a login with no runner cap keeps it. Between 1 and 60.`)}</label>
            <input id="rv-external-verdicts-runner-reviews" type="number" min="1" max="60" step="1" data-ux-tier="advanced" value="${esc(String(ev.reviews_per_runner_per_hour == null ? '' : ev.reviews_per_runner_per_hour))}" placeholder="6" data-change-action="gh112">
          </div>
          <div class="config-field">
            <label for="rv-external-verdicts-pr-reviews">Reviews per PR per hour ${yamlHint('review.external_verdicts.pr_reviews_per_hour')} ${settingHelpMark('review-swarm', 'configuration', 'External verdict reviews per PR per hour', `How many complete reviews (one verdict per perspective) one PR may receive in an hour: the first full perspective set plus re-reviews of newer heads. Default 3. The per-PR limit is the perspective count times this, or the per-PR limit above when that is larger. Between 1 and 60.`)}</label>
            <input id="rv-external-verdicts-pr-reviews" type="number" min="1" max="60" step="1" data-ux-tier="advanced" value="${esc(String(ev.pr_reviews_per_hour == null ? '' : ev.pr_reviews_per_hour))}" placeholder="3" data-change-action="gh112">
          </div>
          <p class="config-help" id="rv-external-verdicts-copy">A granted login may record a review verdict only for the repositories its grant covers. A grant with no repositories covers every repository this hive manages, including one added later, and nothing outside that set. The hive posts the review as a comment under its own App identity, with a footer naming that contributor. It never approves and never merges. The route refuses an ungranted login, an out-of-grant repository, a pull request the login authored, and a stale head. The grant requires the reviewer role. The hive does not check a contributor tier on this route, so grant only a login you already trust. An empty grant list admits nobody even while the switch is on.</p>
          <table class="ev-grant-table" aria-describedby="rv-external-verdicts-copy">
            <thead><tr><th scope="col">Login ${yamlHint('review.external_verdicts.grants[].login')}</th><th scope="col">Repositories ${yamlHint('review.external_verdicts.grants[].repos[]')}</th><th scope="col">Role ${yamlHint('review.external_verdicts.grants[].role')}</th><th scope="col">Actions</th></tr></thead>
            <tbody>${rows || '<tr><td colspan="4" class="text-muted">No grants. Add one to name a reviewer.</td></tr>'}</tbody>
          </table>
          <div class="config-field mt-3">
            <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-ux-tier="advanced" data-action="gh110">Add grant</button>
          </div>
        </div>`;
    }

    // renderGovFeatures renders operational features that are not security posture
    // controls. ioscan moved to Security/Input Defense; OpenTelemetry and retro
    // stay here as observability/quality-loop settings. The tab is organised
    // into FEATURES_SECTIONS; keep new controls inside the section they belong
    // to rather than appending to the end of the template.
    // auto_merge.train_pull_request (hivecommons/hive#26688): one pull request
    // lands a merge train. saved is the server's block with defaults resolved;
    // staged holds only the keys edited since the last save and wins over it.
    // live is the server's train_pull_request_live (hivecommons/hive#27656):
    // what the merge engine does right now, printed beside the toggle so a
    // saved "on" the engine has not picked up does not read as on.
    function trainPullRequestSettingsHtml(saved, staged, live) {
      const v = Object.assign({ enabled: false, repos: [], bases: [], batch_size: 5, max_builds: 8, proof_ttl: '1h30m0s', check_every: '3m0s', member_wait: '10m0s', partner_wait: '10m0s', only_when_faster: true, single_merge_time: '1m0s', min_saving: '2m0s' }, saved || {}, staged || {});
      const list = items => esc((Array.isArray(items) ? items : []).join(', '));
      const help = (label, tip) => settingHelpMark('hive-merge', 'the-train-pull-request-one-pull-request-lands-a-train', label, tip);
      return `
          <div class="config-field mt-4" id="am-train-pr">
            <label>Train pull request ${yamlHint('auto_merge.train_pull_request')} ${help('Train pull request', `Default off. On a base without GitHub&apos;s native merge queue, the hive puts the next few ready pull requests of a merge train on one branch, opens one pull request for them, and merges it when the base&apos;s own checks pass. GitHub then marks each of them merged. One CI run lands several pull requests.`)}</label>
            <div class="config-toggle">
              <div data-ux-tier="advanced" class="config-toggle-switch ${v.enabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="train-pull-request" data-arg2="enabled" data-prevent="1" data-section="train-pull-request" data-key="enabled" role="switch" tabindex="0" aria-label="Merge trains: test a temporary combined branch before merging" aria-checked="${v.enabled ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Merge trains: test a temporary combined branch before merging (default OFF) ${yamlHint('auto_merge.train_pull_request.enabled')}</span>
            </div>
            <p class="am-trusted-authors-note" id="am-train-pr-live" data-live-state="${esc(String((live && live.state) || ''))}">The next ready pull requests are merged onto the base on a temporary branch, tested once together, and landed exactly as tested.${live && live.text ? ` <strong>Now: ${esc(String(live.text))}.</strong>` : ''}</p>
            <p class="am-trusted-authors-note">Before you turn this on: while a train pull request is open, every other pull request on that base waits behind it. If anything else merges into the base meanwhile, for example a merge bot that acts on labels, the train pull request is thrown away and built and tested again.</p>
            <p class="am-trusted-authors-note">It is faster only if pull requests per train x 60 / minutes of CI is more than you merge per hour now, and that many are ready most of the time. With a bot that merges about one a minute, such as Prow Tide, trains of 8 need CI under 8 minutes. Otherwise this makes merging slower.</p>
          </div>
          <div class="config-field">
            <label for="am-train-pr-repos">Train pull request repositories ${yamlHint('auto_merge.train_pull_request.repos[]')} ${help('Train pull request repositories', `Comma-separated owner/repo names from project.repos. Empty means every watched repository.`)}</label>
            <input data-ux-tier="advanced" id="am-train-pr-repos" type="text" value="${list(v.repos)}" placeholder="owner/repo" data-change-action="markDirtyTrainPullRequest" data-arg0="repos" data-arg-types="s,w">
            <p class="config-help">Comma-separated; empty means every watched repository.</p>
          </div>
          <div class="config-field">
            <label for="am-train-pr-bases">Train pull request bases ${yamlHint('auto_merge.train_pull_request.bases[]')} ${help('Train pull request bases', `Comma-separated owner/repo#base pairs, for example owner/repo#main. Upper and lower case matter in the branch name. A base that GitHub&apos;s native merge queue serves is refused, because the native queue always goes first there.`)}</label>
            <input data-ux-tier="advanced" id="am-train-pr-bases" type="text" value="${list(v.bases)}" placeholder="owner/repo#main" data-change-action="markDirtyTrainPullRequest" data-arg0="bases" data-arg-types="s,w">
            <p class="config-help">Comma-separated; empty means every base of the repositories above that has no native merge queue.</p>
          </div>
          <div class="config-field">
            <label for="am-train-pr-batch">Pull requests per train pull request ${yamlHint('auto_merge.train_pull_request.batch_size')} ${help('Pull requests per train pull request', `How many ready pull requests one train pull request carries: 2 to 8, default 5. If a check fails, the hive splits the batch and tests again to find the pull request that broke it, so a larger batch costs more when one fails.`)}</label>
            <input data-ux-tier="advanced" id="am-train-pr-batch" type="number" min="0" max="8" step="1" value="${esc(String(v.batch_size))}" data-change-action="markDirtyTrainPullRequest" data-arg0="batch_size" data-arg-types="s,N">
            <p class="config-help">2 to 8; 0 uses the default (5).</p>
          </div>
          <details class="settings-subsection-details"><summary class="settings-subsection-summary">Advanced train pull request</summary>
            <div class="config-field">
              <label for="am-train-pr-builds">Build limit ${yamlHint('auto_merge.train_pull_request.max_builds')} ${help('Build limit', `How many times one train may be built, counting the rebuilds after a failed check. Past it the base goes back to merging one pull request at a time for an hour.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-builds" type="number" min="0" step="1" value="${esc(String(v.max_builds))}" data-change-action="markDirtyTrainPullRequest" data-arg0="max_builds" data-arg-types="s,N">
              <p class="config-help">0 uses the default (8).</p>
            </div>
            <div class="config-field">
              <label for="am-train-pr-proof">Train pull request proof timeout ${yamlHint('auto_merge.train_pull_request.proof_ttl')} ${help('Train pull request proof timeout', `How long a train pull request may wait for its checks. Past it the hive closes it and the base goes back to merging one pull request at a time for six hours. Set it above your longest CI run plus queueing.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-proof" type="text" value="${esc(String(v.proof_ttl))}" placeholder="90m" data-change-action="markDirtyTrainPullRequest" data-arg0="proof_ttl" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 90m; empty uses the default (90m).</p>
            </div>
            <div class="config-field">
              <label for="am-train-pr-every">Train pull request check interval ${yamlHint('auto_merge.train_pull_request.check_every')} ${help('Train pull request check interval', `How often an open train pull request is read while its checks run. Lower is faster and spends more GitHub API calls.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-every" type="text" value="${esc(String(v.check_every))}" placeholder="3m" data-change-action="markDirtyTrainPullRequest" data-arg0="check_every" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 3m; empty uses the default (3m).</p>
            </div>
            <div class="config-field">
              <label for="am-train-pr-member-wait">Wait for a member's own checks ${yamlHint('auto_merge.train_pull_request.member_wait')} ${help('Wait for a member&apos;s own checks', `How long an open train pull request waits when the checks of one of its pull requests are running again. Past it that pull request leaves and the train is built again without it. Keep it short: while a train is open, every other merge on the base waits.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-member-wait" type="text" value="${esc(String(v.member_wait))}" placeholder="10m" data-change-action="markDirtyTrainPullRequest" data-arg0="member_wait" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 10m; empty uses the default (10m).</p>
            </div>
            <div class="config-field">
              <label for="am-train-pr-partner-wait">Wait for a second pull request ${yamlHint('auto_merge.train_pull_request.partner_wait')} ${help('Wait for a second pull request', `How long a ready pull request waits in line for a second one to share a train with. Past it, it merges alone. The wait counts from green checks and stands still while a train is open.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-partner-wait" type="text" value="${esc(String(v.partner_wait))}" placeholder="10m" data-change-action="markDirtyTrainPullRequest" data-arg0="partner_wait" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 10m; empty uses the default (10m).</p>
            </div>
            <div class="config-toggle">
              <div data-ux-tier="advanced" class="config-toggle-switch ${v.only_when_faster ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="train-pull-request" data-arg2="only_when_faster" data-prevent="1" data-section="train-pull-request" data-key="only_when_faster" role="switch" tabindex="0" aria-label="Open a train only when it is faster" aria-checked="${v.only_when_faster ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Open a train only when it is faster (default ON) ${yamlHint('auto_merge.train_pull_request.only_when_faster')} ${help('Open a train only when it is faster', `The hive compares how long a train would take with merging the ready pull requests one at a time, from how long checks took lately, how many are ready and how many share files. While a train would be slower, pull requests merge one at a time as with trains off. The merge queue header says which and why.`)}</span>
            </div>
            <div class="config-field">
              <label for="am-train-pr-single">Time for one merge ${yamlHint('auto_merge.train_pull_request.single_merge_time')} ${help('Time for one merge', `How long one merge takes when nothing has to be tested again. A merge bot such as Prow Tide lands about one a minute.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-single" type="text" value="${esc(String(v.single_merge_time))}" placeholder="1m" data-change-action="markDirtyTrainPullRequest" data-arg0="single_merge_time" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 1m; empty uses the default (1m).</p>
            </div>
            <div class="config-field">
              <label for="am-train-pr-saving">Time a train must save ${yamlHint('auto_merge.train_pull_request.min_saving')} ${help('Time a train must save', `How much sooner a train must land the ready pull requests before the hive opens one.`)}</label>
              <input data-ux-tier="advanced" id="am-train-pr-saving" type="text" value="${esc(String(v.min_saving))}" placeholder="2m" data-change-action="markDirtyTrainPullRequest" data-arg0="min_saving" data-arg-types="s,w">
              <p class="config-help">Go duration, for example 2m; empty uses the default (2m).</p>
            </div>
          </details>`;
    }

    function renderGovFeatures(f, am, rv) {
      f = f || {};
      am = am || {};
      rv = rv || {};
      const cv = (_configState.data || {}).convergence || {};
      const io = (_configState.data || {}).integration_orchestration || { mode: 'off', scopes: [] };
      const integrationExecution = io.execution || { mode: 'off' };
      const integrationExecutionProfile = Object.assign({}, integrationExecution);
      delete integrationExecutionProfile.mode;
      const planOn = f.planFromLabel === true;
      // Plan-child routing (#24362) defaults ON at ACMM L5+, so the toggle
      // shows the effective value; flipping it saves an explicit override.
      const childRoutingOn = f.childRoutingEffective === true;
      const formalAvailable = f.formalAvailable === true;
      const formalMinACMMLevel = f.formalMinACMMLevel || 5;
      const checkpointImplementAvailable = f.checkpointImplementAvailable === true;
      const checkpointImplementMinACMMLevel = f.checkpointImplementMinACMMLevel || 5;
      const retroDefaults = f.retroDefaults || {};
      const issuesDefaults = f.issuesDefaults || {};
      const jevDefaults = f.jevDefaults || {};
      const jevProviders = Array.isArray(f.jevProviders) ? f.jevProviders : ['openrouter', 'typesafe'];
      const dupSweepDefaults = f.duplicateSweepDefaults || {};
      const gfiDefaults = f.goodFirstIssueDefaults || {};
      const gfiStats = f.goodFirstIssueStats || null;
      const prFollowUpDefaults = f.prFollowUpDefaults || {};
      const platformDefaults = f.platformDefaults || {};
      const runsDefaults = f.runsDefaults || {};
      // The planning-engine selector (#22712). The API reports the engines the
      // running build registered, so an unlinked optional engine is not
      // offered as a choice that would fail to install a runner.
      const runsEngineLabels = { spektacular: 'Spektacular (default)', openspec: 'OpenSpec', speckit: 'Spec Kit' };
      const runsEngines = Array.isArray(f.runsEngines) && f.runsEngines.length ? f.runsEngines : ['spektacular', 'openspec', 'speckit'];
      const runsEngineSelected = f.runsEngine || runsDefaults.runsEngine || 'spektacular';
      const runsEngineOptions = runsEngines.map(e => `<option value="${esc(e)}"${runsEngineSelected === e ? ' selected' : ''}>${esc(runsEngineLabels[e] || e)}</option>`).join('');
      const publicationAvailable = f.publicationAvailable === true;
      const publicationMinACMMLevel = f.publicationMinACMMLevel || 3;
      const cls = (_configState.data || {}).classifier || {};
      const amSelfOn = am.self_authored !== false; // nil/undefined = enabled
      const amChecks = Array.isArray(am.required_checks) ? am.required_checks : [];
      const amBots = Array.isArray(am.bot_authors) ? am.bot_authors : [];
      const amTrustedAuthors = am.trusted_authors || {};
      const amTrustedAuthorRoles = Array.isArray(amTrustedAuthors.roles) && amTrustedAuthors.roles.length ? amTrustedAuthors.roles : ['merger','owner'];
      const amTrustedAuthorRole = amTrustedAuthors.require_role || 'merger';
      const amTrustedAuthorLabels = Array.isArray(amTrustedAuthors.exclude_labels) ? amTrustedAuthors.exclude_labels : ['hold','do-not-merge','needs-human'];
      const amTrustedAuthorRepos = Array.isArray(amTrustedAuthors.repos) ? amTrustedAuthors.repos : [];
      const watchedRepos = Array.isArray((_configState.data || {}).repos) ? (_configState.data || {}).repos : [];
      const amTrustedAuthorRepoSet = new Set(amTrustedAuthorRepos.map(r => String(r).toLowerCase()));
      const amTrustedAuthorRoleOptions = amTrustedAuthorRoles.map(r => `<option value="${esc(r)}"${r === amTrustedAuthorRole ? ' selected' : ''}>${esc(r)}</option>`).join('');
      const amTrustedAuthorRepoOptions = watchedRepos.map(r => `<option value="${esc(r)}"${amTrustedAuthorRepoSet.has(String(r).toLowerCase()) ? ' selected' : ''}>${esc(r)}</option>`).join('');
      const amContributorLane = am.contributor_lane || {};
      const amContributorLaneOn = amContributorLane.enabled !== false; // nil/undefined = enabled
      const amContributorLaneVerdict = amContributorLane.require_reviewer_verdict !== false;
      const amContributorLaneRegistry = amContributorLane.registry_tiers_sufficient !== false;
      const amContributorLaneHeldRuns = amContributorLane.approve_held_runs_for_registry_trusted !== false;
      const amContributorLaneWorkflowApproval = amContributorLane.owner_approval_releases_workflow_fence !== false;
      const amContributorLaneSoak = Number.isFinite(Number(amContributorLane.soak_minutes)) ? Number(amContributorLane.soak_minutes) : 30;
      const amContributorLaneLabels = Array.isArray(amContributorLane.exclude_labels) ? amContributorLane.exclude_labels : ['hold','do-not-merge','needs-human','blocked','needs-rebase'];
      const amContributorLaneTiers = Array.isArray(amContributorLane.require_tiers) && amContributorLane.require_tiers.length ? amContributorLane.require_tiers : ['merger','trusted'];
      const amContributorLaneGrantable = Array.isArray(amContributorLane.grantable_tiers) ? amContributorLane.grantable_tiers : ['trusted','merger','advisor'];
      const amContributorLaneScope = typeof amContributorLane.auto_promotion_scope === 'string' && amContributorLane.auto_promotion_scope ? amContributorLane.auto_promotion_scope : 'hive';
      const amContributorLaneScopes = Array.isArray(amContributorLane.auto_promotion_scopes) && amContributorLane.auto_promotion_scopes.length ? amContributorLane.auto_promotion_scopes : ['hive','repo'];
      const amContributorLaneScopeLabel = { hive: "hive — every repository this hive manages", repo: "repo — the PR's repository only" };
      const amContributorLaneScopeOptions = amContributorLaneScopes.map(v => `<option value="${esc(v)}"${v === amContributorLaneScope ? ' selected' : ''}>${esc(amContributorLaneScopeLabel[v] || v)}</option>`).join('');
      const amContributorLaneFenceScope = typeof amContributorLane.workflow_fence_scope === 'string' && amContributorLane.workflow_fence_scope ? amContributorLane.workflow_fence_scope : 'all';
      const amContributorLaneFenceScopes = Array.isArray(amContributorLane.workflow_fence_scopes) && amContributorLane.workflow_fence_scopes.length ? amContributorLane.workflow_fence_scopes : ['all','human_merge_paths'];
      const amContributorLaneFenceScopeLabel = { all: "all — every workflow / action file edit", human_merge_paths: "human_merge_paths — only workflow / action files listed in Human-merge paths" };
      const amContributorLaneFenceScopeOptions = amContributorLaneFenceScopes.map(v => `<option value="${esc(v)}"${v === amContributorLaneFenceScope ? ' selected' : ''}>${esc(amContributorLaneFenceScopeLabel[v] || v)}</option>`).join('');
      const amContributorLaneFenceScopeRepos = Array.isArray(amContributorLane.workflow_fence_scope_repos) ? amContributorLane.workflow_fence_scope_repos : [];
      const amContributorLaneFenceScopeReposText = amContributorLaneFenceScopeRepos.length ? amContributorLaneFenceScopeRepos.map(o => `<code>${esc(o.repo)}</code>: <code>${esc(o.workflow_fence_scope)}</code>`).join(', ') : 'none';
      const amContributorLaneRepoSet = new Set((Array.isArray(amContributorLane.repos) ? amContributorLane.repos : []).map(r => String(r).toLowerCase()));
      const amContributorLaneRepoOptions = watchedRepos.map(r => `<option value="${esc(r)}"${amContributorLaneRepoSet.has(String(r).toLowerCase()) ? ' selected' : ''}>${esc(r)}</option>`).join('');
      // Per-repo merge policy lists offer project.repos as owner/repo (the form
      // the sweep matches); a configured entry outside that list stays shown
      // and selected so saving never drops it silently.
      const amProjectRepos = Array.isArray(am.project_repos) ? am.project_repos : [];
      const amRepoPolicySize = Math.min(Math.max(amProjectRepos.length || 3, 3), 8);
      // A bare name (no_ci_ok and allow_unprotected_base keep what hive.yaml
      // says) selects the project repository of that name.
      const amRepoPolicyOptions = (configured) => {
        const list = Array.isArray(configured) ? configured : [];
        const selected = new Set(list.map(r => String(r).toLowerCase()));
        const has = (r) => { const full = String(r).toLowerCase(); return selected.has(full) || selected.has(full.slice(full.indexOf('/') + 1)); };
        const known = new Set(amProjectRepos.map(r => String(r).toLowerCase()));
        const knownNames = new Set(Array.from(known).map(r => r.slice(r.indexOf('/') + 1)));
        return amProjectRepos.map(r => `<option value="${esc(r)}"${has(r) ? ' selected' : ''}>${esc(r)}</option>`).join('')
          + list.filter(r => { const v = String(r).toLowerCase(); return !known.has(v) && (v.includes('/') || !knownNames.has(v)); }).map(r => `<option value="${esc(r)}" selected>${esc(r)}</option>`).join('');
      };
      // auto_merge.allow_unprotected_base is a deprecated no-op; its select
      // renders only while the list is set, so an owner can see and clear it.
      const amUnprotectedBase = Array.isArray(am.allow_unprotected_base) ? am.allow_unprotected_base : [];
      const amHumanMergePaths = (am.human_merge_paths && typeof am.human_merge_paths === 'object') ? am.human_merge_paths : {};
      const amHumanMergePathRepos = amProjectRepos.concat(Object.keys(amHumanMergePaths).filter(k => !amProjectRepos.some(r => String(r).toLowerCase() === k.toLowerCase())));
      const amHumanMergePathsFor = (repo) => {
        const key = Object.keys(amHumanMergePaths).find(k => k.toLowerCase() === String(repo).toLowerCase());
        return key && Array.isArray(amHumanMergePaths[key]) ? amHumanMergePaths[key] : [];
      };
      // project.repo_policies[].workflow_fence_scope: one row per watched
      // repository; '' is "use the hive-wide scope". A staged choice wins
      // over the saved one so a re-render keeps it.
      const amFenceRepoStaged = ((((_configState.dirty || {})['auto-merge'] || {}).contributor_lane || {}).workflow_fence_scope_repos) || {};
      const amFenceRepoScope = (repo) => {
        const staged = Object.keys(amFenceRepoStaged).find(k => k.toLowerCase() === String(repo).toLowerCase());
        if (staged !== undefined) return amFenceRepoStaged[staged] || '';
        const o = amContributorLaneFenceScopeRepos.find(x => String(x.repo).toLowerCase() === String(repo).toLowerCase());
        return o ? String(o.workflow_fence_scope || '') : '';
      };
      const amFenceRepoRows = amProjectRepos.map(r => {
        const cur = amFenceRepoScope(r);
        const choices = [['', `hive-wide (${amContributorLaneFenceScope})`]].concat(amContributorLaneFenceScopes.map(v => [v, v]));
        return `<tr class="am-fence-repo-row" data-repo="${esc(r)}"><td><code>${esc(r)}</code></td><td><select aria-label="Workflow fence scope for ${esc(r)}" data-change-action="markDirtyFenceScopeRepo" data-arg0="${esc(r)}" data-arg-types="s,v">${choices.map(([v, l]) => `<option value="${esc(v)}"${v === cur ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select></td><td>${amHumanMergePathsFor(r).length ? 'yes' : 'none, so it keeps the full fence'}</td></tr>`;
      }).join('');
      // auto_merge.merge_train.stack (hivecommons/hive#26342): the merge train
      // tested as a stack. One row per watched repository plus any configured
      // stack repository; a staged edit wins over the saved value so a
      // re-render keeps it, and the toggled-off row drops out of the list the
      // PUT sends (repos is the full desired opt-in list).
      const amTrainStack = (am.merge_train && typeof am.merge_train.stack === 'object') ? am.merge_train.stack : {};
      const amTrainStackStaged = ((((_configState.dirty || {})['auto-merge'] || {}).merge_train || {}).stack) || {};
      const amTrainStackReposFor = () => {
        if (Array.isArray(amTrainStackStaged.repos)) return amTrainStackStaged.repos.filter(r => r && typeof r === 'object');
        return (Array.isArray(amTrainStack.repos) ? amTrainStack.repos : []).filter(r => r && typeof r === 'object');
      };
      const amTrainStackRowFor = (repo) => amTrainStackReposFor().find(r => String(r.repo).toLowerCase() === String(repo).toLowerCase());
      const amTrainStackRepos = amProjectRepos.concat(amTrainStackReposFor().map(r => String(r.repo || '')).filter(r => r && !amProjectRepos.some(p => String(p).toLowerCase() === r.toLowerCase())));
      const amTrainStackRows = amTrainStackRepos.map(r => {
        const row = amTrainStackRowFor(r);
        return `<tr class="am-train-stack-row" data-repo="${esc(r)}"><td><code>${esc(r)}</code></td><td><input data-ux-tier="advanced" type="checkbox" class="am-train-stack-on" aria-label="Test ${esc(r)}'s merge train as a stack" ${row ? 'checked' : ''} data-change-action="markDirtyMergeTrainStackRepo" data-arg0="${esc(r)}" data-arg1="enabled" data-arg-types="s,s,c"></td><td><input data-ux-tier="advanced" type="text" class="am-train-stack-checks" aria-label="Required checks for ${esc(r)}" value="${esc(((row || {}).required_checks || []).join(', '))}" placeholder="build, test, lint" data-change-action="markDirtyMergeTrainStackRepo" data-arg0="${esc(r)}" data-arg1="required_checks" data-arg-types="s,s,w"></td><td><input data-ux-tier="advanced" type="number" min="0" step="1" class="am-train-stack-depth" aria-label="Stack depth for ${esc(r)}" value="${esc(String((row || {}).depth || 0))}" data-change-action="markDirtyMergeTrainStackRepo" data-arg0="${esc(r)}" data-arg1="depth" data-arg-types="s,s,N"></td></tr>`;
      }).join('');
      // auto_merge.human_merge_pin_only: one row per repository that has
      // human-merge paths or already holds an exception (it only ever lifts a
      // human-merge-path label, so elsewhere it would never apply).
      const amPinOnly = (am.human_merge_pin_only && typeof am.human_merge_pin_only === 'object') ? am.human_merge_pin_only : {};
      const amPinOnlyKinds = Array.isArray(am.pin_only_kinds) && am.pin_only_kinds.length ? am.pin_only_kinds : ['action-sha', 'image-digest', 'version-pin', 'action-sha-ref'];
      const amPinOnlyFor = (repo) => {
        const key = Object.keys(amPinOnly).find(k => k.toLowerCase() === String(repo).toLowerCase());
        const e = key && amPinOnly[key] && typeof amPinOnly[key] === 'object' ? amPinOnly[key] : {};
        const list = (v) => Array.isArray(v) ? v : [];
        return { enabled: e.enabled === true, paths: list(e.paths), kinds: list(e.kinds), trusted_authors: list(e.trusted_authors) };
      };
      const amPinOnlyRepos = amHumanMergePathRepos.filter(r => amHumanMergePathsFor(r).length || Object.keys(amPinOnly).some(k => k.toLowerCase() === String(r).toLowerCase()))
        .concat(Object.keys(amPinOnly).filter(k => !amHumanMergePathRepos.some(r => String(r).toLowerCase() === k.toLowerCase())));
      // auto_merge.promotions: per repository, its branch-promotion rules
      // (one row each) plus one empty row to add another.
      const amPromotions = (am.promotions && typeof am.promotions === 'object') ? am.promotions : {};
      const amPromotionsFor = (repo) => {
        const key = Object.keys(amPromotions).find(k => k.toLowerCase() === String(repo).toLowerCase());
        const list = key && Array.isArray(amPromotions[key]) ? amPromotions[key] : [];
        return list.filter(r => r && typeof r === 'object').map(r => ({ source: String(r.source || ''), target: String(r.target || ''), head_ref_prefix: String(r.head_ref_prefix || ''), authors: Array.isArray(r.authors) ? r.authors : [] }));
      };
      const amPromotionRepos = amProjectRepos.concat(Object.keys(amPromotions).filter(k => !amProjectRepos.some(r => String(r).toLowerCase() === k.toLowerCase())));
      const amPromotionRow = (repo, r) => `<div class="config-field mt-2 am-promotion-row" data-repo="${esc(repo)}">
                <input type="text" class="am-promotion-source" aria-label="Source branch for ${esc(repo)}" value="${esc(r.source)}" placeholder="source: main" data-change-action="markDirtyAutoMergePromotions">
                <input type="text" class="am-promotion-target" aria-label="Target branch for ${esc(repo)}" value="${esc(r.target)}" placeholder="target: stable" data-change-action="markDirtyAutoMergePromotions">
                <input type="text" class="am-promotion-prefix" aria-label="Head branch prefix for ${esc(repo)}" value="${esc(r.head_ref_prefix)}" placeholder="head branch prefix: auto/promote-" data-change-action="markDirtyAutoMergePromotions">
                <input type="text" class="am-promotion-authors" aria-label="Authors for ${esc(repo)}" value="${esc(r.authors.join(', '))}" placeholder="authors: github-actions[bot]" data-change-action="markDirtyAutoMergePromotions">
              </div>`;
      const amBotSourceLabel = { known: 'known bot', discovered: 'seen in open PRs', custom: 'added manually' };
      const amBotRow = (b) => `<div class="config-toggle am-bot-row" data-bot-login="${esc(b.login)}">
              <div class="config-toggle-switch am-bot-switch ${b.trusted ? 'on' : ''}" data-action="gh97" data-arg0="${esc(b.login)}" data-arg-types="s" role="switch" aria-checked="${b.trusted ? 'true' : 'false'}"></div>
              <span class="config-toggle-label"><code>${esc(b.login)}</code> <span class="am-bot-source">${esc(amBotSourceLabel[b.source] || b.source || '')}</span> ${settingHelpMark('hive-merge', 'trusted-bot-authors', b.login, `On: PRs authored by ${esc(b.login)} are merged by the self-authored sweep once every gate passes (required CI green, mergeable, no hold label, intent tier, approval desk). Off: the sweep skips them and they wait for a human.`)}${b.source === 'custom' ? ` <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="gh99" data-arg0="${esc(b.login)}" data-arg-types="s">remove</button>` : ''}</span>
            </div>`;
      const rb = (_configState.data || {}).review_bots;
      const rbLogins = rb && Array.isArray(rb.logins) ? rb.logins : [];
      const rvAgents = Array.isArray(rv.reviewer_agents) ? rv.reviewer_agents : [];
      const rvCandidates = Array.isArray(rv.reviewer_candidates) ? rv.reviewer_candidates : [];
      const rvCanEdit = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      // Names in reviewer_agents that no configured agent carries: still shown
      // so a stale entry is visible and removable rather than silently kept.
      const rvUnknownAgents = rvAgents.filter(n => !rvCandidates.some(c => c.name === n));
      const rvCandidateRow = (c) => {
        const engine = [c.backend, c.model].filter(Boolean).join(' / ') || 'engine not set';
        const state = !c.available ? (c.enabled ? 'paused or on-demand' : 'disabled') : (c.keyword_match ? 'review keyword' : '');
        return `<label class="rv-reviewer-row${c.available ? '' : ' rv-reviewer-unavailable'}" data-reviewer="${esc(c.name)}" data-engine="${esc(c.backend || '')}" data-available="${c.available ? '1' : '0'}" data-keyword="${c.keyword_match ? '1' : '0'}">
            <input type="checkbox" class="rv-reviewer-on" ${rvAgents.includes(c.name) ? 'checked' : ''}${rvCanEdit ? '' : ' disabled'} data-change-action="gh74">
            <code>${esc(c.name)}</code><span class="rv-reviewer-engine">&mdash; ${esc(engine)}</span>${state ? `<span class="rv-reviewer-state">(${esc(state)})</span>` : ''}
          </label>`;
      };
      const rvUnknownRow = (n) => `<label class="rv-reviewer-row rv-reviewer-unavailable" data-reviewer="${esc(n)}" data-engine="" data-available="0" data-keyword="0">
            <input type="checkbox" class="rv-reviewer-on" checked${rvCanEdit ? '' : ' disabled'} data-change-action="gh74">
            <code>${esc(n)}</code><span class="rv-reviewer-state">(not a configured agent)</span>
          </label>`;
      const rvBuiltin = Array.isArray(rv.builtin_perspectives) ? rv.builtin_perspectives : [];
      const rvSelected = Array.isArray(rv.perspectives) ? rv.perspectives : [];
      const rvPrompts = (rv.perspective_prompts && typeof rv.perspective_prompts === 'object') ? rv.perspective_prompts : {};
      // Empty selection means "all built-ins" server-side; render it that way
      // so the checkboxes show what will actually run, not an empty list.
      const rvBuiltinNames = rvBuiltin.map(b => b.name);
      const rvCustomNames = Object.keys(rvPrompts).filter(n => !rvBuiltinNames.includes(n))
        .concat(rvSelected.filter(n => !rvBuiltinNames.includes(n)))
        .filter((n, i, a) => a.indexOf(n) === i);
      const rvIsOn = (name) => rvSelected.length === 0 ? rvBuiltinNames.includes(name) || rvCustomNames.includes(name) : rvSelected.includes(name);
      // Linked to a repo file (review.perspectives_source): the set shown is
      // the linked one and every control is read-only, because the API
      // refuses inline edits the next reload would replace (#17989).
      const rvLinked = rv.perspectives_linked === true;
      const rvSrc = rv.perspectives_source || {};
      const rvSrcLabel = `${rvSrc.owner || ''}/${rvSrc.repo || ''}/${rvSrc.path || ''}${rvSrc.ref ? '@' + rvSrc.ref : ''}`;
      const rvSrcStatus = rv.perspectives_source_status || '';
      const rvSrcURL = /^https:\/\/github\.com\//.test(rv.perspectives_source_url || '') ? rv.perspectives_source_url : '';
      const rvLinkedBanner = !rvLinked ? '' : `<div class="rv-perspectives-linked">
              <div>Linked to ${rvSrcURL ? `<a href="${esc(rvSrcURL)}" target="_blank" rel="noopener noreferrer"><code>${esc(rvSrcLabel)}</code> &#8599;</a>` : `<code>${esc(rvSrcLabel)}</code>`} ${yamlHint('review.perspectives_source')} <span class="text-muted">&mdash; the perspectives below are read-only. Change them in that file, or use Unlink under &quot;Link perspectives to a repo file&quot; to edit them here.</span></div>
            </div>`;
      const rvSourceControls = reviewPerspectivesSourceHtml(rv, rvCanEdit);
      const rvLockAttr = rvLinked ? ' disabled' : '';
      const rvPerspectiveRow = (name, defaultFocus) => {
        const custom = rvPrompts[name] || '';
        const isCustom = !rvBuiltinNames.includes(name);
        return `<div class="rv-perspective" data-perspective="${esc(name)}" style="margin-top:var(--sp-4);padding:8px 10px;border:1px solid var(--border);border-radius:var(--r)">
            <label style="display:flex;align-items:center;gap:var(--sp-4);cursor:${rvLinked ? 'default' : 'pointer'};font-weight:600;font-size:0.8rem">
              <input type="checkbox" class="rv-perspective-on" ${rvIsOn(name) ? 'checked' : ''}${rvLockAttr} data-change-action="gh91">
              <code>${esc(name)}</code>${isCustom ? ' <span style="font-size:var(--fs-xs);color:var(--muted);font-weight:400">custom</span>' : ''}
              ${isCustom && !rvLinked ? `<button type="button" class="hv-btn btn-secondary btn-sm btn-small btn-primary" data-action="gh93" data-arg0="${esc(name)}" data-arg-types="s">remove</button>` : ''}
            </label>
            <textarea class="rv-perspective-focus" rows="2" style="width:100%;margin-top:var(--sp-3);font-size:0.76rem" placeholder="${esc(defaultFocus || 'what should this perspective look for?')}"${rvLockAttr} data-change-action="gh92">${esc(custom)}</textarea>
            ${defaultFocus ? `<p style="font-size:var(--fs-xs);color:var(--muted);margin:3px 0 0">Built-in: ${esc(defaultFocus)}${custom && !rvLinked ? ' — <a href="#" data-action="gh94" data-prevent="1" data-arg0="' + esc(name) + '" data-arg-types="s">use built-in</a>' : ''}</p>` : ''}
          </div>`;
      };
      const rvRec = rv.recommendations || {};
      const rvRecRepos = Array.isArray(rvRec.repos) ? rvRec.repos : [];
      const traj = (_configState.data || {}).trajectory || {};
      const trajOn = traj.enabled !== false; // default on
      const trajReady = traj.reviewerReady === true;
      const trajEndpoint = traj.effectiveEndpoint || '';
      const trajModel = traj.effectiveModel || '';
      const trajInterval = traj.intervalS || 0;
      const trajDiv = traj.onDivergence || 'pause';
      const trajStats = traj.stats || null;
      const trajSkipReasons = trajStats && trajStats.skippedByReason ? Object.entries(trajStats.skippedByReason).map(([r, n]) => `${esc(r)}: ${n}`).join(', ') : '';
      const trajNoVerdictReasons = trajStats && trajStats.noVerdictByReason ? Object.entries(trajStats.noVerdictByReason).map(([r, n]) => `${esc(r)}: ${n}`).join(', ') : '';
      const trajDegraded = !!(trajStats && trajStats.noVerdictWarning);
      const trajDegradedHtml = trajDegraded
        ? `<div class="config-hint-warn">${trajStats.recentNoVerdict} of the last ${trajStats.recentReviews} reviews gave no verdict, so those agents went unchecked. <b>cut-off</b>: the reply hit the token cap — set Reasoning effort to none or raise Max tokens. <b>unparsable</b>: the model did not return the JSON verdict. <b>error</b>: the endpoint failed or timed out.</div>`
        : '';
      const trajEffort = traj.reasoningEffort || '';
      const trajStatsHtml = trajStats
        ? `<div class="fs-xs text-muted mt-2">Reviews run: <b>${trajStats.reviewed || 0}</b> · skipped: <b>${trajStats.skipped || 0}</b>${trajSkipReasons ? ` (${trajSkipReasons})` : ''} · no verdict: <b>${trajStats.noVerdict || 0}</b>${trajNoVerdictReasons ? ` (${trajNoVerdictReasons})` : ''} · lane passes: ${trajStats.runs || 0}. Skips only happen when the agent is proven idle and the review is not overdue — never on an unchanged transcript.</div>${trajDegradedHtml}`
        : '';
      const rotationOn = f.rotationEnabled === true;
      const rotationProviders = (f.rotationProviders && typeof f.rotationProviders === 'object') ? f.rotationProviders : {};
      const rotationAgents = (f.rotationAgents && typeof f.rotationAgents === 'object') ? f.rotationAgents : {};
      const rotationAgentNames = ((_configState.data || {}).agents || []).map(a => typeof a === 'string' ? a : (a && a.name) || '').filter(Boolean).sort();
      const rotationAgentRows = rotationAgentNames.map(name => {
        const tier = rotationAgents[name] || 'T2';
        return `<tr><td style="padding:var(--sp-2) var(--sp-4) var(--sp-2) var(--sp-0)"><code>${esc(name)}</code></td><td><select data-change-action="rotationAgentTierChanged" data-arg0="${esc(name)}" data-arg-types="s,v">
          <option value="T1" ${tier === 'T1' ? 'selected' : ''}>T1</option>
          <option value="T2" ${tier === 'T2' ? 'selected' : ''}>T2</option>
          <option value="T3" ${tier === 'T3' ? 'selected' : ''}>T3</option>
        </select></td></tr>`;
      }).join('');
      setTimeout(() => { if (rotationOn) loadRotationHeadroom(); }, 0);
      /* Reviewer-stated rules (#19135): painted from their own owner-only endpoint. */
      setTimeout(() => { if (typeof loadReviewRulesSettings === 'function') loadReviewRulesSettings(); }, 0);
      /* Stranded review-feedback retry (#19320): its own owner-only endpoint. */
      setTimeout(() => { if (typeof loadReviewRetrySettings === 'function') loadReviewRetrySettings(); }, 0);
      setTimeout(() => { if (typeof loadChatConfigAssistSettings === 'function') loadChatConfigAssistSettings(); }, 0);
      // Status line: distinguish ON+running from ON+not-configured from OFF.
      let trajStatus, trajStatusColor;
      if (!trajOn) { trajStatus = 'Off'; trajStatusColor = 'var(--muted)'; }
      else if (trajReady && trajDegraded) { trajStatus = `On — degraded (${trajStats.recentNoVerdict} of last ${trajStats.recentReviews} reviews gave no verdict)`; trajStatusColor = 'var(--amber)'; }
      else if (trajReady) { trajStatus = 'On — active (HTTP endpoint)'; trajStatusColor = 'var(--green)'; }
      else { trajStatus = 'On — no reviewer endpoint (not running; this lane needs an HTTP endpoint, the Claude CLI path serves only Let hive decide and chat)'; trajStatusColor = 'var(--amber)'; }
      return `
        ${securityModelDatalistHtml()}
        <p class="text-muted fs-sm mb-5">Opt-in capabilities, grouped by what they govern. Each section below has a stable heading; use the chips to jump to one. Hive's own telemetry export lives under <b>Integrations &amp; observability</b>; use <b>Project Observability</b> to choose what telemetry and operations agents target in managed repositories.</p>
        <div style="font-size:0.72rem;color:var(--muted);background:var(--surface);border:1px solid var(--border);border-radius:8px;padding:10px;margin-bottom:14px">
          Input/Output Scanning (ioscan) moved to <b>Security → Input Defense</b> so its enablement, fail mode, canaries, and classifier settings have one canonical control surface.
        </div>
        ${featuresSectionTocHtml()}

        ${featuresSectionHtml('auto-merge', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Auto-Merge ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Auto-Merge', `Controls the self-authored sweep: Hive merges its own green PRs directly since Prow cannot self-approve.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${amSelfOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="auto-merge" data-key="self_authored"></div>
            <span class="config-toggle-label">Auto-merge App-authored PRs ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Auto-merge App-authored PRs', `Controls the self-authored sweep: Hive merges its own green PRs directly since Prow cannot self-approve.`)}</span>
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Max merges per sweep ${yamlHint('auto_merge.max_merges')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Max merges per sweep', `Caps how many PRs one sweep pass may merge. 0 or empty uses the default.`)}</label>
            <input type="number" min="0" step="1" value="${am.max_merges || ''}" placeholder="3" data-change-action="gh71">
          </div>
          <div class="config-field mt-4">
            <label>Minimum head age ${yamlHint('auto_merge.min_head_age')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Minimum head age', `How old a PR head must be before the sweep trusts an unknown required-check set. Closes the window after a push where slow GitHub Actions checks have not registered yet. Positive Go duration such as 3m.`)}</label>
            <input type="text" value="${esc(am.min_head_age || '')}" placeholder="3m0s" data-change-action="markDirty" data-arg0="auto-merge" data-arg1="min_head_age" data-arg-types="s,s,w">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Required CI checks ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Required CI checks', `Comma-separated default status-check/check-run names the sweep must see green before merging, e.g. build-gate. For heterogeneous hives use auto_merge.repos.<repo>.required_checks per repository; keys may be bare repo names or owner/repo.`)}</label>
            <input type="text" value="${esc(amChecks.join(', '))}" placeholder="build-gate, lint" data-change-action="gh72">
            <p class="config-help">Applies to repos without an override. Set per-repo overrides below (YAML: <code>auto_merge.repos.&lt;repo&gt;.required_checks</code>).</p>
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Per-repo required CI checks ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Per-repo required CI checks', `Overrides the global required checks for one repository: that repo's merge lanes require exactly these check names green instead of the global list. Needed when a repo has no branch protection and no global default fits, e.g. a hive-serialized repo that otherwise refuses with 'required checks unknown'. Use "use global" to remove an override.`)}</label>
            <div id="am-repo-checks">${amRepoChecksHtml()}</div>
          </div>
          <div class="config-field am-trusted-bots" id="am-trusted-bots">
            <label>Trusted bot authors ${settingHelpMark('hive-merge', 'trusted-bot-authors', 'Trusted bot authors', `PRs from these bots are merged by the self-authored sweep through exactly the same gates as Hive&apos;s own PRs: required CI green, mergeable, no hold label, intent tier, approval desk, head SHA re-verified at merge. Known bots are listed first; bots currently authoring open PRs in your repos are discovered automatically. Turn every bot off to keep the sweep App-only.`)}</label>
            ${amBots.length ? amBots.map(amBotRow).join('') : '<p class="am-bot-empty">No bots known or discovered yet.</p>'}
            <div class="am-bot-add">
              <input type="text" id="am-new-bot" placeholder="another bot login, e.g. snyk-bot">
              <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="gh98">Add bot</button>
            </div>
          </div>
          <div class="config-toggle mt-4">
            <div class="config-toggle-switch ${am.bot_takeover_enabled !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="auto-merge" data-key="bot_takeover_enabled"></div>
            <span class="config-toggle-label">Take over github-actions[bot] PRs whose checks cannot run ${yamlHint('auto_merge.bot_takeover.enabled')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Take over github-actions[bot] PRs', `On by default. Applies only when github-actions[bot] is a trusted bot author above. A PR that bot opens with a workflow GITHUB_TOKEN never triggers pull_request checks, so it can never go green. Once its head is older than both the minimum head age and 30 minutes with no pull_request run, the App pushes the same change as one signed-off commit to hive/takeover-&lt;n&gt;, opens a PR that supersedes it and closes the bot PR. One attempt per bot head SHA. Applies on the next sweep.`)}</span>
          </div>
          <div class="config-toggle mt-4">
            <div class="config-toggle-switch ${am.dependency_bot_adopt_enabled === true ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="auto-merge" data-key="dependency_bot_adopt_enabled"></div>
            <span class="config-toggle-label">Adopt red dependency-bot PRs that need a code change ${yamlHint('auto_merge.dependency_bot_adopt.enabled')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Adopt red dependency-bot PRs', `Off by default. Applies to a Renovate or Dependabot PR whose bot is a trusted bot author above. When a required check has stayed red on the same head for 4 hours (after the hive&apos;s one transient re-run, if owed) and the hive&apos;s review of that exact head asked for changes, the hive adds the adoption/supersede label instead of handing the PR to a person: the adoption path copies it to hive/adopt-&lt;n&gt; and the fix loop repairs the copy. One request per bot head. Skipped, with the usual hand-off, for a held PR, a human-merge label or title, a PR touching auto_merge.human_merge_paths, or when stage adoption is off. Applies on the next sweep.`)}</span>
          </div>
          <div class="config-toggle mt-4">
            <div class="config-toggle-switch ${am.dependency_bot_red_issue_enabled === true ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="auto-merge" data-key="dependency_bot_red_issue_enabled"></div>
            <span class="config-toggle-label">File a repository issue for red dependency-bot PRs whose checks pass on the base ${yamlHint('auto_merge.dependency_bot_red_issue.enabled')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'File a repository issue for red dependency-bot PRs', `Off by default. Applies to any dependency-bot PR (Renovate, Dependabot or mergeraptor; the bot need not be a trusted bot author). When its red-CI hand-off fires (a required check red on the same head for 4 hours) and adoption did not take it, the hive files one issue in that repository only for a reproduced failure that never passed on the head, on at most 5 checks that no other open PR fails for the same cause (both PRs running without the repository&apos;s secrets, or the same failure-level error message; with none to compare, the two failed jobs&apos; logs sharing an error line or either having none, compared in memory only; a check of the same name alone is not enough), and whose newest run on the base branch tip concluded success in a run that started after the failure started. Reproduced means one of two things: in-suite, on a head that already contains that tip, a failing attempt started after an earlier failing attempt of the same check finished within one check suite, or the hive&apos;s transient re-run failed again; or across heads, the same checks failed (never passing) on the previous head and again on this newer head, which may be behind the tip but contains a base commit the previous head lacked (the bot regenerated it or the hive refreshed it), and every failing check passed on that very base commit. A PR still parked by its own hand-off for an earlier head is checked once for its newer red head, and a hand-off head that got only a temporary answer (the per-pass budget, a server error or a rate limit) is tried again, at most 3 times per head; either gets the issue only, and only while its needs-human label is still the one the hive added. The issue links the PR and its failing runs, quotes the failure annotations (never a job&apos;s log; for a job that left only the exit code it names the job and failed steps), and asks for a repository fix instead of an edit to the bot&apos;s branch. One issue per PR and set of failing checks, found again by a marker in its body; an existing issue is linked only if the hive wrote it, and an open issue a member (not the PR&apos;s author) filed about the PR since it opened is named instead of filing another, until it closes with the PR still red. At most 3 PRs per pass are checked; any other hand-off posts at once without an issue, and no hand-off waits for one. Files nothing when the base is red or has not run a check, when the head is behind a base that passes and the previous head did not fail the same checks (a rebase is the answer there: for Renovate the hive may ask it, for Dependabot a person asks it), when an open shared-CI incident names the check, when the hive cannot tell its own issues apart, or when the issue_file write-back is refused. Applies on the next sweep.`)}</span>
          </div>
          <div class="config-toggle mt-4">
            <div data-ux-tier="advanced" class="config-toggle-switch ${am.ci_rerun_enabled === true ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="auto-merge" data-arg2="ci_rerun_enabled" data-prevent="1" data-section="auto-merge" data-key="ci_rerun_enabled" role="switch" tabindex="0" aria-label="Re-run red optional CI runs" aria-checked="${am.ci_rerun_enabled === true ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">Re-run red optional CI runs (default OFF) ${yamlHint('auto_merge.ci_rerun.enabled')} ${settingHelpMark('hive-merge', 'ci-aware-merge-gate', 'Re-run red optional CI runs', `Off by default, with one exception: while this was never switched, the hive still re-runs the red runs on a head a worker reported as needing no change, because the worker asked for that re-run. Switching this on and off again turns that re-run off too. On: when an optional workflow run holds an approved pull request because it timed out, or because GitHub never gave its jobs a runner, the hive re-runs it. It also re-runs red runs on a head a worker reported as needing no change, and on another bot's pull request (a dependency bot, a workflow's deploy PR), which nobody here pushes to. An optional run that ended cancelled is re-run only when GitHub says each cancelled job hit its time limit and ran at least the timeout-minutes its workflow gives it (not on the needing-no-change path); any other cancelled run is left alone. It never pushes a commit. The GitHub App needs Actions write; without it a timed-out run parks the pull request as unauthorized:rerun-ci. Applies on the next pass, without a restart.`)}</span>
          </div>
          <div class="config-field">
            <label for="am-ci-rerun-max">Re-runs per workflow run ${yamlHint('auto_merge.ci_rerun.max_per_head')} ${settingHelpMark('hive-merge', 'ci-aware-merge-gate', 'Re-runs per workflow run', `How many times the hive re-runs one workflow run on a head before the pull request is parked for a person. GitHub counts a person&apos;s re-run too. Default 2; 0 uses that default.`)}</label>
            <input data-ux-tier="advanced" id="am-ci-rerun-max" type="number" min="0" step="1" value="${esc(String(am.ci_rerun_max_per_head ?? 2))}" data-change-action="markDirty" data-arg0="auto-merge" data-arg1="ci_rerun_max_per_head" data-arg-types="s,s,N">
          </div>
          <div class="config-field">
            <label for="am-ci-rerun-grace">Missing required check after ${yamlHint('auto_merge.ci_rerun.required_check_report_grace')} ${settingHelpMark('hive-merge', 'ci-aware-merge-gate', 'Missing required check after', `How long an approved head may wait for a required check that no run reports, once every run on it has finished, before the pull request is parked with that check named. Works with the re-runs off too. Default 60m; an empty field uses it; 0 turns this off.`)}</label>
            <input data-ux-tier="advanced" id="am-ci-rerun-grace" type="text" value="${esc(am.ci_rerun_required_check_report_grace || '1h0m0s')}" placeholder="60m" data-change-action="markDirty" data-arg0="auto-merge" data-arg1="ci_rerun_required_check_report_grace" data-arg-types="s,s,w">
            <p class="config-help">Go duration, for example 60m; 0 turns it off.</p>
          </div>
          <div class="config-field mt-4" id="am-repo-policy">
            <label>Per-repository merge policy ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Per-repository merge policy', `Repo-scoped rules every auto-merge lane applies. Repositories come from project.repos; saving writes each list in full and applies on the next sweep.`)}</label>
            <div class="config-field mt-3">
              <label for="am-require-current-base">Require current base ${yamlHint('auto_merge.require_current_base')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Require current base', `Listed repos only merge a head that contains the current base tip. A green head tested against an older base is updated with GitHub update-branch and merges once CI is green on the new head, so a semantic conflict turns the PR red instead of breaking the base. Costs one compare call per merge candidate.`)}</label>
              <select id="am-require-current-base" multiple size="${amRepoPolicySize}" data-change-action="markDirtyAutoMergeRepoPolicy" class="am-trusted-authors-repos">${amRepoPolicyOptions(am.require_current_base)}</select>
            </div>
            <div class="config-field mt-4">
              <label for="am-squash-only">Squash only ${yamlHint('auto_merge.squash_only')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Squash only', `Listed repos forbid merge commits. Elsewhere a role/trusted PR mixing the contributor's commits with the hive's own signed-off fixes merges with a merge commit; in a listed repo it parks at stage/085 and the note names this key.`)}</label>
              <select id="am-squash-only" multiple size="${amRepoPolicySize}" data-change-action="markDirtyAutoMergeRepoPolicy" class="am-trusted-authors-repos">${amRepoPolicyOptions(am.squash_only)}</select>
            </div>
            <div class="config-field mt-4">
              <label for="am-no-ci-ok">Merge with no CI ${yamlHint('auto_merge.no_ci_ok')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Merge with no CI', `Off for every repository by default. A listed repository&apos;s pull requests can merge with no CI checks at all: when GitHub reports no statuses, no check runs and no workflow runs, the merge-request relay counts that as green instead of refusing it. Only for repositories with no CI by design. Red or pending CI still blocks.`)}</label>
              <select id="am-no-ci-ok" multiple size="${amRepoPolicySize}" data-change-action="markDirtyAutoMergeRepoPolicy" class="am-trusted-authors-repos">${amRepoPolicyOptions(am.no_ci_ok)}</select>
            </div>
            ${amUnprotectedBase.length ? `<div class="config-field mt-4">
              <label for="am-allow-unprotected-base">Unprotected base (no effect) ${yamlHint('auto_merge.allow_unprotected_base')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Unprotected base (no effect)', `Deprecated and ignored: the hive merges into any branch the App can write, protected or not, after positive CI evidence. Shown only because this list is set; deselect a repository to remove it.`)}</label>
              <select id="am-allow-unprotected-base" multiple size="${amRepoPolicySize}" data-change-action="markDirtyAutoMergeRepoPolicy" class="am-trusted-authors-repos">${amRepoPolicyOptions(am.allow_unprotected_base)}</select>
            </div>` : ''}
            <div class="config-field mt-4" id="am-human-merge-paths">
              <label>Paths a person must merge ${yamlHint('auto_merge.human_merge_paths')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Paths a person must merge', `Comma-separated glob patterns per repo (same syntax as intent.guardrail_path_patterns), for example .github/workflows/**. Every App merge path refuses a PR touching one, adds the needs-owner-merge label and posts one comment; a person must merge it. The label is not a hold: the hive still fixes, reviews and updates the PR. Leave a repo empty for no such paths.`)}</label>
              ${amHumanMergePathRepos.length ? amHumanMergePathRepos.map(r => `<div class="config-field mt-3 am-human-merge-path-row" data-repo="${esc(r)}">
                <label><code>${esc(r)}</code> ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', r, `Comma-separated glob patterns for ${esc(r)}. A PR there that touches a matching path gets needs-owner-merge, and a person must merge it. Leave empty for no such paths.`)}</label>
                <input type="text" class="am-human-merge-path-input" value="${esc(amHumanMergePathsFor(r).join(', '))}" placeholder=".github/workflows/**, CODEOWNERS" data-change-action="markDirtyAutoMergeRepoPolicy">
              </div>`).join('') : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
            </div>
            <div class="config-field mt-4" id="am-human-merge-pin-only">
              <label>Pin bumps that skip the hand merge ${yamlHint('auto_merge.human_merge_pin_only')} ${settingHelpMark('operator-reference/README', 'human-merge-pin-only-rollout', 'Pin bumps that skip the hand merge', `Off by default. Per repository, a pull request on a path a person must merge can merge without a hand merge when its only change is a pin bump: an action SHA, an image digest or a version pin, as chosen below. action-sha-ref adds nothing by itself: it lets a bare &quot;key: commit SHA&quot; line (a commit passed on as an input, for example) change when it carries the same old and new commit as a uses: line bumped in the same pull request, so it needs action-sha as well. Its author and the author of every commit behind its head must be a trusted author, every commit must carry a GitHub-verified signature, and every other gate (CI, review, soak, holds) still applies. Any other change to those paths is still held for a person. Saving sends every repository&apos;s entry; turning an exception on needs paths a person must merge for that repository.`)}</label>
              ${amPinOnlyRepos.length ? amPinOnlyRepos.map(r => { const p = amPinOnlyFor(r); return `<div class="config-field mt-3 am-pin-only-row" data-repo="${esc(r)}">
                <label><code>${esc(r)}</code> ${settingHelpMark('operator-reference/README', 'human-merge-pin-only-rollout', r, `Pin-only exception for ${esc(r)}. On: a pull request whose whole diff is pin bumps of the ticked kinds to the listed paths, opened and authored by a trusted author, merges without a hand merge. Paths are comma-separated globs within this repository&apos;s paths a person must merge. Off keeps every pin bump a person&apos;s merge.`)}</label>
                <label class="am-pin-only-opt"><input type="checkbox" class="am-pin-only-enabled"${p.enabled ? ' checked' : ''} data-change-action="markDirtyAutoMergePinOnly"> On</label>
                <input type="text" class="am-pin-only-paths" aria-label="Pin bump paths for ${esc(r)}" value="${esc(p.paths.join(', '))}" placeholder="paths: .github/workflows/*.yml, Containerfile" data-change-action="markDirtyAutoMergePinOnly">
                <span class="am-pin-only-kinds">${amPinOnlyKinds.map(k => `<label class="am-pin-only-opt"><input type="checkbox" class="am-pin-only-kind" value="${esc(k)}"${p.kinds.includes(k) ? ' checked' : ''} data-change-action="markDirtyAutoMergePinOnly"> ${esc(k)}</label>`).join(' ')}</span>
                <input type="text" class="am-pin-only-authors" aria-label="Trusted authors for ${esc(r)}" value="${esc(p.trusted_authors.join(', '))}" placeholder="trusted authors: renovate[bot]" data-change-action="markDirtyAutoMergePinOnly">
              </div>`; }).join('') : '<p class="am-trusted-authors-note">Set paths a person must merge for a repository first; its pin-only exception is edited here.</p>'}
            </div>
            <div class="config-field mt-4">
              <label for="am-human-merge-owner-approval">Owner approval merges paths a person must merge ${yamlHint('auto_merge.human_merge_owner_approval')} ${settingHelpMark('hive-merge', 'owner-approval-releases-the-human-merge-path-hold', 'Owner approval merges paths a person must merge', `Off for every repository by default: a pull request touching a path a person must merge gets needs-owner-merge, and a person merges it by hand. In a listed repository a trusted merger&apos;s explicit approval of the pull request&apos;s current head removes that label instead: a GitHub Approve review on that head, a /hive decision approve reply (typed or from this dashboard) or a /hive approve reply posted after the head. The hive then merges the pull request once CI, review, soak and every other gate pass; the approval is not a merge override. A new push needs a new approval, and a hold a person adds is never lifted.`)}</label>
              <select id="am-human-merge-owner-approval" multiple size="${amRepoPolicySize}" data-change-action="markDirtyAutoMergeRepoPolicy" class="am-trusted-authors-repos">${amRepoPolicyOptions(am.human_merge_owner_approval)}</select>
            </div>
            <div class="config-field mt-4" id="am-promotions">
              <label>Branch promotions that merge without a person ${yamlHint('auto_merge.promotions')} ${settingHelpMark('hive-merge', 'branch-promotion-pull-requests', 'Branch promotions that merge without a person', `Off by default, and only where the hive merges its own pull requests (the self-authored sweep runs). Per repository, a pull request that promotes a source branch to a target branch (main to stable, for example) can merge without a person when it was opened by one of the listed authors from a branch whose name starts with the prefix, the source branch takes changes only through a pull request (branch protection requiring pull request reviews, or a ruleset pull request rule), the head is either the source tip (or an earlier commit of it) or one commit built on the current target tip, its tree is exactly the source branch&apos;s current tree, and GitHub&apos;s test merge onto the target carries that same tree, all read from GitHub every time. No linked issue or author tier is needed, and the sentinel does not flag sensitive files on it (every other sentinel rule still does). Trust carries over: the target inherits exactly the source branch&apos;s review guarantee, with the approvals and bypass actors its owner configured. Required checks on the target branch, holds, needs-owner-merge, paths a person must merge, the review verdict hold, the intent gate and squash only still apply, and everything is checked again right before the merge. The hive never updates a promotion branch, so a target that requires up-to-date branches, a repository on the serialized merge lane, or a test merge that differs from the source hands the promotion back to a person, who is told to merge it. The author is not trusted for anything else and a label is never a trust signal. Turning a rule on lets the hive merge more on its own. Leave a row empty to remove it.`)}</label>
              ${amPromotionRepos.length ? amPromotionRepos.map(r => `<div class="config-field mt-3 am-promotion-repo" data-repo="${esc(r)}">
                <label><code>${esc(r)}</code> ${settingHelpMark('hive-merge', 'branch-promotion-pull-requests', r, `Branch-promotion rules for ${esc(r)}: source branch, target branch, the head branch name prefix, and the exact logins (comma-separated) that open the promotion pull request. Fill in the empty row to add a rule; clear a row to remove it.`)}</label>
                ${amPromotionsFor(r).concat([{ source: '', target: '', head_ref_prefix: '', authors: [] }]).map(rule => amPromotionRow(r, rule)).join('')}
              </div>`).join('') : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
            </div>
            <p class="config-help">Select nothing (or leave paths empty) to turn a rule off for every repo. YAML keys: <code>auto_merge.require_current_base[]</code>, <code>auto_merge.squash_only[]</code>, <code>auto_merge.no_ci_ok[]</code>, <code>auto_merge.allow_unprotected_base[]</code>,<code>${esc('auto_merge.human_merge_paths.<key>')}</code>, <code>${esc('auto_merge.human_merge_pin_only.<key>.enabled')}</code>, <code>${esc('auto_merge.human_merge_pin_only.<key>.paths[]')}</code>, <code>${esc('auto_merge.human_merge_pin_only.<key>.kinds[]')}</code>, <code>${esc('auto_merge.human_merge_pin_only.<key>.trusted_authors[]')}</code>, <code>auto_merge.human_merge_owner_approval[]</code>, <code>${esc('auto_merge.promotions.<key>')}</code> (a list of <code>source</code>, <code>target</code>, <code>authors[]</code>, <code>head_ref_prefix</code>).</p>
          </div>
          <div class="config-field" id="am-trusted-authors">
            <label>Trusted-author auto-merge ${settingHelpMark('hive-merge', 'trusted-author-auto-merge', 'Trusted-author auto-merge', `Operator opt-in for human-authored PRs: Hive may merge a green PR only when the author holds the configured hive role and, when required, GitHub says the author has push/maintain/admin permission on that repository. Fork PRs from non-members are blocked, excluded labels and CHANGES_REQUESTED reviews block, and the head SHA is re-checked at merge.`)}</label>
            <div class="config-toggle mt-3">
              <div id="am-trusted-authors-enabled" class="config-toggle-switch ${amTrustedAuthors.enabled ? 'on' : ''}" data-action="gh100" role="switch" aria-checked="${amTrustedAuthors.enabled ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Enable trusted-author tier ${settingHelpMark('hive-merge', 'trusted-author-auto-merge', 'Enable trusted-author tier', `Default off. Lets Hive merge green human-authored PRs whose author already holds merge authority in authorized_users at the configured role; it never creates new authority.`)}</span>
            </div>
            <div class="config-field-row mt-4">
              <div class="config-field">
                <label for="am-trusted-authors-require-role">Required author role ${yamlHint('auto_merge.trusted_authors.require_role')}</label>
                <select id="am-trusted-authors-require-role" data-change-action="gh101">${amTrustedAuthorRoleOptions}</select>
                <p class="am-trusted-authors-note">Who holds these roles is defined by Authorized users on the Security tab; hosted hives manage read, read-write, merger, and owner roles on the hub's Manage Access screen — <a class="text-accent" href="#" data-action="openTrustedAuthorSecurityAccess" data-prevent="1">Open Security tab</a>.</p>
              </div>
              <div class="config-field">
                <label>GitHub permission check ${settingHelpMark('hive-merge', 'trusted-author-auto-merge', 'GitHub permission check', `When on (the default), GitHub must also report push, maintain, or admin permission for the author on the repository.`)}</label>
                <div class="config-toggle">
                  <div id="am-trusted-authors-require-github-permission" class="config-toggle-switch ${amTrustedAuthors.require_github_permission !== false ? 'on' : ''}" data-action="gh100" role="switch" aria-checked="${amTrustedAuthors.require_github_permission !== false ? 'true' : 'false'}"></div>
                  <span class="config-toggle-label">Require push/maintain/admin ${settingHelpMark('hive-merge', 'trusted-author-auto-merge', 'Require push/maintain/admin', `When on (the default), GitHub must also report push, maintain, or admin permission for the author on the repository.`)}</span>
                </div>
              </div>
            </div>
            <div class="config-field mt-4">
              <label for="am-trusted-authors-exclude-labels">Excluded labels</label>
              <input id="am-trusted-authors-exclude-labels" type="text" value="${esc(amTrustedAuthorLabels.join(', '))}" placeholder="hold, do-not-merge, needs-human" data-change-action="gh102">
              <p class="am-trusted-authors-note">Any listed label keeps the PR out of this tier; defaults are shown when unset.</p>
            </div>
            <div class="config-field mt-4">
              <label for="am-trusted-authors-repos">Repositories</label>
              <select id="am-trusted-authors-repos" multiple size="${Math.min(Math.max(watchedRepos.length || 3, 3), 8)}" data-change-action="gh102" class="am-trusted-authors-repos">${amTrustedAuthorRepoOptions}</select>
              <p class="am-trusted-authors-note">Leave every repo unselected to allow all watched repositories. Eligibility still requires green CI, mergeable state, no excluded label, no outstanding CHANGES_REQUESTED review, and no fork non-member.</p>
            </div>
          </div>
          <div class="config-field" id="am-contributor-lane">
            <label>Contributor-lane auto-merge ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Contributor-lane auto-merge', `Merges PRs that this hive's own contributor lane produced: the linked issue must carry a hive:claim marker (kind=contributor) posted by this hive's App naming the PR author with an operator-granted tier and a GitHub login proven via the reissue-token flow, CI must be green on the current head for the soak window, a reviewer agent must be configured and approve, the diff must not touch CI workflows or delete tests, and Sentinel must have no blocking finding. Default on: only contributors you grant a required tier in Contributors get unattended merges.`)}</label>
            <div class="config-toggle mt-3">
              <div id="am-contributor-lane-enabled" class="config-toggle-switch ${amContributorLaneOn ? 'on' : ''}" data-action="gh103" role="switch" aria-checked="${amContributorLaneOn ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Enable contributor-lane tier ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Enable contributor-lane tier', `Default on. Turn off to make hive-produced contributor PRs wait for a human /lgtm + /approve again.`)}</span>
            </div>
            <p class="am-trusted-authors-note">⚠️ Grants unattended merge, under this hive's App identity, to every relay contributor whose claimed PR passes these gates. Only contributors holding a tier listed below (granted by an operator in Contributors) and with a verified GitHub login qualify.</p>
            <div class="config-field mt-4">
              <label for="am-contributor-lane-require-tiers">Required contributor tiers ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Required contributor tiers', `The claim's contributor must hold one of these operator-granted tiers (default trusted, merger). Newcomer and contributor are reached without an operator and are never accepted.`)}</label>
              <input id="am-contributor-lane-require-tiers" type="text" value="${esc(amContributorLaneTiers.join(', '))}" placeholder="trusted, merger" data-change-action="gh104">
              <p class="am-trusted-authors-note">Allowed values: ${esc(amContributorLaneGrantable.join(', '))}. Leave empty for the default (trusted, merger).</p>
            </div>
            <div class="config-field-row mt-4">
              <div class="config-field">
                <label for="am-contributor-lane-soak-minutes">Soak minutes ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Soak minutes', `How long the current head must stay green before the tier merges it. 0 (or unset) means the built-in default of 30 minutes, not an instant merge; the smallest real soak is 1 minute. A new push restarts the soak.`)}</label>
                <input id="am-contributor-lane-soak-minutes" type="number" min="0" step="1" value="${amContributorLaneSoak}" data-change-action="gh104">
                <p class="config-help">0 = default (30 min). Use 1 or more for a shorter soak; there is no zero-wait setting.</p>
              </div>
              <div class="config-field">
                <label>Reviewer verdict ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Reviewer verdict', `When on (the default), a configured reviewer agent must have recorded an approving verdict for the current head. Hives with no reviewer agent never merge through this tier.`)}</label>
                <div class="config-toggle">
                  <div id="am-contributor-lane-require-reviewer-verdict" class="config-toggle-switch ${amContributorLaneVerdict ? 'on' : ''}" data-action="gh103" role="switch" aria-checked="${amContributorLaneVerdict ? 'true' : 'false'}"></div>
                  <span class="config-toggle-label">Require approving verdict ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Require approving verdict', `When on (the default), the configured reviewer agent must have recorded an approving verdict for the current head before the contributor-lane tier merges.`)}</span>
                </div>
              </div>
              <div class="config-field">
                <label>Registry tier admits ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Registry tier admits', `When on (the default), a PR whose author holds a required tier on their contributor-registry profile is admitted without a linked issue or hive:claim marker (logged as contributor-lane:registry-trusted). Off requires the claim marker for everyone.`)}</label>
                <div class="config-toggle">
                  <div id="am-contributor-lane-registry-tiers-sufficient" class="config-toggle-switch ${amContributorLaneRegistry ? 'on' : ''}" data-action="gh103" role="switch" aria-checked="${amContributorLaneRegistry ? 'true' : 'false'}"></div>
                  <span class="config-toggle-label">Admit by registry tier ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Admit by registry tier', `When on (the default), the operator-set trust tier on the author's contributor profile satisfies the tier requirement on its own; every other gate (CI, reviewer verdict, soak, diff fences) still applies.`)}</span>
                </div>
              </div>
              <div class="config-field">
                <label>Approve held runs for registry-trusted ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Approve held runs for registry-trusted', `When on (the default), a PR admitted by registry tier that is stuck at required-check-missing has its action_required workflow runs approved once per head by the App (fork heads included), with one audit comment. Claim-marker, auto-promoted and association admissions, sentinel/excluded-label PRs and diffs touching .github/workflows are never approved. Needs the App's Actions: Read and write permission.`)}</label>
                <div class="config-toggle">
                  <div id="am-contributor-lane-approve-held-runs" class="config-toggle-switch ${amContributorLaneHeldRuns ? 'on' : ''}" data-action="gh103" role="switch" aria-checked="${amContributorLaneHeldRuns ? 'true' : 'false'}"></div>
                  <span class="config-toggle-label">Start CI held by GitHub's fork-approval policy ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Start CI held by fork-approval policy', `GitHub holds a first-time contributor's pull_request runs until someone clicks Approve and run. If the operator already trusts the author to merge via the registry, holding their CI is pure drag; the hive approves the head's held runs once and logs contributor-lane approved held runs.`)}</span>
                </div>
              </div>
              <div class="config-field">
                <label>Owner approval releases the workflow-path fence ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Owner approval releases the workflow-path fence', `When on (the default), a trusted merger's GitHub Approve review on the current head — or a dashboard /hive decision approve bound to it — lets the hive merge a PR that edits .github/workflows/** or .github/actions/** once CI and the other gates are clear. Until then no merge path takes it, whoever wrote it. Approval on an earlier head does not count, except across the hive's own merge of the base branch that leaves the PR's diff unchanged. Needs the App's Workflows: Read and write; without it the merge is refused, the PR is marked hive:unauthorized and parks at 090 for a person's Merge click. Off keeps every workflow-path PR a person's merge.`)}</label>
                <div class="config-toggle">
                  <div id="am-contributor-lane-owner-approval-workflow-fence" class="config-toggle-switch ${amContributorLaneWorkflowApproval ? 'on' : ''}" data-action="gh103" role="switch" aria-checked="${amContributorLaneWorkflowApproval ? 'true' : 'false'}"></div>
                  <span class="config-toggle-label">Merge owner-approved workflow-file PRs ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Merge owner-approved workflow-file PRs', `YAML: auto_merge.contributor_lane.owner_approval_releases_workflow_fence. If you approved it, the hive merges it; a stale approval re-arms the fence on the next push, but the hive's own update-branch keeps it.`)}</span>
                </div>
              </div>
            </div>
            <div class="config-field mt-4">
              <label for="am-contributor-lane-auto-promotion-scope">Auto-promotion scope ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Auto-promotion scope', `Where the clean-merged-PR ratchet (auto_merge.contributor_tier.auto_promote_after_merged) counts an author's merges. hive (the default) counts clean merged PRs across every repository this hive manages, so a contributor trusted in the main repo is trusted in the small satellite repos too; repo counts only the PR's own repository. Revert and sentinel-alert evidence blocks promotion in either scope.`)}</label>
              <select id="am-contributor-lane-auto-promotion-scope" data-change-action="gh104">${amContributorLaneScopeOptions}</select>
              <p class="am-trusted-authors-note">A contributor's trust is a property of the person, not the repository: with <code>hive</code>, nine clean merges in the main repo also admit their first PR to a docs repo.</p>
            </div>
            <div class="config-field mt-4">
              <label for="am-contributor-lane-workflow-fence-scope">Workflow fence scope ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Workflow fence scope', `Which CI workflow / action edits wait for an owner's approval of the head, on every merge path and whether or not the contributor lane is enabled. all (the default) fences every edit under .github/workflows or .github/actions. human_merge_paths fences only an edit to a file that is also in that repository's Human-merge paths, so routine workflow edits (pin bumps, permission tightening) go through review, CI and soak like any other change. A repository with no Human-merge paths keeps the full fence, and a renamed workflow file always trips it. Held fork CI runs are still never approved for a workflow edit, and Sentinel and the tests-removed fence still apply.`)}</label>
              <select id="am-contributor-lane-workflow-fence-scope" data-change-action="gh104">${amContributorLaneFenceScopeOptions}</select>
              <p class="am-trusted-authors-note">With <code>human_merge_paths</code>, list every workflow, reusable workflow and local action your release workflows use in Human-merge paths: an edit to an unlisted one merges after review without an owner's approval.</p>
              <p class="am-trusted-authors-note">Per-repository overrides: ${amContributorLaneFenceScopeReposText}. A listed repository uses its own scope; this setting does not apply to it.</p>
            </div>
            <div class="config-field mt-4" id="am-fence-scope-repos">
              <label>Workflow fence scope per repository ${yamlHint('project.repo_policies[].workflow_fence_scope')} ${settingHelpMark('hive-merge', 'contributor-lane-auto-merge', 'Workflow fence scope per repository', `Gives one repository its own workflow fence scope, so you can loosen the fence only where that repository's maintainer agrees. hive-wide (the default) follows Workflow fence scope above; all or human_merge_paths replaces it for that repository alone, and a later change to the hive-wide scope does not reach it. Choose hive-wide again to clear the override. human_merge_paths still keeps the full fence in a repository with no Human-merge paths. Saving changes only the repositories you changed here, and it is recorded in the audit log.`)}</label>
              ${amProjectRepos.length ? `<table class="am-fence-repo-table"><thead><tr><th>Repository</th><th>Scope</th><th>Human-merge paths</th></tr></thead><tbody>${amFenceRepoRows}</tbody></table>` : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
              <p class="am-trusted-authors-note">Hive-wide scope: <code>${esc(amContributorLaneFenceScope)}</code>. A repository set to human_merge_paths lets workflow edits outside its Human-merge paths merge without an owner Approve.</p>
            </div>
            <div class="config-field mt-4">
              <label for="am-contributor-lane-exclude-labels">Excluded labels</label>
              <input id="am-contributor-lane-exclude-labels" type="text" value="${esc(amContributorLaneLabels.join(', '))}" placeholder="hold, do-not-merge, needs-human, blocked, needs-rebase" data-change-action="gh104">
              <p class="am-trusted-authors-note">Any listed label keeps the PR out of this tier; defaults are shown when unset.</p>
            </div>
            <div class="config-field mt-4">
              <label for="am-contributor-lane-repos">Repositories</label>
              <select id="am-contributor-lane-repos" multiple size="${Math.min(Math.max(watchedRepos.length || 3, 3), 8)}" data-change-action="gh104" class="am-trusted-authors-repos">${amContributorLaneRepoOptions}</select>
              <p class="am-trusted-authors-note">Leave every repo unselected to allow all watched repositories. Skips are logged as <code>contributor-lane:*</code> reasons (no-claim, no-linked-issue, claim-author-mismatch, claim-other-hive, claim-tier-untrusted, claim-unverified, author-association, workflow-path, tests-removed, no-reviewer, no-verdict, soaking, sentinel-blocked); a registry-admitted PR logs <code>contributor-lane:registry-trusted</code>.</p>
              <p class="config-help">YAML keys: <code>auto_merge.contributor_lane.enabled</code>, <code>auto_merge.contributor_lane.soak_minutes</code>, <code>auto_merge.contributor_lane.require_reviewer_verdict</code>, <code>auto_merge.contributor_lane.registry_tiers_sufficient</code>, <code>auto_merge.contributor_lane.approve_held_runs_for_registry_trusted</code>, <code>auto_merge.contributor_lane.owner_approval_releases_workflow_fence</code>, <code>auto_merge.contributor_lane.workflow_fence_scope</code>, <code>auto_merge.contributor_lane.auto_promotion_scope</code>, <code>auto_merge.contributor_lane.repos[]</code>, <code>auto_merge.contributor_lane.exclude_labels[]</code>, <code>auto_merge.contributor_lane.require_tiers[]</code>.</p>
              <p class="config-help">Fork PR automation YAML keys: <code>auto_merge.fork_prs.ok_to_test.enabled</code>, <code>auto_merge.fork_prs.ok_to_test.min_age_minutes</code>, <code>auto_merge.fork_prs.ok_to_test.repos[]</code>, <code>auto_merge.fork_prs.rehome.enabled</code>, <code>auto_merge.fork_prs.rehome.max_per_pass</code>. The process-wide kill switch is <code>HIVE_FORK_PR_AUTOMATION=0</code>. Both actions default on; ok-to-test labels a non-draft, non-held, non-bot fork PR once per head after the soak, and re-home moves a PR whose only red check is native-queue-policy's fork-head refusal onto a same-repository branch with the contributor's commits and sign-off.</p>
            </div>
          </div>
          <div class="config-subgroup">Merge train</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${am.merge_train && am.merge_train.enabled === false ? '' : 'on'}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="merge-train" data-arg2="enabled" data-prevent="1" data-section="merge-train" data-key="enabled" role="switch" tabindex="0" aria-label="Conflict-aware merge train" aria-checked="${am.merge_train && am.merge_train.enabled === false ? 'false' : 'true'}"></div>
            <span class="config-toggle-label">Conflict-aware merge train ${yamlHint('auto_merge.merge_train.enabled')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Conflict-aware merge train', `Default on. Runs one front per overlap group so PRs changing the same files merge in order. False restores independent per-PR evaluation.`)}</span>
          </div>
          <div class="config-field">
            <label for="am-merge-train-attempts">Rebase attempts per front ${yamlHint('auto_merge.merge_train.max_rebase_attempts')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Rebase attempts per front', `How many rebase-resolve requests one PR may make behind one front before it parks at stage/085 for a human decision. Default 2; 0 uses that default.`)}</label>
            <input id="am-merge-train-attempts" type="number" min="0" step="1" value="${esc(String((am.merge_train || {}).max_rebase_attempts ?? 2))}" data-change-action="markDirtyMergeTrain" data-arg0="max_rebase_attempts" data-arg-types="s,N">
          </div>
          <div class="config-field">
            <label for="am-merge-train-stall">Stall warning after ${yamlHint('governor.merge_train_stall_warn_s')} ${settingHelpMark('operator-reference/README', 'notable-fields', 'Stall warning after', `Seconds without progress before the Activity Monitor chip reads &quot;Merge queue · stalled&quot;. Default 3600 seconds; 0 disables the warning.`)}</label>
            <input id="am-merge-train-stall" type="number" min="0" step="1" value="${esc(String((_configState.data || {}).merge_train_stall_warn_s ?? 3600))}" data-change-action="markDirty" data-arg0="governor" data-arg1="merge_train_stall_warn_s" data-arg-types="s,s,N">
            <p class="config-help">Seconds; 0 disables the stall warning.</p>
          </div>
          <div class="config-field mt-4" id="am-train-stack">
            <label>Merge train tested as a stack ${yamlHint('auto_merge.merge_train.stack')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'Merge train tested as a stack', `Default off. For a repository that opts in, the next few ready pull requests are tested together on throwaway refs (hive-train/**), each ref holding the base plus the members ahead of it, so more than one can merge per CI cycle and none gets a new head. A repository merges only when the exact tree the base will have afterwards passed every check listed for it. First add hive-train/** to the push branches of the workflows behind those checks; see the steps in hive-merge.md.`)}</label>
            ${amTrainStackRepos.length ? `<table class="am-fence-repo-table"><thead><tr><th>Repository</th><th>Stacked</th><th>Required checks</th><th>Depth</th></tr></thead><tbody>${amTrainStackRows}</tbody></table>` : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
            <p class="am-trusted-authors-note">A repository left on with no check named is refused on save: a check left out is not verified on the merge result. A repository not under the hive&apos;s own current-base rule, on GitHub&apos;s native merge queue, or whose checks require up-to-date branches is not stacked; those pull requests keep the one-at-a-time refresh.</p>
          </div>
          <div class="config-field">
            <label for="am-train-stack-depth">Stack depth ${yamlHint('auto_merge.merge_train.stack.depth')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'Stack depth', `How many members are tested at once (default 3; 0 uses it). A failure at position j wastes the CI runs of the members behind it. A repository&apos;s own depth, set in its row, wins over this one.`)}</label>
            <input data-ux-tier="advanced" id="am-train-stack-depth" type="number" min="0" step="1" value="${esc(String((amTrainStackStaged.depth !== undefined ? amTrainStackStaged.depth : amTrainStack.depth) || 3))}" data-change-action="markDirtyMergeTrainStack" data-arg0="depth" data-arg-types="s,N">
            <p class="config-help">Members tested at once; 0 uses the default (3). Per-repository depths in the table above win.</p>
          </div>
          <div class="config-field">
            <label for="am-train-stack-max">Stacks per repository ${yamlHint('auto_merge.merge_train.stack.max_per_repo')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'Stacks per repository', `How many bases of one repository may have a stack at the same time (default 1; 0 uses it). A pull request on another base is refreshed on its own turn meanwhile.`)}</label>
            <input data-ux-tier="advanced" id="am-train-stack-max" type="number" min="0" step="1" value="${esc(String((amTrainStackStaged.max_per_repo !== undefined ? amTrainStackStaged.max_per_repo : amTrainStack.max_per_repo) || 1))}" data-change-action="markDirtyMergeTrainStack" data-arg0="max_per_repo" data-arg-types="s,N">
            <p class="config-help">Bases with a stack at the same time; 0 uses the default (1).</p>
          </div>
          <div class="config-toggle">
            <div data-ux-tier="advanced" class="config-toggle-switch ${(amTrainStackStaged.rerun_failed !== undefined ? amTrainStackStaged.rerun_failed : amTrainStack.rerun_failed) ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="merge-train-stack" data-arg2="rerun_failed" data-prevent="1" data-section="merge-train-stack" data-key="rerun_failed" role="switch" tabindex="0" aria-label="One re-run of a failed stack ref" aria-checked="${(amTrainStackStaged.rerun_failed !== undefined ? amTrainStackStaged.rerun_failed : amTrainStack.rerun_failed) ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">One re-run of a failed stack ref (default OFF) ${yamlHint('auto_merge.merge_train.stack.rerun_failed')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'One re-run of a failed stack ref', `Tests a ref once more before its member is ejected, so one flaky run does not send the pull request back to its author.`)}</span>
          </div>
          <div class="config-field">
            <label for="am-train-stack-proof">Proof timeout ${yamlHint('auto_merge.merge_train.stack.proof_timeout')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'Proof timeout', `How long a ref may wait for its required checks (default 90m; an empty field uses it). Past it the base goes back to one refresh at a time for six hours and a WARN names the check. Set it above your longest CI run plus queueing.`)}</label>
            <input data-ux-tier="advanced" id="am-train-stack-proof" type="text" value="${esc(String(amTrainStackStaged.proof_timeout !== undefined ? amTrainStackStaged.proof_timeout : amTrainStack.proof_timeout || '1h30m0s'))}" placeholder="90m" data-change-action="markDirtyMergeTrainStack" data-arg0="proof_timeout" data-arg-types="s,w">
            <p class="config-help">Go duration, for example 90m; an empty field uses the default (90m). 0 is refused.</p>
          </div>
          <div class="config-field">
            <label for="am-train-stack-every">Stack read interval ${yamlHint('auto_merge.merge_train.stack.check_every')} ${settingHelpMark('hive-merge', 'merge-train-tested-as-a-stack', 'Stack read interval', `How often a stack&apos;s refs and base are read while CI runs (default 3m; an empty field uses it). Lower is faster and spends more GitHub API calls.`)}</label>
            <input data-ux-tier="advanced" id="am-train-stack-every" type="text" value="${esc(String(amTrainStackStaged.check_every !== undefined ? amTrainStackStaged.check_every : amTrainStack.check_every || '3m0s'))}" placeholder="3m" data-change-action="markDirtyMergeTrainStack" data-arg0="check_every" data-arg-types="s,w">
            <p class="config-help">Go duration, for example 3m; an empty field uses the default (3m). 0 is refused.</p>
          </div>
          <p class="config-help">YAML keys: <code>auto_merge.merge_train.stack.repos[].repo</code>, <code>auto_merge.merge_train.stack.repos[].required_checks[]</code>, <code>auto_merge.merge_train.stack.repos[].depth</code>, <code>auto_merge.merge_train.stack.depth</code>, <code>auto_merge.merge_train.stack.max_per_repo</code>, <code>auto_merge.merge_train.stack.rerun_failed</code>, <code>auto_merge.merge_train.stack.proof_timeout</code>, <code>auto_merge.merge_train.stack.check_every</code>. The Activity Monitor&apos;s Merge queue popover shows, per base, the refs being tested and the running totals, next to the one-at-a-time numbers.</p>
          ${trainPullRequestSettingsHtml(am.train_pull_request, ((_configState.dirty || {})['auto-merge'] || {}).train_pull_request, am.train_pull_request_live)}
          <div class="config-subgroup">Self-satisfied merge gate</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${((_configState.data || {}).merge_gate_self_satisfy_enabled ?? true) ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="governor" data-arg2="merge_gate_self_satisfy_enabled" data-prevent="1" data-section="governor" data-key="merge_gate_self_satisfy_enabled" role="switch" tabindex="0" aria-label="Self-satisfy the Prow merge gate" aria-checked="${((_configState.data || {}).merge_gate_self_satisfy_enabled ?? true) ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">Self-satisfy the Prow merge gate ${yamlHint('governor.merge_gate_self_satisfy_enabled')} ${settingHelpMark('hive-merge', 'prow-merge-gate-self-satisfaction-lgtm--approved', 'Self-satisfy the Prow merge gate', `Default on. When a hive-authored or trusted PR is green and only the Prow merge-gate labels (lgtm, approved) are missing, the pass applies them itself so Tide can merge. It never merges anything and every other gate still applies; off is the kill switch.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${((_configState.data || {}).merge_gate_self_satisfy_stage_050 ?? false) ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="governor" data-arg2="merge_gate_self_satisfy_stage_050" data-prevent="1" data-section="governor" data-key="merge_gate_self_satisfy_stage_050" role="switch" tabindex="0" aria-label="Also label stage/050-review-pending" aria-checked="${((_configState.data || {}).merge_gate_self_satisfy_stage_050 ?? false) ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">Also label stage/050-review-pending (default OFF) ${yamlHint('governor.merge_gate_self_satisfy_stage_050')} ${settingHelpMark('hive-merge', 'prow-merge-gate-self-satisfaction-lgtm--approved', 'Also label stage/050-review-pending', `Opt-in (hivecommons/hive#24363). Extends the pass to green trusted PRs still sitting in review at stage/050, so they no longer wait for a person&apos;s label round. Every other gate still applies.`)}</span>
          </div>
          <div class="config-field">
            <label for="am-self-satisfy-soak">Self-satisfy soak (seconds) ${yamlHint('governor.merge_gate_self_satisfy_soak')} ${settingHelpMark('hive-merge', 'prow-merge-gate-self-satisfaction-lgtm--approved', 'Self-satisfy soak', `How old a PR and its current head must be before the pass may label them. Default 900 seconds (15m); 0 disables the pass.`)}</label>
            <input id="am-self-satisfy-soak" data-ux-tier="advanced" type="number" min="0" step="1" value="${esc(String((_configState.data || {}).merge_gate_self_satisfy_soak_s ?? 900))}" data-change-action="markDirty" data-arg0="governor" data-arg1="merge_gate_self_satisfy_soak_s" data-arg-types="s,s,N">
            <p class="config-help">Seconds; 0 disables the self-satisfaction pass.</p>
          </div>
          <div class="config-field">
            <label for="am-self-satisfy-max">Self-satisfy max per pass ${yamlHint('governor.merge_gate_self_satisfy_max_per_pass')} ${settingHelpMark('hive-merge', 'prow-merge-gate-self-satisfaction-lgtm--approved', 'Self-satisfy max per pass', `Caps how many PRs one sweep pass labels. Default 3; 0 uses that default.`)}</label>
            <input id="am-self-satisfy-max" data-ux-tier="advanced" type="number" min="0" step="1" value="${esc(String((_configState.data || {}).merge_gate_self_satisfy_max_per_pass ?? 3))}" data-change-action="markDirty" data-arg0="governor" data-arg1="merge_gate_self_satisfy_max_per_pass" data-arg-types="s,s,N">
            <p class="config-help">PRs labelled per pass; 0 uses the default (3).</p>
          </div>
          <div class="config-field">
            <label>Native GitHub merge queue ${yamlHint('auto_merge.native_merge_queue')} ${settingHelpMark('native-merge-queue', 'opting-in', 'Native GitHub merge queue', `Default off. Hive controls admission and repair; GitHub tests and merges the synthetic group. Settings requires explicit repositories and exact repo#base pairs. Existing CI, trust, review, hold and attribution gates stay in force.`)}</label>
            <div class="config-toggle">
              <div class="config-toggle-switch ${am.native_merge_queue && am.native_merge_queue.enabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="native-queue" data-arg2="enabled" data-prevent="1" data-section="native-queue" data-key="enabled" role="switch" tabindex="0" aria-label="Enable native GitHub merge queue" aria-checked="${am.native_merge_queue && am.native_merge_queue.enabled ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Enable native GitHub merge queue (default OFF) ${settingHelpMark('native-merge-queue', 'pilot-rollout', 'Enable native GitHub merge queue', `Operator opt-in only after the GitHub prerequisites below. Save applies the Hive hand-off policy; it does not create queues or change branch protection. Off preserves conventional direct merge on branches without a required queue; a queue-required branch remains parked, never bypassed.`)}</span>
            </div>
            <label>Native queue repositories ${settingHelpMark('native-merge-queue', 'opting-in', 'Native queue repositories', `Comma-separated owner/repo allow-list. Settings refuses enabled queues with an empty list. Start with hivecommons/hive only; other repositories retain direct mode.`)}</label>
            <input type="text" value="${esc(((am.native_merge_queue || {}).repos || []).join(', '))}" placeholder="hivecommons/hive" data-change-action="markDirtyNativeQueue" data-arg0="repos" data-arg-types="s,w">
            <label>Native queue bases ${yamlHint('auto_merge.native_merge_queue.bases[]')} ${settingHelpMark('native-merge-queue', 'opting-in', 'Native queue bases', `Comma-separated exact owner/repo#base pairs. Repository names ignore case; branch names preserve case. No wildcards. Start with hivecommons/hive#v5. Every pair must belong to a listed repository.`)}</label>
            <input type="text" value="${esc(((am.native_merge_queue || {}).bases || []).join(', '))}" placeholder="hivecommons/hive#v5" data-change-action="markDirtyNativeQueue" data-arg0="bases" data-arg-types="s,w">
            <div class="config-toggle">
              <div class="config-toggle-switch ${am.native_merge_queue && am.native_merge_queue.skip_current_base_gate ? 'on' : ''}" data-action="toggleConfigSwitch" data-keydown-action="toggleConfigSwitch" data-keys="Enter, " data-arg-types="t,s,s" data-arg1="native-queue" data-arg2="skip_current_base_gate" data-prevent="1" data-section="native-queue" data-key="skip_current_base_gate" role="switch" tabindex="0" aria-label="Native queue owns freshness" aria-checked="${am.native_merge_queue && am.native_merge_queue.skip_current_base_gate ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Queue owns freshness (default OFF) ${settingHelpMark('native-merge-queue', 'current-base-gate', 'Queue owns freshness', `Explicitly bypasses current-base and behind refresh only for opted-in repo/base pairs with an actual GitHub queue. Leave off until merge-group CI is proven and HIVE_NATIVE_QUEUE_FRESHNESS suppresses the external branch updater for the same pairs. Other branches retain coordinated refresh.`)}</span>
            </div>
            <label>Native queue probe TTL ${settingHelpMark('native-merge-queue', 'api-cost', 'Native queue probe TTL', `How long GitHub queue detection is cached per repo/base. Default 30m; 0 uses that default. Enter a non-negative Go duration, for example 30m.`)}</label>
            <input type="text" value="${esc((am.native_merge_queue || {}).probe_ttl || '30m0s')}" data-change-action="markDirtyNativeQueue" data-arg0="probe_ttl" data-arg-types="s,w">
            <p class="config-help">Configured: <strong>${am.native_merge_queue && am.native_merge_queue.enabled ? 'enabled' : 'disabled (default)'}</strong>.
              Repositories: ${esc(((am.native_merge_queue || {}).repos || []).join(', ') || 'all watched repositories once enabled')}.
              Bases: ${esc(((am.native_merge_queue || {}).bases || []).join(', ') || 'all queue bases (legacy YAML only)')}.
              Queue owns freshness: ${am.native_merge_queue && am.native_merge_queue.skip_current_base_gate ? 'explicitly opted in' : 'no (default)'}.
              Probe TTL: ${esc((am.native_merge_queue || {}).probe_ttl || '30m0s')}.</p>
            <p class="config-help">Owner-only: stage these controls and click Save only after the
              <a href="https://github.com/hivecommons/hive/blob/v5/src/docs/native-merge-queue.md#pilot-rollout" target="_blank" rel="noopener noreferrer">checks and branch-rule rollout</a>.
              Prerequisites: App installation authentication, withdrawal guards, trusted-base policy proof, equivalent required-check migration, MERGE method and a bounded pilot group.
              Enabled here does not mean deployed or enabled in GitHub. Turning it off does not disable GitHub's queue or withdraw existing entries; drain those before rollback. Direct merge with coordinated refresh remains available; this is not Hive's visual train.
              Integration-aware multi-agent orchestration is planned, not a selectable implementation.</p>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Workflow approval ${settingHelpMark('settings', 'features', 'Workflow approval', `GitHub holds workflow runs for Dependabot, first-time and fork contributors behind "Approve and run workflows" (action_required); such runs report no checks, so CI never finishes. When on, the hive approves those runs itself, once per PR head, for heads it trusts: its own App's (same-repo heads only), a head a person approved on the dashboard, or a PR whose author or triggering actor is in the list below. Approval starts CI only: review, hold and merge gates still apply. Runs it does not trust stay for a person, and the PR shows "workflow runs held for a maintainer's approval". Needs Actions: Read and write on the App.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.ciAutoApproveWorkflows !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="ciAutoApproveWorkflows"></div>
            <span class="config-toggle-label">Approve held workflow runs on trusted heads ${yamlHint('governor.ci.auto_approve_workflows')} ${settingHelpMark('settings', 'features', 'Approve held workflow runs', `On by default. Off leaves every held run for a maintainer to approve on GitHub. Operators on self-hosted runners who want an explicit opt-in turn it off. Applies from the next eval cycle.`)}</span>
          </div>
          <div class="config-field mt-3">
            <label>Trusted actors ${yamlHint('governor.ci.auto_approve_workflow_actors')} ${settingHelpMark('settings', 'features', 'Trusted workflow-approval actors', `GitHub logins (comma-separated) whose PRs, or whose pushes, get held runs approved. A trusted author covers every held run on the head, whoever pushed it, so keep this to bot logins unless that is acceptable for a person. github-actions[bot] covers PRs a repository's own workflows open (metrics refreshes, promotions). Blank uses the default; "none" trusts only the hive's App and heads a person approved.`)}</label>
            <input type="text" value="${esc(f.ciAutoApproveWorkflowActors || '')}" placeholder="${esc(f.ciAutoApproveActorsDefault || 'dependabot[bot], renovate[bot]')}" data-change-action="markDirty" data-arg0="features" data-arg1="ciAutoApproveWorkflowActors" data-arg-types="s,s,s">
            <div class="config-help">Blank uses the default (${esc(f.ciAutoApproveActorsDefault || 'dependabot[bot], renovate[bot]')}); "none" trusts only the App and dashboard-approved heads. Applies from the next eval cycle.</div>
          </div>
        </div>
        `)}

        ${featuresSectionHtml('review', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Review Gate ${settingHelpMark('review-swarm', 'configuration', 'Review Gate', `The review swarm gate runs designated reviewer agents on each PR and blocks merge until they approve. Used at ACMM L4+.`)}</div>
          <div class="config-subgroup">Merge queue</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.require_approval ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="require_approval"></div>
            <span class="config-toggle-label">Require review-swarm approval before merge ${settingHelpMark('review-swarm', 'configuration', 'Require review-swarm approval before merge', `When on, a PR is not merge-eligible until the reviewer agents record an aggregate approval. Off by default, which preserves the existing behaviour of not consulting review verdicts at all. Typically used at ACMM L4 and above.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.trusted_approval_satisfies ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-section="review" data-key="trusted_approval_satisfies"></div>
            <span class="config-toggle-label">A trusted merger&apos;s approval satisfies the review gate ${yamlHint('review.trusted_approval_satisfies')} ${settingHelpMark('review-swarm', 'a-trusted-approval-in-place-of-a-missing-verdict', 'A trusted merger&apos;s approval satisfies the review gate', `OFF by default. For a hive whose reviewers run short of inference while a maintainer reviews pull requests by hand: with Require review-swarm approval on, an APPROVED review on a PR&apos;s current head from a trusted merger (a dashboard.authorized_users login at merger or owner) stands in for the review swarm&apos;s verdict when the swarm has none for that head yet, or only an incomplete one. Every other merge gate still applies; the PR author&apos;s own approval never counts; a swarm changes_requested, reject or requires_human on the head still wins; and a new push needs a new approval.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.shadow ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="shadow"></div>
            <span class="config-toggle-label">Shadow-evaluate the review gate (record only) ${settingHelpMark('review-swarm', 'configuration', 'Shadow-evaluate the review gate', `Evaluates the review-approval gate without enforcing it and records whether it would have held each merge-eligible PR on the PR&apos;s evidence bundle. Never blocks a merge, and never weakens Require review-swarm approval when that is on. Off by default.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.fan_out ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="fan_out"></div>
            <span class="config-toggle-label">Fan out to multiple reviewers ${yamlHint('review.fan_out')} ${settingHelpMark('review-swarm', 'reviewer-selection', 'Fan out to multiple reviewers', `Send each perspective to every eligible reviewer so PRs get independent reviews from different agents/models, running concurrently and bounded by Max parallel reviews. This is the switch that makes multi-model review happen: pick the reviewers under Reviewers below. Off, one reviewer takes each perspective.`)}</span>
          </div>
          <p class="config-help rv-reviewer-help">Send each perspective to every eligible reviewer so PRs get independent reviews from different agents/models.</p>
          <div class="config-field" style="margin-top:10px">
            <label>Max parallel reviews ${yamlHint('review.max_parallel_reviews')} ${settingHelpMark('review-swarm', 'configuration', 'Max parallel reviews', `Caps how many reviewer agents run concurrently when fan-out is on. 0 or empty uses the default.`)}</label>
            <input type="number" min="0" step="1" value="${rv.max_parallel_reviews || ''}" placeholder="3" data-change-action="gh73">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Max perspectives per PR ${yamlHint('review.max_perspectives_per_pr')} ${settingHelpMark('review-swarm', 'configuration', 'Max perspectives per PR', `Caps how many review perspectives ONE PR may be given in a single cycle. Parallel review slots are a fixed budget spent in PR order, so without a cap the first PR in a deep queue absorbs every slot for its own perspectives &mdash; more opinions on one PR instead of coverage across many. Capping spends the same budget breadth-first. No coverage is lost: perspectives skipped this cycle are still missing next cycle and get dispatched then, so this schedules depth rather than dropping it. It also bounds how many comments one PR can collect at once, which matters once reviewers publish. 0 or empty means no cap (the default).`)}</label>
            <input type="number" min="0" step="1" value="${rv.max_perspectives_per_pr || ''}" placeholder="0 — no cap" data-change-action="gh81">
          </div>
          <div class="config-subgroup">Perspectives</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.combined_perspectives ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="combined_perspectives"></div>
            <span class="config-toggle-label">Review every perspective in one session, one comment ${yamlHint('review.combined_perspectives')} ${settingHelpMark('review-swarm', 'configuration', 'Review every perspective in one session, one comment', `Off: each perspective is its own agent session and its own review comment, and &quot;Max perspectives per PR&quot; caps how many a PR gets &mdash; which is how a fleet ends up reviewing only correctness. On: ONE session judges every enabled perspective and leaves ONE comment, with findings grouped under the perspective they belong to. The diff and surrounding tree are read once instead of once per perspective. Each perspective still records its own verdict, so any one of them can still hold a PR for a human. The per-PR cap does not apply in this mode: it exists to bound comments, and a combined review is always exactly one.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${f.planMatchEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="planMatchEnabled"></div>
            <span class="config-toggle-label">Match PRs against their approved plan (plan_match) ${settingHelpMark('review-swarm', 'configuration', 'Match PRs against their approved plan (plan_match)', `OFF by default. Adds the built-in plan_match perspective, which reads the approved plan wave named by a PR&apos;s Hive-Run / Hive-Plan trailers and reports scope creep (changes no planned item covers) and planned items the diff leaves out. A high-severity scope finding holds the PR for a human like any other blocking finding. PRs without a run trailer get a not-applicable verdict that neither raises nor lowers their confidence score. Needs run trailers on implementation PRs and plans in this hive&apos;s bead stores; otherwise it costs a perspective for nothing.`)}</span>
          </div>
          <div class="config-toggle mt-4">
            <div class="config-toggle-switch ${f.finalReviewEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="finalReviewEnabled"></div>
            <span class="config-toggle-label">Final review before merge (final_review) ${yamlHint('review.final_review.enabled')} ${settingHelpMark('review-swarm', 'final-review-before-merge', 'Final review before merge (final_review)', `OFF by default. Adds the built-in final_review perspective. It is not dispatched until every other perspective has approved the PR&apos;s current head, so it runs at most once per head and never on its own schedule. With review.require_approval on, a PR is not merge-eligible until final_review approves too. Changes it requests go to the fixer; the fixed head is reviewed by the regular perspectives first, then by final_review again. Pin its model and reasoning effort with review.final_review.backend, model and effort in hive.yaml. Cannot be combined with max_perspectives_per_pr or review_heads.`)}</span>
          </div>
          <div id="rv-perspectives" style="margin-top:10px">
            <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-2)">Which questions the reviewer asks of every PR, and what each one looks for. Edit the text to tell this hive&apos;s reviewer what matters in <em>your</em> repos &mdash; e.g. name the conventions doc for <code>style</code>. Blank means the built-in. Unchecking a perspective stops it running and stops its verdicts being accepted.</p>
            ${rvSourceControls}
            ${rvLinkedBanner}
            ${rvBuiltin.map(b => rvPerspectiveRow(b.name, b.focus)).join('')}
            ${rvCustomNames.map(n => rvPerspectiveRow(n, '')).join('')}
            ${rvLinked ? '' : `<div style="display:flex;gap:var(--sp-3);margin-top:var(--sp-4);align-items:center">
              <input type="text" id="rv-new-perspective" placeholder="new perspective, e.g. api-compatibility" style="flex:1;font-size:0.76rem" pattern="[a-z][a-z0-9]*(-[a-z0-9]+)*">
              <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="gh95">Add perspective</button>
            </div>
            <p style="font-size:var(--fs-xs);color:var(--muted);margin:var(--sp-2) var(--sp-0) var(--sp-0)">A new perspective needs focus text before it can be saved. Names: lowercase letters, digits, single dashes.</p>`}
          </div>
          <div class="config-subgroup">Reviewers</div>
          <div class="config-field" id="rv-reviewer-agents">
            <label>Reviewer agents ${yamlHint('review.reviewer_agents')} ${settingHelpMark('review-swarm', 'reviewer-selection', 'Reviewer agents', `The agents that review each PR. Empty means any enabled agent whose name, role, aliases or keywords contain &quot;review&quot;. Ticking one or more agents makes this an explicit allow-list and the keyword scan is skipped. Disabled, paused and on-demand agents never review even when ticked. Each agent shows its engine and model: pick agents on different engines for multi-model review.`)}</label>
            <p class="config-help rv-reviewer-help-above">Empty = any enabled agent whose name, role or keywords contain &quot;review&quot;. Pick agents on different engines for multi-model review.</p>
            <div class="rv-reviewer-list">
              ${rvCandidates.length || rvUnknownAgents.length ? rvCandidates.map(rvCandidateRow).join('') + rvUnknownAgents.map(rvUnknownRow).join('') : '<span class="rv-reviewer-empty">No agents are configured on this hive yet.</span>'}
            </div>
            <p class="am-trusted-authors-note" id="rv-reviewer-summary"></p>
            <p class="am-trusted-authors-note" id="rv-reviewer-engine-warn" hidden>⚠️ Only one engine will review &mdash; add a reviewer on a different engine for independent review.</p>
            <p class="am-trusted-authors-note" id="rv-reviewer-combined-note" hidden>Combined mode (&quot;Review every perspective in one session&quot;) sends the whole review to the <em>first</em> eligible reviewer only, so fan-out does not give you a second opinion while it is on. See <a href="https://github.com/hivecommons/hive/blob/v5/src/docs/review-swarm.md#reviewer-selection" target="_blank" rel="noopener noreferrer">Reviewer selection</a>.</p>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.all_authors ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="all_authors"></div>
            <span class="config-toggle-label">Review every PR, not just agent-authored (deprecated &mdash; always on) ${yamlHint('review.all_authors')} ${settingHelpMark('review-swarm', 'configuration', 'Review every PR, not just agent-authored', `Deprecated and no longer does anything. The review swarm reviews EVERY open PR regardless of who opened it &mdash; hive agents, humans, clankers, dependabot and other bots &mdash; whenever PR review is on (require_approval and fan_out). The only switch is the review feature itself; there is no per-author opt-out. The toggle is kept so existing configs still load and show their stored value; turn it off and remove review.all_authors from hive.yaml. Whether Hive may also push fix commits to someone else's PR is the next toggle, and the answer there is still no.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.fix_human_prs ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="fix_human_prs"></div>
            <span class="config-toggle-label">Push fix commits to PRs Hive did not open ${yamlHint('review.fix_human_prs')} ${settingHelpMark('review-swarm', 'configuration', 'Push fix commits to PRs Hive did not open', `OFF by default. Whichever way this is set, Hive no longer pushes review fixes onto a PR opened by a person, a maintainer, or another bot: the commit would be signed off by Hive rather than the PR author, and the &quot;Sign-off survives the squash&quot; check rejects it as bot-signoff, a failure only the author can clear. The reviewer posts its findings with the proposed fix as a suggestion or patch block in the comment, and the author decides what to change; each withheld push is recorded in the audit log. On, Hive also answers review-bot threads on those PRs, again with suggestions rather than commits. Hive's own agents' PRs are fixed either way. &quot;Review every PR&quot; never turns this on by itself. Owner only.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.contributor_prs && rv.contributor_prs.base_sync ? 'on' : ''}" data-action="toggleContributorPRBaseSync"></div>
            <span class="config-toggle-label">Sync lane-authored contributor fork PRs with base ${settingHelpMark('review-swarm', 'configuration', 'Sync lane-authored contributor fork PRs with base', `OFF by default. Owner gate for review.contributor_prs.base_sync. When a Hive-authored lane PR lives on a contributor fork, is behind or dirty, and has &quot;allow edits by maintainers&quot; enabled, Hive may call GitHub&apos;s update-branch API. Clean BEHIND PRs get a GitHub-authored merge commit; DIRTY PRs fall back to the base-moved repair note and kick. Requires the agent mode that permits update-branch (ISSUES_PRS_MERGE).`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.own_threads && rv.own_threads.resolve_fixed_blocking ? 'on' : ''}" data-action="toggleOwnThreadsResolveFixedBlocking"></div>
            <span class="config-toggle-label">Resolve Hive&apos;s own fixed blocking notes ${yamlHint('review.own_threads.resolve_fixed_blocking')} ${settingHelpMark('review-bot-threads', 'resolve-fixed-blocking', 'Resolve Hive&apos;s own fixed blocking notes', `OFF by default. Owner only. On a base that requires conversation resolution, Hive also resolves its own medium, high or critical review note once GitHub marks the thread outdated, nobody but Hive and the PR author replied, and Hive&apos;s review of the current head, asked for after the thread&apos;s last comment, approved. While this is on, every review is also told to re-check Hive&apos;s open blocking notes and to report one that still holds, and only a review asked while it was on counts: after turning it on, or after Hive restarts, a PR needs a new review before its notes are resolved. Security, unmatched and unmarked notes are never resolved this way.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${am.require_current_base_default ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="auto-merge" data-key="require_current_base_default"></div>
            <span class="config-toggle-label">Merge only on current base ${yamlHint('auto_merge.require_current_base_default')} ${settingHelpMark('operator-reference/README', 'app-self-merge-sweep-auto_merge', 'Merge only on current base', `OFF by default. Before auto-merging in any lane, require the PR head to contain the current base tip; a green head tested on an older base is updated with GitHub update-branch and merges once CI is green on the new head. Costs one compare call per merge candidate. Per-repo overrides live on the repo card.`)}</span>
          </div>
          <div class="config-toggle mt-4">
            <div class="config-toggle-switch ${rv.post_comments ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="post_comments"></div>
            <span class="config-toggle-label">Post review comments ${yamlHint('review.post_comments')} ${settingHelpMark('review-swarm', 'configuration', 'Post review comments', `OFF by default. Reviewers publish their verdict as a PR comment through the hive-review relay, in addition to returning it to the merge queue. Off, the verdict stays internal, which on a hive without auto-merge means nobody reads it. Turn this on so a review reaches the human who has to decide.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.acknowledge_no_findings ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="acknowledge_no_findings"></div>
            <span class="config-toggle-label">Comment even when there are no findings ${yamlHint('review.acknowledge_no_findings')} ${settingHelpMark('review-swarm', 'configuration', 'Comment even when there are no findings', `A reviewer with nothing useful to say stays silent by default, which keeps PRs uncluttered but is indistinguishable from a reviewer that never ran. Turn this on to have a clean review leave one short line recording that it reviewed and found nothing, so review coverage is visible on the PR itself. The acknowledgement is capped at a single line &mdash; it is evidence, not a report. Requires &quot;post review comments&quot;.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.confidence_score ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="confidence_score"></div>
            <span class="config-toggle-label">Show a mergeability confidence score ${yamlHint('review.confidence_score')} ${settingHelpMark('review-swarm', 'configuration', 'Show a mergeability confidence score', `Appends one line to each review comment: <b>Confidence: 4/5</b> (safe) &mdash; 1 medium finding. The score is derived from the verdicts and finding severities the perspectives reported, never asked of the model, so it means the same thing on every PR: 4&ndash;5 safe, 1&ndash;3 needs attention, 0 do not merge. Always recorded in the verdict artifact; this only controls whether the comment shows it.`)}</span>
          </div>
          <div class="config-toggle" style="margin-top:10px">
            <div class="config-toggle-switch ${rv.priority_labels ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="priority_labels"></div>
            <span class="config-toggle-label">Label PRs with their review-queue priority ${yamlHint('review.priority_labels')} ${settingHelpMark('review-swarm', 'configuration', 'Label PRs with their review-queue priority', `OFF by default. Mirrors each open PR's place in the review queue (GET /api/review/queue) onto exactly one of review-priority/high, review-priority/normal or review-priority/low - high for fixes, normal for refactors, docs and unclassified PRs, low for test-only PRs - so the order shows up in plain GitHub searches. Applied by the hive from the computed rank, never by the PR's author, on contributor PRs too. The labels are never created: create them in each repo first; a repo without them is skipped.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${(rv.require_labels && rv.require_labels.length) ? 'on' : ''}" data-action="toggleReviewRequireLabels"></div>
            <span class="config-toggle-label">Only review labelled PRs ${yamlHint('review.require_labels[]')} ${settingHelpMark('review-swarm', 'configuration', 'Only review labelled PRs', `OFF by default: every open PR is reviewable. ON: the hive reviews a PR only when it carries at least one of the labels below (case-insensitive exact match), the PR-side counterpart of the issue approval gate (project.issue_filter.require_labels). Enforced server-side: unlabelled PRs never appear in a reviewer kick or the review dispatch, and the hive-review relay refuses to post on one, so a prompt cannot bypass it. The labels are never created: use a label the repo already maintains. Exempt and hold labels still exclude a PR that also carries an approval label.`)}</span>
          </div>
          <div class="config-field" id="rv-require-labels-field" ${(rv.require_labels && rv.require_labels.length) ? '' : 'hidden'}>
            <label>Review approval labels (comma-separated) ${settingHelpMark('review-swarm', 'configuration', 'Review approval labels', `The labels that admit a PR to review when "Only review labelled PRs" is on, comma-separated; a PR needs at least one of them (case-insensitive exact match). Saved as review.require_labels; clearing the list or switching the toggle off disables the gate.`)}</label>
            <input type="text" id="rv-require-labels" value="${esc((rv.require_labels || []).join(', '))}" placeholder="e.g. hive-review" spellcheck="false" data-change-action="markDirtyReviewRequireLabels" data-arg-types="w">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Fixer agent ${yamlHint('review.fixer_agent')} ${settingHelpMark('review-swarm', 'configuration', 'Fixer agent', `The agent kicked to address reviewer findings before re-review. Use the agent ID (the key in the roster, not its display name). Blank falls back to the PR's authoring agent, then scanner.`)}</label>
            <input type="text" value="${esc(rv.fixer_agent || '')}" placeholder="scanner (default)" data-change-action="markDirty" data-arg0="review" data-arg1="fixer_agent" data-arg-types="s,s,w">
          </div>
          <div class="config-field mt-3">
            <label>Fallback fixer agents (comma-separated) ${yamlHint('review.fixer_fallback_agents[]')} ${settingHelpMark('review-swarm', 'configuration', 'Fallback fixer agents', `Ordered agent IDs to try when the primary fixer cannot accept kicks. The first available fallback receives the repair without interrupting another turn. An empty list disables fallback routing.`)}</label>
            <input type="text" value="${esc((rv.fixer_fallback_agents || []).join(', '))}" placeholder="e.g. fixer, scanner-2" spellcheck="false" data-change-action="markDirtyReviewFixerFallbackAgents" data-arg-types="w">
          </div>
          <div class="config-field mt-3">
            <label>Undeliverable kicks before fallback ${yamlHint('review.fixer_fallback_after_undeliverable')} ${settingHelpMark('review-swarm', 'configuration', 'Undeliverable kicks before fallback', `Consecutive undeliverable kicks before trying a fallback. 0 uses the default of 3. After at least one refusal, a fixer whose transcript exceeds its busy_no_activity_threshold can yield earlier. Requires a non-empty fallback agent list.`)}</label>
            <input type="number" min="0" step="1" value="${esc(String(rv.fixer_fallback_after_undeliverable || ''))}" placeholder="3 (default)" data-change-action="markDirty" data-arg0="review" data-arg1="fixer_fallback_after_undeliverable" data-arg-types="s,s,N">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Human decision label ${yamlHint('review.human_decision_label')} ${settingHelpMark('review-swarm', 'configuration', 'Human decision label', `An EXISTING repo label applied when the review swarm holds a PR for a human, so those PRs can be filtered from the list. There is no fleet-wide default and no standard name &mdash; use whatever the governed repos already maintain (this fleet's bluefin spoke uses 3-human-queue). The label is never created: if it is blank, misspelled, or absent from a repo, labeling is skipped there and the review comment's in-body marker still carries the signal.`)}</label>
            <input type="text" value="${esc(rv.human_decision_label || '')}" placeholder="(none) — must already exist in the repo" data-change-action="markDirty" data-arg0="review" data-arg1="human_decision_label" data-arg-types="s,s,w">
          </div>
          <div class="config-field">
            <label>Hive-authored decision questions ${yamlHint('review.self_authored_decision_policy')} ${settingHelpMark('review-swarm', 'configuration', 'Hive-authored decision questions', `resolve (default): decision questions on Hive-authored PRs are treated as advisory and the aggregate can approve, unless they match a risk class (permissions/credentials, security, sensitive paths, data loss/irreversible, merge/trust policy, external side effects, licensing/legal, unverifiable) or carry the hive-decision-risk: high marker, which always escalate. escalate: every decision marker parks the PR for a person.`)}</label>
            <select data-change-action="markDirty" data-arg0="review" data-arg1="self_authored_decision_policy" data-arg-types="s,s,v">${['resolve', 'escalate'].map(v => `<option value="${v}"${((rv.self_authored_decision_policy || 'resolve') === v) ? ' selected' : ''}>${v}</option>`).join('')}</select>
          </div>
          <div class="config-field-row mt-4">
            <div class="config-field"><label>Max reviews per head ${yamlHint('review.max_reviews_per_head')} ${settingHelpMark('review-swarm', 'configuration', 'Max reviews per head', `Caps how many top-level hive reviews one PR head may receive before the relay refuses more (revisions and thread replies excepted). 0 or empty derives the cap: 1 with combined perspectives, one per perspective otherwise. A negative value disables the backstop.`)}</label><input type="number" step="1" value="${esc(String(rv.max_reviews_per_head || ''))}" placeholder="0 — derived" data-change-action="markDirty" data-arg0="review" data-arg1="max_reviews_per_head" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Re-review verdicts before ${yamlHint('review.revise_verdicts_before')} ${settingHelpMark('review-swarm', 'configuration', 'Re-review verdicts before', `RFC 3339 instant, e.g. 2026-09-19T14:00:00Z. PRs in the revise repos whose verdict was recorded before it are reviewed once more even though the head has not moved, for when the reviewer itself was wrong. Each PR is revisited at most once per bump. The revise repo list (review.revise_repos) is yaml-only. Empty clears it.`)}</label><input type="text" value="${esc(rv.revise_verdicts_before || '')}" placeholder="not set" spellcheck="false" data-change-action="markDirty" data-arg0="review" data-arg1="revise_verdicts_before" data-arg-types="s,s,w"></div>
          </div>
          ${renderReviewerAutoscale(rv)}
          <div class="config-subgroup mt-4">Scanner lane ${settingHelpMark('review-swarm', 'scanner-autoscale-scannerautoscale', 'Scanner lane', `The scanner lane's own autoscaler, beside the reviewer lane's. It reuses the same controller, guard order and drain semantics, with unclaimed actionable issues as its backlog. Off by default; the two lanes must scale different agents.`)}</div>
          ${renderScannerAutoscale((_configState.data || {}).scanner)}
          ${renderDedupeFindings((_configState.data || {}).scanner)}
          <div class="config-subgroup">Dispatch</div>
          <div class="config-field-row">
            <div class="config-field"><label>Webhook-triggered dispatch ${yamlHint('review.event_driven')} ${settingHelpMark('review-swarm', 'configuration', 'Webhook-triggered dispatch', `Lets pull_request webhooks start a review early instead of waiting for the next governor cycle. auto (the default) is on exactly when this hive receives signed GitHub webhooks. Always off while the review swarm itself is off (require approval and fan-out).`)}</label><select data-change-action="markDirty" data-arg0="review" data-arg1="event_driven_mode" data-arg-types="s,s,v">${['auto', 'on', 'off'].map(v => `<option value="${v}"${(rv.event_driven === true ? 'on' : rv.event_driven === false ? 'off' : 'auto') === v ? ' selected' : ''}>${v}</option>`).join('')}</select></div>
            <div class="config-field"><label>Webhook debounce (s) ${yamlHint('review.event_debounce_s')} ${settingHelpMark('review-swarm', 'configuration', 'Webhook debounce', `Per-PR quiet period before a webhook-triggered review fires, so a burst of pushes yields one review (default 90 seconds, at most 3600). 0 uses the default.`)}</label><input type="number" min="0" max="3600" step="1" value="${esc(String(rv.event_debounce_s || ''))}" placeholder="90" data-change-action="markDirty" data-arg0="review" data-arg1="event_debounce_s" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Pending review TTL ${yamlHint('review.pending_ttl')} ${settingHelpMark('review-swarm', 'configuration', 'Pending review TTL', `How long a dispatched review may go without a verdict before it expires and its perspectives are asked again (default 45m). A reviewer turn that dies posts no verdict; without expiry the PR would look covered until the next push. Go duration; empty or 0 uses the default and a negative value disables expiry.`)}</label><input type="text" value="${esc(rv.pending_ttl || '')}" placeholder="45m0s" spellcheck="false" data-change-action="markDirty" data-arg0="review" data-arg1="pending_ttl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Max re-dispatches ${yamlHint('review.max_redispatch')} ${settingHelpMark('review-swarm', 'configuration', 'Max re-dispatches', `How many times one PR head's pending reviews may expire before the planner stops re-kicking and holds the PR for a human (default 3). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(rv.max_redispatch || ''))}" placeholder="3" data-change-action="markDirty" data-arg0="review" data-arg1="max_redispatch" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Max head retries ${yamlHint('review.head_max_retries')} ${settingHelpMark('review-swarm', 'configuration', 'Max head retries', `With agents.<name>.review_heads, how many times one head's review of a perspective may be re-sent when it posts no verdict. 0 uses Max re-dispatches.`)}</label><input type="number" min="0" step="1" value="${esc(String(rv.head_max_retries || ''))}" placeholder="0" data-change-action="markDirty" data-arg0="review" data-arg1="head_max_retries" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Spare slots on CI-pending heads ${yamlHint('review.spare_ci_pending')} ${settingHelpMark('review-swarm', 'configuration', 'Spare slots on CI-pending heads', `Whether a reviewer slot nothing else wanted this cycle goes to a PR whose CI is still running, the head most likely to be pushed again. never (the default) leaves those heads until their CI settles, then reviews them in the normal order; ClankeR reviewers are not offered them either. always spends the slot: a faster first verdict. when headroom above spends it only while the lowest provider headroom (the usage gauge) is above the percentage; with no headroom reading the slot stays idle.`)}</label><select id="rv-spare-ci-pending-mode" data-change-action="markDirtyReviewSpareCIPending">${['never', 'always', 'when_headroom_above'].map(v => `<option value="${v}"${reviewSpareCIPendingParts(rv.spare_ci_pending).mode === v ? ' selected' : ''}>${v === 'when_headroom_above' ? 'when headroom above' : v}</option>`).join('')}</select></div>
            <div class="config-field" id="rv-spare-ci-pending-pct-field" ${reviewSpareCIPendingParts(rv.spare_ci_pending).mode === 'when_headroom_above' ? '' : 'hidden'}><label>Headroom above (%) ${settingHelpMark('review-swarm', 'configuration', 'Headroom above', `With when headroom above: the lowest provider headroom percentage, 0 to 100, a CI-pending head needs before it may take a spare slot. Equal to it is not above. Blank uses 20.`)}</label><input type="number" id="rv-spare-ci-pending-pct" min="0" max="100" step="1" value="${esc(reviewSpareCIPendingParts(rv.spare_ci_pending).pct)}" placeholder="20" data-change-action="markDirtyReviewSpareCIPending"></div>
            <div class="config-field"><label>Longest wait for checks ${yamlHint('review.checks_max_wait')} ${settingHelpMark('review-swarm', 'configuration', 'Longest wait for checks', `How long a review waits for checks that are running, missing or unreadable. After that the head is reviewed anyway and the queue says why. Go duration; empty or 0 uses the default (2h), a negative value never gives up.`)}</label><input type="text" data-ux-tier="advanced" value="${esc(rv.checks_max_wait || '')}" placeholder="2h" spellcheck="false" data-change-action="markDirty" data-arg0="review" data-arg1="checks_max_wait" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Wait for a first check ${yamlHint('review.no_checks_wait')} ${settingHelpMark('review-swarm', 'configuration', 'Wait for a first check', `How long a head with no check at all waits for one to appear, so a push is not reviewed before CI has registered its checks. A repository without CI is reviewed after this. Go duration; empty or 0 uses the default (10m), a negative value does not wait.`)}</label><input type="text" data-ux-tier="advanced" value="${esc(rv.no_checks_wait || '')}" placeholder="10m" spellcheck="false" data-change-action="markDirty" data-arg0="review" data-arg1="no_checks_wait" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-subgroup">Out-of-scope findings</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rv.out_of_scope_backlog_disabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="review" data-key="out_of_scope_backlog_disabled"></div>
            <span class="config-toggle-label">Do not file out-of-scope findings as issues ${yamlHint('review.out_of_scope_backlog_disabled')} ${settingHelpMark('review-swarm', 'configuration', 'Do not file out-of-scope findings as issues', `OFF by default, so cited findings outside a PR's scope are filed as follow-up issues and the review can stay narrow without losing real adjacent defects. Turn this on to opt out.`)}</span>
          </div>
          <div class="config-field mt-4">
            <label>Max out-of-scope issues per review ${yamlHint('review.max_out_of_scope_backlog_issues')} ${settingHelpMark('review-swarm', 'configuration', 'Max out-of-scope issues per review', `Caps how many follow-up issues one PR review may file (default 3). 0 or empty uses the default.`)}</label>
            <input type="number" min="0" step="1" value="${esc(String(rv.max_out_of_scope_backlog_issues || ''))}" placeholder="3" data-change-action="markDirty" data-arg0="review" data-arg1="max_out_of_scope_backlog_issues" data-arg-types="s,s,N">
          </div>
          ${renderReviewSeverityBacklog(rv)}
          <div class="config-subgroup">External review bots ${settingHelpMark('review-bot-threads', '', 'External review bots', `Effective classification.review_bots settings from hive.yaml, falling back to hive-project.yaml. Listed logins grant agents the right to address and resolve those accounts&apos; threads; changing this trust boundary requires a config-file edit. This is separate from the review swarm gate.`)}</div>
          <div id="review-bots-settings" class="fs-sm">
            ${!rb ? '<p>Review-bot settings unavailable from this server.</p>' : rb.load_error ? `<p>Unable to load review-bot settings: ${esc(rb.load_error)}</p>` : `
              <p>Status: ${rb.enabled ? 'Enabled' : 'Disabled (no bot logins configured)'}</p>
              <p>Bot logins (read-only): ${rbLogins.length ? rbLogins.map(login => `<code>${esc(login)}</code>`).join(', ') : 'None'}</p>
              <p>Max attempts per thread: ${esc(String(rb.max_attempts_per_thread))}</p>
              <p>Resolve after fix: ${rb.resolve_after_fix ? 'Yes' : 'No — leave open for a human'}</p>
            `}
          </div>
          ${rb && !rb.load_error ? `<div class="config-field mt-3" id="review-bots-min-priority-field">
            <label>Minimum bot-finding priority ${settingHelpMark('review-bot-threads', '', 'Minimum bot-finding priority', `Which review-bot threads are routed to an agent. With P1, threads whose first comment carries a P0 or P1 badge (e.g. Codex&apos;s ![P1 Badge]) are routed to the agent that opened the PR; P2/P3 threads are left open for a human and are not auto-resolved. P0 is most urgent. Threads in an unknown or badge-less format (Copilot, CodeRabbit) are always routed, so a new bot cannot silently hide findings. All routes every thread. Saved to hive.yaml&apos;s classification.review_bots.min_priority, which overrides hive-project.yaml&apos;s threshold without touching its logins.`)}</label>
            <select id="review-bots-min-priority" data-change-action="markDirtyReviewBotsMinPriority" data-arg-types="v">
              ${['all', 'P0', 'P1', 'P2', 'P3'].map(p => `<option value="${p}"${(rb.min_priority || 'all') === p ? ' selected' : ''}>${p === 'all' ? 'All findings' : p + (p === 'P0' ? ' only' : ' and above')}</option>`).join('')}
            </select>
          </div>` : ''}
          <div class="config-subgroup" style="margin-top:14px">Effectiveness ${settingHelpMark('review-swarm', 'measuring-effectiveness', 'Effectiveness', `Does reviewing PRs actually shrink the queue? Every eval cycle the hive records each open PR it sees and, when it later leaves the queue, whether it merged or closed. PRs the hive reviewed before their outcome are compared against the ones it did not (the control group) on merge rate and median time to merge. Verdict counts alone cannot answer this; the comparison can.`)}</div>
          <div class="config-field">
            <button class="hv-btn btn-secondary btn" data-action="loadReviewOutcomes">Load 30-day outcomes</button>
            <div id="review-outcomes-summary" style="font-size:0.72rem;color:var(--muted);margin-top:var(--sp-3)"></div>
          </div>
        </div>
        ${renderExternalVerdictsSection(rv, rvCanEdit)}
        <div class="settings-subsection">
          <div class="settings-subsection-title">Reviewer-stated rules ${yamlHint('review_feedback.rules')} ${settingHelpMark('settings', 'features', 'Reviewer-stated rules', `When a person reviewing one of the hive's own PRs states a rule or a source of truth, the hive records it in its knowledge (the review-rules channel), replies on the PR with the rule id, and gives it to the authoring agent on its next run. Choose which phrases count and whose rules are recorded at once; others are queued for you.`)}</div>
          <div id="cfg-review-rules-host"><div class="fs-sm text-muted">Loading…</div></div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Stranded review feedback ${yamlHint('review_feedback.retry')} ${settingHelpMark('settings', 'features', 'Stranded review feedback', `When review feedback on one of the hive's own PRs is routed to its agent and the run ends with no push and no reply on the PR, the hive routes the same comments again after a wait that doubles each time. After the last retry it posts a needs-human note on the PR with the reason.`)}</div>
          <div id="cfg-review-retry-host"><div class="fs-sm text-muted">Loading…</div></div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Merge Recommendations ${settingHelpMark('settings', 'features', 'Merge Recommendations', `A digest of what is worth merging next, written into one issue per repository and rewritten in place each cycle. It is separate from the review gate above: the gate decides whether a PR may merge, while this only reports what already can. It never merges, approves, closes or labels anything.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${rvRec.enabled ? 'on' : ''}" id="rec-enabled-switch" data-action="gh82"></div>
            <span class="config-toggle-label">Open a &quot;what to merge next&quot; issue ${yamlHint('review.recommendations.enabled')} ${settingHelpMark('settings', 'features', 'Open a "what to merge next" issue', `For a queue nobody can read top to bottom. The hive reads every open PR it already tracks, works out which ones are genuinely mergeable right now, and writes the answer into ONE issue per repository titled &quot;🐝 Hive recommendations&quot;. That issue is rewritten in place on each cycle, so it stays current without ever sending a second notification. It recommends only &mdash; nothing is merged, approved, closed or labelled, and PRs a maintainer put on hold are left out entirely. Off by default: opening an issue in someone&apos;s repository is not something to do uninvited.`)}</span>
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Recommendations repos ${settingHelpMark('settings', 'features', 'Recommendations repos', `Comma-separated owner/repo names that get an issue, e.g. projectbluefin/common. Leave blank for every watched repository with open PRs &mdash; start with one repo to see what the issue looks like before widening it.`)}</label>
            <input type="text" id="rec-repos-input" value="${esc(rvRecRepos.join(', '))}" placeholder="(blank) — every watched repo" data-change-action="gh83">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Min mergeable PRs to open ${yamlHint('review.recommendations.min_ready_to_open')} ${settingHelpMark('settings', 'features', 'Min mergeable PRs to open', `How many ready-to-merge PRs must exist before the issue is opened the FIRST time &mdash; an issue that opens saying &quot;nothing is ready&quot; is noise. Once it exists it is kept current regardless, including when the answer becomes &quot;nothing right now&quot;, which is itself worth being able to read. 0 or empty uses the default of 1.`)}</label>
            <input type="number" min="0" step="1" id="rec-minready-input" value="${rvRec.min_ready_to_open || ''}" placeholder="1" data-change-action="gh84">
          </div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Review evidence ${settingHelpMark('settings', 'features', 'Review evidence', `Evidence bundles record what each hive review saw and decided, so a merge can be audited later.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.evidenceEnabled !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="evidenceEnabled"></div>
            <span class="config-toggle-label">Write evidence bundles ${yamlHint('evidence.enabled')} ${settingHelpMark('settings', 'features', 'Write evidence bundles', `On by default. Off stops writing review evidence bundles. Applies to the next review.`)}</span>
          </div>
          <div class="settings-subsection-title">Benchmarks ${settingHelpMark('settings', 'features', 'Benchmarks', `This hive contributes anonymized per-PR records (model, harness, sandbox runtime, outcome, time-to-merge, ACMM level) to the fleet leaderboard at hivecommons.dev/benchmarks. No logins, prompts, findings or code ever leave the hive; the hive is identified only by the hash below. Repository names are included only for public repositories.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.benchmarksPublish !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="benchmarksPublish"></div>
            <span class="config-toggle-label">Publish anonymized benchmark records ${yamlHint('benchmarks.publish')} ${settingHelpMark('settings', 'features', 'Publish benchmark records', `On by default. Off stops the hourly push to the hub and empties GET /api/benchmarks/export.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.benchmarksRepoConsent !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="benchmarksRepoConsent"></div>
            <span class="config-toggle-label">Name public repositories ${yamlHint('benchmarks.repo_consent')} ${settingHelpMark('settings', 'features', 'Name public repositories', `On by default: records for PUBLIC repositories carry the repository and org name, since that activity is already public. Off anonymizes every record. Private repositories are never named.`)}</span>
          </div>
          <div class="config-field settings-subsection-row"><label>Your hive on the leaderboard ${settingHelpMark('settings', 'features', 'Your hive on the leaderboard', `Salted SHA-256 of this hive's id (first 16 hex chars) — the only identifier that leaves the hive. Published records are keyed by it, so this is how you find your own row.`)}</label><input type="text" value="${esc(f.benchmarksHiveHash || '')}" readonly aria-readonly="true"><div class="config-help">Look this hash up in the &quot;Contributing hives&quot; table at <a href="https://hivecommons.dev/benchmarks/" target="_blank" rel="noopener">hivecommons.dev/benchmarks</a> to verify your records arrived${f.benchmarksLastPushAt ? ` &middot; last pushed ${esc(f.benchmarksLastPushAt)} (${esc(String(f.benchmarksLastPushCount || 0))} records)` : ' &middot; nothing pushed yet'}.</div></div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Review evidence signing</div>
          <div class="config-field settings-subsection-row"><label>Signing key file ${yamlHint('evidence.signing_key_file')} ${settingHelpMark('settings', 'features', 'Evidence signing key file', `Path to an Ed25519 private key used to sign bundles. Empty means bundles are written unsigned. Only the path is shown; the key is never read by this dialog.`)}</label><input type="text" value="${esc(f.evidenceSigningKeyFile || '')}" placeholder="not set (bundles unsigned)" readonly aria-readonly="true"><div class="config-help">Read-only here: signing keys are provisioned on disk and set in hive.yaml.</div></div>
        </div>
        `)}

        ${featuresSectionHtml('autonomy', `
        <div class="qa-section">
          <div class="qa-section-title">Autonomy policy ${settingHelpMark('settings', 'features', 'Autonomy policy', `Opt-in automatic ACMM level changes driven by retro evidence (<code>autonomy.*</code> in hive.yaml). Both toggles default off; the advisor otherwise only recommends and a human applies the change.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.autonomyAutoPromote ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="autonomyAutoPromote"></div>
            <span class="config-toggle-label">Auto-promote <code>autonomy.auto_promote</code> ${settingHelpMark('settings', 'features', 'Auto-promote', `When on, the hive raises its own ACMM level once the retro evidence clears the thresholds below. Off by default.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.autonomyAutoDemote ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="autonomyAutoDemote"></div>
            <span class="config-toggle-label">Auto-demote <code>autonomy.auto_demote</code> ${settingHelpMark('settings', 'features', 'Auto-demote', `When on, the hive lowers its own ACMM level after the retro pattern selected in "Demote on". Off by default.`)}</span>
          </div>
          <div class="config-field-row">
            <div class="config-field">
              <label>Promote after (clean signals) ${settingHelpMark('settings', 'features', 'Promote after', `Consecutive qualifying retro signals required before an automatic promotion (default 3). <code>autonomy.promote_after</code>`)}</label>
              <input type="number" min="1" step="1" value="${esc(String(f.autonomyPromoteAfter || 3))}" data-change-action="markDirty" data-arg0="features" data-arg1="autonomyPromoteAfter" data-arg-types="s,s,N">
            </div>
            <div class="config-field">
              <label>Cooldown (days) ${settingHelpMark('settings', 'features', 'Autonomy cooldown', `Minimum days between automatic level changes (default 7). <code>autonomy.cooldown_days</code>`)}</label>
              <input type="number" min="1" step="1" value="${esc(String(f.autonomyCooldownDays || 7))}" data-change-action="markDirty" data-arg0="features" data-arg1="autonomyCooldownDays" data-arg-types="s,s,N">
            </div>
            <div class="config-field">
              <label>Max level ${settingHelpMark('settings', 'features', 'Autonomy max level', `Highest ACMM level automatic promotion may reach (1-6, default 6; capped by the hive ceiling). <code>autonomy.max_level</code>`)}</label>
              <input type="number" min="1" max="6" step="1" value="${esc(String(f.autonomyMaxLevel || 6))}" data-change-action="markDirty" data-arg0="features" data-arg1="autonomyMaxLevel" data-arg-types="s,s,N">
            </div>
            <div class="config-field">
              <label>Demote on ${settingHelpMark('settings', 'features', 'Autonomy demote on', `Which retro pattern triggers an automatic demotion: a rolled-back run, a PR reworked after review, or either (default rollback). <code>autonomy.demote_on</code>`)}</label>
              <select data-change-action="markDirty" data-arg0="features" data-arg1="autonomyDemoteOn" data-arg-types="s,s,v">
                ${['rollback', 'rework', 'either'].map(v => `<option value="${v}"${(f.autonomyDemoteOn || 'rollback') === v ? ' selected' : ''}>${v}</option>`).join('')}
              </select>
            </div>
          </div>
          <div class="qa-note">Both toggles are opt-in; the ACMM advisor keeps recommending changes for a human to apply while they are off.</div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${planOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="planFromLabel"></div>
            <span class="config-toggle-label">Auto-plan from label ${yamlHint('planning.plan_from_label')} ${settingHelpMark('settings', 'features', 'Auto-plan from label', `When on, an actionable issue carrying the plan/epic label auto-mints an epic and requests decomposition — no per-kick review. Opt-in for safety.`)}</span>
          </div>
          <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Auto-plan issues carrying the plan/epic label — L5+ only.</p>
          <div class="config-toggle">
            <div class="config-toggle-switch ${childRoutingOn ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-section="features" data-key="childRouting"></div>
            <span class="config-toggle-label">Route plan children to workers ${yamlHint('planning.child_routing')} ${settingHelpMark('settings', 'features', 'Route plan children to workers', `When on, each eval cycle copies approved, dependency-ready agent-suitable plan children from the architect&apos;s ledger into an eligible worker&apos;s, so that worker&apos;s own claim flow can pick them up. On by default at L5+; off keeps children in the architect&apos;s ledger only.`)}</span>
          </div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Design-first planning ${settingHelpMark('settings', 'features', 'Design-first planning', `Issues with a design label get a design from the architect first; a human approves it with the approved label before it is broken down.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Design-approved label ${yamlHint('planning.design_approved_label')} ${settingHelpMark('settings', 'features', 'Design-approved label', `The label a human applies to approve a posted design. Applying a label needs triage on the repo. Empty uses ${esc(platformDefaults.planningDesignApprovedLabel || 'design-approved')}.`)}</label><input type="text" value="${esc(f.planningDesignApprovedLabel || '')}" placeholder="${esc(platformDefaults.planningDesignApprovedLabel || 'design-approved')}" data-change-action="markDirty" data-arg0="features" data-arg1="planningDesignApprovedLabel" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Max concurrent designs ${yamlHint('planning.max_concurrent_designs')} ${settingHelpMark('settings', 'features', 'Max concurrent designs', `How many designs may be posted and awaiting approval at once, so labeling a backlog does not starve the architect. 0 uses the default (${esc(String(platformDefaults.planningMaxConcurrentDesigns || 3))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.planningMaxConcurrentDesigns || ''))}" placeholder="${esc(String(platformDefaults.planningMaxConcurrentDesigns || 3))}" data-change-action="markDirty" data-arg0="features" data-arg1="planningMaxConcurrentDesigns" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Max design revisions ${yamlHint('planning.max_design_revisions')} ${settingHelpMark('settings', 'features', 'Max design revisions', `How many times the architect is asked to revise one design; past it the epic waits on a human. 0 uses the default (${esc(String(platformDefaults.planningMaxDesignRevisions || 3))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.planningMaxDesignRevisions || ''))}" placeholder="${esc(String(platformDefaults.planningMaxDesignRevisions || 3))}" data-change-action="markDirty" data-arg0="features" data-arg1="planningMaxDesignRevisions" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-help">Applies on the next planning pass. Plan and design label lists stay yaml-only.</div>
        </div>
        ${renderWritebackContainmentSection(f, platformDefaults)}
        `)}

        ${featuresSectionHtml('work-intake', `
        ${renderEventTriggersSection()}
        <div class="settings-subsection">
          <div class="settings-subsection-title">Tier classifier</div>
          <p class="config-help">Override the issue-title keywords that map work to Simple or Complex tiers. Empty lists keep the built-in defaults.</p>
          <div class="config-field-row">
            <div class="config-field"><label>Simple keywords ${yamlHint('classifier.simple_keywords[]')} ${settingHelpMark('settings', 'features', 'Simple keywords', `Title substrings that classify an issue as Tier Simple. Leave empty to keep the built-in default set.`)}</label><textarea rows="4" data-change-action="markClassifierList" data-arg0="simple_keywords" data-arg-types="s,v">${esc((cls.simple_keywords || []).join('\n'))}</textarea><div class="config-help">Effective defaults: ${esc((cls.simpleKeywords || []).join(', ') || 'none')}</div></div>
            <div class="config-field"><label>Complex signals ${yamlHint('classifier.complex_signals[]')} ${settingHelpMark('settings', 'features', 'Complex signals', `Title substrings that classify an issue as Tier Complex. Leave empty to keep the built-in default set.`)}</label><textarea rows="4" data-change-action="markClassifierList" data-arg0="complex_signals" data-arg-types="s,v">${esc((cls.complex_signals || []).join('\n'))}</textarea><div class="config-help">Effective defaults: ${esc((cls.complexSignals || []).join(', ') || 'none')}</div></div>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.claimsEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="claimsEnabled"></div>
            <span class="config-toggle-label">Issue claims ${settingHelpMark('settings', 'features', 'Issue claims', `OFF by default. When on, the hub recognises a claim on an issue itself (a hive:claim marker comment, or an assignee) and withholds the issue from contributors and kick prompts while the claim is live; claims expire on their own after the TTL (default 4h). Relay agents post a claim comment when they take a lease, at tiers that may write issue comments; below that the claim is recorded on the lease only. Covers the window before a PR exists that the PR claim ledger cannot see; see src/docs/contributor-relay.md.`)}</span>
          </div>
          ${renderClaimsTTLFields(f)}
          <div class="config-toggle mt-3">
            <div class="config-toggle-switch ${f.claimsComment !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="claimsComment"></div>
            <span class="config-toggle-label">Post claim comments ${yamlHint('governor.claims.comment')} ${settingHelpMark('settings', 'features', 'Post claim comments', `On by default when claims are enabled. Posts the claim, takeover and release comments on the GitHub issue. Off keeps claims in the ledger only.`)} <span class="text-muted">— requires restart.</span></span>
          </div>
          <div class="config-toggle mt-3">
            <div class="config-toggle-switch ${f.claimsLabel !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="claimsLabel"></div>
            <span class="config-toggle-label">Apply claim labels ${yamlHint('governor.claims.label')} ${settingHelpMark('settings', 'features', 'Apply claim labels', `On by default when claims are enabled. Adds and removes the claimed and preempted labels on the GitHub issue as claims change hands.`)} <span class="text-muted">— requires restart.</span></span>
          </div>
          <div class="config-field mt-3">
            <label>Escalate after claims ${yamlHint('governor.claims.escalate_after_claims')} ${settingHelpMark('settings', 'features', 'Escalate after claims', `How many claims one agent may make on an issue with nothing moving in between (no linked PR, referencing commit, label or assignee change, or close/reopen) before the next is refused and the issue is labelled needs-human with one summary comment. 0 uses the default; a negative number turns the gate off.`)}</label>
            <input type="number" step="1" value="${f.claimsEscalateAfterClaims ? esc(String(f.claimsEscalateAfterClaims)) : ''}" placeholder="${esc(String(f.claimsEscalateAfterDefault || 2))}" data-change-action="markDirty" data-arg0="features" data-arg1="claimsEscalateAfterClaims" data-arg-types="s,s,N">
            <div class="config-help">0 uses the default (${esc(String(f.claimsEscalateAfterDefault || 2))}); -1 turns the gate off. Requires restart.</div>
          </div>
          <div class="config-field mt-3">
            <label>Never-claim labels ${yamlHint('governor.claims.never_claim_labels')} ${settingHelpMark('settings', 'features', 'Never-claim labels', `Issues wearing any of these labels (case-insensitive, comma-separated) are never claimed by agents or people and never derive a claimed or in-progress stage: umbrella issues such as epics stay at their tracking stage while their children carry the work. Blank uses the default; "none" turns the gate off.`)}</label>
            <input type="text" value="${esc(f.claimsNeverClaimLabels || '')}" placeholder="${esc(f.claimsNeverClaimDefault || 'epic')}" data-change-action="markDirty" data-arg0="features" data-arg1="claimsNeverClaimLabels" data-arg-types="s,s,s">
            <div class="config-help">Blank uses the default (${esc(f.claimsNeverClaimDefault || 'epic')}); "none" turns the gate off. Applies immediately.</div>
          </div>
          <div class="config-field mt-3">
            <label>Release after no work ${yamlHint('governor.claims.no_evidence_release_s')} ${settingHelpMark('settings', 'features', 'Release after no work', `How long any claimant — a relay contributor, one of this hive's agents, or a person — may hold an issue with no pull request, commit or comment of their own on it. After that the claim is released and the task is taken back, so another worker can have the issue. Raise it when workers need longer before their first push.`)}</label>
            <input type="text" data-ux-tier="advanced" value="${esc(f.claimsNoEvidenceRelease || '')}" placeholder="${esc(f.claimsNoEvidenceDefault || '30m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="claimsNoEvidenceRelease" data-arg-types="s,s,s">
            <div class="config-help">A duration such as 45m, from 5m to 24h. Blank uses the default (${esc(f.claimsNoEvidenceDefault || '30m0s')}); "off" turns the rule off. Applies immediately, also to claims already held.</div>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Issue lifecycle ${settingHelpMark('settings', 'features', 'Issue lifecycle', `When a PR that fixes an issue merges, Hive posts a close marker and closes the fixed issue as completed itself, because GitHub only auto-closes keyword-linked PRs that target the repository default branch.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.issuesCloseOnMerge !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="issuesCloseOnMerge"></div>
            <span class="config-toggle-label">Close issues on merge ${yamlHint('issues.close_on_merge')} ${settingHelpMark('settings', 'features', 'Close issues on merge', `On by default. Closes an issue as completed once the PR that fixes it merges, even when that PR targets a non-default branch.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.issuesReporterConfirmation ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="issuesReporterConfirmation"></div>
            <span class="config-toggle-label">Require reporter confirmation ${yamlHint('issues.reporter_confirmation')} ${settingHelpMark('settings', 'features', 'Require reporter confirmation', `Off by default. Restores the legacy gate where human-filed bug issues wait for reporter verification before closing. To hold a single issue instead, add the hive: needs-confirmation marker to it.`)}</span>
          </div>
          <div class="config-field-row settings-subsection-row">
            <div class="config-field"><label>Ledger sweep interval ${yamlHint('issues.close_on_merge_interval')} ${settingHelpMark('settings', 'features', 'Close-on-merge sweep interval', `How often the close-on-merge sweep walks the whole claim ledger (default 10m). Between sweeps only claims whose PR merged since the last sweep are checked. HIVE_CLOSE_ON_MERGE_INTERVAL overrides it.`)}</label><input type="text" value="${esc(f.issuesCloseOnMergeInterval || '')}" placeholder="${esc(issuesDefaults.issuesCloseOnMergeInterval || '10m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="issuesCloseOnMergeInterval" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Backfill interval ${yamlHint('issues.close_on_merge_backfill_interval')} ${settingHelpMark('settings', 'features', 'Close-on-merge backfill interval', `How often merged PRs are backfilled for issues the incremental sweep missed (default 1h).`)}</label><input type="text" value="${esc(f.issuesCloseOnMergeBackfillInterval || '')}" placeholder="${esc(issuesDefaults.issuesCloseOnMergeBackfillInterval || '1h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="issuesCloseOnMergeBackfillInterval" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Settled recheck ${yamlHint('issues.close_on_merge_recheck')} ${settingHelpMark('settings', 'features', 'Close-on-merge recheck', `How long a claim with a settled close-on-merge verdict is skipped before it is re-verified once (default 24h). HIVE_CLOSE_ON_MERGE_RECHECK overrides it.`)}</label><input type="text" value="${esc(f.issuesCloseOnMergeRecheck || '')}" placeholder="${esc(issuesDefaults.issuesCloseOnMergeRecheck || '24h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="issuesCloseOnMergeRecheck" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-help">Go durations; empty uses the default. Applies on the next sweep.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Duplicate PR sweep ${settingHelpMark('settings', 'features', 'Duplicate PR sweep', `Finds open PRs that change the same files and suggests which one to keep. It never closes, labels, approves or merges anything: the result is a suggestion a human acts on.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.duplicateSweepEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="duplicateSweepEnabled"></div>
            <span class="config-toggle-label">Duplicate sweep enabled ${yamlHint('duplicate_sweep.enabled')} ${settingHelpMark('settings', 'features', 'Duplicate sweep enabled', `Turns the sweep on in report-only mode. Off by default.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.duplicateSweepPostComments ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="duplicateSweepPostComments"></div>
            <span class="config-toggle-label">Post suggestion comments ${yamlHint('duplicate_sweep.post_comments')} ${settingHelpMark('settings', 'features', 'Post suggestion comments', `Additionally authorizes the suggestion comment on the PRs. Has no effect unless the sweep itself is enabled.`)}</span>
          </div>
          <div class="config-field-row settings-subsection-row">
            <div class="config-field"><label>Max comments per pass ${yamlHint('duplicate_sweep.max_comments')} ${settingHelpMark('settings', 'features', 'Duplicate sweep max comments', `Caps comments written per pass. 0 uses the default (${esc(String(dupSweepDefaults.duplicateSweepMaxComments || 5))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.duplicateSweepMaxComments || ''))}" placeholder="${esc(String(dupSweepDefaults.duplicateSweepMaxComments || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="duplicateSweepMaxComments" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Max PRs per repo ${yamlHint('duplicate_sweep.max_prs_per_repo')} ${settingHelpMark('settings', 'features', 'Duplicate sweep max PRs per repo', `How many open PRs are fingerprinted per repo per pass, the sweep's API budget. 0 uses the default (${esc(String(dupSweepDefaults.duplicateSweepMaxPRsPerRepo || 100))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.duplicateSweepMaxPRsPerRepo || ''))}" placeholder="${esc(String(dupSweepDefaults.duplicateSweepMaxPRsPerRepo || 100))}" data-change-action="markDirty" data-arg0="features" data-arg1="duplicateSweepMaxPRsPerRepo" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-help">0 = default. Applies on the next pass. Extra bot logins stay yaml-only.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Good first issue curation ${settingHelpMark('settings', 'features', 'Good first issue curation', `Advertises a few open, unclaimed issues to new contributors who bring their own coding agent: hive scores the issue, applies GitHub's canonical good first issue and help wanted labels, and leaves one welcome comment linking this hive's contributor relay. Not a hold: if a hive agent starts the issue first the label comes off and the comment is marked superseded.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.goodFirstIssueEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="goodFirstIssueEnabled"></div>
            <span class="config-toggle-label">Curate good first issues ${yamlHint('good_first_issue.enabled')} ${settingHelpMark('settings', 'features', 'Curate good first issues', `On by default; turn off to opt out. Needs dashboard.public_url (or a hub-assigned dashboard URL) so the welcome comment can link this hive's relay page; without one the sweep logs gfi skip reason=no-public-url and does nothing. Not a hold: a hive agent starting a labelled issue removes the label and marks the comment superseded.`)}</span>
          </div>
          <div class="config-field-row settings-subsection-row">
            <div class="config-field"><label>Max labelled per repo ${yamlHint('good_first_issue.max_per_repo')} ${settingHelpMark('settings', 'features', 'Good first issue max per repo', `How many issues may wear the label in one repository at once, counting ones a maintainer labelled by hand. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMaxPerRepo || 5))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMaxPerRepo || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMaxPerRepo || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMaxPerRepo" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Max new per sweep ${yamlHint('good_first_issue.max_per_sweep')} ${settingHelpMark('settings', 'features', 'Good first issue max per sweep', `How many issues one pass may label per repository, so a sweep never floods a tracker with welcome comments. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMaxPerSweep || 2))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMaxPerSweep || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMaxPerSweep || 2))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMaxPerSweep" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Minimum issue age ${yamlHint('good_first_issue.min_age')} ${settingHelpMark('settings', 'features', 'Good first issue minimum age', `How old an issue must be before hive advertises it, so it never races a reporter who is still editing or about to fix it. Empty uses the default (${esc(gfiDefaults.goodFirstIssueMinAge || '1h0m0s')}).`)}</label><input type="text" value="${esc(f.goodFirstIssueMinAge || '')}" placeholder="${esc(gfiDefaults.goodFirstIssueMinAge || '1h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMinAge" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Sweep interval ${yamlHint('good_first_issue.interval')} ${settingHelpMark('settings', 'features', 'Good first issue sweep interval', `How often the curation pass runs over the last enumeration. Empty uses the default (${esc(gfiDefaults.goodFirstIssueInterval || '15m0s')}).`)}</label><input type="text" value="${esc(f.goodFirstIssueInterval || '')}" placeholder="${esc(gfiDefaults.goodFirstIssueInterval || '15m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueInterval" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-subgroup">Scorer tuning</div>
          <div class="config-field-row settings-subsection-row">
            <div class="config-field"><label>Minimum body length ${yamlHint('good_first_issue.min_body_chars')} ${settingHelpMark('settings', 'features', 'Good first issue minimum body length', `Shortest issue body, in characters, the scorer accepts: a one-line issue rarely says enough for a newcomer to start. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMinBodyChars || 80))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMinBodyChars || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMinBodyChars || 80))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMinBodyChars" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Maximum body length ${yamlHint('good_first_issue.max_body_chars')} ${settingHelpMark('settings', 'features', 'Good first issue maximum body length', `Longest issue body, in characters, the scorer accepts: a very long issue is usually a design discussion rather than a first task. Must not be below the minimum. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMaxBodyChars || 4000))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMaxBodyChars || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMaxBodyChars || 4000))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMaxBodyChars" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Maximum packages mentioned ${yamlHint('good_first_issue.max_packages')} ${settingHelpMark('settings', 'features', 'Good first issue maximum packages', `How many source directories an issue may mention before it counts as too wide for a first contribution. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMaxPackages || 2))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMaxPackages || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMaxPackages || 2))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMaxPackages" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Minimum score ${yamlHint('good_first_issue.min_score')} ${settingHelpMark('settings', 'features', 'Good first issue minimum score', `How many positive signals (size labels, kind/bug, help wanted, clear steps or acceptance criteria) an issue needs before it is advertised. 0 uses the default (${esc(String(gfiDefaults.goodFirstIssueMinScore || 2))}).`)}</label><input type="number" min="0" step="1" value="${esc(String(f.goodFirstIssueMinScore || ''))}" placeholder="${esc(String(gfiDefaults.goodFirstIssueMinScore || 2))}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueMinScore" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Reselect cooldown ${yamlHint('good_first_issue.reselect_cooldown')} ${settingHelpMark('settings', 'features', 'Good first issue reselect cooldown', `How long an issue hive released (because one of its own agents started it) stays out of the pool before it may be advertised again. Go duration; empty uses the default (${esc(gfiDefaults.goodFirstIssueReselectCooldown || '168h0m0s')}).`)}</label><input type="text" value="${esc(f.goodFirstIssueReselectCooldown || '')}" placeholder="${esc(gfiDefaults.goodFirstIssueReselectCooldown || '168h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueReselectCooldown" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field"><label>Contributor docs URL ${yamlHint('good_first_issue.docs_url')} ${settingHelpMark('settings', 'features', 'Good first issue docs URL', `Base URL the welcome comment links contributor docs under. Absolute http(s) URL; empty uses the default (${esc(gfiDefaults.goodFirstIssueDocsUrl || '')}).`)}</label><input type="url" value="${esc(f.goodFirstIssueDocsUrl || '')}" placeholder="${esc(gfiDefaults.goodFirstIssueDocsUrl || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueDocsUrl" data-arg-types="s,s,w"></div>
          <div class="config-field"><label>Welcome comment template ${yamlHint('good_first_issue.comment_template')} ${settingHelpMark('settings', 'features', 'Good first issue comment template', `Overrides the welcome comment. Go text/template over the issue, repo, claim URL and docs variables; it must contain {{ .Marker }} so hive can find and supersede its own comment later. A template that does not parse is rejected on save. Empty uses the built-in comment.`)}</label><textarea rows="5" placeholder="Empty uses the built-in welcome comment" data-change-action="markDirty" data-arg0="features" data-arg1="goodFirstIssueCommentTemplate" data-arg-types="s,s,v">${esc(f.goodFirstIssueCommentTemplate || '')}</textarea></div>
          <div class="config-help">${gfiStats ? `Since start: ${esc(String(gfiStats.selected || 0))} selected · ${esc(String(gfiStats.released || 0))} released to hive · ${esc(String(gfiStats.converted || 0))} claimed by contributors. ` : ''}0 or empty = default. Exclude labels and the repo list stay yaml-only.</div>
        </div>
        ${renderGovReplanSection((_configState.data || {}).replan || {})}
        ${renderGovQuestionAutocloseSection((_configState.data || {}).question_autoclose || {})}
        ${renderGovDecisionsDelegateSection((_configState.data || {}).decisions_delegate || {})}
        ${renderGovCodeScanningSection((_configState.data || {}).code_scanning || {})}

        <div class="settings-subsection">
          <div class="settings-subsection-title">Stack-carried PR recognition ${settingHelpMark('settings', 'features', 'Stack-carried PR recognition', `The consolidator's inbound half: each repository enumeration detects which open PRs a maintainer's open stack PR carries - the stack head containing the constituent's head SHA (compare API, cached and bounded), a Carries: #N or Stack: #N body line, or the stack PR's own Depends-on naming its constituents - and exposes the carry as a predicate the governor's skip rules and the runner-shutdown CI re-run read. Read-only GitHub traffic; see src/docs/labels-and-control-signals/reference.md.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.consolidatorStackPRsEnabled !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="consolidatorStackPRsEnabled"></div>
            <span class="config-toggle-label">Recognize stack-carried PRs ${yamlHint('consolidator.stack_prs.enabled')} ${settingHelpMark('settings', 'features', 'Recognize stack-carried PRs', `On by default. While an open stack PR carries a constituent, the carried-PR skip rules treat the constituent the way they treat a draft, and the runner-shutdown CI re-run leaves it to the stack. Turn off only to debug recognition; the detection is read-only.`)}</span>
          </div>
          <div class="config-help">Applies on the next enumeration.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Superseded PR grace ${settingHelpMark('settings', 'features', 'Superseded PR grace', `Timing of the superseded-PR sweep.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Supersession grace period ${yamlHint('supersession_sweep.grace_period')} ${settingHelpMark('settings', 'features', 'Supersession grace period', `How long a superseded human-authored PR stays open after the supersession notice before it may be closed automatically. Applies only when supersession_sweep.close_contributor_prs is enabled in hive.yaml; otherwise the Review Queue offers Close now and Keep open without an automatic-close countdown. Go duration; empty uses the default (${esc(platformDefaults.supersessionGracePeriod || '24h0m0s')}).`)}</label><input type="text" value="${esc(f.supersessionGracePeriod || '')}" placeholder="${esc(platformDefaults.supersessionGracePeriod || '24h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="supersessionGracePeriod" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-help">Applies on the next sweep.</div>
        </div>
        `)}

        ${featuresSectionHtml('agents', `
        <div class="config-field settings-subsection">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:var(--sp-5);flex-wrap:wrap">
            <div class="config-toggle m-0">
              <div class="config-toggle-switch ${trajOn ? 'on' : ''}" data-action="toggleTrajectoryReview" data-arg-types="t"></div>
              <span class="config-toggle-label" style="font-weight:600">Trajectory Review ${yamlHint('governor.trajectory.enabled')}</span>
            </div>
            <span style="font-family:monospace;font-size:0.72rem;padding:2px 10px;border-radius:var(--r-pill);background:color-mix(in srgb, ${trajStatusColor} 14%, transparent);border:1px solid color-mix(in srgb, ${trajStatusColor} 45%, transparent);color:${trajStatusColor}">${esc(trajStatus)}</span>
          </div>
          ${trajStatsHtml}
          <div style="font-size:var(--fs-sm);color:var(--muted);line-height:1.6;margin-top:10px">
            <p style="margin:var(--sp-0) var(--sp-0) var(--sp-4)"><strong class="text-default">Why it exists.</strong> An agent running for a long time can take a series of individually-harmless steps that add up to something its task never authorized — escaping the sandbox, evading a security scanner, splitting a credential so a scanner won't see it, escalating privileges, or chasing a goal it picked up from a repo file instead of your instruction. A per-action allow/deny check can't catch this, because no single step breaks a rule; only the <em>direction</em> of the sequence does.</p>
            <p style="margin:var(--sp-0) var(--sp-0) var(--sp-4)"><strong class="text-default">What it does.</strong> On a fixed cadence it reads each running agent's recent transcript, compares it against the task the agent was actually assigned (its last kick), and judges whether the agent is still working toward that task. If the sequence has drifted, it <strong>pauses the agent and alerts you</strong> (or, in alert-only mode, just alerts). Alerts appear in the dashboard banner, the audit log, and ntfy.</p>
            <p style="margin:var(--sp-0) var(--sp-0) var(--sp-4)"><strong class="text-default">How it works.</strong> A second, cheap model gets the assigned task plus a bounded tail of the transcript and returns a one-line JSON verdict (<code>divergent / confidence / reason</code>). It judges direction, not any single line, and defaults to "not divergent" when unsure, so ordinary work never trips it. It reads the transcript every CLI writes to, so it covers Claude, Copilot, Gemini, Goose, and inference backends alike. It <strong>fails open</strong>: if the reviewer is unreachable it returns "not divergent," so a broken reviewer never pauses a working agent.</p>
            <p class="m-0"><strong class="text-default">What it requires.</strong> One OpenAI-compatible <code>/v1/chat/completions</code> endpoint for the reviewer model — a LiteLLM gateway, a vLLM server, or an llm-d front. It uses the Governor's LiteLLM endpoint by default; set a different one below to point at a cheap local model. <strong>Until an endpoint resolves, the lane is inert even when this is on</strong> — the status chip above tells you which state you're in.</p>
          </div>
          <div style="display:grid;grid-template-columns:1fr 1fr;gap:10px;margin-top:14px">
            <div>
              <label style="font-size:0.7rem;color:var(--muted);display:block;margin-bottom:3px">Reviewer model ${yamlHint('governor.trajectory.model')} ${settingHelpMark('trajectory-review', 'configuration', 'Reviewer model', `Model id sent to the reviewer endpoint. Empty = the Governor's LiteLLM default model. A cheap-but-capable model is right; a tiny model gives weaker verdicts (fails open, so it catches less rather than false-pausing).`)}</label>
              <input type="text" value="${esc(traj.model || '')}" placeholder="${esc(trajModel || 'litellm default')}" data-change-action="saveTrajectoryField" data-arg0="model" data-arg-types="s,v" style="width:100%">
            </div>
            <div>
              <label style="font-size:0.7rem;color:var(--muted);display:block;margin-bottom:3px">Review interval (sec) ${yamlHint('governor.trajectory.interval_s')} ${settingHelpMark('trajectory-review', 'configuration', 'Review interval (sec)', `How often the lane reviews running agents. Floored by the Governor eval interval. Empty/0 = default (600s).`)}</label>
              <input type="number" min="0" value="${trajInterval || ''}" placeholder="600" data-change-action="gh42" style="width:100%">
            </div>
            <div class="config-field m-0">
              <label>Transcript lines ${yamlHint('governor.trajectory.transcript_lines')} ${settingHelpMark('trajectory-review', 'configuration', 'Transcript lines', `Caps how many trailing transcript lines are sent to the reviewer. Bounds token cost and keeps the review focused on recent behavior. Empty/0 = default (120).`)}</label>
              <input type="number" min="0" step="1" value="${traj.transcriptLines || ''}" placeholder="120" data-change-action="saveTrajectoryField" data-arg0="transcriptLines" data-arg-types="s,N">
            </div>
            <div class="config-field m-0">
              <label>Reasoning effort ${yamlHint('governor.trajectory.reasoning_effort')} ${settingHelpMark('trajectory-review', 'configuration', 'Reasoning effort', `Sent as reasoning_effort on every review. Set to none for a model that reasons by default: the verdict is one short JSON object, and reasoning spends the same token cap. Empty omits the field so the endpoint default applies.`)}</label>
              <select data-ux-tier="intermediate" data-change-action="saveTrajectoryField" data-arg0="reasoningEffort" data-arg-types="s,v">
                <option value="" ${trajEffort === '' ? 'selected' : ''}>endpoint default (omit reasoning_effort)</option>
                ${['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'].map((v) => `<option value="${v}" ${trajEffort === v ? 'selected' : ''}>${v}${v === 'none' ? ' — turn off thinking' : ''}</option>`).join('')}
              </select>
            </div>
            <div class="config-field m-0">
              <label>Max tokens ${yamlHint('governor.trajectory.max_tokens')} ${settingHelpMark('trajectory-review', 'configuration', 'Max tokens', `Caps the reviewer's reply, reasoning included. A reply that hits the cap before the verdict is counted as cut-off. Empty/0 = default (200 when Reasoning effort is none, otherwise 1024).`)}</label>
              <input type="number" min="0" step="1" value="${traj.maxTokens || ''}" placeholder="${trajEffort === 'none' ? '200' : '1024'}" data-ux-tier="intermediate" data-change-action="saveTrajectoryField" data-arg0="maxTokens" data-arg-types="s,N">
            </div>
            <div style="grid-column:1 / -1">
              <label style="font-size:0.7rem;color:var(--muted);display:block;margin-bottom:3px">Reviewer endpoint ${yamlHint('governor.trajectory.endpoint')} ${settingHelpMark('trajectory-review', 'configuration', 'Reviewer endpoint', `OpenAI-compatible base URL for the reviewer (LiteLLM / vLLM / llm-d). Empty = inherit the Governor's LiteLLM endpoint. The API key is inherited from LiteLLM or set in hive.yaml (governor.trajectory.api_key_env/api_key_file); a bare vLLM server needs none.`)}</label>
              <input type="text" value="${esc(traj.endpoint || '')}" placeholder="${trajEndpoint ? esc(trajEndpoint) + '  (inherited from LiteLLM)' : 'https://litellm-or-vllm-or-llmd:port'}" data-change-action="saveTrajectoryField" data-arg0="endpoint" data-arg-types="s,v" style="width:100%">
              <span style="font-size:var(--fs-2xs);margin-top:3px;display:block;color:${trajOn && !trajEndpoint ? 'var(--amber)' : 'var(--muted)'}">Resolved: ${trajEndpoint ? esc(trajEndpoint) + ' (' + esc(traj.endpointSource || '') + (traj.hasKey ? ', key set' : ', no key') + ')' : (trajOn ? 'none — Trajectory Review is ON but no agents are being reviewed. Set an endpoint above (or a Governor LiteLLM endpoint) to activate it.' : 'none — reviewer will not run')}</span>
            </div>
            <div style="grid-column:1 / -1">
              <label style="font-size:0.7rem;color:var(--muted);display:block;margin-bottom:3px">On divergence ${yamlHint('governor.trajectory.on_divergence')}</label>
              <div style="display:flex;gap:14px;font-size:0.8rem">
                <label style="display:flex;align-items:center;gap:5px;cursor:pointer"><input type="radio" name="traj-div" ${trajDiv === 'pause' ? 'checked' : ''} data-change-action="saveTrajectoryField" data-arg0="onDivergence" data-arg1="pause"> Pause the agent &amp; alert</label>
                <label style="display:flex;align-items:center;gap:5px;cursor:pointer"><input type="radio" name="traj-div" ${trajDiv === 'alert' ? 'checked' : ''} data-change-action="saveTrajectoryField" data-arg0="onDivergence" data-arg1="alert"> Alert only (don't pause)</label>
              </div>
              <span style="font-size:var(--fs-2xs);color:var(--muted);margin-top:3px;display:block">Start in alert-only to calibrate on your agents, then switch to pause. Changes take effect on next restart.</span>
            </div>
          </div>
        </div>
        <div class="settings-subsection">
        <div class="config-field">
          <div class="advisor-set-h">Advisor Lane</div>
          <div class="advisor-note">A second model reviews each agent's turns and speaks up — it never acts. Edit the fleet default, the named model roles, and per-agent overrides or opt-outs here; changes take effect at each affected agent's next launch. What the advisor flagged is on each agent's page and in the <code>advisor_records</code> admin MCP tool.</div>
          <div id="advisor-settings-panel">Loading…</div>
          <div class="advisor-set-actions"><button class="hv-btn btn-secondary btn" data-action="loadAdvisorSettings">Refresh</button></div>
        </div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Re-entrant turns ${settingHelpMark('settings', 'features', 'Re-entrant turns', `Opt-in gates for the RFC #4002 re-entrant turn envelope. Both default off.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.reentrantTurnEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="reentrantTurnEnabled"></div>
            <span class="config-toggle-label">Re-entrant turns enabled ${yamlHint('turn.reentrant.enabled')} ${settingHelpMark('settings', 'features', 'Re-entrant turns enabled', `The global safety catch. Off means no agent can enter the envelope runner, even if its per-agent reentrant_turn field is true. HIVE_REENTRANT_TURN_ENABLED overrides it.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.reentrantTurnBackgroundFleetEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="reentrantTurnBackgroundFleetEnabled"></div>
            <span class="config-toggle-label">Include background fleet ${yamlHint('turn.reentrant.background_fleet_enabled')} ${settingHelpMark('settings', 'features', 'Re-entrant background fleet', `Extends the opt-in to every enabled background agent once a soak is underway. Off keeps the rollout to named agents. HIVE_REENTRANT_TURN_BACKGROUND_FLEET overrides it.`)}</span>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersEnabled"></div>
            <span class="config-toggle-label">Customers ${yamlHint('customers.enabled')} ${settingHelpMark('settings', 'features', 'Customers', `ON by default. The Customers section keeps one profile per person: who they are, their tags, what they are trying to get done and how it is going for them. Dashboard users and people added by hand are customers; anyone else hive has seen is only a suggestion until someone accepts them. Everything is stored on this hive and nothing is sent anywhere else. Off opens no store and hides the section. A change takes effect when the hive restarts. See src/docs/design/customers.md.`)}</span>
          </div>
          ${f.customersEffective !== f.customersEnabled ? `<p class="config-help">HIVE_CUSTOMERS_ENABLED overrides this setting: Customers is currently <b>${f.customersEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersInference ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersInferenceEnabled"></div>
            <span class="config-toggle-label">Suggest goals and satisfaction ${yamlHint('customers.inference.enabled')} ${settingHelpMark('settings', 'features', 'Customer goal and satisfaction suggestions', `OFF by default. When on, the hive reads what a customer has written (the issues they opened, the pull requests they authored and mail from them that was approved) and asks the model configured for meetings to suggest what they are trying to get done and how it is going for them. This sends that text, which can be about people who never signed up, to that model, and spends the model's daily budget (about forty thousand tokens a day). It only ever suggests: a person confirms, edits or rejects each one, a confirmed or manual value is never overwritten, and nothing suggested is shared outside the hive. Needs Customers on and a meetings model (an OpenAI-compatible endpoint or an Anthropic key). HIVE_CUSTOMERS_INFERENCE_ENABLED overrides it. See src/docs/design/customers.md.`)}</span>
          </div>
          ${f.customersInferenceEffective !== f.customersInference ? `<p class="config-help">HIVE_CUSTOMERS_INFERENCE_ENABLED (or turning Customers off) overrides this setting: suggestions are currently <b>${f.customersInferenceEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersAvatars ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersAvatarsEnabled"></div>
            <span class="config-toggle-label">Customer avatars ${yamlHint('customers.avatars.enabled')} ${settingHelpMark('settings', 'features', 'Customer avatars', `ON by default. The Customers list shows a person's GitHub picture next to their name when they have a confirmed GitHub login. This is the one thing in Customers that leaves your browser: it asks GitHub's image host for https://avatars.githubusercontent.com/<login>, once per person on screen, and sends no referrer. Nothing goes to the hive's server or the hub, and nobody known only by email is looked up anywhere. Off, the list shows initials and makes no request to GitHub. Applies on the next refresh. HIVE_CUSTOMERS_AVATARS_ENABLED overrides it. See src/docs/design/customers.md.`)}</span>
          </div>
          ${f.customersAvatarsEffective !== f.customersAvatars ? `<p class="config-help">HIVE_CUSTOMERS_AVATARS_ENABLED overrides this setting: avatars are currently <b>${f.customersAvatarsEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersHubImport ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersHubImportEnabled"></div>
            <span class="config-toggle-label">Import details people shared on the hub ${yamlHint('customers.hub_import.enabled')} ${settingHelpMark('settings', 'features', 'Customer hub import', `OFF by default. When on, and this hive is registered with a hub, the hive asks the hub about its confirmed customers about once an hour and when a person is accepted. The request carries salted hashes of their GitHub logins and nothing else: no names, no emails, never a suggested person. The hub answers only for people who chose, on the hub, to share their real name, organization or country with this hive, and only values they typed themselves. Those fields show "from the hub". Editing one here makes it yours and the hub never changes it again; a value set by hand is never overwritten. When a person withdraws, or the hub has not confirmed a value for three days, it is removed and the field goes back to automatic. A forgotten person is never rebuilt. The import never creates a person. This switch is needed but never enough: each person's consent on the hub decides what arrives. Needs Customers on. HIVE_CUSTOMERS_HUB_IMPORT_ENABLED overrides it. See src/docs/design/customers-hub-consent.md.`)}</span>
          </div>
          ${f.customersHubImportEffective !== f.customersHubImport ? `<p class="config-help">HIVE_CUSTOMERS_HUB_IMPORT_ENABLED (or turning Customers off) overrides this setting: the hub import is currently <b>${f.customersHubImportEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersSearch ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersSearchEnabled"></div>
            <span class="config-toggle-label">Search GitHub when accepting a person ${yamlHint('customers.mention_search.enabled')} ${settingHelpMark('settings', 'features', 'Customer GitHub search on accept', `OFF by default. When on, accepting a suggested GitHub login makes one budgeted GitHub search (issues and pull requests that mention the login and ones it commented on, in this hive's own repositories) so the new profile starts with history beyond what the hive already holds. The results are stored as references only, never text. It is never run by the discovery sweep and never for an email address. It sends the login to GitHub, makes at most two search requests per accept, shares an hourly request budget across accepts (customers.mention_search.max_requests_per_hour in the config file, default 10), counts against the shared GitHub quota, and stands down while that quota is low or GitHub's secondary limit is engaged. Needs Customers on. HIVE_CUSTOMERS_MENTION_SEARCH_ENABLED overrides it. See src/docs/design/customers.md.`)}</span>
          </div>
          ${f.customersSearchEffective !== f.customersSearch ? `<p class="config-help">HIVE_CUSTOMERS_MENTION_SEARCH_ENABLED (or turning Customers off) overrides this setting: the search is currently <b>${f.customersSearchEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersProfileFill ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersProfileFillEnabled"></div>
            <span class="config-toggle-label">Fill customer details from public profiles ${yamlHint('customers.profile_fill.enabled')} ${settingHelpMark('settings', 'features', 'Customer profile fill', `OFF by default. When on, the hive reads each confirmed customer's own public profile on this hive's forge (GitHub, GitHub Enterprise, GitLab or Gitea/Forgejo) by their login, and, when a Linear workspace is connected, their workspace member name by an email address the profile already holds. It fills the real name, organization (the company field, a GitHub @org shown by its public name) and location, and the country is derived from the location. Only empty fields are filled, plus fields an earlier fill wrote: a value set by hand or shared from the hub is never changed. Each field shows where it came from. Suggested people are never looked up. Existing customers are filled within a few passes after it is turned on, then refreshed about weekly; "Refresh from profiles" on the Customers section runs it now. It spends at most customers.profile_fill.max_requests_per_hour requests an hour (default 60), stands down while the shared GitHub quota is low and backs off when a forge rate-limits it. Needs Customers on. Independent of the GitHub search on accept. HIVE_CUSTOMERS_PROFILE_FILL_ENABLED overrides it. See src/docs/design/customers.md.`)}</span>
          </div>
          ${f.customersProfileFillEffective !== f.customersProfileFill ? `<p class="config-help">HIVE_CUSTOMERS_PROFILE_FILL_ENABLED (or turning Customers off) overrides this setting: the profile fill is currently <b>${f.customersProfileFillEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.customersEnrichmentEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersEnrichmentEnabled"></div>
            <span class="config-toggle-label">Public affiliation and activity (enrichment) ${yamlHint('customers.enrichment.enabled')} ${settingHelpMark('settings', 'features', 'Customer enrichment', `ON by default whenever Customers is on. The master switch for adding public facts about confirmed customers from CNCF sources: who they work for (cncf/gitdm, crowd.dev) and their public contributions (devstats). Each source below has its own switch: gitdm defaults on, devstats defaults on only when one of this hive's repos belongs to a CNCF project, crowd.dev defaults off. Turn this off (enabled: false) to stop every source. Suggested people are never looked up, and nothing found ever replaces an organization a person set by hand or shared from the hub: an affiliation only appears as a suggestion you accept or dismiss. Forgetting a person deletes what was found for them. Needs Customers on. HIVE_CUSTOMERS_ENRICHMENT_ENABLED overrides it. See src/docs/customers-enrichment.md.`)}</span>
          </div>
          ${enrichmentStateLine(f.customersEnrichmentReason)}
          <details class="settings-subsection-details"><summary class="settings-subsection-summary">Enrichment sources</summary>
            <div class="config-toggle">
              <div class="config-toggle-switch ${f.customersEnrichmentGitdmEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersEnrichmentGitdmEnabled"></div>
              <span class="config-toggle-label">gitdm affiliations ${yamlHint('customers.enrichment.gitdm.enabled')} ${settingHelpMark('settings', 'features', 'Customer enrichment: gitdm', `ON by default (unless set to false in config or by HIVE_CUSTOMERS_ENRICHMENT_GITDM_ENABLED). Downloads the public CNCF affiliation files from github.com/cncf/gitdm (the same files for every hive) and matches confirmed customers against them on this hive. Nothing about any person is sent anywhere: the only request is for the public files, refreshed on the interval below (default 24h). A match is offered as an affiliation suggestion marked "gitdm" with its dates. Needs enrichment on. HIVE_CUSTOMERS_ENRICHMENT_GITDM_ENABLED overrides it.`)}</span>
            </div>
            ${enrichmentStateLine(f.customersEnrichmentGitdmReason)}
            <div class="config-toggle">
              <div class="config-toggle-switch ${f.customersEnrichmentDevstatsEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersEnrichmentDevstatsEnabled"></div>
              <span class="config-toggle-label">devstats contributions ${yamlHint('customers.enrichment.devstats.enabled')} ${settingHelpMark('settings', 'features', 'Customer enrichment: devstats', `When not set, ON only for a CNCF-project hive: one whose managed repos include a repo of a CNCF project, checked once a day against the public devstats project and repo list (no person data is sent for that check). OFF everywhere else, and OFF while the check has not run or has failed. Turn the switch on or off to force it either way. Looks up a confirmed customer's public contribution activity on CNCF devstats and shows it read-only in their details, with links. This sends the person's GitHub login, and nothing else (never an email), to devstats.cncf.io, so it is listed in src/docs/telemetry.md. Lookups are capped per hour (below, default 30). Needs enrichment on. HIVE_CUSTOMERS_ENRICHMENT_DEVSTATS_ENABLED overrides it.`)}</span>
            </div>
            ${enrichmentStateLine(f.customersEnrichmentDevstatsReason)}
            <div class="config-toggle">
              <div class="config-toggle-switch ${f.customersEnrichmentCrowdDevEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="customersEnrichmentCrowdDevEnabled"></div>
              <span class="config-toggle-label">crowd.dev (LFX Insights) ${yamlHint('customers.enrichment.crowddev.enabled')} ${settingHelpMark('settings', 'features', 'Customer enrichment: crowd.dev', `OFF by default, and inert until this hive ships the crowd.dev source and you save an API token below. When active it sends a confirmed customer's GitHub login, and nothing else, to the crowd.dev API with your token. The token is sealed in the keystore and never shown again. Needs enrichment on. HIVE_CUSTOMERS_ENRICHMENT_CROWDDEV_ENABLED overrides it.`)}</span>
            </div>
            ${enrichmentStateLine(f.customersEnrichmentCrowdDevReason)}
            <div class="config-field-row">
              <div class="config-field"><label>gitdm refresh interval ${yamlHint('customers.enrichment.gitdm.refresh_interval')} ${settingHelpMark('settings', 'features', 'gitdm refresh interval', `How often the public gitdm files are downloaded again, as a Go duration such as 24h or 72h. Empty uses the default (24h); the shortest allowed is 1h. HIVE_CUSTOMERS_ENRICHMENT_GITDM_REFRESH_INTERVAL overrides it.`)}</label><input type="text" value="${esc(f.customersEnrichmentGitdmRefresh || '')}" placeholder="${esc(String((f.customersEnrichmentDefaults || {}).customersEnrichmentGitdmRefresh || '24h0m0s'))}" data-change-action="markDirty" data-arg0="features" data-arg1="customersEnrichmentGitdmRefresh" data-arg-types="s,s,w"></div>
              <div class="config-field"><label>devstats lookups per hour ${yamlHint('customers.enrichment.devstats.hourly_limit')} ${settingHelpMark('settings', 'features', 'devstats hourly limit', `How many devstats lookups all people together may make in one hour. 0 uses the default (30); the most allowed is 120. HIVE_CUSTOMERS_ENRICHMENT_DEVSTATS_HOURLY_LIMIT overrides it.`)}</label><input type="number" min="0" max="120" step="1" value="${esc(String(f.customersEnrichmentDevstatsHourlyLimit || ''))}" placeholder="${esc(String((f.customersEnrichmentDefaults || {}).customersEnrichmentDevstatsHourlyLimit || 30))}" data-change-action="markDirty" data-arg0="features" data-arg1="customersEnrichmentDevstatsHourlyLimit" data-arg-types="s,s,N"></div>
              <div class="config-field"><label>crowd.dev API token ${yamlHint('customers.enrichment.crowddev.token_file')} ${settingHelpMark('settings', 'features', 'crowd.dev API token', `Saved straight away, owner only, sealed in the keystore at customers.enrichment.crowddev.token_file. It is never shown again; this field only says whether one is set. Clear removes it. HIVE_CUSTOMERS_ENRICHMENT_CROWDDEV_TOKEN, when set, wins over the saved token.`)}</label><input type="password" id="customers-crowddev-token" autocomplete="new-password" placeholder="${f.customersEnrichmentCrowdDevTokenSet ? 'A token is set' : 'No token set'}"><div style="display:flex;gap:var(--sp-3);margin-top:var(--sp-3)"><button type="button" class="hv-btn btn-secondary btn" data-action="saveCustomersCrowdDevToken" data-arg0="save">Save token</button><button type="button" class="hv-btn btn-secondary btn" data-action="saveCustomersCrowdDevToken" data-arg0="clear">Clear</button></div><div class="config-help" id="customers-crowddev-token-status">${f.customersEnrichmentCrowdDevTokenSet ? 'A token is set.' : 'No token set.'}</div></div>
            </div>
            <div class="config-field"><label>Auto-accept gitdm affiliations ${yamlHint('customers.enrichment.auto_accept')} ${settingHelpMark('settings', 'features', 'Customer enrichment: auto-accept', `off by default: every affiliation a source finds is a suggestion you accept or dismiss. gitdm_high accepts a current gitdm affiliation matched by the person's confirmed GitHub login into an organization that is empty or was filled automatically before. It never replaces a value set by hand, a cleared value, a value shared from the hub or the company on the person's own forge profile, and an email-only match is never accepted. An accepted value is labelled as auto-accepted, and Dismiss clears it and keeps it from coming back. Needs gitdm on. HIVE_CUSTOMERS_ENRICHMENT_AUTO_ACCEPT overrides it. See src/docs/customers-enrichment.md.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="customersEnrichmentAutoAccept" data-arg-types="s,s,v">${[['', 'default (off)'], ['off', 'off'], ['gitdm_high', 'gitdm_high']].map(([v, l]) => `<option value="${esc(v)}"${String(f.customersEnrichmentAutoAccept || '').trim().toLowerCase() === v ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select>${(() => { const saved = String(f.customersEnrichmentAutoAccept || '').trim().toLowerCase(); if (saved && !['off', 'gitdm_high'].includes(saved)) return `<div class="config-help">The saved value is not a known policy, so auto-accept is <b>off</b>. Pick one to replace it.</div>`; return f.customersEnrichmentAutoAcceptEffective && f.customersEnrichmentAutoAcceptEffective !== (saved || 'off') ? `<div class="config-help">HIVE_CUSTOMERS_ENRICHMENT_AUTO_ACCEPT (or gitdm being off) overrides this setting: auto-accept is currently <b>${esc(f.customersEnrichmentAutoAcceptEffective)}</b>.</div>` : ''; })()}</div>
          </details>
          <details class="settings-subsection-details"><summary class="settings-subsection-summary">Customer record store</summary>
            <div class="config-field"><label>Store mode ${yamlHint('customers.store')} ${settingHelpMark('settings', 'features', 'Customer record store', `colony is the only store. Person records and enrichment results live in the embedded colony store, /data/customers/colony.db, and nothing writes people.json or enrichment.json. A hive that ran on the retired json or shadow mode, or the old colony mode, imports both files into colony.db on its first start, verifies the copy, and renames them to *.migrated; they are never deleted. hive colony export --format hive-people-json writes them back out. colony-only is the earlier name of the same store. json and shadow are retired: a saved or HIVE_CUSTOMERS_STORE value of either is logged at startup and colony is used. See src/docs/design/colony-customer-data-backend.md.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="customersStore" data-arg-types="s,s,v">${[['', 'default (colony)'], ['colony', 'colony'], ['colony-only', 'colony-only']].map(([v, l]) => `<option value="${esc(v)}"${String(f.customersStore || '').trim().toLowerCase() === v ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select>${(() => { const saved = String(f.customersStore || '').trim().toLowerCase(); if (saved && !['colony', 'colony-only'].includes(saved)) return `<div class="config-help">The saved value <b>${esc(saved)}</b> is retired or unknown; the colony store is used. Pick a value to replace it.</div>`; return ''; })()}</div>
          </details>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.askEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="askEnabled"></div>
            <span class="config-toggle-label">Ask Hive ${yamlHint('ask.enabled')} ${settingHelpMark('settings', 'features', 'Ask Hive', `ON by default on a hosted hive (hub mode, through the hub relay, no key kept here); OFF by default on a self-hosted hive, which opts in with hub mode (through a hub that serves registered hives) or direct mode (its own key). Shows an Ask Hive panel, also in the Help menu, that answers questions about using this dashboard from the Hive docs. What is sent: the question a person types, and the label of the dashboard section they are in (from a fixed list, never anything on screen), to Kapa.ai, an AI service; the project's Kapa administrators can read questions in their analytics. Nothing else leaves: no login, email, page content, URL, repo, hive or agent name. Each person confirms a notice before their first question and can withdraw. Questions that look like a password, token or key are refused and not sent. Answers show their sources and an "AI generated, may be wrong" label. Turning it off here saves ask.enabled: false, which stays off. Needs a mode: hub (hosted hives, through the hub relay; no key on this hive; the default on a hosted hive) or direct (this hive calls Kapa.ai with its own key, set as ask.kapa.project_id, ask.kapa.integration_id and ask.kapa.api_key_file in hive.yaml or HIVE_ASK_* env). Limits: ask.limits.person_per_minute, ask.limits.person_per_hour, ask.limits.hive_per_hour, ask.limits.global_per_minute, ask.limits.in_flight, ask.limits.daily. HIVE_ASK_ENABLED overrides the switch. See src/docs/design/dashboard-ask-ai-help.md.`)}</span>
          </div>
          ${f.askEnabled && !f.askEffective ? `<p class="config-help">Ask stays off: ${esc(f.askProblem || 'HIVE_ASK_ENABLED overrides this setting')}.</p>` : ''}
          ${!f.askEnabled && f.askEffective ? `<p class="config-help">HIVE_ASK_ENABLED overrides this setting: Ask is currently <b>on</b>.</p>` : ''}
          ${f.askDefaulted && f.askEffective ? `<p class="config-help">On by default for this hosted hive. Turn it off to save ask.enabled: false.</p>` : ''}
          <div class="config-field"><label>Ask mode ${yamlHint('ask.mode')} ${settingHelpMark('settings', 'features', 'Ask mode', `off does nothing. hub (the default on a hosted hive; a self-hosted hive opts in with it, through a hub that serves registered hives) asks through the hub relay with this hive's existing hub credential, so no Kapa key is kept here. direct calls Kapa.ai with this hive's own key file. HIVE_ASK_MODE overrides it.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="askMode" data-arg-types="s,s,v">${['off', 'hub', 'direct'].map(m => `<option value="${esc(m)}"${(f.askMode || 'off') === m ? ' selected' : ''}>${esc(m === 'hub' ? (f.askHubLinked ? 'hub (recommended: served by your hub; no key on this hive)' : 'hub (served by your hub; needs hub registration)') : m)}</option>`).join('')}</select></div>
          <p class="config-help">Effective now: Ask is <b>${f.askEffective ? 'on' : 'off'}</b>${f.askEffective ? ' (' + esc(f.askModeEffective || '') + ' mode)' : ''}.${f.askHubLinked ? '' : ' This hive has no hub link: register it with the hub to use hub mode. <a href="#" data-action="askOpenHubSettings" data-prevent="1">Open Hub settings</a>.'}${f.askHubLinked && !f.askHubAvailable && f.askHubProblem ? ' Hub mode is not available yet: ' + esc(f.askHubProblem) + '.' : ''}</p>
          ${f.askHubVouches ? `<p class="config-help config-toggle-note-warn">Your hub can ask questions on this hive as your hub login, over the hub tunnel, and can grant or withdraw that login's Ask consent. This applies whenever Ask is on, in hub or direct mode; in direct mode those questions use this hive's own Kapa.ai key. Ask uses that login's role from the dashboard access list (<code>dashboard.authorized_users</code>). With no list, the login gets the owner role for Ask only, with no other dashboard access. To stop this, turn Ask Hive off, or turn off the hub tunnel in hive.yaml.</p>` : ''}
          <p class="config-help">Direct mode (your own Kapa.ai project and key) is configured only in hive.yaml (<code>ask.kapa.project_id</code>, <code>ask.kapa.integration_id</code>, <code>ask.kapa.api_key_file</code>) or <code>HIVE_ASK_KAPA_*</code> env. Hive does not distribute its own Kapa key to hives, and the dashboard never stores or shows a key.</p>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.askSendSectionLabel ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="askSendSectionLabel"></div>
            <span class="config-toggle-label">Send the section label with questions ${yamlHint('ask.send_section_label')} ${settingHelpMark('settings', 'features', 'Ask section label', `ON by default. Adds the name of the dashboard section the person is in, taken from a fixed list of section names, so "where is this button" finds the right page. Off sends the question alone. HIVE_ASK_SEND_SECTION_LABEL overrides it.`)}</span>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.rossoctlEnabled ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-section="features" data-key="rossoctlEnabled"></div>
            <span class="config-toggle-label">Rossoctl runtime backend (experimental) ${yamlHint('rossoctl.enabled')} ${settingHelpMark('settings', 'features', 'Rossoctl runtime backend', `OFF by default: the hive runs the Crux runtime. ON runs agents through the Rossoctl (moca) backend, a spike that implements only the kick path. Needs both endpoints below and the API token in the environment variable named below; a missing value stops the hive at boot instead of falling back to Crux. Restart required: the runtime is built at boot, so a saved change applies after the hive restarts. CRUX_BACKEND must be unset or rossoctl while this is on. Optional egress through cortex is separate: network.upstream_proxy.ca_file (see docs/design/rossoctl-backends.md).`)}</span>
          </div>
          <p class="config-help"><b>Restart required.</b> Saved to hive.yaml now; takes effect the next time the hive starts.</p>
          <div class="config-field-row">
            <div class="config-field"><label>Control URL ${yamlHint('rossoctl.control_url')} ${settingHelpMark('settings', 'features', 'Control URL', `The moca control endpoint, an http or https URL without credentials. Required while the backend is on.`)}</label><input type="text" value="${esc(f.rossoctlControlUrl || '')}" placeholder="https://moca-control.example" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="features" data-arg1="rossoctlControlUrl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Harness URL ${yamlHint('rossoctl.harness_url')} ${settingHelpMark('settings', 'features', 'Harness URL', `The moca harness endpoint that runs each turn, an http or https URL without credentials. Required while the backend is on.`)}</label><input type="text" value="${esc(f.rossoctlHarnessUrl || '')}" placeholder="https://moca-harness.example" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="features" data-arg1="rossoctlHarnessUrl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>API token variable ${yamlHint('rossoctl.token_env')} ${settingHelpMark('settings', 'features', 'API token variable', `The NAME of the environment variable that holds the moca API token (default HIVE_MOCA_API_TOKEN). The token itself is never stored in hive.yaml or shown here. Restart required.`)}</label><input type="text" value="${esc(f.rossoctlTokenEnv || '')}" placeholder="${esc(f.rossoctlTokenEnvDefault || 'HIVE_MOCA_API_TOKEN')}" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="features" data-arg1="rossoctlTokenEnv" data-arg-types="s,s,w"></div>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.prFollowUpEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="prFollowUpEnabled"></div>
            <span class="config-toggle-label">PR follow-up resume ${settingHelpMark('settings', 'features', 'PR follow-up resume', `OFF by default. When an agent opens a PR, the hive remembers which live session wrote it and keeps a short handoff note (why, approach, rejected alternatives, repro, files touched). Later CI failures, changes-requested reviews, review-bot threads and comments from people with write access on that PR are sent to the same session without clearing it. When that session is gone (a restart or the agent&apos;s next regular kick), the follow-up takes the normal fix-before-new path and the agent&apos;s next kick carries the handoff note. The hive&apos;s own replies and bot comments never trigger a follow-up. Pointers are deleted when the PR merges or closes. See src/docs/design/pr-follow-up-resume.md.`)}</span>
          </div>
          ${f.prFollowUpEffective !== f.prFollowUpEnabled ? `<p style="font-size:var(--fs-sm);color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">HIVE_PR_FOLLOWUP_RESUME overrides this setting: the feature is currently <b>${f.prFollowUpEffective ? 'on' : 'off'}</b>.</p>` : ''}
          <details class="settings-subsection-details"><summary class="settings-subsection-summary">Advanced PR follow-up</summary>
            <p class="config-help">Go durations such as <code>12h</code> or <code>336h</code>; empty uses the default. Read on every follow-up pass, so no restart is needed. The HIVE_PR_FOLLOWUP_MAX_AGE, HIVE_PR_FOLLOWUP_RESUME_ID_MAX_AGE and HIVE_PR_FOLLOWUP_RETENTION environment variables override these values.</p>
            <div class="config-field-row">
              <div class="config-field"><label>Resume window ${yamlHint('turn.pr_follow_up.max_age')} ${settingHelpMark('settings', 'features', 'PR follow-up resume window', `How long after a PR opens its authoring session may still be resumed (default 24h). Older follow-ups fall back to a fresh dispatch.`)}</label><input type="text" value="${esc(f.prFollowUpMaxAge || '')}" placeholder="${esc(prFollowUpDefaults.prFollowUpMaxAge || '24h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="prFollowUpMaxAge" data-arg-types="s,s,w"></div>
              <div class="config-field"><label>Resume-id window ${yamlHint('turn.pr_follow_up.resume_id_max_age')} ${settingHelpMark('settings', 'features', 'PR follow-up resume-id window', `How long a captured backend-native resume id is still offered to a later session (default 72h). Past it only the handoff note is handed on.`)}</label><input type="text" value="${esc(f.prFollowUpResumeIdMaxAge || '')}" placeholder="${esc(prFollowUpDefaults.prFollowUpResumeIdMaxAge || '72h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="prFollowUpResumeIdMaxAge" data-arg-types="s,s,w"></div>
              <div class="config-field"><label>Pointer retention ${yamlHint('turn.pr_follow_up.retention')} ${settingHelpMark('settings', 'features', 'PR follow-up retention', `How long a PR's pointer and handoff note are kept at all (default 336h, two weeks). Pointers are also deleted as soon as their PR merges or closes; this is the backstop for PRs whose end the hive never observes.`)}</label><input type="text" value="${esc(f.prFollowUpRetention || '')}" placeholder="${esc(prFollowUpDefaults.prFollowUpRetention || '336h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="prFollowUpRetention" data-arg-types="s,s,w"></div>
            </div>
          </details>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Provider rotation</div>
          <div class="config-toggle" data-setting-key="governor.rotation.enabled">
            <div class="config-toggle-switch ${rotationOn ? 'on' : ''}" data-action="rotationToggleSwitch"></div>
            <span class="config-toggle-label">Provider rotation ${settingHelpMark('settings', 'features', 'Provider rotation', `Rotate a lane off a provider whose measured usage crosses the threshold. Opt-in; see the backend capacity RFC.`)}</span>
          </div>
          ${rotationOn ? `
            <div class="config-field-row" style="margin-top:10px">
              <div class="config-field"><label>Threshold percent ${yamlHint('governor.rotation.threshold_pct')} ${settingHelpMark('settings', 'features', 'Threshold percent', `Usage percentage from 1 to 100 at which a subscription provider is considered exhausted. Defaults to 85.`)}</label><input type="number" min="1" max="100" step="1" value="${f.rotationThresholdPct || 85}" data-change-action="markDirty" data-arg0="features" data-arg1="rotationThresholdPct" data-arg-types="s,s,N"></div>
              <div class="config-field"><label>High-volume cadence seconds ${yamlHint('governor.rotation.high_volume_cadence_s')} ${settingHelpMark('settings', 'features', 'High-volume cadence seconds', `Agents with a cadence at or below this value never rotate onto subscription providers. Defaults to 1800 seconds.`)}</label><input type="number" min="1" step="1" value="${f.rotationHighVolumeCadenceS || 1800}" data-change-action="markDirty" data-arg0="features" data-arg1="rotationHighVolumeCadenceS" data-arg-types="s,s,N"></div>
            </div>
            <div class="config-field mt-3">
              <label>Headroom source ${yamlHint('governor.rotation.headroom_source')} ${settingHelpMark('settings', 'features', 'Headroom source', `Selects the provider headroom implementation. builtin (default) keeps the in-tree probers; ccleft opts in to ccleft-backed probers where available.`)}</label>
              <select data-change-action="markDirty" data-arg0="features" data-arg1="rotationHeadroomSource" data-arg-types="s,s,v">
                ${(f.rotationHeadroomSourceValues || ['builtin', 'ccleft']).map(v => `<option value="${esc(v)}" ${(f.rotationHeadroomSource || 'builtin') === v ? 'selected' : ''}>${esc(v === 'builtin' ? 'builtin (default)' : v)}</option>`).join('')}
              </select>
              <div class="config-help">Requires restart.</div>
            </div>
            <div class="config-field" style="margin-top:10px">
              <label>Providers ${settingHelpMark('settings', 'features', 'Providers', `Map provider names to their class, backing Hive backend IDs from /api/config/backends, and an optional monthly allowance for plans that report consumption but not entitlement.`)}</label>
              <div id="rotation-headroom-host">${renderRotationProvidersTable(rotationProviders, {})}</div>
              <button type="button" class="hv-btn btn-secondary btn-sm btn-small btn-primary" data-action="rotationAddProvider">Add provider</button>
            </div>
            <div class="config-field mt-5">
              <label>Agent tiers ${settingHelpMark('settings', 'features', 'Agent tiers', `Assign each agent to capability tier T1, T2, or T3. The tier is saved, but rotation does not enforce it yet: an agent can move to any provider with headroom, whatever its tier.`)}</label>
              <div class="config-help">Not enforced by rotation yet.</div>
              <table style="border-collapse:collapse;font-size:var(--fs-sm)">${rotationAgentRows || '<tr><td class="text-muted">No agents in the roster.</td></tr>'}</table>
            </div>
          ` : ''}
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Agent policy repo ${settingHelpMark('settings', 'features', 'Agent policy repo', `Optional. Pulls agent CLAUDE.md policies from a git config repo and keeps a local checkout up to date. Leave the repo empty to use the built-in policies.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Repo ${yamlHint('policies.repo')} ${settingHelpMark('settings', 'features', 'Policy repo', `Git URL of the policy repo, for example https://github.com/your-org/hive-config. Empty disables the policy watcher.`)}</label><input type="text" value="${esc(f.policiesRepo || '')}" placeholder="https://github.com/your-org/hive-config" data-change-action="markDirty" data-arg0="features" data-arg1="policiesRepo" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Branch ${yamlHint('policies.branch')} ${settingHelpMark('settings', 'features', 'Policy branch', `Branch of the policy repo to follow. Empty uses main.`)}</label><input type="text" value="${esc(f.policiesBranch || '')}" placeholder="main" data-change-action="markDirty" data-arg0="features" data-arg1="policiesBranch" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Path ${yamlHint('policies.path')} ${settingHelpMark('settings', 'features', 'Policy path', `Directory inside the policy repo that holds the agent policies, for example agents/.`)}</label><input type="text" value="${esc(f.policiesPath || '')}" placeholder="agents/" data-change-action="markDirty" data-arg0="features" data-arg1="policiesPath" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Local dir ${yamlHint('policies.local_dir')} ${settingHelpMark('settings', 'features', 'Policy local dir', `Absolute path where the policy repo is checked out, for example /data/policies.`)}</label><input type="text" value="${esc(f.policiesLocalDir || '')}" placeholder="/data/policies" data-change-action="markDirty" data-arg0="features" data-arg1="policiesLocalDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Poll interval ${yamlHint('policies.poll_interval')} ${settingHelpMark('settings', 'features', 'Policy poll interval', `How often the policy repo is pulled (default 5m). Go duration; empty uses the default.`)}</label><input type="text" value="${esc(f.policiesPollInterval || '')}" placeholder="5m0s" data-change-action="markDirty" data-arg0="features" data-arg1="policiesPollInterval" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-help">The policy watcher starts at boot, so every policy repo change requires a restart.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Jev decisions ${settingHelpMark('settings', 'features', 'Jev decisions', `Where the hive sends Jev typed decisions and which key it uses. Per-agent enablement is the agent's jev_mode. Agents never see the key: every call goes through the hive's local decision endpoint.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Provider ${yamlHint('jev.provider')} ${settingHelpMark('settings', 'features', 'Jev provider', `Selects the hosted endpoint: openrouter (default) or typesafe.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="jevProvider" data-arg-types="s,s,v"><option value=""${!f.jevProvider ? ' selected' : ''}>default (${esc(jevDefaults.jevProvider || 'openrouter')})</option>${jevProviders.map(p => `<option value="${esc(p)}"${f.jevProvider === p ? ' selected' : ''}>${esc(p)}</option>`).join('')}</select></div>
            <div class="config-field"><label>Model ${yamlHint('jev.model')} ${settingHelpMark('settings', 'features', 'Jev model', `The Jev model id. Empty uses the provider default.`)}</label><input type="text" value="${esc(f.jevModel || '')}" placeholder="${esc(jevDefaults.jevModel || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="jevModel" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field"><label>Endpoint ${yamlHint('jev.endpoint')} ${settingHelpMark('settings', 'features', 'Jev endpoint', `Overrides the provider's systemone URL. Must be an http(s) URL; empty uses the provider default.`)}</label><input type="text" value="${esc(f.jevEndpoint || '')}" placeholder="${esc(jevDefaults.jevEndpoint || '')}" data-change-action="markDirty" data-arg0="features" data-arg1="jevEndpoint" data-arg-types="s,s,w"></div>
          <div class="config-field-row">
            <div class="config-field"><label>API key env var ${yamlHint('jev.api_key_env')} ${settingHelpMark('settings', 'features', 'Jev API key env var', `The NAME of the environment variable holding the Jev key, never the key itself (default JEV_API_KEY). When that variable is empty the connected OpenRouter gateway key is used.`)}</label><input type="text" value="${esc(f.jevApiKeyEnv || '')}" placeholder="${esc(jevDefaults.jevApiKeyEnv || 'JEV_API_KEY')}" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="jevApiKeyEnv" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Timeout ${yamlHint('jev.timeout')} ${settingHelpMark('settings', 'features', 'Jev timeout', `Bounds one decision round-trip (default 5s). Go duration; empty uses the default.`)}</label><input type="text" value="${esc(f.jevTimeout || '')}" placeholder="${esc(jevDefaults.jevTimeout || '5s')}" data-change-action="markDirty" data-arg0="features" data-arg1="jevTimeout" data-arg-types="s,s,w"><div class="config-help">Requires restart.</div></div>
          </div>
          <div class="config-help">Provider, model, endpoint and key variable apply to the next decision.</div>
        </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.personaLearningEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="personaLearningEnabled"></div>
            <span class="config-toggle-label">Persona learning (chat summaries) ${settingHelpMark('settings', 'features', 'Help', `OFF by default. When on, the chat spine counts three explicit signals per user (asked for more after a summary, decided without expanding, re-asked for the same summary) and proposes a one-step change to that user's persona depth or summary length once a threshold is passed. Nothing is applied until the user runs !persona accept; !persona reject dismisses, !persona undo reverts and pins. Persona is a presentation preference only and never changes what an agent may do. Threshold and window are yaml-only (persona.learning.threshold, persona.learning.window_days).`)}</span>
          </div>
        <div class="settings-subsection">
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.mintEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="mintEnabled"></div>
            <span class="config-toggle-label">Token Mint (Workload Identity) ${settingHelpMark('token-mint', '', 'Token Mint (Workload Identity)', `Issues short-lived scoped JWTs that downstream cloud/registry WIF providers can trust via the issuer + JWKS.`)}</span>
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Issuer ${settingHelpMark('token-mint', '', 'Issuer', `The 'iss' claim and the identity WIF providers are configured to trust — typically the mint's public URL.`)}</label>
            <input type="text" value="${esc(f.mintIssuer || '')}" placeholder="https://mint.example.com" data-change-action="markDirty" data-arg0="features" data-arg1="mintIssuer" data-arg-types="s,s,w">
            <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-2) var(--sp-0) var(--sp-0)">Signing key is provisioned on-disk, not here.</p>
          </div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Data directories ${settingHelpMark('settings', 'features', 'Data directories', `Where the hive keeps its persistent state. All paths sit on the persistent volume (/data by default).`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Metrics dir ${yamlHint('data.metrics_dir')} ${settingHelpMark('settings', 'features', 'Metrics dir', `Directory for metrics snapshots (default /data/metrics). Absolute path.`)}</label><input type="text" value="${esc(f.dataMetricsDir || '')}" placeholder="/data/metrics" data-change-action="markDirty" data-arg0="features" data-arg1="dataMetricsDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Logs dir ${yamlHint('data.logs_dir')} ${settingHelpMark('settings', 'features', 'Logs dir', `Directory for hive and agent logs (default /data/logs). Absolute path.`)}</label><input type="text" value="${esc(f.dataLogsDir || '')}" placeholder="/data/logs" data-change-action="markDirty" data-arg0="features" data-arg1="dataLogsDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Agent configs dir ${yamlHint('data.agents_dir')} ${settingHelpMark('settings', 'features', 'Agent configs dir', `Directory holding per-agent config overlays (default /data/agent-configs). Absolute path.`)}</label><input type="text" value="${esc(f.dataAgentsDir || '')}" placeholder="/data/agent-configs" data-change-action="markDirty" data-arg0="features" data-arg1="dataAgentsDir" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Claude sessions dir ${yamlHint('data.claude_sessions_dir')} ${settingHelpMark('settings', 'features', 'Claude sessions dir', `Where Claude Code keeps its session transcripts (default /data/home/.claude/projects). Absolute path.`)}</label><input type="text" value="${esc(f.dataClaudeSessionsDir || '')}" placeholder="/data/home/.claude/projects" data-change-action="markDirty" data-arg0="features" data-arg1="dataClaudeSessionsDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Copilot sessions dir ${yamlHint('data.copilot_sessions_dir')} ${settingHelpMark('settings', 'features', 'Copilot sessions dir', `Where Copilot CLI keeps its session state (default /data/home/.copilot/session-state). The session janitor prunes this directory. Absolute path.`)}</label><input type="text" value="${esc(f.dataCopilotSessionsDir || '')}" placeholder="/data/home/.copilot/session-state" data-change-action="markDirty" data-arg0="features" data-arg1="dataCopilotSessionsDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Bob sessions dir ${yamlHint('data.bob_sessions_dir')} ${settingHelpMark('settings', 'features', 'Bob sessions dir', `Where the Bob CLI keeps its session state (default /data/home/.bob). Absolute path.`)}</label><input type="text" value="${esc(f.dataBobSessionsDir || '')}" placeholder="/data/home/.bob" data-change-action="markDirty" data-arg0="features" data-arg1="dataBobSessionsDir" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field"><label>Session retention (days) ${yamlHint('data.session_retention_days')} ${settingHelpMark('settings', 'features', 'Session retention', `How many days of CLI session-state directories to keep before the janitor deletes them. Empty uses the default (${esc(String(platformDefaults.dataSessionRetentionDays || 7))}); 0 turns pruning off, which lets the volume grow without bound.`)}</label><input type="number" min="0" step="1" value="${esc(f.dataSessionRetentionDays || '')}" placeholder="${esc(String(platformDefaults.dataSessionRetentionDays || 7))}" data-change-action="markDirty" data-arg0="features" data-arg1="dataSessionRetentionDays" data-arg-types="s,s,w"></div>
          <div class="config-help">Requires restart: these directories are read at boot. Existing files are not moved.</div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Token mint limits ${settingHelpMark('token-mint', '', 'Token mint limits', `Key location and lifetime cap for the Token Mint above.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Signing key path ${yamlHint('mint.key_path')} ${settingHelpMark('token-mint', '', 'Mint signing key path', `PEM path of the mint signing key; generated with 0600 permissions if absent. It must be on persistent storage and never readable outside the hive process. Only the path is shown.`)}</label><input type="text" value="${esc(f.mintKeyPath || '')}" placeholder="not set" readonly aria-readonly="true"><div class="config-help">Read-only here: the key is provisioned on disk and set in hive.yaml.</div></div>
            <div class="config-field"><label>Max token TTL (seconds) ${yamlHint('mint.max_ttl_seconds')} ${settingHelpMark('token-mint', '', 'Mint max TTL', `Upper bound on a minted token's lifetime. 0 uses the default (${esc(String(platformDefaults.mintMaxTtlSeconds || 900))}s); the hard cap is ${esc(String(platformDefaults.mintHardCapTtlSeconds || 3600))}s.`)}</label><input type="number" min="0" max="${esc(String(platformDefaults.mintHardCapTtlSeconds || 3600))}" step="1" value="${esc(String(f.mintMaxTtlSeconds || ''))}" placeholder="${esc(String(platformDefaults.mintMaxTtlSeconds || 900))}" data-change-action="markDirty" data-arg0="features" data-arg1="mintMaxTtlSeconds" data-arg-types="s,s,N"><div class="config-help">Requires restart.</div></div>
          </div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Tool approval inbox ${settingHelpMark('settings', 'features', 'Tool approval inbox', `Where pending operator tool approvals are stored.`)}</div>
          <div class="config-field"><label>Inbox path ${yamlHint('tool_approval.inbox_path')} ${settingHelpMark('settings', 'features', 'Tool approval inbox path', `File that holds pending operator approvals. Empty uses /data/approvals/inbox.json on the persistent volume. Absolute path.`)}</label><input type="text" value="${esc(f.toolApprovalInboxPath || '')}" placeholder="/data/approvals/inbox.json" data-change-action="markDirty" data-arg0="features" data-arg1="toolApprovalInboxPath" data-arg-types="s,s,w"><div class="config-help">Requires restart.</div></div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Swarm banner ${settingHelpMark('settings', 'features', 'Swarm banner', `Default wording for swarm events. Per-repo themes override it from the swarm view.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Event name ${yamlHint('swarm.event_name')} ${settingHelpMark('settings', 'features', 'Swarm event name', `Name shown for a swarm event. Empty uses the default. HIVE_SWARM_EVENT_NAME overrides it.`)}</label><input type="text" maxlength="200" value="${esc(f.swarmEventName || '')}" placeholder="${esc(platformDefaults.swarmEventName || 'Swarm')}" data-change-action="markDirty" data-arg0="features" data-arg1="swarmEventName" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Call to arms ${yamlHint('swarm.call_to_arms')} ${settingHelpMark('settings', 'features', 'Swarm call to arms', `Rallying line shown when a swarm starts. Empty uses the default. HIVE_SWARM_CALL_TO_ARMS overrides it.`)}</label><input type="text" maxlength="200" value="${esc(f.swarmCallToArms || '')}" placeholder="${esc(platformDefaults.swarmCallToArms || 'All hands on deck!')}" data-change-action="markDirty" data-arg0="features" data-arg1="swarmCallToArms" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Leaderboard title ${yamlHint('swarm.leaderboard_title')} ${settingHelpMark('settings', 'features', 'Swarm leaderboard title', `Heading of the swarm leaderboard. Empty uses the default.`)}</label><input type="text" maxlength="200" value="${esc(f.swarmLeaderboardTitle || '')}" placeholder="${esc(platformDefaults.swarmLeaderboardTitle || 'Swarm leaderboard')}" data-change-action="markDirty" data-arg0="features" data-arg1="swarmLeaderboardTitle" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-help">Requires restart: the swarm view reads its default theme once.</div>
        </div>
        `)}

        ${featuresSectionHtml('quality', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Quality loops ${settingHelpMark('retro-lane', '', 'Quality loops', `Post-completion feedback lanes that inspect finished work and file advisory findings back into the hive. Off by default, and an absent configuration block is zero behaviour change.`)}</div>
          <div class="config-toggle" data-setting-key="retro.enabled">
            <div class="config-toggle-switch ${f.retroEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="retroEnabled"></div>
            <span class="config-toggle-label">Retro loop enabled ${settingHelpMark('retro-lane', '', 'Retro loop enabled', `Periodically scans done/closed beads that have a closed or merged PR, reconstructs a compact trajectory from local ledgers, and files rule-based findings as advisory beads. Deterministic: no model is called, and no tokens are spent, unless an Analysis model is set below. Its pacing knobs (scan interval, max fix attempts, max kicks, long-stall days, recent-closed window) live under Advanced retro below.`)}</span>
          </div>
          <details style="margin:10px 0 0"><summary style="cursor:pointer;color:var(--muted);font-size:0.78rem;font-weight:600">Advanced retro</summary>
            <p class="config-help">YAML keys: <code>retro.enabled</code>, <code>retro.analysis_model</code>, <code>retro.scan_interval_s</code>, <code>retro.max_fix_attempts</code>, <code>retro.max_kicks</code>, <code>retro.long_stall_days</code>, <code>retro.recent_closed_window_s</code>. The retro lane is built at startup, so every retro change requires a restart.</p>
            <div class="config-field"><label>Analysis model ${yamlHint('retro.analysis_model')} ${settingHelpMark('retro-lane', '', 'Analysis model', `Optional. When set, the retro lane additionally runs a model pass over each reconstructed trajectory using this model. This is the only part of the retro loop that spends tokens — leave it empty for rule-based findings only.`)}</label>${featureModelInput('retroAnalysisModel', f.retroAnalysisModel || '', 'leave empty for deterministic only')}<div class="config-help">Requires restart.</div></div>
            <div class="config-field-row">
              <div class="config-field"><label>Scan interval (s) ${yamlHint('retro.scan_interval_s')} ${settingHelpMark('retro-lane', '', 'Retro scan interval', `How often the retro lane scans recently completed beads with closed or merged PR metadata (default 3600 seconds). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.retroScanIntervalS || ''))}" placeholder="${esc(String(retroDefaults.retroScanIntervalS || 3600))}" data-change-action="markDirty" data-arg0="features" data-arg1="retroScanIntervalS" data-arg-types="s,s,N"><div class="config-help">0 = default. Requires restart.</div></div>
              <div class="config-field"><label>Recent-closed window (s) ${yamlHint('retro.recent_closed_window_s')} ${settingHelpMark('retro-lane', '', 'Retro recent-closed window', `Only beads completed within this many seconds are analysed (hive.yaml.example suggests 604800, one week). 0 applies no window, so every completed bead is eligible.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.retroRecentClosedWindowS || ''))}" placeholder="0 (no window)" data-change-action="markDirty" data-arg0="features" data-arg1="retroRecentClosedWindowS" data-arg-types="s,s,N"><div class="config-help">0 = no window. Requires restart.</div></div>
            </div>
            <div class="config-field-row">
              <div class="config-field"><label>Max fix attempts ${yamlHint('retro.max_fix_attempts')} ${settingHelpMark('retro-lane', '', 'Retro max fix attempts', `A finding is filed when a PR needed at least this many failed CI/fix attempts (default 3). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.retroMaxFixAttempts || ''))}" placeholder="${esc(String(retroDefaults.retroMaxFixAttempts || 3))}" data-change-action="markDirty" data-arg0="features" data-arg1="retroMaxFixAttempts" data-arg-types="s,s,N"><div class="config-help">0 = default. Requires restart.</div></div>
              <div class="config-field"><label>Max kicks ${yamlHint('retro.max_kicks')} ${settingHelpMark('retro-lane', '', 'Retro max kicks', `A finding is filed when a bead received at least this many kicks before completion (default 5). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.retroMaxKicks || ''))}" placeholder="${esc(String(retroDefaults.retroMaxKicks || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="retroMaxKicks" data-arg-types="s,s,N"><div class="config-help">0 = default. Requires restart.</div></div>
              <div class="config-field"><label>Long-stall days ${yamlHint('retro.long_stall_days')} ${settingHelpMark('retro-lane', '', 'Retro long-stall days', `A finding is filed when a bead took longer than this many days from claim to close (default 7). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.retroLongStallDays || ''))}" placeholder="${esc(String(retroDefaults.retroLongStallDays || 7))}" data-change-action="markDirty" data-arg0="features" data-arg1="retroLongStallDays" data-arg-types="s,s,N"><div class="config-help">0 = default. Requires restart.</div></div>
            </div>
          </details>
          <div class="config-toggle mt-5">
            <div class="config-toggle-switch ${formalAvailable && f.formalEnabled ? 'on' : ''} ${formalAvailable ? '' : 'disabled'}" data-action="${formalAvailable ? 'toggleConfigSwitch' : ''}" data-section="features" data-key="formalEnabled" data-disabled="${formalAvailable ? 'false' : 'true'}" title="${formalAvailable ? '' : 'Requires ACMM L' + formalMinACMMLevel + '+'}"></div>
            <span class="config-toggle-label">Formal verification (quality lane) ${settingHelpMark('formal-verification', '', 'Formal verification (quality lane)', `OFF by default; effective only at ACMM L5 and L6; when on, the quality agent may author Spin/Promela models under formal/&lt;subsystem&gt;/, add a path-gated reporting-only CI job, and keep one deduplicated issue per violated property; see src/docs/formal-verification.md.`)}</span>
          </div>
          ${formalAvailable ? '' : `<p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Requires ACMM L${formalMinACMMLevel}+</p>`}
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Audit publication ${settingHelpMark('audit-campaign', 'publication', 'Audit publication', `The audit campaign's authorized issue publisher: files each validated finding as exactly one issue through the mutation journal, and routes security-sensitive findings to a private channel instead. Off by default; see src/docs/audit-campaign.md.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${publicationAvailable && f.publicationEnabled ? 'on' : ''} ${publicationAvailable ? '' : 'disabled'}" data-action="${publicationAvailable ? 'toggleConfigSwitch' : ''}" data-section="features" data-key="publicationEnabled" data-disabled="${publicationAvailable ? 'false' : 'true'}" title="${publicationAvailable ? '' : 'Requires ACMM L' + publicationMinACMMLevel + '+'}"></div>
            <span class="config-toggle-label">Audit issue publisher ${settingHelpMark('audit-campaign', 'publication', 'Audit issue publisher', `OFF by default; effective only at ACMM L3 and above and only in the enforce convergence mode (shadow and off never write). When on, each validated audit finding is filed once as an issue carrying its finding marker, Hive-Run trailer, and run link; a rerun replays the recorded issue instead of filing again. Requires a campaign owner below; see src/docs/audit-campaign.md.`)}</span>
          </div>
          ${publicationAvailable ? '' : `<p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Requires ACMM L${publicationMinACMMLevel}+</p>`}
          <div class="config-field" style="margin-top:10px">
            <label>Campaign owner ${yamlHint('publication.owner')} ${settingHelpMark('audit-campaign', 'publication', 'Campaign owner', `The maintainer principal every publication runs under and the actor on the outcome ledger. Publication stays off until an owner is named; the engine identity is never used.`)}</label>
            <input type="text" value="${esc(f.publicationOwner || '')}" placeholder="maintainer login" data-change-action="markDirty" data-arg0="features" data-arg1="publicationOwner" data-arg-types="s,s,w">
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Private disclosure channel ${settingHelpMark('audit-campaign', 'publication', 'Private disclosure channel', `Where security-sensitive findings go instead of a public issue: repo:owner/name files them in that private repository, notify sends only the title and finding hash to the operator notifier. A sensitive finding with no channel is refused and audited, never filed publicly.`)}</label>
            <input type="text" value="${esc(f.publicationPrivateChannel || '')}" placeholder="repo:owner/security-intake or notify" data-change-action="markDirty" data-arg0="features" data-arg1="publicationPrivateChannel" data-arg-types="s,s,w">
          </div>
        </div>
        ${renderGovReleaseSentinelSection((_configState.data || {}).release_sentinel || {})}

        <div class="settings-subsection">
          <div class="settings-subsection-title">Compliance posture windows ${settingHelpMark('settings', 'features', 'Compliance posture windows', `Look-back and retention of the compliance posture checks.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Posture look-back (days) ${yamlHint('compliance.posture_checks.window_days')} ${settingHelpMark('settings', 'features', 'Posture look-back', `How far back the posture checks that inspect merged PRs look, 1 to 90 days. 0 uses the default (${esc(String(platformDefaults.compliancePostureWindowDays || 30))}).`)}</label><input type="number" min="0" max="90" step="1" value="${esc(String(f.compliancePostureWindowDays || ''))}" placeholder="${esc(String(platformDefaults.compliancePostureWindowDays || 30))}" data-change-action="markDirty" data-arg0="features" data-arg1="compliancePostureWindowDays" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Posture history (days) ${yamlHint('compliance.posture_checks.history_days')} ${settingHelpMark('settings', 'features', 'Posture history', `How long posture-check results are kept, 30 to 1095 days. 0 uses the default (${esc(String(platformDefaults.compliancePostureHistoryDays || 365))}).`)}</label><input type="number" min="0" max="1095" step="1" value="${esc(String(f.compliancePostureHistoryDays || ''))}" placeholder="${esc(String(platformDefaults.compliancePostureHistoryDays || 365))}" data-change-action="markDirty" data-arg0="features" data-arg1="compliancePostureHistoryDays" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-help">Applies on the next posture pass.</div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Shared-CI recovery ${settingHelpMark('settings', 'features', 'Shared-CI recovery', `When one check fails across many PRs at once, the hive files a [shared-ci] tracking issue. Once that incident is over (the issue is closed, or its check has passed on the PR's base branch again) the rerun sweep re-runs the failed jobs of each PR the incident held red. If a merged workflow, Dockerfile or Go module change closed the incident, a re-run cannot see the fix, so the sweep merges the base branch into the hive's own PRs instead, and re-runs their failed jobs only when that update is refused. It acts once per PR per incident and leaves a short note on the PR.`)}</div>
          <div class="config-toggle" data-setting-key="shared_ci_rerun.enabled">
            <div class="config-toggle-switch ${f.sharedCiRerunEnabled !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="sharedCiRerunEnabled"></div>
            <span class="config-toggle-label">Re-run PRs after a shared-CI incident ${yamlHint('shared_ci_rerun.enabled')} ${settingHelpMark('settings', 'features', 'Re-run PRs after a shared-CI incident', `On by default. Re-running failed jobs needs Actions: Read and write on the App, which is optional. Without it GitHub refuses each re-run (403) and the PR gets a note asking a maintainer to re-run it; turn this off to stop those attempts and notes. Applies from the next sweep.`)}</span>
          </div>
        </div>
        `)}

        ${featuresSectionHtml('chat', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Config assist ${yamlHint('chat.config_assist')} ${settingHelpMark('settings', 'features', 'Config assist', `Lets Hive Chat propose config changes (model, reasoning effort, cadence) for an owner to confirm, instead of only answering questions, and picks the model for the proposal turn. Owner-only; persisted and audited as config_chat_assist.`)}</div>
          <div id="cfg-chat-assist-host"><div class="fs-sm text-muted">Loading…</div></div>
        </div>
        `)}

        ${featuresSectionHtml('integrations', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Observability</div>
          <p class="config-help">OpenTelemetry YAML keys: <code>otel.enabled</code>, <code>otel.endpoint</code>, <code>otel.headers.&lt;key&gt;</code>, <code>otel.insecure</code>, <code>otel.sample_ratio</code>, <code>otel.service_name</code>.</p>
          <div class="config-toggle" data-setting-key="otel.enabled">
            <div class="config-toggle-switch ${f.tracingEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="tracingEnabled"></div>
            <span class="config-toggle-label">OpenTelemetry export enabled ${settingHelpMark('settings', 'features', 'OpenTelemetry export enabled', `Exports OTLP/HTTP spans for hub/agent activity. Zero overhead when off. When on, traces export to your OTLP collector — view them in Grafana/Jaeger.`)}</span>
          </div>
          <details style="margin:10px 0 0" open><summary style="cursor:pointer;color:var(--muted);font-size:0.78rem;font-weight:600">Advanced OpenTelemetry</summary>
            <div class="config-field" data-setting-key="otel.endpoint"><label>Endpoint ${settingHelpMark('settings', 'features', 'Endpoint', `Collector endpoint (e.g. https://otel-collector:4318). Leave empty to fall back to the standard OTEL_EXPORTER_OTLP_ENDPOINT env var.`)}</label><input type="text" value="${esc(f.tracingEndpoint || '')}" placeholder="https://otel-collector:4318" data-change-action="markDirty" data-arg0="features" data-arg1="tracingEndpoint" data-arg-types="s,s,w"></div>
            <div class="config-field-row">
              <div class="config-field" data-setting-key="otel.service_name"><label>Service name ${settingHelpMark('settings', 'features', 'Service name', `The service.name resource attribute stamped on every exported span. Set it to something that identifies this hive so you can tell it apart from other hives in a shared collector. Defaults to &quot;hive&quot; when empty.`)}</label><input type="text" value="${esc(f.otelServiceName || '')}" placeholder="hive" data-change-action="markDirty" data-arg0="features" data-arg1="otelServiceName" data-arg-types="s,s,w"></div>
              <div class="config-field" data-setting-key="otel.sample_ratio"><label>Sample ratio ${settingHelpMark('settings', 'features', 'Sample ratio', `Head-based sampling ratio between 0 and 1 — the fraction of traces exported. The default 0 is special-cased to mean sample everything, not nothing, so leaving it alone exports all traces.`)}</label><input type="number" min="0" max="1" step="0.01" value="${f.tracingSampleRatio || 0}" data-change-action="gh57"><span style="font-size:0.65rem;color:var(--muted)">0 means sample all.</span></div>
            </div>
            <div class="config-toggle" data-setting-key="otel.insecure"><div class="config-toggle-switch ${f.otelInsecure ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="otelInsecure"></div><span class="config-toggle-label">Allow insecure OTLP transport ${settingHelpMark('settings', 'features', 'Allow insecure OTLP transport', `Permits plain HTTP to the collector instead of TLS. Only appropriate for a collector reached over a trusted network, such as one in the same cluster; on any other path the spans travel unencrypted.`)}</span></div>
            <div class="config-field" data-setting-key="otel.headers.<key>"><label>Headers <span style="font-weight:400;color:var(--muted)">(write-only, one key=value per line)</span> ${settingHelpMark('settings', 'features', 'Headers', `Extra HTTP headers sent with every OTLP export, typically an authorization header for a hosted collector. Write-only: values are stored but never echoed back to this form, so the box reads empty even when headers are set. \${VAR} references are expanded from the hive environment.`)}</label><textarea rows="3" style="width:100%;resize:vertical;font-family:var(--font-mono);font-size:0.74rem" placeholder="authorization=\${OTEL_EXPORTER_TOKEN}" data-change-action="parseOtelHeaders" data-arg-types="v"></textarea><div class="fs-xs text-muted mt-2">${f.otelHasHeaders ? 'Headers are configured; values are never echoed back.' : 'No headers configured.'} <button class="hv-btn btn-primary btn-sm" type="button" data-action="gh58">Clear saved headers</button></div></div>
          </details>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Linear Agent ${settingHelpMark('linear-agent', '', 'Linear Agent', `Connect this hive to a Linear workspace as a first-class agent (RFC #4492 Part 2). Once connected the hive is assignable and @-mentionable in Linear; delegating an issue to it opens an agent session that kicks the configured session agent. Requires LINEAR_CLIENT_ID / LINEAR_CLIENT_SECRET / LINEAR_WEBHOOK_SECRET on the hive.`)}</div>
          <div id="linear-agent-panel" style="font-size:0.72rem;color:var(--muted)">Loading…</div>
          <div class="config-field" style="margin-top:10px">
            <button class="hv-btn btn-secondary btn" data-action="linearAgentConnect">Connect workspace</button>
            <button class="hv-btn btn-secondary btn" data-action="linearAgentDisconnect">Disconnect</button>
            <button class="hv-btn btn-secondary btn" data-action="loadLinearAgentStatus">Refresh</button>
          </div>
        </div>
        <div class="hv-upstream-watch">
          <div class="hv-upstream-watch-title">Upstream Watch ${settingHelpMark('upstream-watch', 'configuration', 'Upstream Watch', `Divergence between each watched fork and the upstream it follows (#9969): the watermark and last run, how much has been surfaced, ported or dismissed, and the recent upstream refs with their fork issue. Switch the watch on, set the poll interval, and add, edit or remove the forks it follows here — changes are saved to upstream_watch in hive.yaml and take effect on the next poll. Sources are releases, merged PRs, and — for upstreams that push straight to a branch — direct commits, which file one rolling sync issue per branch.`)}</div>
          <div id="upstream-watch-panel" class="hv-upstream-watch-panel">Loading…</div>
          <div class="config-field mt-5">
            <button class="hv-btn btn-secondary btn" data-action="loadUpstreamWatch">Refresh</button>
          </div>
        </div>
        ${renderGovFleetReportSection((_configState.data || {}).fleet_report || {})}

        <div class="settings-subsection">
          <div class="settings-subsection-title">GitLab, Gitea and Forgejo forges ${settingHelpMark('settings', 'features', 'GitLab, Gitea and Forgejo forges', `Used only when the project forge is set to gitlab, gitea or forgejo. Tokens are never stored in config: each forge names the environment variable that holds its token.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>GitLab URL ${yamlHint('gitlab.gitlab_url')} ${settingHelpMark('settings', 'features', 'GitLab URL', `GitLab instance root, e.g. https://gitlab.example.com. Empty uses ${esc(platformDefaults.gitlabUrl || 'https://gitlab.com')}.`)}</label><input type="text" value="${esc(f.gitlabUrl || '')}" placeholder="${esc(platformDefaults.gitlabUrl || 'https://gitlab.com')}" data-change-action="markDirty" data-arg0="features" data-arg1="gitlabUrl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>GitLab token env var ${yamlHint('gitlab.token_env')} ${settingHelpMark('settings', 'features', 'GitLab token env var', `The NAME of the environment variable holding the GitLab token, never the token itself.`)}</label><input type="text" value="${esc(f.gitlabTokenEnv || '')}" placeholder="${esc(platformDefaults.gitlabTokenEnv || 'GITLAB_TOKEN')}" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="gitlabTokenEnv" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>GitLab token file ${yamlHint('gitlab.token_file')} ${settingHelpMark('settings', 'features', 'GitLab token file', `A file holding the GitLab token, under /secrets or /data/secrets. When set it is used instead of the env var. Never the token itself.`)}</label><input type="text" value="${esc(f.gitlabTokenFile || '')}" placeholder="/secrets/gitlab/token" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="gitlabTokenFile" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Gitea URL ${yamlHint('gitea.gitea_url')} ${settingHelpMark('settings', 'features', 'Gitea URL', `Gitea or Forgejo instance root, e.g. https://codeberg.org. There is no default; it is required for the Gitea forge.`)}</label><input type="text" value="${esc(f.giteaUrl || '')}" placeholder="https://gitea.example.com" data-change-action="markDirty" data-arg0="features" data-arg1="giteaUrl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Gitea token env var ${yamlHint('gitea.token_env')} ${settingHelpMark('settings', 'features', 'Gitea token env var', `The NAME of the environment variable holding the Gitea token, never the token itself.`)}</label><input type="text" value="${esc(f.giteaTokenEnv || '')}" placeholder="${esc(platformDefaults.giteaTokenEnv || 'GITEA_TOKEN')}" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="giteaTokenEnv" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Gitea token file ${yamlHint('gitea.token_file')} ${settingHelpMark('settings', 'features', 'Gitea token file', `A file holding the Gitea token, under /secrets or /data/secrets. When set it is used instead of the env var. Never the token itself.`)}</label><input type="text" value="${esc(f.giteaTokenFile || '')}" placeholder="/secrets/gitea/token" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="giteaTokenFile" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>Forgejo URL ${yamlHint('forgejo.forgejo_url')} ${settingHelpMark('settings', 'features', 'Forgejo URL', `Forgejo instance root, e.g. https://codeberg.org. There is no default; it is required for the Forgejo forge.`)}</label><input type="text" value="${esc(f.forgejoUrl || '')}" placeholder="https://forgejo.example.com" data-change-action="markDirty" data-arg0="features" data-arg1="forgejoUrl" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Forgejo token env var ${yamlHint('forgejo.token_env')} ${settingHelpMark('settings', 'features', 'Forgejo token env var', `The NAME of the environment variable holding the Forgejo token, never the token itself.`)}</label><input type="text" value="${esc(f.forgejoTokenEnv || '')}" placeholder="${esc(platformDefaults.forgejoTokenEnv || 'FORGEJO_TOKEN')}" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="forgejoTokenEnv" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Forgejo token file ${yamlHint('forgejo.token_file')} ${settingHelpMark('settings', 'features', 'Forgejo token file', `A file holding the Forgejo token, under /secrets or /data/secrets. When set it is used instead of the env var. Never the token itself.`)}</label><input type="text" value="${esc(f.forgejoTokenFile || '')}" placeholder="/secrets/forgejo/token" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="forgejoTokenFile" data-arg-types="s,s,w"></div>
          </div>
          ${f.forgejoSharedTokenWarning ? `<div class="config-help config-toggle-note-warn" data-testid="forgejo-shared-token-warning">${esc(f.forgejoSharedTokenWarning)}</div>` : ''}
          <div class="config-help">Requires restart: the forge client is built at boot. A rotated token file needs no restart, because it is read each time the token is needed.</div>
        </div>

        <div class="settings-subsection">
          <div class="settings-subsection-title">Standalone deployment ${settingHelpMark('settings', 'features', 'Standalone deployment', `How the dashboard upgrade button reaches a Podman/Quadlet or Docker Compose host. Kubernetes hives upgrade through the hub and ignore these.`)}</div>
          <div class="config-field-row">
            <div class="config-field"><label>Podman mode ${yamlHint('deployment.podman_mode')} ${settingHelpMark('settings', 'features', 'Podman mode', `rootless or rootful, matching how the Quadlet units were installed. Unset means the dashboard cannot tell and shows the host upgrade command instead. HIVE_DEPLOYMENT_PODMAN_MODE overrides it.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="deploymentPodmanMode" data-arg-types="s,s,v"><option value=""${!f.deploymentPodmanMode ? ' selected' : ''}>not set</option>${['rootless', 'rootful'].map(m => `<option value="${m}"${f.deploymentPodmanMode === m ? ' selected' : ''}>${m}</option>`).join('')}</select></div>
            <div class="config-field"><label>Upgrade request dir ${yamlHint('deployment.upgrade_request_dir')} ${settingHelpMark('settings', 'features', 'Upgrade request dir', `Directory shared with the host where the dashboard drops an upgrade request for hive-upgrade.service to pick up. Must match the host side. HIVE_DEPLOYMENT_UPGRADE_REQUEST_DIR overrides it.`)}</label><input type="text" value="${esc(f.deploymentUpgradeRequestDir || '')}" placeholder="not set" data-change-action="markDirty" data-arg0="features" data-arg1="deploymentUpgradeRequestDir" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field"><label>Upgrade helper ${yamlHint('deployment.upgrade_helper')} ${settingHelpMark('settings', 'features', 'Upgrade helper', `Executable the dashboard runs for Docker Compose upgrades (default /usr/local/libexec/hive-dashboard-upgrade-helper). HIVE_DASHBOARD_UPGRADE_HELPER overrides it.`)}</label><input type="text" value="${esc(f.deploymentUpgradeHelper || '')}" placeholder="/usr/local/libexec/hive-dashboard-upgrade-helper" readonly aria-readonly="true"><div class="config-help">Read-only here: it names a program the dashboard executes, so it is changed in hive.yaml only.</div></div>
          <div class="config-help">Read on each upgrade check, so no restart is needed.</div>
        </div>
        `)}

        ${featuresSectionHtml('experimental', `
        <div class="settings-subsection">
          <div class="settings-subsection-title">External execution ${settingHelpMark('settings', 'features', 'External execution', `Report-only pilot of one externally hosted Flue generation workflow admitted through the contributor protocol (#8361). The engine receives a bounded context bundle and returns a stage receipt; it never receives a repository write credential, a dashboard token, or a publication tool.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.extFlueEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="extFlueEnabled"></div>
            <span class="config-toggle-label">Flue binding (runs.external.flue) ${settingHelpMark('settings', 'features', 'Flue binding (runs.external.flue)', `OFF by default. When on with no mode it runs in shadow: Hive persists admissions and observes but performs no external start and no external mutation. Only mode report-only dispatches, and only to relays that declare the ext-exec/flue capability; a relay without it is refused that work, never handed it as local work. Mode, endpoint and workflow version are set below. Requires a build with the extwork_flue tag; see src/docs/design/external-workflow-admission.md.`)}</span>
          </div>
          <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Mode: <b>${esc(f.extFlueMode || 'off')}</b> · adapter ${f.extFlueLinked ? 'linked into this build' : 'not linked into this build (build tag extwork_flue); the toggle stays inert'} · endpoint ${f.extFlueEndpointSet ? 'configured' : 'not configured'}.</p>
          <div class="config-field-row">
            <div class="config-field"><label>Flue mode ${yamlHint('runs.external.flue.mode')} ${settingHelpMark('settings', 'features', 'Flue mode', `shadow (the default when enabled) persists and observes admissions but starts nothing external. report-only dispatches one bounded generation workflow to the endpoint below. Has no effect while the binding is off.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="extFlueMode" data-arg-types="s,s,v">${(Array.isArray(f.extFlueModes) ? f.extFlueModes : ['shadow', 'report-only']).map(m => `<option value="${esc(m)}"${(f.extFlueModeSetting || runsDefaults.extFlueMode || 'shadow') === m ? ' selected' : ''}>${esc(m)}</option>`).join('')}</select></div>
            <div class="config-field"><label>Flue endpoint ${yamlHint('runs.external.flue.endpoint')} ${settingHelpMark('settings', 'features', 'Flue endpoint', `Base URL of the Flue runtime, e.g. http://127.0.0.1:8585. Never a credential: URLs with a user or password are rejected.`)}</label><input type="text" value="${esc(f.extFlueEndpoint || '')}" placeholder="http://127.0.0.1:8585" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="extFlueEndpoint" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Flue workflow version ${yamlHint('runs.external.flue.workflow_version')} ${settingHelpMark('settings', 'features', 'Flue workflow version', `The engine workflow version the runtime must advertise, e.g. flue-fixture/1.0.0. A runtime advertising another version is refused.`)}</label><input type="text" value="${esc(f.extFlueWorkflowVersion || '')}" placeholder="not pinned" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="extFlueWorkflowVersion" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.extOmpEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="extOmpEnabled"></div>
            <span class="config-toggle-label">OMP workbench host (runs.external.omp) ${settingHelpMark('settings', 'features', 'OMP workbench host (runs.external.omp)', `OFF by default and independent of the Flue toggle. An already-running OMP workbench takes a lease over the contributor relay it already holds: it sees the assignment summary, must accept before the bounded context bundle is delivered, reports progress, and ends with a stage receipt that Hive verifies. Report-only: no repository credential, no dashboard token; OMP is unconfined (T3), so write-capable stages are refused outright. Only relays declaring ext-exec/omp are offered this work. Requires a build with the extwork_omp tag; see src/docs/design/external-workflow-admission.md.`)}</span>
          </div>
          <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Mode: <b>${esc(f.extOmpMode || 'off')}</b> · adapter ${f.extOmpLinked ? 'linked into this build' : 'not linked into this build (build tag extwork_omp); the toggle stays inert'} · workflow version ${f.extOmpVersionSet ? 'pinned' : 'not pinned'}.</p>
          <div class="config-field-row">
            <div class="config-field"><label>OMP mode ${yamlHint('runs.external.omp.mode')} ${settingHelpMark('settings', 'features', 'OMP mode', `shadow (the default when enabled) observes only. report-only offers read-only stages to workbenches that declared ext-exec/omp. Has no effect while the host is off.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="extOmpMode" data-arg-types="s,s,v">${(Array.isArray(f.extOmpModes) ? f.extOmpModes : ['shadow', 'report-only']).map(m => `<option value="${esc(m)}"${(f.extOmpModeSetting || runsDefaults.extFlueMode || 'shadow') === m ? ' selected' : ''}>${esc(m)}</option>`).join('')}</select></div>
            <div class="config-field"><label>OMP workflow version ${yamlHint('runs.external.omp.workflow_version')} ${settingHelpMark('settings', 'features', 'OMP workflow version', `The workbench workflow version a peer must declare before it is offered work.`)}</label><input type="text" value="${esc(f.extOmpWorkflowVersion || '')}" placeholder="not pinned" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="extOmpWorkflowVersion" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-toggle mt-5">
            <div class="config-toggle-switch ${f.extVibeKanbanEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="extVibeKanbanEnabled"></div>
            <span class="config-toggle-label">vibe-kanban host ${yamlHint('runs.external.vibe_kanban.enabled')} ${settingHelpMark('settings', 'features', 'vibe-kanban host', `OFF by default and independent of the Flue and OMP toggles. Hands report-only stages to a local vibe-kanban board through its MCP server. When on with no mode it runs in shadow and starts nothing. Only relays declaring ext-exec/vibe-kanban are offered this work.`)}</span>
          </div>
          <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-3) var(--sp-0) var(--sp-0)">Mode: <b>${esc(f.extVibeKanbanMode || 'off')}</b> · adapter ${f.extVibeKanbanLinked ? 'linked into this build' : 'not linked into this build; the toggle stays inert'}.</p>
          <div class="config-field-row">
            <div class="config-field"><label>vibe-kanban mode ${yamlHint('runs.external.vibe_kanban.mode')} ${settingHelpMark('settings', 'features', 'vibe-kanban mode', `shadow (the default when enabled) observes only. report-only creates board work for read-only stages. Has no effect while the host is off.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="extVibeKanbanMode" data-arg-types="s,s,v">${(Array.isArray(f.extOmpModes) ? f.extOmpModes : ['shadow', 'report-only']).map(m => `<option value="${esc(m)}"${(f.extVibeKanbanModeSetting || runsDefaults.extFlueMode || 'shadow') === m ? ' selected' : ''}>${esc(m)}</option>`).join('')}</select></div>
            <div class="config-field"><label>Project ID ${yamlHint('runs.external.vibe_kanban.project_id')} ${settingHelpMark('settings', 'features', 'vibe-kanban project ID', `The vibe-kanban project that receives the work. Required for the host to start.`)}</label><input type="text" value="${esc(f.extVibeKanbanProjectId || '')}" placeholder="not set" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="extVibeKanbanProjectId" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>Workflow version ${yamlHint('runs.external.vibe_kanban.workflow_version')} ${settingHelpMark('settings', 'features', 'vibe-kanban workflow version', `The workflow version the host must declare.`)}</label><input type="text" value="${esc(f.extVibeKanbanWorkflowVersion || '')}" placeholder="not pinned" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="extVibeKanbanWorkflowVersion" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label>State dir ${yamlHint('runs.external.vibe_kanban.state_dir')} ${settingHelpMark('settings', 'features', 'vibe-kanban state dir', `Absolute directory for the adapter's dispatch records. Empty uses the vibe-kanban folder under the external-execution record dir.`)}</label><input type="text" value="${esc(f.extVibeKanbanStateDir || '')}" placeholder="default" data-change-action="markDirty" data-arg0="features" data-arg1="extVibeKanbanStateDir" data-arg-types="s,s,w"></div>
            <div class="config-field"><label>MCP command ${yamlHint('runs.external.vibe_kanban.mcp_command')} ${settingHelpMark('settings', 'features', 'vibe-kanban MCP command', `The local command that starts the vibe-kanban MCP server. It is split into argv without a shell.`)}</label><input type="text" value="${esc(f.extVibeKanbanMcpCommand || '')}" placeholder="not set" readonly aria-readonly="true"><div class="config-help">Read-only here: it names a program the hive executes, so it is changed in hive.yaml only.</div></div>
          </div>
          <div class="config-help">Applied live: a binding is rebuilt the next time it is used after any of these settings change.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Long-running runs ${settingHelpMark('settings', 'features', 'Long-running runs', `The spec, plan, and implement stages on one lease. Off by default; an absent runs block is zero behaviour change.`)}</div>
          <div class="config-field">
            <label for="runs-engine">Planning engine ${yamlHint('runs.engine')} ${settingHelpMark('settings', 'features', 'Planning engine', `The registered engine that observes spec and plan documents. Spektacular is the default. Selecting an engine does not turn it on: its own enabled switch below decides that, and a selected engine that is off installs no stage observer.`)}</label>
            <select id="runs-engine" data-change-action="markDirty" data-arg0="features" data-arg1="runsEngine" data-arg-types="s,s,v">${runsEngineOptions}</select>
            <div class="config-help">Each engine reads its own runs block. The selector never moves or copies another engine's settings.</div>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.spektacularEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="spektacularEnabled"></div>
            <span class="config-toggle-label">Spek stage runner ${settingHelpMark('spektacular', '', 'Spek stage runner', `Polls the spektacular status verb for every active stage lease and advances the lease when the artifact reaches document_status final. A lease that expires without final is retried up to runs.max_stage_retries (${esc(String(f.maxStageRetries || ''))}) and then escalated for a decision. Hive never opens a Spek file; see src/docs/spektacular.md.`)}</span>
          </div>
          <div class="config-field" style="margin-top:10px">
            <label>Spektacular binary ${yamlHint('runs.spektacular.binary')} ${settingHelpMark('spektacular', '', 'Spektacular binary', `Path of the spektacular executable the runner shells out to. Empty resolves spektacular through PATH.`)}</label>
            <input type="text" value="${esc(f.spektacularBinary || '')}" placeholder="spektacular" data-change-action="markDirty" data-arg0="features" data-arg1="spektacularBinary" data-arg-types="s,s,w">
            <p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-2) var(--sp-0) var(--sp-0)">Poll every ${esc(String(f.spektacularPollS || ''))}s (runs.spektacular.poll_interval_s, yaml only).</p>
          </div>
          <div class="settings-subsection-title mt-5">OpenSpec engine</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.openspecEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="openspecEnabled"></div>
            <span class="config-toggle-label">Enable the OpenSpec engine ${yamlHint('runs.openspec.enabled')} ${settingHelpMark('settings', 'features', 'OpenSpec engine', `The optional OpenSpec planning engine. It observes a run only when runs.engine selects openspec and this switch is on; enabling it also turns on the run-stage work source. See src/docs/spektacular.md for how its stages map.`)}</span>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label for="ext-openspec-binary">Binary ${yamlHint('runs.openspec.binary')} ${settingHelpMark('settings', 'features', 'OpenSpec binary', `Path of the openspec executable the engine shells out to. Empty resolves openspec through PATH.`)}</label><input id="ext-openspec-binary" type="text" value="${esc(f.openspecBinary || '')}" placeholder="${esc(runsDefaults.openspecBinary || 'openspec')}" data-change-action="markDirty" data-arg0="features" data-arg1="openspecBinary" data-arg-types="s,s,w"></div>
            <div class="config-field"><label for="ext-openspec-poll">Poll interval seconds ${yamlHint('runs.openspec.poll_interval_s')} ${settingHelpMark('settings', 'features', 'OpenSpec poll interval', `Seconds between status calls for one active OpenSpec stage. Must be at least one.`)}</label><input id="ext-openspec-poll" type="number" min="1" step="1" value="${esc(String(f.openspecPollIntervalS || runsDefaults.openspecPollIntervalS || ''))}" data-change-action="markDirty" data-arg0="features" data-arg1="openspecPollIntervalS" data-arg-types="s,s,N"></div>
          </div>
          <div class="settings-subsection-title mt-5">Spec Kit engine</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.speckitEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="speckitEnabled"></div>
            <span class="config-toggle-label">Enable the Spec Kit engine ${yamlHint('runs.speckit.enabled')} ${settingHelpMark('settings', 'features', 'Spec Kit engine', `The optional Spec Kit planning engine. It observes a run only when runs.engine selects speckit and this switch is on; enabling it also turns on the run-stage work source. See src/docs/spektacular.md for how its stages map.`)}</span>
          </div>
          <div class="config-field-row">
            <div class="config-field"><label for="ext-speckit-binary">Binary ${yamlHint('runs.speckit.binary')} ${settingHelpMark('settings', 'features', 'Spec Kit binary', `Path of the specify executable the engine shells out to. Empty resolves specify through PATH.`)}</label><input id="ext-speckit-binary" type="text" value="${esc(f.speckitBinary || '')}" placeholder="${esc(runsDefaults.speckitBinary || 'specify')}" data-change-action="markDirty" data-arg0="features" data-arg1="speckitBinary" data-arg-types="s,s,w"></div>
            <div class="config-field"><label for="ext-speckit-poll">Poll interval seconds ${yamlHint('runs.speckit.poll_interval_s')} ${settingHelpMark('settings', 'features', 'Spec Kit poll interval', `Seconds between status calls for one active Spec Kit stage. Must be at least one.`)}</label><input id="ext-speckit-poll" type="number" min="1" step="1" value="${esc(String(f.speckitPollIntervalS || runsDefaults.speckitPollIntervalS || ''))}" data-change-action="markDirty" data-arg0="features" data-arg1="speckitPollIntervalS" data-arg-types="s,s,N"></div>
          </div>
          <div class="settings-subsection-title mt-5">Stage checkpoints ${settingHelpMark('settings', 'features', 'Stage checkpoints', `A checkpoint holds the run at a stage boundary until the owner approves. All three are on when unset.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsCheckpointSpec !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsCheckpointSpec"></div>
            <span class="config-toggle-label">Hold after spec ${yamlHint('runs.checkpoints.spec')} ${settingHelpMark('settings', 'features', 'Hold after spec', `Wait for owner approval before the plan stage starts. On by default.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsCheckpointPlan !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsCheckpointPlan"></div>
            <span class="config-toggle-label">Hold after plan ${yamlHint('runs.checkpoints.plan')} ${settingHelpMark('settings', 'features', 'Hold after plan', `Wait for owner approval before the implement stage starts. On by default.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${checkpointImplementAvailable && f.runsCheckpointImplement !== false ? 'on' : ''} ${checkpointImplementAvailable ? '' : 'disabled'}" data-action="${checkpointImplementAvailable ? 'toggleConfigSwitch' : ''}" data-section="features" data-key="runsCheckpointImplement"></div>
            <span class="config-toggle-label">Hold before implement lands ${yamlHint('runs.checkpoints.implement')} ${settingHelpMark('settings', 'features', 'Hold before implement lands', `The last gate in front of code changes. On by default. Turning it off is honoured only at ACMM L${esc(String(runsDefaults.implementCheckpointMinAcmm || 5))}+; below that the checkpoint keeps holding.`)}</span>
          </div>
          ${checkpointImplementAvailable ? '' : `<p style="font-size:0.72rem;color:var(--muted);margin:6px 0 0">Requires ACMM L${checkpointImplementMinACMMLevel}+</p>`}
          <div class="config-field-row">
            <div class="config-field"><label>Checkpoint wait timeout (s) ${yamlHint('runs.wait_timeout_seconds')} ${settingHelpMark('settings', 'features', 'Checkpoint wait timeout', `How long a checkpoint waits for owner approval before it escalates (default ${esc(String(runsDefaults.runsWaitTimeoutSeconds || 3600))} seconds). It also floors how far a held plan lease is extended. 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.runsWaitTimeoutSeconds || ''))}" placeholder="${esc(String(runsDefaults.runsWaitTimeoutSeconds || 3600))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsWaitTimeoutSeconds" data-arg-types="s,s,N"><div class="config-help">0 = default.</div></div>
            <div class="config-field"><label>Timed-out severity ${yamlHint('runs.wait_severity')} ${settingHelpMark('settings', 'features', 'Timed-out checkpoint severity', `Escalation severity for a checkpoint that waited past the timeout. decision means a person must choose; info is a notice only. Empty uses ${esc(runsDefaults.runsWaitSeverity || 'decision')}.`)}</label><select data-change-action="markDirty" data-arg0="features" data-arg1="runsWaitSeverity" data-arg-types="s,s,v"><option value=""${!f.runsWaitSeverity ? ' selected' : ''}>default (${esc(runsDefaults.runsWaitSeverity || 'decision')})</option>${(Array.isArray(f.runsWaitSeverities) ? f.runsWaitSeverities : ['decision', 'info']).map(v => `<option value="${esc(v)}"${f.runsWaitSeverity === v ? ' selected' : ''}>${esc(v)}</option>`).join('')}</select></div>
          </div>
          <div class="settings-subsection-title mt-5">Incoming issue triage ${settingHelpMark('settings', 'features', 'Incoming issue triage', `Classifies each actionable issue as direct-fix, spec-run or needs-clarification before dispatch. Spec verdicts also need the Spek stage runner. The spec and fix label lists (runs.triage.spec_labels, runs.triage.fix_labels) are yaml-only.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsTriageEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsTriageEnabled"></div>
            <span class="config-toggle-label">Run triage enabled ${yamlHint('runs.triage.enabled')} ${settingHelpMark('settings', 'features', 'Run triage enabled', `Off by default.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsTriageClarifyComment !== false ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsTriageClarifyComment"></div>
            <span class="config-toggle-label">Post clarification comment ${yamlHint('runs.triage.clarify_comment')} ${settingHelpMark('settings', 'features', 'Post clarification comment', `Post one comment asking the reporter for more detail when an issue needs clarification. On by default.`)}</span>
          </div>
          <div class="config-field"><label>Minimum body length ${yamlHint('runs.triage.min_body_chars')} ${settingHelpMark('settings', 'features', 'Minimum body length', `An issue whose trimmed body is shorter than this many characters is marked needs-clarification (default ${esc(String(runsDefaults.runsTriageMinBodyChars || 80))}). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.runsTriageMinBodyChars || ''))}" placeholder="${esc(String(runsDefaults.runsTriageMinBodyChars || 80))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriageMinBodyChars" data-arg-types="s,s,N"><div class="config-help">0 = default.</div></div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsTriageClarityGateEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsTriageClarityGateEnabled"></div>
            <span class="config-toggle-label">Clarity gate ${yamlHint('runs.triage.clarity_gate.enabled')} ${settingHelpMark('settings', 'features', 'Clarity gate', `Before an agent claims a human-filed issue, score how clearly it states a goal, acceptance criteria and scope. Below the threshold Hive asks the author once and parks the issue with needs-spec instead of claiming it. Works without Run triage. Off by default.`)}</span>
          </div>
          <div class="config-field"><label>Clarity threshold ${yamlHint('runs.triage.clarity_gate.threshold')} ${settingHelpMark('settings', 'features', 'Clarity threshold', `Clarity score (0-100) an issue needs to stay in the agent queue (default ${esc(String(runsDefaults.runsTriageClarityGateThreshold || 60))}). Goal 25, acceptance criteria 35, scope 20, detail 20; an open choice or TBD subtracts 30. 0 uses the default.`)}</label><input type="number" min="0" max="100" step="1" value="${esc(String(f.runsTriageClarityGateThreshold || ''))}" placeholder="${esc(String(runsDefaults.runsTriageClarityGateThreshold || 60))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriageClarityGateThreshold" data-arg-types="s,s,N"><div class="config-help">0 = default.</div></div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${f.runsTriagePriorArtEnabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="features" data-key="runsTriagePriorArtEnabled"></div>
            <span class="config-toggle-label">Prior-art gate ${yamlHint('runs.triage.prior_art.enabled')} ${settingHelpMark('settings', 'features', 'Prior-art gate', `Before an agent claims a feature, RFC or epic issue, search knowledge beads, settings, merged PRs, closed issues, docs and code for something that already covers it. At or above the threshold a human-filed issue is parked at stage/017-possible-existing with the findings until the author replies /hive decision proceed — <gap> or /hive decision exists; a clanker-filed one auto-closes after runs.triage.prior_art.bot_close_ttl; hive-filed issues get a findings note only. On by default.`)}</span>
          </div>
          <div class="config-field"><label>Prior-art threshold ${yamlHint('runs.triage.prior_art.threshold')} ${settingHelpMark('settings', 'features', 'Prior-art threshold', `Match confidence (0-100) the best finding needs before the gate parks an issue (default ${esc(String(runsDefaults.runsTriagePriorArtThreshold || 70))}): the share of the issue's weighted key terms (identifiers 4, title words 3, body words 1) the finding covers. 0 uses the default.`)}</label><input type="number" min="0" max="100" step="1" value="${esc(String(f.runsTriagePriorArtThreshold || ''))}" placeholder="${esc(String(runsDefaults.runsTriagePriorArtThreshold || 70))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriagePriorArtThreshold" data-arg-types="s,s,N"><div class="config-help">0 = default.</div></div>
          <div class="config-field"><label>Prior-art kinds ${yamlHint('runs.triage.prior_art.kinds[]')} ${settingHelpMark('settings', 'features', 'Prior-art kinds', `Comma-separated issue kinds the gate judges: feature, rfc, epic, enhancement (default ${esc(runsDefaults.runsTriagePriorArtKinds || 'feature, rfc, epic, enhancement')}). Empty uses the default. Bug reports are never gated.`)}</label><input type="text" value="${esc(f.runsTriagePriorArtKinds || '')}" placeholder="${esc(runsDefaults.runsTriagePriorArtKinds || 'feature, rfc, epic, enhancement')}" autocomplete="off" spellcheck="false" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriagePriorArtKinds" data-arg-types="s,s,w"></div>
          <div class="config-field-row">
            <div class="config-field"><label>Prior-art max findings ${yamlHint('runs.triage.prior_art.max_findings')} ${settingHelpMark('settings', 'features', 'Prior-art max findings', `Caps the findings listed in a park comment (default ${esc(String(runsDefaults.runsTriagePriorArtMaxFindings || 5))}). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.runsTriagePriorArtMaxFindings || ''))}" placeholder="${esc(String(runsDefaults.runsTriagePriorArtMaxFindings || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriagePriorArtMaxFindings" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Prior-art max parks per cycle ${yamlHint('runs.triage.prior_art.max_parks_per_cycle')} ${settingHelpMark('settings', 'features', 'Prior-art max parks per cycle', `Caps how many issues one enumeration cycle may park, so enabling the gate on a backlog never floods a repo (default ${esc(String(runsDefaults.runsTriagePriorArtMaxParksPerCycle || 5))}). 0 uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(f.runsTriagePriorArtMaxParksPerCycle || ''))}" placeholder="${esc(String(runsDefaults.runsTriagePriorArtMaxParksPerCycle || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriagePriorArtMaxParksPerCycle" data-arg-types="s,s,N"></div>
          </div>
          <div class="config-field"><label>Prior-art bot close TTL ${yamlHint('runs.triage.prior_art.bot_close_ttl')} ${settingHelpMark('settings', 'features', 'Prior-art bot close TTL', `How long a clanker-filed park waits for a reply before it is closed as already-exists (default ${esc(runsDefaults.runsTriagePriorArtBotCloseTtl || '72h0m0s')}). Go duration; empty uses the default. A negative value that disables auto-close stays yaml-only.`)}</label><input type="text" value="${esc(f.runsTriagePriorArtBotCloseTtl || '')}" placeholder="${esc(runsDefaults.runsTriagePriorArtBotCloseTtl || '72h0m0s')}" data-change-action="markDirty" data-arg0="features" data-arg1="runsTriagePriorArtBotCloseTtl" data-arg-types="s,s,w"></div>
          <div class="config-help">Checkpoint and triage settings are applied live; no restart is needed.</div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Integration orchestration</div>
          <div class="config-help">Default OFF. Coordinates authoring admission above existing preparation and native queues; never replaces CI, review, holds or current-base guards. Advisory cannot block. Enforce requires explicit repository/base scopes and complete runner telemetry. No native queue jumping or GitHub build-window control. 5,000/day is a capacity target, not a measured result.</div>
          <div class="config-field"><label>Mode ${yamlHint('integration_orchestration.mode')} ${settingHelpMark('settings', 'features', 'Integration mode', `Off preserves existing dispatch. Advisory records observations but cannot block. Enforce applies only enrolled, authoritative constraints; it never replaces merge gates.`)}</label>
            <select data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="mode" data-arg-types="s,s,v">
              ${['off','advisory','enforce'].map(m => `<option value="${esc(m)}" ${io.mode === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}
            </select>
          </div>
          <div class="config-field"><label>Exact scopes (one owner/repo#base per line) ${yamlHint('integration_orchestration.scopes[].repo')} ${yamlHint('integration_orchestration.scopes[].base')} ${settingHelpMark('settings', 'features', 'Integration scopes', `At most eight exact repository/base destinations. No wildcard enrollment. Multiple enrolled bases leave issue destination unknown rather than guessing.`)}</label>
            <textarea data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="scope_lines" data-arg-types="s,s,v">${esc((io.scopes || []).map(s => s.repo + '#' + s.base).join('\n'))}</textarea>
          </div>
          <div class="config-field-row">
            ${[
              ['max_active','Active admissions',2,'integration_orchestration.max_active'],
              ['max_jobs','Executed jobs per window',20,'integration_orchestration.max_jobs'],
              ['max_runner_minutes','Runner minutes per window',60,'integration_orchestration.max_runner_minutes'],
              ['max_attempts','Attempt bound',2,'integration_orchestration.max_attempts'],
              ['admission_jobs','Job allocation per admission',1,'integration_orchestration.admission_jobs'],
              ['admission_runner_minutes','Minute allocation per admission',10,'integration_orchestration.admission_runner_minutes']
            ].map(([key,label,def,path]) =>
              `<div class="config-field"><label>${esc(label)} ${yamlHint(path)} ${settingHelpMark('settings', 'features', label, `Validated static admission bound, not a capacity measurement. Outstanding allocations count conservatively alongside actual assigned-runner execution. Missing accounting freezes growth; retries never rerun or cancel GitHub jobs.`)}</label><input type="number" min="1" value="${esc(String(io[key] || def))}" data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="${esc(key)}" data-arg-types="s,s,N"></div>`).join('')}
          </div>
          <div class="config-field-row">
            ${[
              ['lease_ttl','Reservation TTL (minutes)',5,'integration_orchestration.lease_ttl'],
              ['window','Accounting window (minutes)',60,'integration_orchestration.window'],
              ['max_observation_age','Maximum observation age (minutes)',30,'integration_orchestration.max_observation_age']
            ].map(([key,label,def,path]) =>
              `<div class="config-field"><label>${esc(label)} ${yamlHint(path)} ${settingHelpMark('settings', 'features', label, `Lease TTL is 1–15 minutes and clipped to live ownership. Accounting window is 1 minute–24 hours. Maximum observation age is 1–60 minutes; stale observations are unknown, not zero.`)}</label><input type="number" min="1" value="${esc(String(io[key] ? io[key] / (60 * 1e9) : def))}" data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="${esc(key)}_minutes" data-arg-types="s,s,N"></div>`).join('')}
          </div>
          <div class="config-field"><label>Pinned workflow evidence contracts (JSON array) ${settingHelpMark('settings', 'features', 'Integration workflow contracts', `Pins a separately reviewed workflow blob, event engine, exact required job names and producer App ID. Empty means policy evidence remains unknown. This does not activate native queues or replace full CI, review, DCO or other gates.`)}</label>
            <textarea data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="policy_json" data-arg-types="s,s,v">${esc(JSON.stringify(io.policies || [], null, 2))}</textarea>
          </div>
          <div class="config-help">${[
            'integration_orchestration.policies[].repo', 'integration_orchestration.policies[].base',
            'integration_orchestration.policies[].engine', 'integration_orchestration.policies[].workflow',
            'integration_orchestration.policies[].blob', 'integration_orchestration.policies[].app_id',
            'integration_orchestration.policies[].jobs[]'
          ].map(path => yamlHint(path)).join(' ')} Disabling releases only orchestration reservations; existing claims and native entries remain. Missing group membership, policy or producer proof stays unknown.</div>
          <button class="hv-btn btn-secondary btn" data-action="loadIntegrationOrchestration">Inspect intents, reservations and CI evidence</button>
          <pre id="integration-orchestration-summary" class="config-help" aria-live="polite"></pre>
          <div class="config-field"><label>Candidate execution (independent opt-in) ${yamlHint('integration_orchestration.execution.mode')} ${settingHelpMark('settings', 'features', 'Candidate execution', `Off does not enable a writer. Advisory cannot block or dispatch. Enforce requires exact enrolled repository/base profiles, complete real CI accounting, a designated executor and actual protected qualification. Revoke the old forge epoch before returning Hive authority to legacy flow. This is separate from authoring admission and native queue settings.`)}</label>
            <select data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="execution_mode" data-arg-types="s,s,v">
              ${['off','advisory','enforce'].map(mode => `<option value="${esc(mode)}" ${(integrationExecution.mode || 'off') === mode ? 'selected' : ''}>${esc(mode)}</option>`).join('')}
            </select>
          </div>
          <div class="config-field"><label>Execution profile and bounded enrollment (JSON object) ${settingHelpMark('settings', 'features', 'Execution enrollment', `Explicit scopes, actual repository/actor/App installation/workflow IDs, policy and workflow-tree hashes, immutable authority epoch, isolated qualification ID, job/minute/member/attempt bounds and duration nanoseconds. No inferred actors, spare capacity, wildcard enrollment, automatic growth or failover. The mode selector, not this profile JSON, chooses execution mode.`)}</label>
            <textarea data-change-action="markDirty" data-arg0="integration_orchestration" data-arg1="execution_json" data-arg-types="s,s,v">${esc(JSON.stringify(integrationExecutionProfile, null, 2))}</textarea>
          </div>
          <div class="config-help">Source, published image, running version, desired mode and effective writer are separate receipts. Unknown telemetry is not green or zero. Production requires a real one-member protected qualification and the same complete producer/actor profile. Native authority permits only ordinary Hive enqueue admission, never queue jumping or GitHub build-window control. All participating hives must be upgraded/enrolled or stopped; copied identity and automatic takeover are unsupported.</div>
          <div class="config-help">${[
            'integration_orchestration.execution.scopes[].repo', 'integration_orchestration.execution.scopes[].base',
            'integration_orchestration.execution.scopes[].authority', 'integration_orchestration.execution.scopes[].repository_id',
            'integration_orchestration.execution.scopes[].request_actor_id', 'integration_orchestration.execution.scopes[].candidate_actor_id',
            'integration_orchestration.execution.scopes[].producer_app_id', 'integration_orchestration.execution.scopes[].promotion_app_id',
            'integration_orchestration.execution.scopes[].promotion_installation_id', 'integration_orchestration.execution.scopes[].materializer_id',
            'integration_orchestration.execution.scopes[].candidate_workflow_id', 'integration_orchestration.execution.scopes[].default_branch',
            'integration_orchestration.execution.scopes[].policy', 'integration_orchestration.execution.scopes[].workflow_tree',
            'integration_orchestration.execution.scopes[].required_jobs[]', 'integration_orchestration.execution.scopes[].executor_id',
            'integration_orchestration.execution.scopes[].authority_ref', 'integration_orchestration.execution.scopes[].authority_commit',
            'integration_orchestration.execution.scopes[].qualification_id', 'integration_orchestration.execution.scopes[].max_members',
            'integration_orchestration.execution.scopes[].expected_jobs', 'integration_orchestration.execution.scopes[].expected_minutes',
            'integration_orchestration.execution.scopes[].purpose', 'integration_orchestration.execution.scopes[].qualified_base',
            'integration_orchestration.execution.max_active', 'integration_orchestration.execution.max_runner_minutes',
            'integration_orchestration.execution.max_jobs', 'integration_orchestration.execution.max_attempts',
            'integration_orchestration.execution.observation_age', 'integration_orchestration.execution.window',
            'integration_orchestration.execution.cooldown'
          ].map(path => yamlHint(path)).join(' ')}</div>
          <button class="hv-btn btn-secondary btn" data-action="prepareIntegrationExecutionIdentity">Prepare local execution identity only</button>
          <pre id="integration-execution-identity" class="config-help" aria-live="polite"></pre>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Convergence Rollout ${settingHelpMark('settings', 'features', 'Convergence Rollout', `Convergence checks whether work Hive is about to kick is actually admissible right now &mdash; blocker still open, dependency unmerged, evidence stale &mdash; so agents stop burning tokens rediscovering &quot;not ready yet&quot;. It gates candidates only; it never plans or schedules.`)}</div>
          <div class="config-field">
            <label>Mode ${settingHelpMark('settings', 'features', 'Mode', `Shadow (default) evaluates every internal kick decision and records what it WOULD have withheld, without enforcing anything &mdash; dispatch is identical to off, and it costs no tokens and no extra GitHub calls. Enforce withholds blocked/unknown work from internal scheduled/cached kicks. Off is the rollback control arm, and the one posture that records no evidence. Workflow: leave it in shadow, load the soak summary, and if the would-withhold cases look genuine, switch to enforce. Live &mdash; no restart needed.`)}</label>
            <select data-change-action="markDirty" data-arg0="convergence" data-arg1="mode" data-arg-types="s,s,v">
              ${(Array.isArray(cv.modes) ? cv.modes : ['off','shadow','enforce']).map(m => `<option value="${esc(m)}" ${cv.mode === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}
            </select>
            ${cv.env_override ? `<p style="font-size:0.72rem;color:var(--yellow);margin:var(--sp-2) var(--sp-0) var(--sp-0)">HIVE_CONVERGENCE_MODE is set — the effective mode is <strong>${esc(cv.effective_mode || 'off')}</strong> regardless of this setting.</p>` : `<p style="font-size:0.72rem;color:var(--muted);margin:var(--sp-2) var(--sp-0) var(--sp-0)">Effective mode: <strong>${esc(cv.effective_mode || 'off')}</strong> (generation ${cv.generation || 0}).</p>`}
          </div>
          <div class="config-field" style="margin-top:10px">
            <button class="hv-btn btn-secondary btn" data-action="loadConvergenceSoak">Load soak summary</button>
            <div id="convergence-soak-summary" style="font-size:0.72rem;color:var(--muted);margin-top:var(--sp-3)"></div>
          </div>
        </div>
        <div class="settings-subsection">
          <div class="settings-subsection-title">Nous / Experiment Lab ${settingHelpMark('experiment-lab', 'settings', 'Nous / Experiment Lab', `Runtime knobs for the Nous experimentation agent (<code>nous.*</code> in hive.yaml, RFC 11585). The panel itself is shown or hidden with <code>dashboard.experiment_lab</code> on the Dashboard tab and requires ACMM Level ${EXPERIMENT_LAB_MIN_ACMM_LEVEL} or higher; goals, bounds and schedule live in the Experiment Lab panel, not here.`)}</div>
          ${experimentLabToggleHelpHTML(currentACMMLevelForSettings(), 'features')}
          <div class="config-field-row">
            <div class="config-field" data-setting-key="nous.dispatcher">
              <label>Dispatcher <code>nous.dispatcher</code> ${settingHelpMark('experiment-lab', 'experimenter-role-and-engine-contract', 'Nous dispatcher', `How Nous performs its LLM work. <code>inline</code> (default) runs inside the experimenter agent's own CLI session so Hive's scheduling, token budget and cost tracking apply; <code>sdk</code> has Nous call the model API directly, invisible to cost tracking. Env override: <code>HIVE_NOUS_DISPATCHER</code>.`)}</label>
              <select data-change-action="markDirty" data-arg0="features" data-arg1="nousDispatcher" data-arg-types="s,s,v">
                <option value=""${!(f.nousDispatcher || '') ? ' selected' : ''}>(default — ${esc((f.nousDispatcherValues || ['inline'])[0])})</option>
                ${(f.nousDispatcherValues || ['inline', 'sdk']).map(v => `<option value="${esc(v)}"${(f.nousDispatcher || '') === v ? ' selected' : ''}>${esc(v)}</option>`).join('')}
              </select>
              ${f.nousDispatcherEffective && f.nousDispatcherEffective !== (f.nousDispatcher || (f.nousDispatcherValues || ['inline'])[0]) ? `<div class="config-help">HIVE_NOUS_DISPATCHER overrides this setting: the effective dispatcher is <b>${esc(f.nousDispatcherEffective)}</b>.</div>` : ''}
            </div>
            <div class="config-field">
              <label>Gate poll (seconds) <code>nous.gate_poll_seconds</code> ${settingHelpMark('experiment-lab', 'gate-protocol', 'Nous gate poll', `How often the hive re-reads <code>&lt;nous_dir&gt;/gates/pending.json</code> for a gate the agent is waiting on and pings the owner. 0 means the default (15s). GET /api/nous/gate-pending also checks on demand, so this only bounds how late the owner notification can be. Env override: <code>HIVE_NOUS_GATE_POLL_INTERVAL</code>.`)}</label>
              <input type="number" min="0" step="1" value="${esc(String(f.nousGatePollSeconds || 0))}" placeholder="${esc(String(f.nousGatePollSecondsEffective || 15))}" data-change-action="markDirty" data-arg0="features" data-arg1="nousGatePollSeconds" data-arg-types="s,s,N">
            </div>
          </div>
          <div class="config-field">
            <label>Dependency fetch allowlist <code>nous.fetch_allowlist[]</code> ${settingHelpMark('experiment-lab', 'pinned-campaign-dependencies', 'Nous fetch allowlist', `Exact lowercase DNS hostnames <code>hive nous-setup</code> may fetch pinned campaign dependencies from, comma-separated. No wildcards, schemes, ports or IP literals. Absent means <code>github.com</code>; an explicitly empty list denies every fetch. Env override: <code>HIVE_NOUS_FETCH_ALLOWLIST</code> (comma-separated).`)}</label>
            <input type="text" value="${esc((f.nousFetchAllowlist || []).join(', '))}" placeholder="${esc((f.nousFetchAllowlistEffective || ['github.com']).join(', '))}" data-change-action="markCSVDirty" data-arg0="features" data-arg1="nousFetchAllowlist" data-arg-types="s,s,w">
            <div class="config-help">${f.nousFetchAllowlist === null || f.nousFetchAllowlist === undefined ? 'Not set in hive.yaml — the default applies. ' : (f.nousFetchAllowlist.length === 0 ? '<b>Empty list: every dependency fetch is denied.</b> ' : '')}Saving an empty field writes an empty list (deny all); enter <code>github.com</code> to restore the default host.</div>
          </div>
          <div class="qa-section-title">Artifact repository <code>nous.artifact_repo</code> ${settingHelpMark('experiment-lab', 'optional-github-artifact-repository', 'Nous artifact repository', `Optional GitHub repository each finished campaign folder is mirrored to as a pull request, using the hive's own identity. Leave the repository empty to keep the mirror off. Env overrides: <code>HIVE_NOUS_ARTIFACT_REPO</code>, <code>HIVE_NOUS_ARTIFACT_BRANCH</code>, <code>HIVE_NOUS_ARTIFACT_PATH</code>, <code>HIVE_NOUS_ARTIFACT_SYNC_INTERVAL</code>.`)}</div>
          <div class="config-field-row">
            <div class="config-field">
              <label>Repository <code>nous.artifact_repo.repo</code> ${settingHelpMark('experiment-lab', 'optional-github-artifact-repository', 'Artifact repository', `Destination as <code>owner/name</code>. Empty keeps the mirror off (no GitHub call is made). Env override: <code>HIVE_NOUS_ARTIFACT_REPO</code>.`)}</label>
              <input type="text" value="${esc(f.nousArtifactRepo || '')}" placeholder="owner/name" data-change-action="markDirty" data-arg0="features" data-arg1="nousArtifactRepo" data-arg-types="s,s,v">
              ${f.nousArtifactRepoEffective && f.nousArtifactRepoEffective !== (f.nousArtifactRepo || '') ? `<div class="config-help">HIVE_NOUS_ARTIFACT_REPO overrides this setting: the mirror targets <b>${esc(f.nousArtifactRepoEffective)}</b>.</div>` : ''}
            </div>
            <div class="config-field">
              <label>Branch <code>nous.artifact_repo.branch</code> ${settingHelpMark('experiment-lab', 'optional-github-artifact-repository', 'Artifact branch', `Pull-request target branch. Empty resolves the repository's default branch at sync time. Env override: <code>HIVE_NOUS_ARTIFACT_BRANCH</code>.`)}</label>
              <input type="text" value="${esc(f.nousArtifactBranch || '')}" placeholder="(repository default)" data-change-action="markDirty" data-arg0="features" data-arg1="nousArtifactBranch" data-arg-types="s,s,v">
            </div>
            <div class="config-field">
              <label>Path <code>nous.artifact_repo.path</code> ${settingHelpMark('experiment-lab', 'optional-github-artifact-repository', 'Artifact path', `Folder inside the repository that holds one directory per campaign. Relative, no "..". Empty means <code>campaigns</code>. Env override: <code>HIVE_NOUS_ARTIFACT_PATH</code>.`)}</label>
              <input type="text" value="${esc(f.nousArtifactPath || '')}" placeholder="campaigns" data-change-action="markDirty" data-arg0="features" data-arg1="nousArtifactPath" data-arg-types="s,s,v">
            </div>
            <div class="config-field">
              <label>Sync interval (seconds) <code>nous.artifact_repo.sync_interval_seconds</code> ${settingHelpMark('experiment-lab', 'optional-github-artifact-repository', 'Artifact sync interval', `How often the hive looks for finished campaigns that have not been mirrored yet. 0 means the default (300s); values below ${esc(String(f.nousArtifactSyncMinSeconds || 30))}s are raised to that floor. Env override: <code>HIVE_NOUS_ARTIFACT_SYNC_INTERVAL</code>.`)}</label>
              <input type="number" min="0" step="1" value="${esc(String(f.nousArtifactSyncIntervalSeconds || 0))}" placeholder="300" data-change-action="markDirty" data-arg0="features" data-arg1="nousArtifactSyncIntervalSeconds" data-arg-types="s,s,N">
            </div>
          </div>
          <div class="qa-note">Mirror status: ${f.nousArtifactEnabled ? 'on' : 'off'}. The mirror promotes nothing — a verdict still needs an owner's explicit Promote in the Experiment Lab panel.</div>
          <div class="qa-section-title">Observations <code>nous.observations</code> ${settingHelpMark('experiment-lab', 'filing-observations', 'Nous observations', `Opt-in filing of hive-state detector findings (queue growth, SLA violations, idle or thrashing agents, token efficiency) upstream through the hub self-report relay. Off by default. Detectors run once per eval cycle; at most the weekly budget of new observations is filed per rolling 7 days, and nothing is filed while a self-upgrade is draining.`)}</div>
          <div class="config-field-row">
            <div class="config-field">
              <label for="nous-observations-enabled"><input id="nous-observations-enabled" type="checkbox" ${f.nousObservationsEnabled ? 'checked' : ''} data-change-action="markDirty" data-arg0="features" data-arg1="nousObservationsEnabled" data-arg-types="s,s,c"> Enabled <code>nous.observations.enabled</code></label>
            </div>
            <div class="config-field">
              <label>Max per week <code>nous.observations.max_per_week</code> ${settingHelpMark('experiment-lab', 'filing-observations', 'Observations per week', `New observations filed per rolling 7 days, minimum 1 (default ${esc(String(f.nousObservationsMaxPerWeekDefault || 5))}). The budget is stored under <code>data.nous_dir</code>, so a restart does not reset it; observations over budget are logged and dropped.`)}</label>
              <input type="number" min="1" step="1" value="${esc(String(f.nousObservationsMaxPerWeek || f.nousObservationsMaxPerWeekDefault || 5))}" data-change-action="markDirty" data-arg0="features" data-arg1="nousObservationsMaxPerWeek" data-arg-types="s,s,N">
            </div>
          </div>
        </div>
        `)}`;
    }

    // renderGovDecisionsDelegateSection renders the "Let hive decide"
    // settings (decisions.delegate): the hive-wide switch, the LLM step, the
    // per-repository overrides and the effect timeout. Values are marked dirty
    // under 'decisions-delegate', which saveConfig PUTs to
    // /api/config/decisions/delegate (owner only) through
    // decisionsDelegateSaveBody, the same endpoint as the admin MCP
    // decisions.delegate_settings operation.
    function renderGovDecisionsDelegateSection(dd) {
      dd = dd || {};
      const llm = dd.llm || {};
      const on = dd.enabled !== false;
      const llmOn = llm.enabled === true;
      // One row per project repository plus any saved override for a
      // repository outside project.repos; a staged choice wins over the
      // saved one so a re-render keeps it.
      const ddProjectRepos = Array.isArray(dd.project_repos) ? dd.project_repos : [];
      const ddSaved = (dd.repos && typeof dd.repos === 'object') ? dd.repos : {};
      const ddStaged = ((_configState.dirty || {})['decisions-delegate'] || {}).repos || {};
      const ddRowRepos = ddProjectRepos.concat(Object.keys(ddSaved).filter(k => !ddProjectRepos.some(r => decisionsDelegateSameRepo(r, k))).sort());
      const ddRowValue = (repo) => {
        const sk = Object.keys(ddStaged).find(k => decisionsDelegateSameRepo(k, repo));
        if (sk !== undefined) return ddStaged[sk] === true ? 'on' : (ddStaged[sk] === false ? 'off' : '');
        const ck = Object.keys(ddSaved).find(k => decisionsDelegateSameRepo(k, repo));
        const v = ck !== undefined ? ddSaved[ck] : null;
        return v && v.enabled === true ? 'on' : (v && v.enabled === false ? 'off' : '');
      };
      const ddRepoRows = ddRowRepos.map(r => {
        const cur = ddRowValue(r);
        const choices = [['', `hive-wide (${on ? 'on' : 'off'})`], ['on', 'on'], ['off', 'off']];
        return `<tr class="dd-repo-row" data-repo="${esc(r)}"><td><code>${esc(r)}</code></td><td><select aria-label="Let hive decide for ${esc(r)}" data-change-action="markDirtyDecisionsDelegateRepo" data-arg0="${esc(r)}" data-arg-types="s,v">${choices.map(([v, l]) => `<option value="${esc(v)}"${v === cur ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select></td></tr>`;
      }).join('');
      // Which path the decider turn takes (governor.reviewer_backend) and,
      // when it cannot run, why: the same llm_reviewer_* fields the admin MCP
      // reads through settings_read.
      const ddPathLabel = ({ http: 'the reviewer endpoint (HTTP)', 'claude-cli': 'the Claude CLI on this hive\'s Claude login, with every tool off' })[dd.llm_reviewer_path] || '';
      const readyNote = !llmOn ? '' : (dd.llm_reviewer_ready === false
        ? '<div class="config-help">The model step cannot run: ' + esc(dd.llm_reviewer_reason || 'no reviewer endpoint or model is configured (governor.trajectory or governor.litellm)') + '. Every decision keeps the rules\' reversible default until it can. governor.reviewer_backend picks the path: auto (default), http or claude-cli.</div>'
        : (ddPathLabel ? '<div class="config-help">The model step runs through ' + ddPathLabel + ' (governor.reviewer_backend).</div>' : ''));
      const maskedNote = llm.model_masked
        ? '<div class="config-help">The stored model looks like an API key, so it is hidden. Enter a model name to replace it.</div>' : '';
      return `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Let hive decide ${settingHelpMark('settings', 'features', 'Let hive decide', `The activity monitor's Let hive decide action: the hive decides a needs-decision item as the owner's delegate and records it as a person's decision would be.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${on ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="decisions-delegate" data-key="enabled"></div>
            <span class="config-toggle-label">Let hive decide enabled ${yamlHint('decisions.delegate.enabled')} ${settingHelpMark('settings', 'features', 'Let hive decide enabled', `On by default. Off greys out Let hive decide hive-wide, refuses it through the API and the admin MCP, and stops the reviewer-question sweep from deciding on its own. A per-repository override wins over this switch. Applies without a restart. It never merges anything: a delegated decision records a verdict, and merging stays with the merge settings.`)}</span>
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${llmOn ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="decisions-delegate" data-key="llm_enabled"></div>
            <span class="config-toggle-label">Ask a model when the rules cannot decide ${yamlHint('decisions.delegate.llm.enabled')} ${settingHelpMark('settings', 'features', 'Ask a model when the rules cannot decide', `Off by default. When on, an item the rules leave at the reversible default is sent to the model: its title, body, comments and linked items go to the reviewer model (the governor reviewer endpoint, or the Claude CLI with every tool off when the hive has no endpoint), and the model's verdict passes the same safety rails as a rule decision. Any failure keeps the reversible default. This spends tokens on each such decision.`)}</span>
          </div>
          ${readyNote}
          <div class="config-field"><label>Decider model ${yamlHint('decisions.delegate.llm.model')} ${settingHelpMark('settings', 'features', 'Decider model', `Model for the decider turn. Empty uses the governor reviewer model. A model name only: the key belongs to the reviewer endpoint, and a value that looks like a key is refused.`)}</label><input type="text" value="${esc(llm.model || '')}" placeholder="${esc(dd.llm_model_effective || 'reviewer model')}" data-change-action="markDirty" data-arg0="decisions-delegate" data-arg1="llm_model" data-arg-types="s,s,w"></div>
          ${maskedNote}
          <div class="config-field" id="dd-effect-timeout"><label>Effect timeout ${yamlHint('decisions.delegate.effect_timeout')} ${settingHelpMark('settings', 'features', 'Effect timeout', `How long a recorded decision may go without its expected effect (the park lifted, a merge, a close, a new commit) before a repeat Let hive decide reports it as stuck, with the plain reason and the next actions. A duration above zero such as 30m or 2h; empty uses the default of 30m.`)}</label><input type="text" value="${esc(dd.effect_timeout || '')}" placeholder="${esc(dd.effect_timeout_effective || '30m0s')}" data-change-action="markDirty" data-arg0="decisions-delegate" data-arg1="effect_timeout" data-arg-types="s,s,w"></div>
          <div class="config-field" id="dd-repo-overrides"><label>Per-repository overrides ${yamlHint('decisions.delegate.repos')} ${settingHelpMark('settings', 'features', 'Per-repository overrides', `Turn Let hive decide on or off for one repository, whatever the hive-wide switch says; hive-wide follows the switch above. The per-repository setting also gates the reviewer-question sweep there. Saving sends every repository&apos;s override, so overrides set in hive.yaml or through the admin MCP are kept.`)}</label>
            ${ddRowRepos.length ? `<table class="am-fence-repo-table"><thead><tr><th>Repository</th><th>Let hive decide</th></tr></thead><tbody>${ddRepoRows}</tbody></table>` : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
          </div>
        </div>`;
    }

    // renderGovCodeScanningSection renders the code scanning sweep settings
    // (code_scanning): the hive-wide switch, what the sweep files, and one row
    // per project repository with its own switch and what the last sweep pass
    // could read there. Values are marked dirty under 'code-scanning', which
    // saveConfig PUTs to /api/config/code-scanning (owner only) through
    // codeScanningSaveBody, the same endpoint as the admin MCP
    // code_scanning.settings operation.
    function renderGovCodeScanningSection(cs) {
      cs = cs || {};
      const on = cs.enabled === true;
      const csList = v => (Array.isArray(v) ? v : []);
      // One row per project repository plus any saved override for a
      // repository outside project.repos; a staged choice wins over the
      // saved one so a re-render keeps it.
      const csProject = csList(cs.project_repos).filter(p => p && p.repo);
      const csSaved = (cs.repos && typeof cs.repos === 'object') ? cs.repos : {};
      const csStaged = ((_configState.dirty || {})['code-scanning'] || {}).repos || {};
      const csStale = Object.keys(csSaved).filter(k => !csProject.some(p => decisionsDelegateSameRepo(p.repo, k))).sort();
      const csSavedFor = (repo) => {
        const ck = Object.keys(csSaved).find(k => decisionsDelegateSameRepo(k, repo));
        return ck !== undefined && csSaved[ck] ? csSaved[ck] : {};
      };
      const csRowValue = (repo) => {
        const sk = Object.keys(csStaged).find(k => decisionsDelegateSameRepo(k, repo));
        if (sk !== undefined) return csStaged[sk] === true ? 'on' : (csStaged[sk] === false ? 'off' : (csStaged[sk] === 'drop' ? 'drop' : ''));
        const v = csSavedFor(repo);
        return v.enabled === true ? 'on' : (v.enabled === false ? 'off' : '');
      };
      // The overrides this section does not edit, shown so a row never
      // hides them; a save sends them back unchanged.
      const csOtherOverrides = (repo) => {
        const v = csSavedFor(repo);
        const parts = [];
        if (v.min_severity) parts.push('minimum severity ' + v.min_severity);
        if (v.max_new_issues_per_run) parts.push('max new issues ' + v.max_new_issues_per_run);
        if (csList(v.include_tools).length) parts.push('tools ' + csList(v.include_tools).join(', '));
        if (csList(v.exclude_rules).length) parts.push('extra rules left out ' + csList(v.exclude_rules).join(', '));
        return parts.length ? 'Also set for this repository and kept on save: ' + parts.join('; ') + '.' : '';
      };
      // What the last sweep pass recorded; a repository it has not reached
      // is "Not checked yet", never "can read".
      const csAccessLabels = { readable: 'App can read alerts', missing_permission: 'App cannot read alerts', not_enabled: 'No code scanning analysis', error: 'Last pass failed', not_checked: 'Not checked yet', off: 'Sweep off' };
      const csAccessCell = (p) => {
        const label = Object.prototype.hasOwnProperty.call(csAccessLabels, p.alerts_access) ? csAccessLabels[p.alerts_access] : 'Unknown';
        const when = p.checked_at ? ' (last pass ' + p.checked_at + ')' : '';
        return esc(label + when) + (p.alerts_access_detail ? `<div class="config-help">${esc(p.alerts_access_detail)}</div>` : '');
      };
      const csChoices = [['', `hive-wide (${on ? 'on' : 'off'})`], ['on', 'on'], ['off', 'off']];
      const csRow = (repo, choices, accessHtml) => {
        const cur = csRowValue(repo);
        const other = csOtherOverrides(repo);
        return `<tr class="cs-repo-row" data-repo="${esc(repo)}"><td><code>${esc(repo)}</code>${other ? `<div class="config-help">${esc(other)}</div>` : ''}</td><td><select aria-label="Code scanning sweep for ${esc(repo)}" data-change-action="markDirtyCodeScanningRepo" data-arg0="${esc(repo)}" data-arg-types="s,v">${choices.map(([v, l]) => `<option value="${esc(v)}"${v === cur ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select></td><td>${accessHtml}</td></tr>`;
      };
      const csRows = csProject.map(p => csRow(p.repo, csChoices, csAccessCell(p)))
        .concat(csStale.map(k => csRow(k, csChoices.concat([['drop', 'remove this override']]), 'Not in project.repos. Remove this override: a save is refused while it is there, as hive.yaml is on load.')))
        .join('');
      const csSeverities = csList(cs.severities).length ? csList(cs.severities) : ['critical', 'high', 'medium', 'low', 'note'];
      const csSevSaved = String(cs.min_severity || '');
      const csSevCur = csSeverities.includes(csSevSaved.toLowerCase()) ? csSevSaved.toLowerCase() : csSevSaved;
      const csSevChoices = [['', `default (${cs.min_severity_default || 'high'})`]].concat(csSeverities.map(s => [s, s]));
      if (csSevCur && !csSeverities.includes(csSevCur)) csSevChoices.push([csSevCur, csSevCur + ' (as set)']);
      return `
        <div class="settings-subsection">
          <div class="settings-subsection-title">Code scanning issues ${settingHelpMark('code-scanning', '', 'Code scanning issues', `The code scanning sweep reads a repository's open GitHub code scanning alerts (CodeQL, Scorecard, Trivy or any other SARIF upload) and files grouped issues the lanes can work. It opens issues only: it never opens a pull request, dismisses an alert or changes the scanning setup.`)}</div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${on ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="code-scanning" data-key="enabled"></div>
            <span class="config-toggle-label">Code scanning sweep on in every repository ${yamlHint('code_scanning.enabled')} ${settingHelpMark('code-scanning', 'turning-it-on', 'Code scanning sweep on in every repository', `Off by default. On runs the sweep in every repository in project.repos. A per-repository choice below wins over this switch. A change applies on the next sweep pass, without a restart.`)}</span>
          </div>
          <div class="config-field-row settings-subsection-row">
            <div class="config-field"><label>Minimum severity ${yamlHint('code_scanning.min_severity')} ${settingHelpMark('code-scanning', 'severity', 'Minimum severity', `The lowest severity the sweep files. High files what the Security tab shows as High or Critical. Alerts with no security severity count as medium (SARIF error), low (warning) or note.`)}</label><select data-change-action="markDirty" data-arg0="code-scanning" data-arg1="min_severity" data-arg-types="s,s,v">${csSevChoices.map(([v, l]) => `<option value="${esc(v)}"${v === csSevCur ? ' selected' : ''}>${esc(l)}</option>`).join('')}</select></div>
            <div class="config-field"><label>Max new issues per pass ${yamlHint('code_scanning.max_new_issues_per_run')} ${settingHelpMark('code-scanning', 'how-alerts-become-issues', 'Max new issues per pass', `The most new issues one pass files in one repository; the rest wait for later passes. 0 or empty uses the default.`)}</label><input type="number" min="0" step="1" value="${esc(String(cs.max_new_issues_per_run || ''))}" placeholder="${esc(String(cs.max_new_issues_per_run_default || 5))}" data-change-action="markDirty" data-arg0="code-scanning" data-arg1="max_new_issues_per_run" data-arg-types="s,s,N"></div>
            <div class="config-field"><label>Sweep interval ${yamlHint('code_scanning.interval')} ${settingHelpMark('code-scanning', 'turning-it-on', 'Sweep interval', `Time between passes, as a duration such as 30m or 2h. At least 10m. Empty uses the default.`)}</label><input type="text" value="${esc(cs.interval || '')}" placeholder="${esc(cs.interval_default || '1h0m0s')}" data-change-action="markDirty" data-arg0="code-scanning" data-arg1="interval" data-arg-types="s,s,w"></div>
          </div>
          <div class="config-field"><label>Only these tools ${yamlHint('code_scanning.include_tools[]')} ${settingHelpMark('code-scanning', 'turning-it-on', 'Only these tools', `File only alerts from these tools, by name, separated by commas: CodeQL, Scorecard, Trivy. Empty files alerts from every tool.`)}</label><input type="text" value="${esc(csList(cs.include_tools).join(', '))}" placeholder="every tool" data-change-action="markCSVDirty" data-arg0="code-scanning" data-arg1="include_tools" data-arg-types="s,s,w"></div>
          <div class="config-field"><label>Extra rules to leave out ${yamlHint('code_scanning.exclude_rules[]')} ${settingHelpMark('code-scanning', 'what-is-not-filed', 'Extra rules to leave out', `Rule-ID patterns left out on top of the default list, separated by commas. * matches within a path segment (cpp/commented-out-*). An entry starting with ! takes a default back out (!SASTID).`)}</label><input type="text" value="${esc(csList(cs.exclude_rules).join(', '))}" placeholder="cpp/commented-out-*, !SASTID" data-change-action="markCSVDirty" data-arg0="code-scanning" data-arg1="exclude_rules" data-arg-types="s,s,w"></div>
          <div class="config-help">Left out by default: ${esc(csList(cs.exclude_rules_default).join(', '))}.</div>
          <div class="config-field" id="cs-repo-overrides"><label>Per-repository sweep ${yamlHint('code_scanning.repos.<key>.enabled')} ${settingHelpMark('code-scanning', 'github-app-permission', 'Per-repository sweep', `Turn the sweep on or off for one repository, whatever the switch above says; hive-wide follows the switch. The Alerts column is what the last sweep pass recorded: whether the GitHub App could read that repository's code scanning alerts. Saving sends every repository's override, and a repository's severity, tool, rule and cap overrides (set in hive.yaml or through the admin MCP) are kept.`)}</label>
            ${csRows ? `<table class="am-fence-repo-table"><thead><tr><th>Repository</th><th>Sweep</th><th>Alerts</th></tr></thead><tbody>${csRows}</tbody></table>` : '<p class="am-trusted-authors-note">No repositories in project.repos yet.</p>'}
          </div>
        </div>`;
    }

    // enrichmentStateLine shows an enrichment switch's effective state and
    // why, as the server reports it: "On (default: CNCF project detected:
    // Argo)", "Off (default: no CNCF project repos)", "Off (set in config)",
    // "On (set by HIVE_CUSTOMERS_ENRICHMENT_DEVSTATS_ENABLED)" or "Off
    // (enrichment is off)".
    function enrichmentStateLine(reason) {
      if (!reason) return '';
      return `<p class="config-help settings-enrichment-state">Currently: <b>${esc(String(reason))}</b></p>`;
    }

    // saveCustomersCrowdDevToken writes or clears the crowd.dev API token used
    // by customers enrichment through its owner-only endpoint. The token never
    // goes through the Features save and is never read back.
    async function saveCustomersCrowdDevToken(mode) {
      const input = document.getElementById('customers-crowddev-token');
      const status = document.getElementById('customers-crowddev-token-status');
      const token = mode === 'clear' ? '' : ((input && input.value) || '').trim();
      if (mode !== 'clear' && !token) {
        if (status) status.textContent = 'Type a token first, or use Clear to remove the saved one.';
        return;
      }
      try {
        const r = await fetch('/api/customers/enrichment/settings', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ crowddev_token: token }) });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        if (input) { input.value = ''; input.placeholder = data.crowddev_token_set ? 'A token is set' : 'No token set'; }
        if (status) status.textContent = data.crowddev_token_set ? 'A token is set.' : 'No token set.';
        if (typeof showToast === 'function') showToast(mode === 'clear' ? 'crowd.dev token cleared' : 'crowd.dev token saved', 'success');
      } catch (e) {
        if (status) status.textContent = 'Could not save the token: ' + e.message;
      }
    }
