    /* renderConfigLoadError replaces the dialog body with an explicit
       "nothing loaded" state. No tab renders (a tab would read the
       placeholder data and show it as real values) and Save is disabled
       through syncRepoSaveGuard. */
    function renderConfigLoadError() {
      const body = document.getElementById('config-body');
      if (!body) return;
      const expired = _configState.loadError === 'session';
      const detail = expired ? SESSION_EXPIRED_MESSAGE : escapeHtml(_configState.loadErrorDetail || 'unknown error');
      body.innerHTML = '<div class="config-load-error" style="text-align:center;padding:40px">' +
        '<div style="color:var(--red);font-weight:600">Could not load configuration — not showing values</div>' +
        '<div style="color:var(--muted);margin-top:var(--sp-4);font-size:0.8rem">' + detail + '</div>' +
        '<div class="mt-6">' +
        (expired
          ? '<button class="hv-btn btn-secondary btn" data-action="signInAgain">Sign in</button>'
          : '<button class="hv-btn btn-secondary btn" data-action="retryConfigLoad">Retry</button>') +
        '</div></div>';
      if (typeof syncRepoSaveGuard === 'function') syncRepoSaveGuard();
    }

    function retryConfigLoad() {
      if (!_configModalOpen || _configState.isCreate || !_configState.type) return;
      openConfigDialog(_configState.type, _configState.agent, _configState.initialTabOverride);
    }

    function renderConfigTab(tabId) {
      if (_configState.type === 'governor' && _settingsSearch.active) { renderSettingsSearchResults(_settingsSearch.query); return; }
      const body = document.getElementById('config-body');
      // A tab click after a failed load must not render the placeholder data
      // as if it were the agent's config (#7405).
      if (_configState.loadError) { renderConfigLoadError(); return; }
      if (_configState.type === 'governor' && typeof configWarmTab === 'function') configWarmTab(tabId);
      if (_configState.type === 'agent') {
        body.innerHTML = renderAgentTab(tabId);
        // The Prompts tab renders a shell synchronously, then loads this
        // agent's kick history over the selected time window.
        if (tabId === AGENT_PROMPTS_TAB) initAgentPromptHistory();
      } else {
        body.innerHTML = renderGateRegressionBanner() + renderGovernorTab(tabId);
        settingsAnnotateRows(body);
        if (tabId === 'Hub') { fetchQueueCount(); fetchAutoUpdateStatus(); loadModelExceptions(); }
        if (tabId === 'Agents') govBulkInit((_configState.data || {}).agents || []);
        // The escalation breaker lives at the top level of hive.yaml, so the
        // Health tab loads it from its own endpoint.
        if (tabId === 'Health') { loadEscalationConfig(); loadWatchdogActivity(); }
        if (tabId === 'Channels') loadChannelsConfig();
        // The operator PR notices panel renders its shell synchronously, then
        // loads the hive-wide switch (owner), the caller's own per-event
        // preferences, watched PRs and recent audit rows (#25218).
        if (tabId === 'Notifications' && typeof prnInitPanel === 'function') prnInitPanel();
        // Settings → Skills renders a shell synchronously, then lists the
        // server's /data/skills registry (hosted users cannot read it themselves).
        if (tabId === 'Skills') loadSkillsPanel();
        // Opening the Model Gateways tab loads the live gateway list and
        // renders the manager into its container.
        if (tabId === 'Model Gateways') {
          loadGateways();
          loadInferenceAuth();
        }
        // The Forge App tab renders a shell synchronously, then loads the
        // credential inventory (fingerprints only) from the spoke.
        if (tabId === 'Forge App') { loadForgeApps(); loadWebhookSetup(); }
        // The Features tab's Linear Agent panel loads install/session state
        // from its own endpoint (owner-only; the render is a static shell).
        if (tabId === 'Features') loadLinearAgentStatus();
        // The Features tab also hosts the advisor lane settings panel.
        if (tabId === 'Features') loadAdvisorSettings();
        if (tabId === 'Inbox') loadInboxSettingsInline();
        if (tabId === 'Meetings') loadMeetingsSettingsInline();
        if (tabId === 'Meeting attendee') loadMeetingAttendeeInline();
        // The same tab carries the upstream-watch editor and divergence view
        // (#9969, #11211); it loads from its own endpoint.
        if (tabId === 'Features') loadUpstreamWatch();
        if (tabId === 'Extensions') loadExtensionRelayStatus();
        if (tabId === 'Smart classifier') loadSmartClassifierStats();
        if (tabId === 'Features') loadEventTriggers();
        // Review Gate → Reviewers: the eligibility summary and engine warning
        // are derived from the rendered rows and the fan-out/combined switches.
        if (tabId === 'Features') refreshReviewerAgentSummary();
        if (tabId === 'Appearance') loadThemeConfig();
        // Settings → Skins renders a shell synchronously, then loads the
        // catalogue (/api/skins through js/skins.js) and, for the owner, the
        // dashboard.skins policy block.
        if (tabId === 'Skins') loadSkinsTab();
        if (tabId === 'Knowledge') { renderPublicKnowledgeControls(); loadKnowledgeConnectors(); loadKnowledgePipeline(); }
        if (tabId === 'Compliance') loadComplianceStatus();
        // The workflow editor's canvas needs real pointer listeners and a
        // measured viewport once its SVG is in the DOM.
        if (tabId === 'Workflows' && typeof wfEdAfterRender === 'function') wfEdAfterRender();
      }
      // Keep the Save button's enabled state in lockstep with the repos/default
      // invariant on every render (requirement #4). Cheap and idempotent — a
      // no-op on tabs/dialogs without a repos list.
      if (typeof syncRepoSaveGuard === 'function') syncRepoSaveGuard();
      if (typeof configMarkChecking === 'function') configMarkChecking(body);
    }

    // Safety-gate regression banner (#16438): /api/status config.gate_regressions
    // lists the gates (review.require_labels, project.paused_repos, …) a
    // previous runtime overlay carried that this boot's config dropped or
    // loosened. Shown at the top of every Settings tab until the operator
    // restores the gate (or removes it on purpose) and the hive restarts.
    function renderGateRegressionBanner() {
      const regs = ((window._lastStatus || {}).config || {}).gate_regressions || [];
      if (!regs.length) return '';
      const items = regs.map(g => `<li><code>${esc(g.gate || '')}</code> was <code>${esc(g.previous || '')}</code>, now ${esc(g.effective || '')}${g.source ? ` <span class="text-muted">(from ${esc(g.source)})</span>` : ''}</li>`).join('');
      return `<div class="cmp-banner" id="gate-regression-banner" role="alert"><strong>Safety gate dropped at boot.</strong> This hive booted without ${regs.length === 1 ? 'a gate' : regs.length + ' gates'} its previous runtime config enforced; agents may now act on items it used to leave alone. Restore the setting here and save, or set <code>config.refuse_gate_regression: true</code> to make this fatal.<ul class="cmp-banner-detail">${items}</ul></div>`;
    }

    function renderAgentImport() {
      var exampleURL = 'https://github.com/hivecommons/hive/blob/HEAD/src/examples/agents/customized-agent.yaml';
      var rawURL = 'https://raw.githubusercontent.com/hivecommons/hive/HEAD/src/examples/agents/customized-agent.yaml';
      // Field-by-field reference on the docs site (documents the same v2 schema
      // as the example, and explains the ref+path "v2/src" URL). See #1929/#1930.
      var docsURL = 'https://docs.hivecommons.dev/docs/hive/agent-definition-yaml';
      var quickStarts = AGENT_QUICK_START_TEMPLATES.map(function(t) {
        return '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="applyAgentQuickStart" data-arg0="' + esc(t.id) + '" title="' + esc(t.description) + '">' + esc(t.emoji) + ' ' + esc(t.displayName) + '</button>';
      }).join('');
      setTimeout(loadDiscoveredAgents, 0);
      return '<div style="max-width:600px;margin:0 auto">' +
        '<div id="discovered-agents" class="mb-6"></div>' +
        '<div style="background:color-mix(in srgb, var(--accent) 7%, transparent);border:1px solid color-mix(in srgb, var(--accent) 22%, transparent);border-radius:var(--r);padding:var(--sp-5);margin-bottom:var(--sp-6)">' +
          '<div style="font-weight:700;color:var(--text);margin-bottom:var(--sp-2)">Start with a template, then tune it</div>' +
          '<p class="fs-base text-muted" style="margin:var(--sp-0) var(--sp-0) var(--sp-4)">Pick a common agent role to prefill the create form, or import/paste a full definition below.</p>' +
          '<div style="display:flex;flex-wrap:wrap;gap:var(--sp-2)">' + quickStarts + '</div>' +
        '</div>' +
        '<p class="fs-base text-muted mb-6">Import an agent from a YAML definition file. <a class="text-accent" href="' + docsURL + '" target="_blank" rel="noopener">Field reference ↗</a> · <a class="text-accent" href="' + exampleURL + '" target="_blank" rel="noopener">example definition ↗</a></p>' +
        '<div class="config-field mb-5">' +
          '<label>Import from URL</label>' +
          '<div style="display:flex;gap:var(--sp-4)"><input type="text" id="import-url-input" placeholder="' + rawURL + '" style="flex:1"><button class="hv-btn btn-primary" data-action="previewImportFromURL">Preview</button></div>' +
          '<label style="display:flex;align-items:center;gap:var(--sp-4);margin-top:var(--sp-4);font-size:0.78rem;cursor:pointer;font-weight:400">' +
            '<input type="checkbox" id="import-keep-linked" style="width:auto;margin:var(--sp-0)">' +
            '<span>Keep linked to repo (live) <span class="text-muted">— re-fetch this definition on reload so repo edits propagate. Keep-linked URL imports support GitHub blob URLs and raw.githubusercontent.com file URLs only; gist URLs are one-shot imports, so uncheck this box for gists. Only presentation/behavior fields are re-applied; security and privilege fields are never changed. The repo must be on the operator\'s allowlist. (URL import only.)</span></span>' +
          '</label>' +
        '</div>' +
        '<div class="config-field mb-5">' +
          '<label>Or paste agent definition</label>' +
          '<textarea id="import-paste-input" rows="20" style="width:100%;font-family:var(--font-mono);font-size:var(--fs-sm);resize:vertical;min-height:300px;overscroll-behavior:contain;overscroll-behavior-y:contain" placeholder="apiVersion: hive.kubestellar.io/v1\nkind: AgentDefinition\n..."></textarea>' +
          '<div style="text-align:right;margin-top:var(--sp-3)"><button class="hv-btn btn-primary" data-action="previewImportFromPaste">Preview</button></div>' +
        '</div>' +
        '<div id="import-preview" style="display:none;background:var(--surface);border:1px solid var(--border);border-radius:8px;padding:var(--sp-6);margin-top:var(--sp-6)">' +
          '<div style="font-weight:600;margin-bottom:var(--sp-5)">Preview</div>' +
          '<div id="import-preview-content"></div>' +
          '<div style="display:flex;justify-content:flex-end;gap:var(--sp-4);margin-top:var(--sp-6)">' +
            '<button class="hv-btn btn-icon btn-sm" data-action="gh30">Cancel</button>' +
            '<button class="hv-btn btn-primary" data-action="confirmImport">Create Agent</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    var _pendingImportData = null;

    // Agents a managed repo declares under .hive/agents/ (#18491). Nothing
    // runs until an owner approves; backend, model, mode and tools stay
    // owner-controlled, so Approve registers the agent with the defaults and
    // the owner tunes them in the agent's settings afterwards.
    var DISCOVERED_AGENT_STATUS_LABELS = {pending: 'Waiting for approval', invalid: 'Invalid definition', approved: 'Approved', rejected: 'Rejected', orphaned: 'File removed, agent paused'};

    async function loadDiscoveredAgents() {
      var box = document.getElementById('discovered-agents');
      if (!box) return;
      try {
        var resp = await fetch('/api/agents/discovered', {headers:_inceptionAuthHeaders()});
        var d = await resp.json();
        if (!resp.ok) { box.innerHTML = ''; return; }
        renderDiscoveredAgents(box, d);
      } catch(e) { box.innerHTML = ''; }
    }

    function renderDiscoveredAgents(box, d) {
      if (!d || !d.enabled) { box.innerHTML = ''; return; }
      var entries = (d.entries || []).filter(function(e) { return e.status !== 'approved'; });
      var rows = entries.map(function(e) {
        var title = (e.emoji ? esc(e.emoji) + ' ' : '') + esc(e.display_name || e.name || e.path);
        var meta = esc(e.repo) + ' · ' + esc(e.path) + ' · ' + esc(DISCOVERED_AGENT_STATUS_LABELS[e.status] || e.status);
        var detail = e.error ? '<div class="fs-base text-muted">' + esc(e.error) + '</div>' : (e.description ? '<div class="fs-base text-muted">' + esc(e.description) + '</div>' : '');
        var actions = '';
        if (e.status === 'pending') {
          actions = '<button type="button" class="hv-btn btn-primary btn-sm" data-action="approveDiscoveredAgent" data-arg0="' + esc(e.id) + '">Approve</button> ' +
            '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="rejectDiscoveredAgent" data-arg0="' + esc(e.id) + '">Reject</button>';
        } else if (e.status === 'invalid') {
          actions = '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="rejectDiscoveredAgent" data-arg0="' + esc(e.id) + '">Reject</button>';
        }
        return '<div class="config-field mb-5"><label>' + title + '</label><div class="fs-base text-muted">' + meta + '</div>' + detail + (actions ? '<div>' + actions + '</div>' : '') + '</div>';
      }).join('');
      box.innerHTML = '<div class="config-field mb-5"><label>Declared in your repos</label>' +
        '<p class="fs-base text-muted">Agent definitions found under <code>.hive/agents/</code> in allowlisted managed repos. Approving registers the agent with a copilot backend; set its model, mode and tools in the agent settings. <button type="button" class="hv-btn btn-secondary btn-sm" data-action="refreshDiscoveredAgents">Rescan</button></p>' +
        (rows || '<p class="fs-base text-muted">None waiting.</p>') + '</div>';
    }

    async function discoveredAgentAction(path, id, okMessage) {
      try {
        var resp = await fetch(path, {method:'POST', headers:_inceptionAuthHeaders(), body:JSON.stringify({id:id})});
        var d = await resp.json();
        if (!resp.ok) { showToast(d.error || 'Request failed', 'error'); return false; }
        showToast(okMessage(d), 'success');
        return true;
      } catch(e) { showToast('Error: ' + e.message, 'error'); return false; }
    }

    async function approveDiscoveredAgent(id) {
      var ok = await discoveredAgentAction('/api/agents/discovered/approve', id, function(d) { return 'Agent "' + (d.name || '?') + '" approved'; });
      if (!ok) return;
      closeConfigDialog();
      fetch('/api/status').then(r => r.json()).then(render).catch(() => {});
    }

    async function rejectDiscoveredAgent(id) {
      if (await discoveredAgentAction('/api/agents/discovered/reject', id, function() { return 'Definition rejected'; })) loadDiscoveredAgents();
    }

    async function refreshDiscoveredAgents() {
      var box = document.getElementById('discovered-agents');
      try {
        var resp = await fetch('/api/agents/discovered/refresh', {method:'POST', headers:_inceptionAuthHeaders()});
        var d = await resp.json();
        if (!resp.ok) { showToast(d.error || 'Rescan failed', 'error'); return; }
        if (box) renderDiscoveredAgents(box, d);
      } catch(e) { showToast('Error: ' + e.message, 'error'); }
    }

    function applyAgentQuickStart(templateID) {
      var t = AGENT_QUICK_START_TEMPLATES.find(function(x) { return x.id === templateID; });
      if (!t || !_configState.isCreate) return;
      if (!_configState.data.general) _configState.data.general = {};
      Object.assign(_configState.data.general, {
        displayName: t.displayName,
        description: t.description,
        emoji: t.emoji,
        role: t.role,
        kickTemplate: t.kickTemplate,
        cliPinValue: t.backend,
        cliPinned: true,
        launchCmd: 'agent-launch.sh --backend ' + t.backend,
      });
      markDirty('_create', 'name', t.name);
      markDirty('general', 'displayName', t.displayName);
      markDirty('general', 'description', t.description);
      markDirty('general', 'emoji', t.emoji);
      markDirty('general', 'role', t.role);
      markDirty('general', 'kickTemplate', t.kickTemplate);
      markDirty('general', 'cliPinValue', t.backend);
      markDirty('general', 'cliPinned', true);
      markDirty('general', 'launchCmd', 'agent-launch.sh --backend ' + t.backend);
      switchConfigTab('General');
      var nameInput = document.getElementById('cfg-create-name');
      if (nameInput) nameInput.value = t.name;
      updateConfigAgentName(t.displayName);
      showToast(t.displayName + ' template loaded — review the fields, then save', 'success');
    }

    async function previewImportFromURL() {
      var url = (document.getElementById('import-url-input') || {}).value;
      if (!url) { showToast('Enter a URL', 'error'); return; }
      // Keep-linked persists the ORIGINAL (blob) URL as the source pointer, but
      // the preview/bake fetch uses the raw URL. The server derives owner/repo/
      // path/ref from whichever URL it receives, so keep the raw form here and
      // let the server round-trip it back in _importBody.
      var keepLinked = !!(document.getElementById('import-keep-linked') || {}).checked;
      // Org migration: rewrite blob->raw for BOTH the new (hivecommons) org and
      // the legacy (kubestellar) one, so pre-transfer links pasted from old
      // docs/bookmarks still import; raw.githubusercontent follows the repo
      // transfer for the old spelling.
      url = url.replace('github.com/hivecommons/hive/blob/', 'raw.githubusercontent.com/hivecommons/hive/');
      url = url.replace('github.com/kubestellar/hive/blob/', 'raw.githubusercontent.com/kubestellar/hive/');
      try {
        var resp = await fetch('/api/agents/import', {method:'POST', headers:_inceptionAuthHeaders(), body:JSON.stringify({source:'url',url:url,preview:true,keepLinked:keepLinked})});
        var d = await resp.json();
        if (!resp.ok) { showToast(d.error || 'Import failed', 'error'); return; }
        showImportPreview(d);
      } catch(e) { showToast('Error: ' + e.message, 'error'); }
    }

    async function previewImportFromPaste() {
      var content = (document.getElementById('import-paste-input') || {}).value;
      if (!content) { showToast('Paste a definition', 'error'); return; }
      try {
        var resp = await fetch('/api/agents/import', {method:'POST', headers:_inceptionAuthHeaders(), body:JSON.stringify({source:'paste',content:content,preview:true})});
        var d = await resp.json();
        if (!resp.ok) { showToast(d.error || 'Import failed', 'error'); return; }
        showImportPreview(d);
      } catch(e) { showToast('Error: ' + e.message, 'error'); }
    }

    function showImportPreview(d) {
      _pendingImportData = d;
      var p = d.parsed || {};
      var meta = p.metadata || {};
      var spec = p.spec || {};
      var html = '<table style="width:100%;font-size:0.8rem;border-collapse:collapse">';
      html += '<tr><td class="py-2-px-4 text-muted">Name</td><td style="padding:var(--sp-2) var(--sp-4);font-weight:600">' + (meta.emoji || '') + ' ' + (meta.name || '?') + '</td></tr>';
      html += '<tr><td class="py-2-px-4 text-muted">Display</td><td class="py-2-px-4">' + (meta.displayName || '') + '</td></tr>';
      html += '<tr><td class="py-2-px-4 text-muted">Backend</td><td class="py-2-px-4">' + (spec.backend || '?') + ' / ' + (spec.model || '?') + '</td></tr>';
      html += '<tr><td class="py-2-px-4 text-muted">Mode</td><td class="py-2-px-4">' + (spec.mode || '?') + '</td></tr>';
      html += '<tr><td class="py-2-px-4 text-muted">Role</td><td class="py-2-px-4">' + (spec.role || '') + '</td></tr>';
      if (spec.promptTemplate) html += '<tr><td class="py-2-px-4 text-muted">Template</td><td style="padding:var(--sp-2) var(--sp-4);font-size:0.7rem;color:var(--muted)">' + spec.promptTemplate.substring(0,120) + '...</td></tr>';
      if (spec.channels && spec.channels.length) html += '<tr><td class="py-2-px-4 text-muted">Channels</td><td class="py-2-px-4">' + spec.channels.map(function(c){return c.type}).join(', ') + '</td></tr>';
      if (spec.tools) html += '<tr><td class="py-2-px-4 text-muted">Tools</td><td class="py-2-px-4">' + (spec.tools.preset || 'custom rules') + '</td></tr>';
      if (spec.connections && spec.connections.length) html += '<tr><td class="py-2-px-4 text-muted">Connections</td><td class="py-2-px-4">' + spec.connections.map(function(c){return c.name}).join(', ') + '</td></tr>';
      html += '</table>';
      document.getElementById('import-preview-content').innerHTML = html;
      document.getElementById('import-preview').style.display = 'block';
    }

    async function confirmImport() {
      if (!_pendingImportData) return;
      try {
        var body = _pendingImportData._importBody || {};
        body.preview = false;
        var resp = await fetch('/api/agents/import', {method:'POST', headers:_inceptionAuthHeaders(), body:JSON.stringify(body)});
        var d = await resp.json();
        if (!resp.ok) { showToast(d.error || 'Import failed', 'error'); return; }
        showToast('Agent "' + (d.name || '?') + '" created!', 'success');
        closeConfigDialog();
        fetch('/api/status').then(r => r.json()).then(render).catch(() => {});
      } catch(e) { showToast('Error: ' + e.message, 'error'); }
    }

    function renderAgentTab(tab) {
      const d = _configState.data;
      switch (tab) {
        case 'Import': return renderAgentImport();
        case 'General': return renderAgentGeneral(d.general || {});
        case 'Cadences': return renderAgentCadences(d.cadences || {});
        case 'Pipeline': return renderAgentPipeline(d.pipeline || {});
        case 'Hooks': return renderAgentHooks(d.hooks || {});
        case 'Restrictions': return renderAgentRestrictions(d.restrictions || {});
        case 'Channels': return renderAgentChannels(d.channels || []);
        case 'Tools': return renderAgentTools(d.tools || null);
        case 'Connections': return renderAgentConnections(d.connections || []);
        case 'Variables': return renderAgentVariables();
        case 'Stats': return renderAgentStatsTab(d.stats || []);
        case 'Prompt Template': return renderAgentPromptTemplate();
        case AGENT_PROMPTS_TAB: return renderAgentPromptHistoryShell();
        case 'Export': return renderAgentExport();
        default: return '';
      }
    }

    function renderGovernorTab(tab) {
      const d = _configState.data;
      switch (tab) {
        case 'General': return renderGovGeneral();
        case 'Appearance': return renderGovAppearance();
        case 'Skins': return renderGovSkins();
        case 'Dashboard': return renderGovDashboard(d.dashboard || {});
        case 'Agents': return renderGovAgents(d.agents || []);
        case 'Thresholds': return renderGovThresholds(d) + renderGovSLATargets(d);
        case 'Labels': return renderGovLabels(d.labels || [], d.holdLabels || [], d.requireLabels || []);
        case 'Repos': return renderGovRepos(d.repos || []);
        case 'Workflows': return renderGovWorkflows();
        case 'Budget': return renderGovBudget(d.budget || {}, d.health || {}) + renderGovTokenSourceSection(d.tokens_source || {});
        case 'Notifications': return renderGovNotifications(d.notifications || {});
        case 'Channels': return renderGovChannels(d.channels);
        case 'Health': return renderGovHealth(d.health || {});
        case 'Sensing': return renderGovSensing(d.sensing || {});
        case 'Logging': return renderGovLogging(d.logging || {});
        case 'Security': return renderGovSecurity(d.security || {});
        case 'Access': return renderGovSecurity(d.security || {});
        case 'Features': return renderGovFeatures(d.features || {}, d.auto_merge || {}, d.review || {});
        case 'Extensions': return renderGovExtensions(d.features || {});
        case 'Knowledge': return renderGovKnowledgeSharing();
        case 'Skills': return renderGovSkills();
        case 'Inbox': return renderGovInbox();
        case 'Meetings': return renderGovMeetings();
        case 'Meeting attendee': return renderGovMeetingAttendee();
        case 'Project Observability': return renderGovProjectObservability(d.project_observability || {});
        case 'Advisory': return renderGovAdvisory(d.advisory || {});
        case 'Smart classifier': return renderGovSmartClassifier(d.classifier || {});
        case 'Work Source': return renderGovWorkSource(d.work_source || {});
        case 'Hub': return renderGovHub(d.hub || {});
        case 'Forge App': return renderGovForgeApp();
        case 'Model Gateways': return renderGovGateways();
        case GOVERNOR_BOB_TAB: return renderGovBob();
        case 'Variables': return renderGovVariables();
        case 'Compliance': return renderGovCompliance();
        default: return '';
      }
    }

    function renderGovKnowledgeSharing() {
      return '<div class="config-section">' +
        '<h3>Knowledge sharing</h3>' +
        '<p class="text-muted fs-base">Control whether the read-only MCP endpoint can serve operational knowledge facts without dashboard credentials. ' + yamlHint('knowledge.public.enabled') + ' Applies without a restart.</p>' +
        '<div id="public-knowledge-settings-control" data-public-knowledge-control="settings">' + renderPublicKnowledgeControl('settings') + '</div>' +
      '</div>' +
        renderKnowledgePipelineSection() +
        renderKnowledgeConnectorsSection();
    }

    // ---- Settings → Skills ----
    // The registry lives at /data/skills on the hive host. A hosted user has no
    // PVC access, so this tab reads and writes it through /api/config/skills.
    // The scheduler re-reads the directory on every kick, so a saved skill takes
    // effect on the next kick — no restart.
    const SKILL_NAME_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;
    let _skillsState = { data: null, editing: null };

    function renderGovSkills() {
      return '<div id="skills-panel" class="config-section"><h3>Skills</h3>' +
        '<p class="text-muted fs-base">Loading the skills registry…</p></div>';
    }

    async function loadSkillsPanel() {
      const panel = document.getElementById('skills-panel');
      if (!panel) return;
      try {
        const res = await fetch('/api/config/skills', { headers: _inceptionAuthHeaders() });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        _skillsState.data = data;
        panel.innerHTML = renderSkillsPanel(data);
      } catch (e) {
        panel.innerHTML = '<h3>Skills</h3><p class="text-muted fs-base">Could not load the skills registry: ' + esc(e.message || String(e)) + '</p>';
      }
    }

    function skillsRefs(name) {
      const d = _skillsState.data || {};
      const agents = (d.agents || []).filter(a => (a.skills || []).includes(name)).map(a => a.name);
      return { agents, inDefault: (d.default || []).includes(name) };
    }

    function renderSkillsPanel(data) {
      const skills = data.skills || [];
      const cap = data.capBytes || 8192;
      const rows = skills.length ? skills.map(s => {
        const name = s.name || '';
        const status = s.loaded
          ? '<span class="skills-badge ok">loaded</span>'
          : '<span class="skills-badge warn">skipped</span><div class="text-muted fs-sm">' + esc(s.skipReason || '') + '</div>';
        const edit = SKILL_NAME_RE.test(name)
          ? '<button class="hv-btn btn-secondary btn-sm" data-action="skillsEditSkill" data-arg0="' + esc(name) + '">Edit</button>'
          : '';
        return '<tr>' +
          '<td><code>' + esc(name || s.file) + '</code><div class="text-muted fs-sm">' + esc(s.file) + '</div></td>' +
          '<td>' + esc(s.version || '') + '</td>' +
          '<td>' + esc(s.description || '') + '</td>' +
          '<td>' + esc((s.tags || []).join(', ')) + '</td>' +
          '<td>' + (s.size || 0) + ' B</td>' +
          '<td>' + status + '</td>' +
          '<td>' + edit + ' ' + (SKILL_NAME_RE.test(name)
            ? '<button class="hv-btn btn-danger btn-sm" data-action="skillsDeleteSkill" data-arg0="' + esc(name) + '">Delete</button>'
            : '') + '</td>' +
        '</tr>';
      }).join('') : '<tr><td colspan="7" class="text-muted">No skill files yet. Create one below.</td></tr>';

      const agentRows = (data.agents || []).map(a =>
        '<div class="config-field"><label><code>' + esc(a.name) + '</code> skills</label>' +
        '<input data-skills-agent="' + esc(a.name) + '" placeholder="skill-a, skill-b" value="' + esc((a.skills || []).join(', ')) + '"></div>'
      ).join('');

      return '<h3>Skills</h3>' +
        '<p class="text-muted fs-base">Skills are named instruction snippets injected into an agent\'s kick when the agent (or <code>skills.default</code>) names them. Saved files take effect on the <strong>next agent kick — no restart</strong>. Each skill body may be at most ' + cap + ' bytes (8 KiB, the same cap the injector enforces).</p>' +
        '<p class="text-muted fs-sm">These files live in <code>' + esc(data.dir || '/data/skills') + '</code>. Skills can also come from a repository\'s <code>skills/&lt;name&gt;.md</code> next to its <code>AGENTS.md</code>; those repo-local skills are resolved by name but are not listed here.</p>' +
        '<div class="config-subgroup">Registry files</div>' +
        '<table class="gov-table"><thead><tr><th>Name</th><th>Version</th><th>Description</th><th>Tags</th><th>Size</th><th>Status</th><th></th></tr></thead><tbody>' + rows + '</tbody></table>' +
        (skills.some(s => !s.loaded)
          ? '<p class="text-muted fs-sm">A skipped file is present in the directory but the loader will not inject it — the reason is shown in its row. Fix it here or remove it.</p>'
          : '') +
        '<div class="config-subgroup">Create or edit a skill</div>' +
        '<div class="config-field-row">' +
          '<div class="config-field"><label>Name</label><input id="skills-name" placeholder="go-testing" value="' + esc(_skillsState.editing || '') + '"></div>' +
          '<div class="config-field"><label>Version</label><input id="skills-version" placeholder="1.0.0" aria-describedby="skills-version-help">' +
            '<div class="config-help" id="skills-version-help">Optional; dotted numeric (1, 1.2 or 1.2.3). Defaults to 0.0.0.</div>' +
            '<div class="field-error" id="skills-version-error" hidden></div></div>' +
        '</div>' +
        '<div class="config-field"><label>Description</label><input id="skills-description" placeholder="One-line summary"></div>' +
        '<div class="config-field"><label>Tags (comma separated)</label><input id="skills-tags" placeholder="go, testing"></div>' +
        '<div class="config-field"><label>Body</label>' +
          '<textarea id="skills-body" rows="12" data-input-action="skillsCountBytes" data-arg-types="t" placeholder="Instructions the agent should follow."></textarea>' +
          '<div class="config-help"><span id="skills-byte-count">0 / ' + cap + ' bytes</span> — the body only; front matter is not counted.</div>' +
        '</div>' +
        '<div class="mt-3"><button class="hv-btn btn-primary btn-sm" data-action="skillsSaveSkill">Save skill</button> ' +
        '<button class="hv-btn btn-secondary btn-sm" data-action="skillsNewSkill">New skill</button></div>' +
        '<div class="config-subgroup">Default skills for every agent ' + yamlHint('skills.default[]') + '</div>' +
        '<div class="config-field"><label>One name per line</label>' +
          '<textarea id="skills-default" rows="4" placeholder="company-context">' + esc((data.default || []).join('\n')) + '</textarea>' +
          '<div class="config-help">Defaults apply first, so an agent gets them even when added later by a level pack. Names may refer to a repo-local skill.</div>' +
        '</div>' +
        '<div class="config-subgroup">Skill bundle sources ' + yamlHint('skills.sources[]') + '</div>' +
        '<div class="config-field"><label>One source per line: name url [ref] [path]</label>' +
          '<textarea id="skills-sources" rows="3" placeholder="ace-skills https://github.com/org/skills main skills">' + esc((data.sources || []).map(x => [x.name, x.url, x.ref || '', x.path || ''].join(' ').trim()).join('\n')) + '</textarea>' +
          '<div class="config-help">Each subdirectory holding a <code>SKILL.md</code> is imported unmodified (scripts and references included) into the registry directory, re-synced periodically. Name it in a skill list above like any other skill.</div>' +
          '<div class="config-help">Fields: <code>skills.sources[].name</code>, <code>skills.sources[].url</code>, <code>skills.sources[].ref</code>, <code>skills.sources[].path</code>. Re-sync cadence is <code>skills.sync_interval</code> in hive.yaml (default 30m).</div>' +
        '</div>' +
        '<div class="config-subgroup">Per-agent skills ' + yamlHint('agents.<key>.skills[]') + '</div>' +
        (agentRows || '<p class="text-muted fs-sm">No agents configured.</p>') +
        '<div class="mt-3"><button class="hv-btn btn-primary btn-sm" data-action="skillsSaveDeclarations">Save assignments</button></div>';
    }

    function skillsCountBytes(el) {
      const cap = (_skillsState.data || {}).capBytes || 8192;
      const bytes = new TextEncoder().encode(el.value).length;
      const out = document.getElementById('skills-byte-count');
      if (!out) return;
      out.textContent = bytes + ' / ' + cap + ' bytes';
      out.style.color = bytes > cap ? 'var(--red)' : '';
    }

    function skillsNewSkill() {
      _skillsState.editing = '';
      ['skills-name', 'skills-version', 'skills-description', 'skills-tags', 'skills-body'].forEach(id => {
        const el = document.getElementById(id);
        if (el) el.value = '';
      });
      skillsClearVersionError();
      skillsCountBytes(document.getElementById('skills-body') || { value: '' });
    }

    function skillsClearVersionError() {
      const el = document.getElementById('skills-version-error');
      if (el) { el.hidden = true; el.textContent = ''; }
    }

    async function skillsEditSkill(name) {
      _skillsState.editing = name;
      skillsClearVersionError();
      try {
        const res = await fetch('/api/config/skills/' + encodeURIComponent(name), { headers: _inceptionAuthHeaders() });
        const d = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(d.error || ('HTTP ' + res.status));
        const s = d.skill || {};
        const set = (id, v) => { const el = document.getElementById(id); if (el) el.value = v || ''; };
        set('skills-name', s.name || name);
        set('skills-version', s.version || '');
        set('skills-description', s.description || '');
        set('skills-tags', (s.tags || []).join(', '));
        set('skills-body', d.body || '');
        skillsCountBytes(document.getElementById('skills-body') || { value: '' });
        const body = document.getElementById('skills-body');
        if (body && body.scrollIntoView) body.scrollIntoView({ block: 'center' });
      } catch (e) {
        showToast('Could not load skill: ' + (e.message || e), 'error');
      }
    }

    async function skillsSaveSkill() {
      const name = (document.getElementById('skills-name').value || '').trim().toLowerCase();
      if (!SKILL_NAME_RE.test(name)) {
        showToast('Skill name must be lowercase letters, numbers, and hyphens (1–64 chars, starting with a letter or number).', 'error');
        return;
      }
      const body = {
        version: (document.getElementById('skills-version').value || '').trim(),
        description: (document.getElementById('skills-description').value || '').trim(),
        tags: splitConfigLines(document.getElementById('skills-tags').value || ''),
        body: document.getElementById('skills-body').value || '',
      };
      const cap = (_skillsState.data || {}).capBytes || 8192;
      if (new TextEncoder().encode(body.body).length > cap) {
        showToast('Skill body is larger than the ' + cap + '-byte cap and would be dropped from every kick.', 'error');
        return;
      }
      skillsClearVersionError();
      try {
        const res = await fetch('/api/config/skills/' + encodeURIComponent(name), {
          method: 'PUT', headers: _inceptionAuthHeaders(), body: JSON.stringify(body),
        });
        const d = await res.json().catch(() => ({}));
        if (!res.ok) {
          // A bad version is a field error, so it is shown beside the field
          // rather than only as a transient toast.
          if (res.status === 422) {
            const verErr = document.getElementById('skills-version-error');
            if (verErr) { verErr.textContent = d.error || 'Invalid version.'; verErr.hidden = false; }
            return;
          }
          showToast(d.error || 'Save failed', 'error');
          return;
        }
        showToast('Skill "' + name + '" saved — applies on the next kick, no restart.', 'success');
        _skillsState.editing = name;
        await loadSkillsPanel();
      } catch (e) {
        showToast('Network error: ' + (e.message || e), 'error');
      }
    }

    async function skillsDeleteSkill(name) {
      const refs = skillsRefs(name);
      let warning = 'Delete skill "' + name + '"? This removes ' + name + '.md from the registry.';
      if (refs.agents.length || refs.inDefault) {
        warning += '\n\nIt is still declared' +
          (refs.agents.length ? ' by: ' + refs.agents.join(', ') : '') +
          (refs.inDefault ? ' and in skills.default' : '') +
          '. The server refuses to delete a declared skill; clear the declaration first.';
      }
      const ok = await hiveConfirm({ title: 'Delete skill', message: warning, confirmLabel: 'Delete' });
      if (!ok) return;
      try {
        const res = await fetch('/api/config/skills/' + encodeURIComponent(name), {
          method: 'DELETE', headers: _inceptionAuthHeaders(),
        });
        const d = await res.json().catch(() => ({}));
        if (!res.ok) {
          const list = (d.referencingAgents || []).join(', ');
          showToast((d.error || 'Delete failed') + (list ? ' (' + list + ')' : ''), 'error');
          return;
        }
        showToast('Skill "' + name + '" deleted.', 'success');
        if (_skillsState.editing === name) _skillsState.editing = '';
        await loadSkillsPanel();
      } catch (e) {
        showToast('Network error: ' + (e.message || e), 'error');
      }
    }

    async function skillsSaveDeclarations() {
      const payload = {
        default: splitConfigLines(document.getElementById('skills-default').value || ''),
        sources: splitConfigLines(document.getElementById('skills-sources').value || '').map(line => {
          const [name, url, ref, path] = line.split(/\s+/);
          return { name: name, url: url || '', ref: ref || '', path: path || '' };
        }),
        agents: {},
      };
      document.querySelectorAll('[data-skills-agent]').forEach(el => {
        payload.agents[el.dataset.skillsAgent] = splitConfigLines(el.value || '');
      });
      try {
        const res = await fetch('/api/config/skills', {
          method: 'PUT', headers: _inceptionAuthHeaders(), body: JSON.stringify(payload),
        });
        const d = await res.json().catch(() => ({}));
        if (!res.ok) { showToast(d.error || 'Save failed', 'error'); return; }
        showToast('Skill assignments saved — applies on the next kick, no restart.', 'success');
        if (d && d.skills) { _skillsState.data = d; document.getElementById('skills-panel').innerHTML = renderSkillsPanel(d); }
        else await loadSkillsPanel();
      } catch (e) {
        showToast('Network error: ' + (e.message || e), 'error');
      }
    }

    // ---- Settings → Knowledge → Connectors (#11075) ----
    const KB_CONNECTOR_TYPE_ORDER = ['confluence', 'context7', 'discord', 'document', 'fathom', 'fireflies', 'git', 'github-wiki', 'google-drive', 'google-meet', 'granola', 'limitless', 'notion', 'openviking', 'otter', 'plaud', 'repo-wiki', 'sharepoint', 'slack-huddles', 'teams', 'webex', 'wisprflow', 'zoom'];
    const KC_TYPE_INFO = {
      'confluence': { label: 'Confluence', description: 'Sync Confluence Cloud or Data Center pages into knowledge facts.' },
      'context7': { label: 'Context7', description: 'Sync documentation for default Context7 libraries. The API key is a reference to an environment variable or secret file; the value is never shown.' },
      'document': { label: 'Document', description: 'Import one URL, local file path, or Context7 library document as facts.' },
      'git': { label: 'Git repository', description: 'Clone and index markdown from a Git repository or subdirectory.' },
      'github-wiki': { label: 'GitHub Wiki', description: 'Clone and index one or more GitHub wiki repositories.' },
      'google-drive': { label: 'Google Drive', description: 'Sync Google Docs, Sheets, markdown, and text files from Drive folders or shared drives.' },
      'notion': { label: 'Notion', description: 'Sync Notion pages and database rows visible to an internal integration.' },
      'openviking': { label: 'OpenViking', description: 'Sync files under the viking:// roots you select from an OpenViking server (self-hosted or in-cluster) with a user or admin API key. Memories and roots you do not list stay out; agents read the facts through hive knowledge, so workers need no access to OpenViking.' },
      'discord': { label: 'Discord meetings', description: 'Sync Discord meetings with a bot token: finished recordings posted to a channel (audio uploads or recording-bot links) and scheduled events with their channel chat. One fact per recording or event; items land in the Inbox.' },
      'plaud': { label: 'Plaud voice notes', description: 'Sync Plaud Note recordings (Plaud summary + transcript) through the free official Plaud MCP server. Sign-in is Plaud OAuth in your browser; hive never stores the token.' },
      'repo-wiki': { label: 'Repo wiki', description: 'Sync .hive/wiki (or another directory) from one or more GitHub repositories.' },
      'sharepoint': { label: 'SharePoint / OneDrive', description: 'Sync markdown, text, and HTML files from SharePoint document libraries or OneDrive drives.' },
      'google-meet': { label: 'Google Meet recordings', description: 'Sync Google Meet meetings that produced a recording, transcript or Gemini notes through the Meet REST API: user-level OAuth for your own meetings or a service account with domain-wide delegation for Workspace users. One fact per meeting; items land in the Inbox.' },
      'webex': { label: 'Webex recordings', description: 'Sync Webex Meetings recordings, transcripts and AI Assistant summaries through a Webex integration (OAuth) you register. One fact per meeting; items land in the Inbox with playback.' },
      'slack-huddles': { label: 'Slack huddle notes', description: 'Sync the AI notes (and transcript, when the workspace allows it) Slack writes for a huddle into the huddle thread, from the channels you list, with a Slack bot or user token. Slack never records huddle audio, so items are text only. One fact per huddle; items land in the Inbox.' },
      'otter': { label: 'Otter.ai conversations', description: 'Sync Otter.ai conversations: transcript, AI summary, outline and action items, through the Otter.ai Public API (Enterprise workspaces) with an API key. One fact per conversation; items land in the Inbox with playback.' },
      'granola': { label: 'Granola meeting notes', description: 'Sync Granola meeting notes: the AI notes, your own notes and the transcript, through the Granola API with an API key. Granola keeps no audio, so items are text only. One fact per meeting; items land in the Inbox.' },
      'limitless': { label: 'Limitless Pendant', description: 'Sync Limitless Pendant lifelogs (transcribed conversations with speakers and topics) through the Limitless Developer API with an API key. One fact per lifelog; items land in the Inbox as text (Pendant audio stays behind the API key).' },
      'fathom': { label: 'Fathom meetings', description: 'Sync Fathom call recordings: transcript, AI summary and action items, through the Fathom API with an API key. One fact per meeting; items land in the Inbox with playback through Fathom recording downloads.' },
      'fireflies': { label: 'Fireflies.ai meetings', description: 'Sync Fireflies.ai meeting transcripts, speakers and AI summaries (overview, action items) through the Fireflies GraphQL API with an API key. One fact per meeting; items land in the Inbox with playback (audio link on Pro plans and higher).' },
      'teams': { label: 'Microsoft Teams recordings', description: 'Sync Teams meeting recordings and transcripts for the organizers you list, through Microsoft Graph application permissions (Entra app registration + admin consent). One fact per recorded meeting; items land in the Inbox.' },
      'zoom': { label: 'Zoom recordings', description: 'Sync Zoom cloud recordings (topic, participants, AI summary, transcript) through a Zoom OAuth app you register: user-level OAuth for your own recordings or Server-to-Server for the account. One fact per recorded meeting; items land in the Inbox with playback.' },
      'wisprflow': { label: 'Wispr Flow dictation', description: 'Sync your Wispr Flow dictation history (what you spoke, when, into which app) from the desktop app\'s local flow.sqlite or an export folder. Read-only, no sign-in, $0 beyond your Wispr Flow plan.' }
    };
    const KC_TYPE_ICONS = {
      // Vendor marks: simple-icons (CC0 1.0) paths, 24x24 viewBox, rendered with currentColor.
      'obsidian': 'M19.355 18.538a68.967 68.959 0 0 0 1.858-2.954.81.81 0 0 0-.062-.9c-.516-.685-1.504-2.075-2.042-3.362-.553-1.321-.636-3.375-.64-4.377a1.707 1.707 0 0 0-.358-1.05l-3.198-4.064a3.744 3.744 0 0 1-.076.543c-.106.503-.307 1.004-.536 1.5-.134.29-.29.6-.446.914l-.31.626c-.516 1.068-.997 2.227-1.132 3.59-.124 1.26.046 2.73.815 4.481.128.011.257.025.386.044a6.363 6.363 0 0 1 3.326 1.505c.916.79 1.744 1.922 2.415 3.5zM8.199 22.569c.073.012.146.02.22.02.78.024 2.095.092 3.16.29.87.16 2.593.64 4.01 1.055 1.083.316 2.198-.548 2.355-1.664.114-.814.33-1.735.725-2.58l-.01.005c-.67-1.87-1.522-3.078-2.416-3.849a5.295 5.295 0 0 0-2.778-1.257c-1.54-.216-2.952.19-3.84.45.532 2.218.368 4.829-1.425 7.531zM5.533 9.938c-.023.1-.056.197-.098.29L2.82 16.059a1.602 1.602 0 0 0 .313 1.772l4.116 4.24c2.103-3.101 1.796-6.02.836-8.3-.728-1.73-1.832-3.081-2.55-3.831zM9.32 14.01c.615-.183 1.606-.465 2.745-.534-.683-1.725-.848-3.233-.716-4.577.154-1.552.7-2.847 1.235-3.95.113-.235.223-.454.328-.664.149-.297.288-.577.419-.86.217-.47.379-.885.46-1.27.08-.38.08-.72-.014-1.043-.095-.325-.297-.675-.68-1.06a1.6 1.6 0 0 0-1.475.36l-4.95 4.452a1.602 1.602 0 0 0-.513.952l-.427 2.83c.672.59 2.328 2.316 3.335 4.711.09.21.175.43.253.653z',
      'confluence': 'M.87 18.257c-.248.382-.53.875-.763 1.245a.764.764 0 0 0 .255 1.04l4.965 3.054a.764.764 0 0 0 1.058-.26c.199-.332.454-.763.733-1.221 1.967-3.247 3.945-2.853 7.508-1.146l4.957 2.337a.764.764 0 0 0 1.028-.382l2.364-5.346a.764.764 0 0 0-.382-1 599.851 599.851 0 0 1-4.965-2.361C10.911 10.97 5.224 11.185.87 18.257zM23.131 5.743c.249-.405.531-.875.764-1.25a.764.764 0 0 0-.256-1.034L18.675.404a.764.764 0 0 0-1.058.26c-.195.335-.451.763-.734 1.225-1.966 3.246-3.945 2.85-7.508 1.146L4.437.694a.764.764 0 0 0-1.027.382L1.046 6.422a.764.764 0 0 0 .382 1c1.039.49 3.105 1.467 4.965 2.361 6.698 3.246 12.392 3.029 16.738-4.04z',
      'git': 'M13.09 23.549a1.54 1.54 0 0 1-2.18 0L.451 13.089a1.54 1.54 0 0 1 0-2.179l7.191-7.19 2.733 2.733a1.85 1.85 0 0 0 .964 2.326v6.66a1.849 1.849 0 1 0 1.54 0V8.957l2.508 2.508a1.85 1.85 0 1 0 1.09-1.09l-2.634-2.634a1.85 1.85 0 0 0-2.378-2.377L8.73 2.63 10.91.451a1.54 1.54 0 0 1 2.179 0l10.459 10.46a1.54 1.54 0 0 1 0 2.179z',
      'github-wiki': 'M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12',
      'google-drive': 'M12.01 1.485c-2.082 0-3.754.02-3.743.047.01.02 1.708 3.001 3.774 6.62l3.76 6.574h3.76c2.081 0 3.753-.02 3.742-.047-.005-.02-1.708-3.001-3.775-6.62l-3.76-6.574zm-4.76 1.73a789.828 789.861 0 0 0-3.63 6.319L0 15.868l1.89 3.298 1.885 3.297 3.62-6.335 3.618-6.33-1.88-3.287C8.1 4.704 7.255 3.22 7.25 3.214zm2.259 12.653-.203.348c-.114.198-.96 1.672-1.88 3.287a423.93 423.948 0 0 1-1.698 2.97c-.01.026 3.24.042 7.222.042h7.244l1.796-3.157c.992-1.734 1.85-3.23 1.906-3.323l.104-.167h-7.249z',
      'notion': 'M4.459 4.208c.746.606 1.026.56 2.428.466l13.215-.793c.28 0 .047-.28-.046-.326L17.86 1.968c-.42-.326-.981-.7-2.055-.607L3.01 2.295c-.466.046-.56.28-.374.466zm.793 3.08v13.904c0 .747.373 1.027 1.214.98l14.523-.84c.841-.046.935-.56.935-1.167V6.354c0-.606-.233-.933-.748-.887l-15.177.887c-.56.047-.747.327-.747.933zm14.337.745c.093.42 0 .84-.42.888l-.7.14v10.264c-.608.327-1.168.514-1.635.514-.748 0-.935-.234-1.495-.933l-4.577-7.186v6.952L12.21 19s0 .84-1.168.84l-3.222.186c-.093-.186 0-.653.327-.746l.84-.233V9.854L7.822 9.76c-.094-.42.14-1.026.793-1.073l3.456-.233 4.764 7.279v-6.44l-1.215-.139c-.093-.514.28-.887.747-.933zM1.936 1.035l13.31-.98c1.634-.14 2.055-.047 3.082.7l4.249 2.986c.7.513.934.653.934 1.213v16.378c0 1.026-.373 1.634-1.68 1.726l-15.458.934c-.98.047-1.448-.093-1.962-.747l-3.129-4.06c-.56-.747-.793-1.306-.793-1.96V2.667c0-.839.374-1.54 1.447-1.632z',
      'sharepoint': 'M24 13.5q0 1.242-.475 2.332-.474 1.09-1.289 1.904-.814.815-1.904 1.29-1.09.474-2.332.474-.762 0-1.523-.2-.106.997-.557 1.858-.451.862-1.154 1.494-.704.633-1.606.99-.902.358-1.91.358-1.09 0-2.045-.416-.955-.416-1.664-1.125-.709-.709-1.125-1.664Q6 19.84 6 18.75q0-.188.018-.375.017-.188.04-.375H.997q-.41 0-.703-.293T0 17.004V6.996q0-.41.293-.703T.996 6h3.54q.14-1.277.726-2.373.586-1.096 1.488-1.904Q7.652.914 8.807.457 9.96 0 11.25 0q1.395 0 2.625.533T16.02 1.98q.914.915 1.447 2.145T18 6.75q0 .188-.012.375-.011.188-.035.375 1.242 0 2.344.469 1.101.468 1.928 1.277.826.809 1.3 1.904Q24 12.246 24 13.5zm-12.75-12q-.973 0-1.857.34-.885.34-1.577.943-.691.604-1.154 1.43Q6.2 5.039 6.06 6h4.945q.41 0 .703.293t.293.703v4.945l.21-.035q.212-.75.61-1.424.399-.673.944-1.218.545-.545 1.213-.944.668-.398 1.43-.61.093-.503.093-.96 0-1.09-.416-2.045-.416-.955-1.125-1.664-.709-.709-1.664-1.125Q12.34 1.5 11.25 1.5zM6.117 15.902q.54 0 1.06-.111.522-.111.932-.37.41-.257.662-.679.252-.422.252-1.055 0-.632-.263-1.054-.264-.422-.662-.703-.399-.282-.856-.463l-.855-.34q-.399-.158-.662-.334-.264-.176-.264-.445 0-.2.14-.323.141-.123.335-.193.193-.07.404-.094.21-.023.351-.023.598 0 1.055.152.457.153.95.457V8.543q-.282-.082-.522-.14-.24-.06-.475-.1-.234-.041-.486-.059-.252-.017-.557-.017-.515 0-1.054.117-.54.117-.979.375-.44.258-.715.68-.275.421-.275 1.03 0 .598.263.997.264.398.663.68.398.28.855.474l.856.363q.398.17.662.358.263.187.263.457 0 .222-.123.351-.123.13-.31.2-.188.07-.393.087-.205.018-.369.018-.703 0-1.248-.234-.545-.235-1.107-.621v1.875q1.195.468 2.472.468zM11.25 22.5q.773 0 1.453-.293t1.19-.803q.51-.51.808-1.195.299-.686.299-1.459 0-.668-.223-1.277-.222-.61-.62-1.096-.4-.486-.95-.826-.55-.34-1.207-.48v1.933q0 .41-.293.703t-.703.293H7.57q-.07.375-.07.75 0 .773.293 1.459t.803 1.195q.51.51 1.195.803.686.293 1.459.293zM18 18q.926 0 1.746-.352.82-.351 1.436-.966.615-.616.966-1.43.352-.815.352-1.752 0-.926-.352-1.746-.351-.82-.966-1.436-.616-.615-1.436-.966Q18.926 9 18 9t-1.74.357q-.815.358-1.43.973t-.973 1.43q-.357.814-.357 1.74 0 .129.006.258t.017.258q.551.27 1.02.65t.838.855q.369.475.627 1.026.258.55.387 1.148Q17.18 18 18 18Z',
      // Generic glyphs (no vendor): document sheet and open book, drawn in-house.
      'context7': 'M4 4h3v16H4zm5 0h3v16H9zm5.2.6 2.9-.8 3.8 15.5-2.9.8z',
      'document': 'M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8zm4 18H6V4h7v5h5zM8 12h8v1.6H8zm0 3.2h8v1.6H8zm0 3.2h5V20H8z',
      'plaud': 'M12 2a3.5 3.5 0 0 0-3.5 3.5v6a3.5 3.5 0 0 0 7 0v-6A3.5 3.5 0 0 0 12 2zm-6 9.5h1.8a4.2 4.2 0 0 0 8.4 0H18a6 6 0 0 1-5.1 5.93V20h3v1.8H8.1V20h3v-2.57A6 6 0 0 1 6 11.5z',
      'wisprflow': 'M3 10h2v4H3zm4-3h2v10H7zm4-5h2v20h-2zm4 5h2v10h-2zm4 3h2v4h-2z',
      // Generic glyphs (no vendor): a camera for meeting recordings, two heads for a team.
      'zoom': 'M3 6a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v3.2l4.2-2.8a.8.8 0 0 1 1.3.7v9.8a.8.8 0 0 1-1.3.7L16 14.8V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zm2 0v12h9V6z',
      'discord': 'M12 3a8 8 0 0 0-8 8v5a3 3 0 0 0 3 3h1v-7H6v-1a6 6 0 0 1 12 0v1h-2v7h1a3 3 0 0 0 3-3v-5a8 8 0 0 0-8-8z',
      'google-meet': 'M4 5h12a2 2 0 0 1 2 2v2.5l3.2-2.2a.8.8 0 0 1 1.3.6v8.2a.8.8 0 0 1-1.3.6L18 14.5V17a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2zm4 4v6l5-3z',
      'webex': 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zm0 2a7 7 0 1 1 0 14 7 7 0 0 1 0-14zm-1 3v8l6-4z',
      'slack-huddles': 'M5 4h14a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-6l-5 4v-4H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zm3 4v5h2V8zm4-1v7h2V7zm4 2v3h2V9z',
      'otter': 'M12 4c4.4 0 8 2.9 8 7.5S16.4 20 12 20s-8-3.9-8-8.5S7.6 4 12 4zm-3 6a1 1 0 1 0 0 2 1 1 0 0 0 0-2zm6 0a1 1 0 1 0 0 2 1 1 0 0 0 0-2zm-3 3c-1.1 0-2 .6-2 1.3s.9 1.2 2 1.2 2-.5 2-1.2-.9-1.3-2-1.3z',
      'granola': 'M4 10h16a8 8 0 0 1-16 0zm3-6h2v4H7zm4-1h2v5h-2zm4 1h2v4h-2z',
      'limitless': 'M12 2a1 1 0 0 1 1 1v2.1a7 7 0 1 1-2 0V3a1 1 0 0 1 1-1zm0 5a5 5 0 1 0 0 10 5 5 0 0 0 0-10zm0 2a3 3 0 1 1 0 6 3 3 0 0 1 0-6z',
      'fathom': 'M3 14c2-3 4-3 6 0s4 3 6 0 4-3 6 0v2c-2-3-4-3-6 0s-4 3-6 0-4-3-6 0zm0-6c2-3 4-3 6 0s4 3 6 0 4-3 6 0v2c-2-3-4-3-6 0s-4 3-6 0-4-3-6 0z',
      'fireflies': 'M12 2a3 3 0 0 1 3 3v1.2a5 5 0 0 1 2 4V16a5 5 0 0 1-10 0v-5.8a5 5 0 0 1 2-4V5a3 3 0 0 1 3-3zm-1 9v6h2v-6zM4 8l3 2-1 1.6-3-2zm16 0l1 1.6-3 2-1-1.6z',
      'teams': 'M9 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6zm8 1a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5zM3 19a6 6 0 0 1 12 0v1H3zm13.5 1v-1c0-1.6-.5-3-1.3-4.2.5-.2 1.1-.3 1.8-.3a4 4 0 0 1 4 4v1.5z',
      'repo-wiki': 'M4 3h7.2c1.1 0 2 .55 2.8 1.3.8-.75 1.7-1.3 2.8-1.3H20v16h-3.2c-1 0-1.95.4-2.8 1.1V22h-4v-1.9c-.85-.7-1.8-1.1-2.8-1.1H4zm2 2v12h1.2c1.3 0 2.5.4 3.6 1.1V6.2C10.4 5.55 9.6 5 8.8 5zm12 0h-1.2c-.8 0-1.6.55-2 1.2v12.1c1.1-.7 2.3-1.1 3.6-1.1H18z',
      // Generic glyph (no vendor mark): stacked layers for OpenViking's context store.
      'openviking': 'M12 2 2 7l10 5 10-5zm-8.2 8.1L2 11l10 5 10-5-1.8-.9L12 14zm0 5L2 16l10 5 10-5-1.8-.9L12 19z',
    };
    function kbIntegrationIcon(type) {
      const d = KC_TYPE_ICONS[type];
      if (!d) return '<span class="kb-integration-icon" aria-hidden="true">🔌</span>';
      return '<svg class="kb-integration-icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false" data-kb-icon="' + escapeHtml(type) + '"><path fill="currentColor" d="' + d + '"/></svg>';
    }
    const KC_SCOPE_FIELDS = {
      'confluence': [['base_url', 'Base URL', 'https://acme.atlassian.net/wiki'], ['deployment', 'Deployment', 'cloud or datacenter'], ['email', 'Cloud account email', 'hive-bot@acme.com'], ['spaces', 'Spaces', 'ENG, OPS'], ['root_page_ids', 'Root page IDs', '12345, 67890'], ['include_labels', 'Include labels', 'runbook,decision'], ['exclude_labels', 'Exclude labels', 'draft'], ['include_attachments', 'Include attachments', 'false'], ['max_pages', 'Max pages', '2000'], ['full_sync_every', 'Full sync every', '10']],
      'context7': [['library_ids', 'Default library IDs (comma-separated)', '/vercel/next.js, /golang/go'], ['topic', 'Topic (optional)', 'routing']],
      'document': [['url', 'Document URL', 'https://example.org/guide.html'], ['file_path', 'File path', '/data/knowledge/guide.pdf'], ['context7_id', 'Context7 ID', '/org/project']],
      'git': [['url', 'Repository URL', 'https://github.com/org/repo'], ['branch', 'Branch', 'main'], ['subpath', 'Subpath', 'docs/']],
      'github-wiki': [['repos', 'Repositories (comma-separated)', 'org/repo-a, org/repo-b'], ['branch', 'Branch', 'master']],
      'google-drive': [['folder_ids', 'Folder IDs', 'folder123, folder456'], ['shared_drive_ids', 'Shared drive IDs', 'drive123'], ['include_mime', 'Include MIME groups', 'docs,md,txt']],
      'openviking': [['base_url', 'Server URL', 'http://openviking.openviking.svc:1933'], ['roots', 'viking:// roots (comma-separated)', 'viking://resources/acme/runbooks/'], ['allow_private', 'Allow a private / in-cluster server URL', 'false'], ['account', 'Account header (trusted auth mode only)', ''], ['user', 'User header (trusted auth mode only)', ''], ['max_pages', 'Max pages', '2000'], ['full_sync_every', 'Full sync every', '10']],
      'notion': [['root_page_ids', 'Root page IDs', '1a2b3c4d5e6f47a8b9c0d1e2f3a4b5c6'], ['database_ids', 'Database IDs', '0f1e2d3c-4b5a-4968-8776-655443322110'], ['include_archived', 'Include archived', 'false'], ['max_pages', 'Max pages', '2000'], ['full_sync_every', 'Full sync every', '10']],
      'plaud': [['command', 'MCP command', 'npx -y @plaud-ai/mcp@0.3.14'], ['since_days', 'Days back on first sync', '30'], ['max_files', 'Max recordings per sync', '200'], ['include_audio', 'Also store 24h audio link in the fact (Inbox playback never needs it)', 'false'], ['query', 'Name filter (optional)', 'standup'], ['tags', 'Extra tags (comma-separated)', 'voice, ideas'], ['home', 'Token store HOME (optional)', '/data/knowledge/connector-state/plaud/home']],
      'repo-wiki': [['repos', 'Repositories (comma-separated)', 'org/repo-a, org/repo-b'], ['branch', 'Branch', 'v5'], ['dir', 'Wiki directory', '.hive/wiki']],
      'sharepoint': [['drive_ids', 'Drive IDs', 'b!drive-id'], ['site_ids', 'Site IDs', 'contoso.sharepoint.com,site-id,web-id'], ['folder_path', 'Folder path', '/Docs/Sub'], ['include_files', 'Include file extensions', '.md,.txt,.html']],
      'discord': [['guild', 'Server (guild) id, for scheduled events', '111111111111111111'], ['channels', 'Recording channel ids (comma-separated; where recordings are posted)', '222222222222222222'], ['recorder_bots', 'Only messages from these user ids (optional, e.g. the recording bot)', ''], ['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max items per sync', '200'], ['include_events', 'Scheduled events as meeting items', 'true'], ['include_chat', 'Include the event channel chat', 'true'], ['include_participants', 'List interested users', 'true'], ['include_video_link', 'Also store the recording-bot download link in the fact', 'false'], ['link_hosts', 'Recording-bot link hosts (comma-separated)', 'craig.horse, craig.chat'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'google-meet': [['users', 'Users to read (service account only: Workspace addresses, comma-separated)', 'alice@example.com, bob@example.com'], ['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max meetings per sync', '200'], ['include_summary', 'Fetch Gemini "Take notes for me" notes as the summary', 'true'], ['include_participants', 'Fetch the participant list', 'true'], ['include_video_link', 'Also store the Drive recording link in the fact', 'false'], ['redirect_uri', 'OAuth redirect URL registered on the client (user-level)', 'http://localhost:8199/google-meet/callback'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'webex': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max meetings per sync', '200'], ['include_summary', 'Fetch the AI Assistant summary (meeting:summaries_read)', 'true'], ['include_participants', 'Fetch the participant list (host only)', 'true'], ['include_video_link', 'Also store the Webex playback link in the fact', 'false'], ['site_url', 'Webex site (optional; default: all your sites)', 'acme.webex.com'], ['redirect_uri', 'OAuth redirect URL registered on the integration', 'http://localhost:8199/webex/callback'], ['oauth_scopes', 'OAuth scopes to request (optional override)', 'meeting:recordings_read meeting:transcripts_read'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'slack-huddles': [['channels', 'Channel ids whose huddles to read (comma-separated)', 'C0123ABC, G0456DEF'], ['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max huddles per sync', '200'], ['include_participants', 'List the huddle participants (users:read)', 'true'], ['tags', 'Extra tags (comma-separated)', 'huddles']],
      'otter': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max conversations per sync', '200'], ['include_shared', 'Include conversations shared with you', 'false'], ['channel', 'Only this channel id (optional; overrides shared)', ''], ['include_summary', 'Fetch the summary, outline and action items', 'true'], ['include_participants', 'List the calendar guests', 'true'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'granola': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max notes per sync', '200'], ['folder', 'Only this folder id (optional)', ''], ['space', 'Only this space id (optional)', ''], ['include_private_notes', 'Include your own notes', 'true'], ['include_participants', 'List the attendees', 'true'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'limitless': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max lifelogs per sync', '200'], ['starred_only', 'Only starred lifelogs', 'false'], ['include_participants', 'List the speakers', 'true'], ['tags', 'Extra tags (comma-separated)', 'pendant']],
      'fathom': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max meetings per sync', '200'], ['recorded_by', 'Only calls recorded by (emails, comma-separated; optional)', 'andy@example.com'], ['teams', 'Only these Fathom teams (comma-separated; optional)', ''], ['include_summary', 'Fetch the AI summary and action items', 'true'], ['include_participants', 'List the calendar invitees', 'true'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'fireflies': [['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max meetings per sync', '200'], ['mine', 'Only meetings you organized', 'false'], ['include_summary', 'Fetch the AI summary (overview, action items)', 'true'], ['include_participants', 'List the attendees', 'true'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'teams': [['users', 'Meeting organizers (object ids or UPNs, comma-separated)', '8b081ef6-4792-4def-b2c9-c363a1bf41d5, someone@contoso.example'], ['group', 'Or an Entra group object id (members are the organizers)', ''], ['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max recordings per sync', '200'], ['include_video_link', 'Also store the Teams meeting link in the fact', 'false'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'zoom': [['users', 'Recording owners (me, or user ids/emails for Server-to-Server)', 'me'], ['since_days', 'Days back on first sync', '30'], ['max_recordings', 'Max recordings per sync', '200'], ['include_summary', 'Fetch the Zoom AI meeting summary (meeting_summary:read)', 'true'], ['include_participants', 'Fetch the participant list (meeting:read past participants)', 'true'], ['include_video_link', 'Also store the Zoom play link in the fact (Inbox playback never needs it)', 'false'], ['redirect_uri', 'OAuth redirect URL registered on the Zoom app (user-level)', 'http://localhost:8199/zoom/callback'], ['tags', 'Extra tags (comma-separated)', 'meetings']],
      'wisprflow': [['path', 'flow.sqlite or export folder (empty = app default)', '/Users/me/Library/Application Support/Wispr Flow/flow.sqlite'], ['since_days', 'Days back on first sync', '30'], ['max_items', 'Max dictations per sync', '500'], ['min_words', 'Skip dictations shorter than (words)', '3'], ['group', 'Fact per dictation or day', 'dictation'], ['apps', 'Only these apps (comma-separated, optional)', 'slack, obsidian, vscode'], ['include_raw', 'Include raw ASR text', 'false'], ['tags', 'Extra tags (comma-separated)', 'voice, ideas'], ['sqlite3', 'sqlite3 command (optional)', 'sqlite3']]
    };
    let _kcState = { loaded: false, error: '', connectors: [], rows: [], types: [], layers: ['personal', 'project', 'org', 'community'], runtime: false, publish: null };

    async function loadKnowledgeConnectors() {
      try {
        const [cfgRes, stRes] = await Promise.all([fetch('/api/config/knowledge/connectors'), fetch('/api/config/knowledge/connectors/status')]);
        const cfg = await cfgRes.json().catch(() => ({}));
        if (!cfgRes.ok) throw new Error(cfg.error || ('HTTP ' + cfgRes.status));
        const st = stRes.ok ? await stRes.json().catch(() => ({})) : {};
        _kcState = Object.assign(_kcState, { loaded: true, error: '', connectors: cfg.connectors || [], types: cfg.types || [], ctx7AutoImport: cfg.context7_auto_import || [], layers: cfg.layers || _kcState.layers, rows: st.connectors || [], runtime: !!st.runtime, publish: st.publish || null });
      } catch (e) {
        _kcState.loaded = true;
        _kcState.error = e.message;
      }
      renderKnowledgeConnectorsInto();
    }

    function renderKnowledgeConnectorsInto() {
      const el = document.getElementById('kc-connectors-root');
      if (el) el.innerHTML = renderKnowledgeConnectorsBody();
    }

    function kcAgo(iso) {
      if (!iso) return '—';
      const t = Date.parse(iso);
      if (isNaN(t)) return '—';
      const s = Math.max(0, Math.round((Date.now() - t) / 1000));
      if (s < 60) return s + 's ago';
      if (s < 3600) return Math.round(s / 60) + 'm ago';
      if (s < 86400) return Math.round(s / 3600) + 'h ago';
      return Math.round(s / 86400) + 'd ago';
    }

    function renderKnowledgeConnectorsBody() {
      if (!_kcState.loaded) return '<p class="text-muted fs-base">Loading connectors…</p>';
      if (_kcState.error) return '<p class="kc-error">Failed to load connectors: ' + esc(_kcState.error) + '</p>';
      const owner = viewerIsOwner();
      const byName = {};
      (_kcState.rows || []).forEach(r => { byName[r.name] = r; });
      let html = '';
      if (owner) html += '<div class="kc-toolbar"><button type="button" class="hv-btn btn-primary btn-sm" data-action="kcOpenEditor" data-arg0="">Add connector</button></div>';
      if (!_kcState.connectors.length) {
        return html + '<p class="text-muted fs-base">No connectors configured.' + (owner ? '' : ' Only the hive owner can add connectors.') + '</p>' + renderKnowledgePublishBlock(owner);
      }
      html += '<table class="kc-table"><thead><tr><th>Name</th><th>Type</th><th>Layer</th><th>Status</th><th>Last sync</th><th>Pages / facts</th><th>Last error</th>' + (owner ? '<th>Actions</th>' : '') + '</tr></thead><tbody>';
      _kcState.connectors.forEach(c => {
        const r = byName[c.name] || {};
        const status = r.status || (c.enabled ? 'pending' : 'disabled');
        const err = r.last_error || '';
        const n = esc(c.name);
        html += '<tr data-connector="' + n + '"><td><code>' + n + '</code></td><td>' + esc(c.type) + '</td><td>' + esc(c.layer) + '</td>'
          + '<td><span class="kc-pill" data-status="' + esc(status) + '">' + esc(status) + '</span><div data-kc-progress-slot>' + (typeof kcProgressHtml === 'function' ? kcProgressHtml(r) : '') + '</div></td>'
          + '<td title="' + esc(r.last_sync || '') + '">' + esc(kcAgo(r.last_sync)) + '</td>'
          + '<td>' + (r.pages || 0) + ' / ' + (r.facts || 0) + '</td>'
          + '<td class="kc-error-cell" title="' + esc(err) + '">' + (err ? esc(err.length > 80 ? err.slice(0, 80) + '…' : err) : '—') + '</td>';
        if (owner) {
          html += '<td class="kc-actions">'
            + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="kcSyncNow" data-arg0="' + n + '"' + (status === 'syncing' ? ' disabled' : '') + '>Sync now</button>'
            + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="kcOpenEditor" data-arg0="' + n + '">Edit</button>'
            + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="kcToggleEnabled" data-arg0="' + n + '">' + (c.enabled ? 'Disable' : 'Enable') + '</button>'
            + '<button type="button" class="hv-btn btn-danger btn-sm" data-action="kcRemove" data-arg0="' + n + '">Remove</button></td>';
        }
        html += '</tr>';
      });
      html += '</tbody></table>';
      if (!_kcState.runtime) html += '<p class="text-muted fs-base">The connector syncer is not running, so status and Sync now are unavailable until the hive restarts with these connectors.</p>';
      return html + renderKnowledgePublishBlock(owner);
    }

    // Publish mirror (knowledge.publish, #11076): read-only status plus an
    // owner-only "Publish now". Hidden when publishing is not configured.
    function renderKnowledgePublishBlock(owner) {
      const p = _kcState.publish;
      if (!p) return '';
      const status = !p.active ? 'disabled' : p.running ? 'syncing' : p.last_error ? 'error' : p.last_success ? 'ok' : 'pending';
      const err = p.last_error || '';
      const row = (k, v) => '<dt>' + esc(k) + '</dt><dd>' + v + '</dd>';
      let html = '<div class="kc-publish" data-section="knowledge-publish"><div class="kc-publish-head"><h4>Publish mirror</h4>';
      if (owner) html += '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="kcPublishNow"' + (!p.active || p.running ? ' disabled' : '') + '>Publish now</button>';
      html += '</div><dl class="kc-publish-grid">'
        + row('Status', '<span class="kc-pill" data-status="' + esc(status) + '">' + esc(status) + '</span>' + (p.dry_run ? ' <span class="text-muted">dry run</span>' : ''))
        + row('Connector', '<code>' + esc(p.connector || '') + '</code>')
        + row('Layers', esc((p.layers || []).join(', ') || '—'))
        + row('Root', esc(p.root || '—'))
        + row('Last run', '<span title="' + esc(p.last_run || '') + '">' + esc(kcAgo(p.last_run)) + '</span>')
        + row('Pages', (p.pages || 0) + ' published · last batch: ' + (p.pages_created || 0) + ' created, ' + (p.pages_updated || 0) + ' updated, ' + (p.pages_deprecated || 0) + ' deprecated, ' + (p.pages_unchanged || 0) + ' unchanged')
        + row('Collisions', (p.collisions || []).length ? esc(p.collisions.join('; ')) : '—')
        + row('Last error', err ? '<span class="kc-error" title="' + esc(err) + '">' + esc(err.length > 120 ? err.slice(0, 120) + '…' : err) + '</span>' : '—')
        + '</dl>';
      if (!p.active) html += '<p class="text-muted fs-base">The publish mirror is not running. Check the hive log for "knowledge publish mirror disabled", or restart the hive after configuring knowledge.publish.</p>';
      return html + '</div>';
    }

    function renderKnowledgeConnectorsSection() {
      return '<div class="config-section" data-section="knowledge-connectors">'
        + '<h3>Connectors</h3>'
        + '<p class="text-muted fs-base">External knowledge systems synced into the vault. Credentials are referenced by environment variable name or secret file path, never stored here.</p>'
        + '<div id="kc-connectors-root">' + renderKnowledgeConnectorsBody() + '</div></div>';
    }

    // ---- Settings → Knowledge → Knowledge pipeline ----
    // The scalar knowledge.bead_synthesizer, curator, code_maps and primer
    // keys, saved through PUT /api/config/knowledge/pipeline. The bead
    // synthesizer switch applies at once; everything else is read at boot, so
    // it applies after a restart. The engine, vault paths (directories the
    // hive writes to) and primer merge strategy are display-only.
    let _kpState = { loaded: false, error: '', data: {} };

    async function loadKnowledgePipeline() {
      try {
        const r = await fetch('/api/config/knowledge/pipeline');
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        _kpState = { loaded: true, error: '', data: data };
      } catch (e) {
        _kpState = { loaded: true, error: e.message, data: {} };
      }
      const el = document.getElementById('kp-pipeline-root');
      if (el) el.innerHTML = renderKnowledgePipelineBody();
    }

    function renderKnowledgePipelineSection() {
      return '<div class="config-section" data-section="knowledge-pipeline">'
        + '<h3>Knowledge pipeline</h3>'
        + '<p class="text-muted fs-base">How completed beads become wiki facts, how facts are promoted between layers, generated repository code maps, and the size of the knowledge primer each kick receives.</p>'
        + '<div id="kp-pipeline-root">' + renderKnowledgePipelineBody() + '</div></div>';
    }

    function renderKnowledgePipelineBody() {
      if (!_kpState.loaded) return '<p class="text-muted fs-base">Loading knowledge pipeline settings…</p>';
      if (_kpState.error) return '<p class="kc-error">Failed to load knowledge pipeline settings: ' + esc(_kpState.error) + '</p>';
      const d = _kpState.data || {};
      const bs = d.bead_synthesizer || {};
      const rp = bs.retention_policy || {};
      const cu = d.curator || {};
      const cm = d.code_maps || {};
      const pr = d.primer || {};
      const def = d.defaults || {};
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = owner ? '' : 'disabled';
      const restart = ' Requires restart.';
      const mark = (label, tip) => settingHelpMark('settings', 'knowledge', label, tip);
      const num = (id, label, path, value, placeholder, step, max, help, tip) => `
          <div class="config-field">
            <label for="kp-${id}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <input id="kp-${id}" type="number" min="0" ${max ? `max="${max}"` : ''} step="${step}" value="${value ? esc(String(value)) : ''}" placeholder="${esc(String(placeholder))}" ${dis}>
            <div class="config-help">${help}${restart}</div>
          </div>`;
      const choice = (id, label, path, value, values, emptyLabel, help, tip) => `
          <div class="config-field">
            <label for="kp-${id}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <select id="kp-${id}" ${dis}>
              <option value="" ${value ? '' : 'selected'}>${esc(emptyLabel)}</option>
              ${values.map(v => `<option value="${esc(v)}" ${value === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}
            </select>
            <div class="config-help">${help}${restart}</div>
          </div>`;
      const toggle = (id, label, path, on, help, live, tip) => `
          <div class="config-toggle mt-3">
            <div id="kp-${id}" class="config-toggle-switch ${on ? 'on' : ''} ${owner ? '' : 'disabled'}" data-action="${owner ? 'kpToggle' : ''}" data-arg-types="t" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">${esc(label)} ${yamlHint(path)} ${mark(label, tip)} <span class="text-muted">— ${help}${live ? ' Applies without a restart.' : restart}</span></span>
          </div>`;
      const roRow = (label, path, value, fallback) => `<div class="config-field"><label>${esc(label)} ${yamlHint(path)}</label><div class="fs-sm break-all">${value ? '<code>' + esc(String(value)) + '</code>' : '<span class="text-muted">' + esc(fallback) + '</span>'} <span class="text-muted">— set in hive.yaml; requires restart</span></div></div>`;
      const pub = bs.publish || {};
      const directCommitOK = Number((window._lastStatus && window._lastStatus.acmmLevel) || 0) >= 5;
      const pubText = (id, label, path, value, placeholder, help) => `
          <div class="config-field">
            <label for="kp-${id}">${esc(label)} ${yamlHint(path)}</label>
            <input id="kp-${id}" type="text" value="${esc(String(value || ''))}" placeholder="${esc(placeholder)}" ${dis}>
            <div class="config-help">${help}${restart}</div>
          </div>`;
      const pubModes = directCommitOK ? ['pr', 'commit'] : ['pr'];
      const pubModeField = `
          <div class="config-field">
            <label for="kp-pub-mode">Mode ${yamlHint('knowledge.bead_synthesizer.publish.mode')}</label>
            <select id="kp-pub-mode" ${directCommitOK ? dis : 'disabled'}>
              ${pubModes.map(v => `<option value="${v}" ${(directCommitOK ? pub.mode : 'pr') === v ? 'selected' : ''}>${v === 'pr' ? 'Pull request' : 'Direct commit'}</option>`).join('')}
            </select>
            <div class="config-help">${directCommitOK ? 'Pull request opens a PR for review; direct commit pushes to the base branch.' : 'Pull request only: this hive\'s policy level does not allow direct commits to the base branch.'}${restart}</div>
          </div>`;
      const schedules = d.schedules || ['hourly', 'daily'];
      const layers = d.layers || ['personal', 'project', 'org', 'community'];
      const advisorOn = !!d.advisor;
      return `
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Mid-task advisor for sidecar runtimes</div>
          ${toggle('sa-enabled', 'Serve the mid-task knowledge advisor to a sidecar runtime', 'knowledge.sidecar_advise', d.sidecar_advise, 'off by default; with it off a sidecar runtime gets no advisor.', true, 'Lets a sidecar-mode runtime ask this hive for mid-task knowledge hints over the callback endpoint. Needs the mid-task advisor, which is switched on in hive.yaml. The hive runs the same advisor it runs in-process and sends no model settings or credentials to the runtime. Off unless turned on.')}
          ${advisorOn ? '' : '<div class="config-help">The mid-task advisor is off in hive.yaml, so this has no effect until it is on.</div>'}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Bead synthesizer</div>
          ${toggle('bs-enabled', 'Synthesize completed beads into wiki facts', 'knowledge.bead_synthesizer.enabled', bs.enabled, 'on by default; starts or stops the running synthesizer.', true, 'Turns completed beads (and their merged PRs) into wiki facts on a schedule. On unless set to false. Saving starts or stops the running synthesizer at once.')}
          <div class="config-field-row">
            ${choice('bs-schedule', 'Schedule', 'knowledge.bead_synthesizer.schedule', bs.schedule, schedules, 'Default (' + (def.bead_synthesizer_schedule || 'hourly') + ')', 'How often a synthesis cycle runs.', 'hourly or daily. Empty restores the default (hourly).')}
            ${choice('bs-target_layer', 'Target layer', 'knowledge.bead_synthesizer.target_layer', bs.target_layer, layers, 'Default (' + (def.bead_synthesizer_target_layer || 'project') + ')', 'Layer the synthesizer vault is registered at with the primer.', 'The primer layer the synthesized facts are served from. Empty restores the default (project).')}
            ${num('bs-min_confidence', 'Minimum confidence', 'knowledge.bead_synthesizer.min_confidence', bs.min_confidence, def.bead_synthesizer_min_confidence || 0.5, '0.05', '1', 'Facts classified below this confidence (0–1) are skipped.', 'Facts whose classification confidence falls below this are not written. Between 0 and 1; 0 restores the default (0.5).')}
          </div>
          <div class="config-field-row">
            ${num('bs-max_facts_per_cycle', 'Max facts per cycle', 'knowledge.bead_synthesizer.max_facts_per_cycle', bs.max_facts_per_cycle, def.bead_synthesizer_max_facts_per_cycle || 20, '1', '', 'Cap on facts written per cycle after deduplication.', 'Cap on facts written per synthesis cycle after deduplication. 0 restores the default (20).')}
            ${num('bs-max_api_calls_per_cycle', 'Max GitHub API calls per cycle', 'knowledge.bead_synthesizer.max_api_calls_per_cycle', bs.max_api_calls_per_cycle, def.bead_synthesizer_max_api_calls_per_cycle || 40, '1', '', 'Cap on charged PR GETs per cycle; HIVE_BEAD_SYNTH_MAX_API_CALLS still overrides.', 'Cap on charged GitHub PR GETs per synthesis cycle. PR reads are conditional, so a 304 reuses the cached PR and does not count. The HIVE_BEAD_SYNTH_MAX_API_CALLS environment variable overrides this. 0 restores the default (40).')}
          </div>
          ${roRow('Vault path', 'knowledge.bead_synthesizer.vault_path', bs.vault_path, 'default ' + (def.bead_synthesizer_vault_path || ''))}
          <div class="settings-subsection-title mt-4">Publish to repository</div>
          ${toggle('pub-enabled', 'Publish synthesized facts to a repository', 'knowledge.bead_synthesizer.publish.enabled', pub.enabled, 'off by default; only owners can change this.', false, 'Opt in to committing synthesized wiki facts into a repository path. Disabled unless you turn it on.')}
          <div class="config-field-row">
            ${pubText('pub-repo', 'Target repository', 'knowledge.bead_synthesizer.publish.repo', pub.repo, 'Default (hive primary repository)', 'owner/name. Empty uses the hive primary repository.')}
            ${pubText('pub-path', 'Path', 'knowledge.bead_synthesizer.publish.path', pub.path, 'docs/knowledge/', 'Relative directory in the repository, no .. components.')}
            ${pubText('pub-base_branch', 'Base branch', 'knowledge.bead_synthesizer.publish.base_branch', pub.base_branch, 'Default (repository default branch)', 'Branch the PR targets or the commit lands on.')}
          </div>
          <div class="config-field-row">
            ${pubModeField}
            ${choice('pub-cadence', 'Cadence', 'knowledge.bead_synthesizer.publish.cadence', pub.cadence, ['per_run', 'daily'], 'Default (per_run)', 'How often facts are published.', 'per_run publishes after each synthesis cycle; daily batches them once a day. Empty restores the default (per_run).')}
          </div>
          <div class="settings-subsection-title mt-4">Bead retention</div>
          <div class="config-field-row">
            ${num('rp-max_beads', 'Max beads', 'knowledge.bead_synthesizer.retention_policy.max_beads', rp.max_beads, 5000, '1', '', 'Archiving starts above this many beads.', 'The bead lifecycle manager archives the lowest-scored beads once a store holds more than this, down to 80% of it. 0 uses the default (5000).')}
            ${num('rp-archive_after_synth_days', 'Archive after synthesis (days)', 'knowledge.bead_synthesizer.retention_policy.archive_after_synth_days', rp.archive_after_synth_days, 7, '1', '', 'Synthesized beads older than this become archive candidates.', 'Days after a bead has been synthesized into a fact before it may be archived. 0 uses the default (7).')}
            ${num('rp-high_priority_retain_days', 'Keep high-priority beads (days)', 'knowledge.bead_synthesizer.retention_policy.high_priority_retain_days', rp.high_priority_retain_days, 30, '1', '', 'High-priority beads are kept at least this long.', 'Days a high-priority bead is kept before it may be archived. 0 uses the default (30).')}
          </div>
          ${toggle('rp-preserve_with_deps', 'Never archive beads with open dependents', 'knowledge.bead_synthesizer.retention_policy.preserve_with_deps', rp.preserve_with_deps, 'on when the retention block is absent.', false, 'A bead that other open beads depend on is never archived. On when no retention_policy block is set.')}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Curator (scheduled promotion)</div>
          ${toggle('cu-enabled', 'Promote facts on a schedule', 'knowledge.curator.enabled', cu.enabled, 'off by default; promotes verified facts with no human review.', false, 'Opt-in. On each run, verified facts in the source layer whose confidence reaches the threshold are copied into the target layer without human review. A schedule alone does not start it.')}
          <div class="config-field-row">
            ${choice('cu-schedule', 'Schedule', 'knowledge.curator.schedule', cu.schedule, schedules, 'Default (' + (def.curator_schedule || 'daily') + ')', 'How often the promotion sweep runs.', 'hourly or daily. Empty uses daily once the curator is enabled.')}
            ${num('cu-auto_promote_threshold', 'Auto-promote threshold', 'knowledge.curator.auto_promote_threshold', cu.auto_promote_threshold, def.curator_auto_promote_threshold || 0.9, '0.05', '1', 'Minimum confidence (0–1) a verified fact needs to be promoted.', 'A verified fact is promoted only when its confidence is at least this. Between 0 and 1; 0 restores the default (0.9).')}
          </div>
          <div class="config-field-row">
            ${choice('cu-promote_from', 'Promote from', 'knowledge.curator.promote_from', cu.promote_from, layers, 'Default (' + (def.curator_promote_from || 'project') + ')', 'Source layer for the sweep.', 'The layer facts are promoted from. Must differ from the target layer. Empty uses project.')}
            ${choice('cu-promote_to', 'Promote to', 'knowledge.curator.promote_to', cu.promote_to, layers, 'Default (' + (def.curator_promote_to || 'org') + ')', 'Target layer for the sweep.', 'The layer promoted facts are copied into. Must differ from the source layer. Empty uses org.')}
          </div>
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Repository code maps</div>
          ${toggle('cm-enabled', 'Generate repository code maps', 'knowledge.code_maps.enabled', cm.enabled, 'off by default; the repositories to map stay yaml-only.', false, 'Opt-in. Writes a generated, size-capped summary of each repository listed under knowledge.code_maps in hive.yaml and regenerates it when HEAD moves.')}
          <div class="config-field-row">
            ${choice('cm-schedule', 'Schedule', 'knowledge.code_maps.schedule', cm.schedule, schedules, 'Default (hourly)', 'How often HEAD is checked.', 'hourly or daily. Empty uses hourly.')}
            ${choice('cm-layer', 'Layer', 'knowledge.code_maps.layer', cm.layer, layers, 'Default (project)', 'Knowledge layer recorded on each map.', 'The layer recorded on each generated map. Empty uses project.')}
            ${num('cm-max_bytes', 'Max bytes per map', 'knowledge.code_maps.max_bytes', cm.max_bytes, 16384, '1', '', 'Cap on the rendered size of each map.', 'Cap on the rendered size of each map, in bytes. 0 uses the generator default (16384).')}
          </div>
          ${roRow('Vault path', 'knowledge.code_maps.vault_path', cm.vault_path, 'default /data/vaults/code-maps')}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Kick primer</div>
          <div class="config-field-row">
            ${num('pr-max_facts', 'Max facts', 'knowledge.primer.max_facts', pr.max_facts, def.primer_max_facts || 25, '1', '', 'Most facts placed in one kick primer.', 'The most knowledge facts placed in one kick primer. 0 restores the default (25).')}
            ${num('pr-max_bytes', 'Max bytes', 'knowledge.primer.max_bytes', pr.max_bytes, def.primer_max_bytes || 4096, '1', '', 'Cap on the rendered primer; facts past it are dropped whole.', 'Cap on the rendered knowledge primer per kick. Facts past it are dropped whole and a marker says so. 0 restores the default (4096).')}
          </div>
          ${roRow('Merge strategy', 'knowledge.primer.merge_strategy', pr.merge_strategy, 'default ' + (def.primer_merge_strategy || 'precedence'))}
          ${roRow('Engine', 'knowledge.engine', d.engine, 'unset')}
          ${owner ? '<button class="hv-btn btn-primary mt-4" id="kp-save-btn" data-action="saveKnowledgePipeline">Save</button>' : '<div class="config-help mt-3">Owner role required to change these settings.</div>'}
        </div>`;
    }

    function kpToggle(el) {
      if (!el || el.classList.contains('disabled')) return;
      const on = el.classList.toggle('on');
      el.setAttribute('aria-checked', on ? 'true' : 'false');
    }

    async function saveKnowledgePipeline() {
      const d = _kpState.data || {};
      const cur = {
        top: { sidecar_advise: d.sidecar_advise },
        bead_synthesizer: d.bead_synthesizer || {},
        publish: (d.bead_synthesizer || {}).publish || {},
        retention_policy: (d.bead_synthesizer || {}).retention_policy || {},
        curator: d.curator || {},
        code_maps: d.code_maps || {},
        primer: d.primer || {}
      };
      const fields = [
        ['top', 'sidecar_advise', 'sa-enabled', 'bool'],
        ['bead_synthesizer', 'enabled', 'bs-enabled', 'bool'],
        ['bead_synthesizer', 'schedule', 'bs-schedule', 'str'],
        ['bead_synthesizer', 'target_layer', 'bs-target_layer', 'str'],
        ['bead_synthesizer', 'min_confidence', 'bs-min_confidence', 'frac'],
        ['bead_synthesizer', 'max_facts_per_cycle', 'bs-max_facts_per_cycle', 'int'],
        ['bead_synthesizer', 'max_api_calls_per_cycle', 'bs-max_api_calls_per_cycle', 'int'],
        ['publish', 'enabled', 'pub-enabled', 'bool'],
        ['publish', 'repo', 'pub-repo', 'str'],
        ['publish', 'path', 'pub-path', 'str'],
        ['publish', 'base_branch', 'pub-base_branch', 'str'],
        ['publish', 'mode', 'pub-mode', 'str'],
        ['publish', 'cadence', 'pub-cadence', 'str'],
        ['retention_policy', 'max_beads', 'rp-max_beads', 'int'],
        ['retention_policy', 'archive_after_synth_days', 'rp-archive_after_synth_days', 'int'],
        ['retention_policy', 'high_priority_retain_days', 'rp-high_priority_retain_days', 'int'],
        ['retention_policy', 'preserve_with_deps', 'rp-preserve_with_deps', 'bool'],
        ['curator', 'enabled', 'cu-enabled', 'bool'],
        ['curator', 'schedule', 'cu-schedule', 'str'],
        ['curator', 'auto_promote_threshold', 'cu-auto_promote_threshold', 'frac'],
        ['curator', 'promote_from', 'cu-promote_from', 'str'],
        ['curator', 'promote_to', 'cu-promote_to', 'str'],
        ['code_maps', 'enabled', 'cm-enabled', 'bool'],
        ['code_maps', 'schedule', 'cm-schedule', 'str'],
        ['code_maps', 'layer', 'cm-layer', 'str'],
        ['code_maps', 'max_bytes', 'cm-max_bytes', 'int'],
        ['primer', 'max_facts', 'pr-max_facts', 'int'],
        ['primer', 'max_bytes', 'pr-max_bytes', 'int']
      ];
      const body = {};
      const put = (group, key, v) => {
        if (group === 'top') {
          body[key] = v;
        } else if (group === 'retention_policy' || group === 'publish') {
          body.bead_synthesizer = body.bead_synthesizer || {};
          body.bead_synthesizer[group] = body.bead_synthesizer[group] || {};
          body.bead_synthesizer[group][key] = v;
        } else {
          body[group] = body[group] || {};
          body[group][key] = v;
        }
      };
      for (const [group, key, id, kind] of fields) {
        const el = document.getElementById('kp-' + id);
        if (!el) continue;
        const was = cur[group][key];
        if (kind === 'bool') {
          const on = el.classList.contains('on');
          if (on !== !!was) put(group, key, on);
        } else if (kind === 'str') {
          const v = (el.value || '').trim();
          if (v !== (was || '')) put(group, key, v);
        } else {
          const raw = (el.value || '').trim();
          const v = raw === '' ? 0 : (kind === 'frac' ? parseFloat(raw) : parseInt(raw, 10));
          if (isNaN(v) || v < 0 || (kind === 'frac' && v > 1)) { showToast(key + (kind === 'frac' ? ' must be between 0 and 1' : ' must be a non-negative number'), 'error'); return; }
          if (v !== (was || 0)) put(group, key, v);
        }
      }
      if (!Object.keys(body).length) { showToast('Nothing to save', 'error'); return; }
      const btn = document.getElementById('kp-save-btn');
      if (btn) { btn.disabled = true; btn.textContent = 'Saving…'; }
      try {
        const res = await fetch('/api/config/knowledge/pipeline', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        _kpState = { loaded: true, error: '', data: data };
        const bsKeys = Object.keys(body.bead_synthesizer || {});
        const liveOnly = Object.keys(body).every(k => k === 'sidecar_advise' || (k === 'bead_synthesizer' && bsKeys.length === 1 && bsKeys[0] === 'enabled'));
        showToast(liveOnly ? 'Knowledge settings saved' : 'Knowledge settings saved — restart the hive to apply them', 'success');
        const el = document.getElementById('kp-pipeline-root');
        if (el) el.innerHTML = renderKnowledgePipelineBody();
      } catch (e) {
        showToast('Save failed: ' + e.message, 'error');
      } finally {
        if (btn) { btn.disabled = false; btn.textContent = 'Save'; }
      }
    }

    async function kcSave(list, extra) {
      const r = await fetch('/api/config/knowledge/connectors', {
        method: 'PUT',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify(Object.assign({connectors: list}, extra || {}))
      });
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
      _kcState.connectors = data.connectors || [];
      await loadKnowledgeConnectors();
      // The config is saved even when the running syncer did not follow;
      // surface that verbatim instead of the caller's success toast (#18091).
      if (data.runtime_error) throw new Error('saved, but the running syncer did not reload: ' + data.runtime_error);
    }

    function kcFind(name) { return _kcState.connectors.find(c => c.name === name); }

    function kcToggleEnabled(name) {
      const list = _kcState.connectors.map(c => c.name === name ? Object.assign({}, c, { enabled: !c.enabled }) : c);
      kcSave(list).then(() => showToast('Connector ' + name + ' updated', 'success')).catch(e => showToast('Connector update failed: ' + e.message, 'error'));
    }

    async function kcRemove(name) {
      const ok = await hiveConfirm({ title: 'Remove connector?', message: 'Remove connector "' + name + '"? Facts it already synced stay in the vault.', confirmLabel: 'Remove', danger: true });
      if (!ok) return;
      kcSave(_kcState.connectors.filter(c => c.name !== name)).then(() => showToast('Connector ' + name + ' removed', 'success')).catch(e => showToast('Connector removal failed: ' + e.message, 'error'));
    }

    async function kcSyncNow(name) {
      try {
        const r = await fetch('/api/config/knowledge/connectors/' + encodeURIComponent(name) + '/sync', { method: 'POST' });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        showToast('Sync started for ' + name, 'success');
        setTimeout(loadKnowledgeConnectors, 1500);
        // Start the live progress poll right away (card bar + header indicator).
        if (typeof kbSyncProgressTick === 'function') setTimeout(() => kbSyncProgressTick().catch(() => {}), 300);
      } catch (e) {
        showToast('Sync failed to start: ' + e.message, 'error');
      }
    }

    async function kcPublishNow() {
      try {
        const r = await fetch('/api/knowledge/publish/sync', { method: 'POST' });
        const data = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
        showToast('Publish started', 'success');
        setTimeout(loadKnowledgeConnectors, 1500);
      } catch (e) {
        showToast('Publish failed to start: ' + e.message, 'error');
      }
    }

    function kcScopeFieldsHTML(type, scope) {
      const known = KC_SCOPE_FIELDS[type];
      scope = scope || {};
      if (known) {
        return known.map(f => '<label class="hive-dialog-label">' + esc(f[1]) + '<input class="hive-dialog-input" type="text" data-kc-scope="' + esc(f[0]) + '" value="' + esc(scope[f[0]] || '') + '" placeholder="' + esc(f[2]) + '" autocomplete="off"></label>').join('');
      }
      const lines = Object.keys(scope).map(k => k + '=' + scope[k]).join('\n');
      return '<label class="hive-dialog-label">Scope (key=value per line)<textarea class="hive-dialog-input" rows="4" data-kc-scope-raw>' + esc(lines) + '</textarea></label>';
    }

    function kcReadForm(overlay) {
      const val = sel => { const el = overlay.querySelector(sel); return el ? el.value.trim() : ''; };
      const scope = {};
      overlay.querySelectorAll('[data-kc-scope]').forEach(el => { if (el.value.trim()) scope[el.dataset.kcScope] = el.value.trim(); });
      const raw = overlay.querySelector('[data-kc-scope-raw]');
      if (raw) raw.value.split('\n').forEach(line => { const i = line.indexOf('='); if (i > 0 && line.slice(i + 1).trim()) scope[line.slice(0, i).trim()] = line.slice(i + 1).trim(); });
      const authKind = val('[data-kc-auth-kind]');
      const authVal = val('[data-kc-auth-value]');
      return {
        name: val('[data-kc-name]'),
        type: val('[data-kc-type]'),
        enabled: !overlay.querySelector('[data-kc-enabled]') || overlay.querySelector('[data-kc-enabled]').checked,
        layer: val('[data-kc-layer]'),
        interval: val('[data-kc-interval]'),
        scope: scope,
        auth: authKind === 'env' ? { env: authVal } : authKind === 'file' ? { file: authVal } : {}
      };
    }

    function kcOpenEditor(name) {
      const existing = name ? kcFind(name) : null;
      const c = existing || { name: '', type: (_kcState.types[0] || 'git'), enabled: true, layer: 'project', interval: '', scope: {}, auth: {} };
      const authKind = c.auth && c.auth.env ? 'env' : (c.auth && c.auth.file ? 'file' : '');
      const authVal = (c.auth && (c.auth.env || c.auth.file)) || '';
      const opts = (arr, sel) => arr.map(v => '<option value="' + esc(v) + '"' + (v === sel ? ' selected' : '') + '>' + esc(v) + '</option>').join('');
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      overlay.innerHTML = '<div class="hive-dialog" role="dialog" aria-modal="true" aria-labelledby="kc-dialog-title">'
        + '<div id="kc-dialog-title" class="hive-dialog-title">' + (existing ? 'Edit connector' : 'Add connector') + '</div>'
        + '<label class="hive-dialog-label">Name<input class="hive-dialog-input" type="text" data-kc-name data-initial-focus value="' + esc(c.name) + '"' + (existing ? ' readonly' : '') + ' placeholder="team-wiki" autocomplete="off"></label>'
        + '<label class="hive-dialog-label">Type<select class="hive-dialog-input" data-kc-type' + (existing ? ' disabled' : '') + '>' + opts(_kcState.types, c.type) + '</select></label>'
        + '<label class="hive-dialog-label">Layer<select class="hive-dialog-input" data-kc-layer>' + opts(_kcState.layers, c.layer) + '</select></label>'
        + '<div data-kc-scope-box>' + kcScopeFieldsHTML(c.type, c.scope) + '</div>'
        + '<label class="hive-dialog-label">Credential source (name or path only, never the secret)<select class="hive-dialog-input" data-kc-auth-kind>'
        + '<option value=""' + (authKind === '' ? ' selected' : '') + '>None</option><option value="env"' + (authKind === 'env' ? ' selected' : '') + '>Environment variable name</option><option value="file"' + (authKind === 'file' ? ' selected' : '') + '>Secret file path</option></select></label>'
        + '<input class="hive-dialog-input" type="text" data-kc-auth-value value="' + esc(authVal) + '" placeholder="CONFLUENCE_TOKEN or /run/secrets/token" autocomplete="off">'
        + '<label class="hive-dialog-label">Sync interval (blank = 15m)<input class="hive-dialog-input" type="text" data-kc-interval value="' + esc(c.interval || '') + '" placeholder="15m" autocomplete="off"></label>'
        + '<label class="hive-dialog-label"><input type="checkbox" data-kc-enabled' + (c.enabled ? ' checked' : '') + '> Enabled</label>'
        + '<div class="hive-dialog-error" role="alert" data-kc-msg></div>'
        + '<div class="hive-dialog-buttons"><button type="button" class="hv-btn btn-secondary hive-dialog-btn cancel">Cancel</button>'
        + '<button type="button" class="hv-btn btn-secondary hive-dialog-btn" data-kc-validate>Validate</button>'
        + '<button type="button" class="hv-btn btn-primary hive-dialog-btn primary">' + (existing ? 'Save' : 'Add') + '</button></div></div>';
      document.body.appendChild(overlay);
      const msg = overlay.querySelector('[data-kc-msg]');
      const setMsg = (text, ok) => { msg.textContent = text; msg.dataset.ok = ok ? 'true' : 'false'; };
      overlay.querySelector('[data-kc-type]').addEventListener('change', e => {
        overlay.querySelector('[data-kc-scope-box]').innerHTML = kcScopeFieldsHTML(e.target.value, {});
      });
      overlay.querySelector('[data-kc-validate]').addEventListener('click', async () => {
        setMsg('Validating…', true);
        try {
          const r = await fetch('/api/config/knowledge/connectors/validate', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(kcReadForm(overlay)) });
          const data = await r.json().catch(() => ({}));
          if (!r.ok) throw new Error(data.error || ('HTTP ' + r.status));
          setMsg(data.ok ? 'Configuration is valid.' : (data.error || 'Invalid configuration'), !!data.ok);
        } catch (e) {
          setMsg('Validation failed: ' + e.message, false);
        }
      });
      hiveWireDialog(overlay, () => {}, null, '.primary', '.cancel', async close => {
        const next = kcReadForm(overlay);
        const list = existing ? _kcState.connectors.map(x => x.name === existing.name ? next : x) : _kcState.connectors.concat([next]);
        try {
          await kcSave(list);
          showToast('Connector ' + next.name + ' saved', 'success');
          close(true);
        } catch (e) {
          setMsg(e.message, false);
        }
      });
    }

    var _themeState = { loaded:false, theme:'hive', theme_overrides:{}, catalog:[], effective:null };
    const HONEYCOMB_WATERMARK = "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='56' height='97' viewBox='0 0 56 97'%3E%3Cpath d='M28 1l27 15.5v31L28 63 1 47.5v-31zM28 34l27 15.5v31L28 96 1 80.5v-31z' fill='none' stroke='%23e0a33a' stroke-opacity='.09'/%3E%3C/svg%3E";

    function yamlHint(path) {
      return '<span class="settings-yaml-hint" data-yaml-key="' + esc(path) + '">YAML <code>' + esc(path) + '</code></span>';
    }

    function splitConfigLines(value) {
      return String(value || '').split(/\r?\n|,/).map(s => s.trim()).filter(Boolean);
    }

    function parseSettingsMap(value) {
      const out = {};
      String(value || '').split(/\r?\n/).forEach(line => {
        line = line.trim();
        if (!line) return;
        const idx = line.indexOf('=');
        const key = (idx >= 0 ? line.slice(0, idx) : line).trim();
        const val = (idx >= 0 ? line.slice(idx + 1) : '').trim();
        if (key && val) out[key] = val;
      });
      return out;
    }

    function settingsMapText(map) {
      return Object.keys(map || {}).sort().map(k => k + '=' + (map || {})[k]).join('\n');
    }

    function markDashboardList(key, value) {
      _configState.data.dashboard = _configState.data.dashboard || {};
      _configState.data.dashboard[key] = splitConfigLines(value);
      markDirty('dashboard', key, _configState.data.dashboard[key]);
    }

    function markDashboardNames(value) {
      const names = parseSettingsMap(value);
      _configState.data.dashboard = _configState.data.dashboard || {};
      _configState.data.dashboard.authorized_user_names = names;
      markDirty('dashboard', 'authorized_user_names', names);
    }

    function markDashboardIssueBands(key, value) {
      const d = _configState.data.dashboard = _configState.data.dashboard || {};
      const bands = d.issue_bands = Object.assign({}, d.issue_bands || {});
      bands[key] = key === 'stale_days' ? Math.max(0, parseInt(value || '0', 10) || 0) : splitConfigLines(value);
      markDirty('dashboard', 'issue_bands', bands);
    }

    // dashboard.sessions.* is saved as one nested block (like issue_bands), so a
    // toggle or a limit edit stages the whole block with the other fields intact.
    function markDashboardSessions(key, value) {
      const d = _configState.data.dashboard = _configState.data.dashboard || {};
      const sessions = d.sessions = Object.assign({}, d.sessions || {});
      sessions[key] = (key === 'enabled' || key === 'autostart' || key === 'publish') ? !!value : Math.max(0, parseInt(value || '0', 10) || 0);
      markDirty('dashboard', 'sessions', sessions);
    }

    function markBackendsPolicy(key, value) {
      _configState.data.backends = _configState.data.backends || {};
      _configState.data.backends[key] = splitConfigLines(value);
      markDirty('backends', key, _configState.data.backends[key]);
    }

    function markClassifierList(key, value) {
      _configState.data.classifier = _configState.data.classifier || {};
      _configState.data.classifier[key] = splitConfigLines(value);
      markDirty('classifier', key, _configState.data.classifier[key]);
    }

    // #12076: the Experiment Lab (nous) section needs dashboard.experiment_lab
    // AND ACMM L3+ (ACMM_NOUS_MIN_LEVEL in applyACMMVisibility). The toggle
    // must say so at flip time, with the current level, so a spoke below L3
    // never files "toggle does nothing" again.
    const EXPERIMENT_LAB_MIN_ACMM_LEVEL = 3;
    function currentACMMLevelForSettings() {
      const lvl = Number(window._lastStatus && window._lastStatus.acmmLevel);
      return Number.isFinite(lvl) ? lvl : 0;
    }
    function experimentLabACMMNotice(level) {
      level = Number(level);
      if (!Number.isFinite(level)) level = 0;
      const requirement = 'Requires ACMM Level ' + EXPERIMENT_LAB_MIN_ACMM_LEVEL + ' or higher.';
      if (level >= EXPERIMENT_LAB_MIN_ACMM_LEVEL) return { below: false, requirement, inline: '', toast: '' };
      const where = 'Your hive is at Level ' + level + ' — Experiment Lab will appear once it reaches Level ' + EXPERIMENT_LAB_MIN_ACMM_LEVEL + '.';
      return {
        below: true,
        requirement,
        inline: where,
        toast: 'Experiment Lab setting saved, but the section stays hidden until your hive reaches ACMM Level ' + EXPERIMENT_LAB_MIN_ACMM_LEVEL + ' (currently Level ' + level + ').',
      };
    }
    // One helper renders the requirement/current-level line for every surface
    // that exposes dashboard.experiment_lab: the Dashboard tab's toggle
    // ("dashboard") and the Features tab's "Nous / Experiment Lab" card
    // ("features"). `surface` keys the element ids so both can coexist in one
    // dialog and the flip-time notice reaches whichever is rendered.
    function experimentLabToggleHelpHTML(level, surface) {
      const n = experimentLabACMMNotice(level);
      const sfx = surface ? '-' + surface : '';
      return '<div class="config-help" id="experiment-lab-acmm-help' + sfx + '" data-experiment-lab-acmm-help="1">' + esc(n.requirement) +
        (n.below ? ' <span class="text-warn" id="experiment-lab-acmm-below' + sfx + '">' + esc(n.inline) + '</span>' : '') + '</div>' +
        '<div class="config-help text-warn" id="experiment-lab-acmm-notice' + sfx + '" data-experiment-lab-acmm-notice="1" hidden></div>';
    }
    function experimentLabNoticeElements() {
      return Array.prototype.slice.call(document.querySelectorAll('[data-experiment-lab-acmm-notice]'));
    }
    function noteExperimentLabToggle(isOn) {
      const n = experimentLabACMMNotice(currentACMMLevelForSettings());
      const notices = experimentLabNoticeElements();
      if (!isOn || !n.below) {
        notices.forEach(el => { el.hidden = true; el.textContent = ''; });
        return;
      }
      const msg = 'The setting is saved when you click Save. The Experiment Lab section and its menu entry stay hidden until your hive reaches ACMM Level ' + EXPERIMENT_LAB_MIN_ACMM_LEVEL + ' (currently Level ' + currentACMMLevelForSettings() + ').';
      notices.forEach(el => { el.textContent = msg; el.hidden = false; });
      showToast(msg, 'warning');
    }
    function noteExperimentLabSaved(values) {
      if (!values || values.experiment_lab !== true) return;
      const n = experimentLabACMMNotice(currentACMMLevelForSettings());
      if (n.below) showToast(n.toast, 'warning');
    }

    function renderGovDashboardSessions(dash) {
      const sessions = dash.sessions || {};
      const envNote = sessions.env_override ? ' <span class="text-muted">Overridden by <code>HIVE_SESSIONS_ENABLED</code> on this hive; the switch shows the saved value.</span>' : '';
      const limit = (key, label, help) =>
        '<div class="config-field"><label>' + label + ' ' + yamlHint('dashboard.sessions.' + key) + '</label><input type="number" min="0" step="1" value="' + esc(String(sessions[key] || 0)) + '" data-change-action="markDashboardSessions" data-arg0="' + key + '" data-arg-types="s,v"><div class="config-help">' + help + '</div></div>';
      return '<div class="config-toggle"><div class="config-toggle-switch ' + (sessions.enabled ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard-sessions" data-key="enabled"></div><span class="config-toggle-label">Inception (spek) sessions ' + yamlHint('dashboard.sessions.enabled') + ' ' + settingHelpMark('settings', 'dashboard', 'Sessions', 'Turns on the Inception (spek) section: named, shared CLI-agent terminals inside the dashboard. On by default; turning it off hides the section. The HIVE_SESSIONS_ENABLED environment variable, when set, overrides this switch.') + envNote + '</span></div>' +
        '<div class="config-field-row">' +
          limit('max_sessions', 'Max running sessions', 'Live sessions per hive. 0 uses the default (12); HIVE_SESSIONS_MAX overrides.') +
          limit('max_per_user', 'Max per user', 'Live sessions one person may create. 0 uses the default (4); HIVE_SESSIONS_MAX_PER_USER overrides.') +
          limit('idle_ttl_hours', 'Idle close (hours)', 'A session ends after this long with no input and nobody attached. Set 0 for the default (72); HIVE_SESSIONS_IDLE_TTL_HOURS overrides.') +
        '</div>' +
        '<div class="config-toggle"><div class="config-toggle-switch ' + (sessions.autostart !== false ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard-sessions" data-key="autostart"></div><span class="config-toggle-label">Answer the CLI startup screens ' + yamlHint('dashboard.sessions.autostart') + ' ' + settingHelpMark('settings', 'dashboard', 'Session startup', 'When a session starts, Hive answers the vendor CLI\'s startup screens: the first-run notice, folder trust and onboarding. The first request then runs without a person. It never answers a tool or command permission prompt and never signs in. On by default. The HIVE_SESSIONS_AUTOSTART environment variable, when set, overrides this switch.') + '</span></div>' +
        renderGovDashboardSessionsPublish(sessions);
    }

    // dashboard.sessions.publish (#23355): owner opt-in for the hive-side
    // Publish spec… action. The switch shows the SAVED value; the note always
    // states the effective value and, when HIVE_SESSIONS_PUBLISH decides, says
    // the saved value is not what the hive enforces.
    function renderGovDashboardSessionsPublish(sessions) {
      const effective = sessions.publish_effective === true ? 'on' : 'off';
      const note = sessions.publish_source === 'env'
        ? 'Effective: <strong>' + effective + '</strong>, set by <code>HIVE_SESSIONS_PUBLISH</code> on this hive. The switch shows the saved value, which takes effect only once that variable is unset.'
        : 'Effective: <strong>' + effective + '</strong>' + (sessions.publish_source === 'config' ? ' (saved setting).' : ' (default).');
      return '<div class="config-toggle"><div class="config-toggle-switch ' + (sessions.publish === true ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard-sessions" data-key="publish"></div><span class="config-toggle-label">Publish specs from sessions ' + yamlHint('dashboard.sessions.publish') + ' ' + settingHelpMark('settings', 'dashboard', 'Session publishing', 'Lets the person who created an Inception (spek) session use the Publish spec… action. The hive then files the session\'s RFC and child issues in the session\'s own workspace repository. It also pushes the session\'s own hive-session/&lt;id&gt; branch, and no other branch. It uses the hive\'s GitHub credential for this. The session itself never receives a credential. The switch also lets a signed-in owner or read-write user start an RFC from Hive News. That RFC is filed in any managed repository that is not paused. Off by default. It applies to the next publish without a restart. The HIVE_SESSIONS_PUBLISH environment variable, when set, overrides this switch.') + ' <span class="text-muted" data-testid="sessions-publish-effective">' + note + '</span></span></div>';
    }

    // dashboard.effective_models.* (#21606): the minimum sample before the
    // model effectiveness rank ranks a row. Saved as one nested block; 0 means
    // "use the environment variable or the default".
    function markDashboardEffectiveModels(key, value) {
      const d = _configState.data.dashboard = _configState.data.dashboard || {};
      const em = d.effective_models = Object.assign({}, d.effective_models || {});
      em[key] = Math.max(0, parseInt(value || '0', 10) || 0);
      markDirty('dashboard', 'effective_models', em);
    }

    // dashboard.effective_models.router_aliases.<key>: one "alias = model"
    // per line. A line without a model is sent with an empty one, so the save
    // is refused with a message instead of dropping the line.
    function markDashboardRouterAliases(value) {
      const d = _configState.data.dashboard = _configState.data.dashboard || {};
      const em = d.effective_models = Object.assign({}, d.effective_models || {});
      em.router_aliases = {};
      String(value || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean).forEach(line => {
        const at = line.indexOf('=');
        const alias = at < 0 ? line : line.slice(0, at).trim();
        em.router_aliases[alias] = at < 0 ? '' : line.slice(at + 1).trim();
      });
      markDirty('dashboard', 'effective_models', em);
    }

    function renderGovDashboardEffectiveModels(dash) {
      const em = dash.effective_models || {};
      const field = (key, label, help, max) =>
        '<div class="config-field"><label>' + label + ' ' + yamlHint('dashboard.effective_models.' + key) + '</label><input type="number" min="0" max="' + (max || 1000) + '" step="1" value="' + esc(String(em[key] || 0)) + '" data-change-action="markDashboardEffectiveModels" data-arg0="' + key + '" data-arg-types="s,v"><div class="config-help">' + help + '</div></div>';
      return '<h3>Model effectiveness rank ' + settingHelpMark('settings', 'dashboard', 'Model effectiveness rank', 'Two views rank models: Governor > PRs by model and Operations > Most effective models. They rank a model only once it has enough evidence. A row under either minimum is listed under Not enough data yet instead of being ranked. Hive-agent PRs never have contributor runs, so a minimum number of runs leaves their rows unranked.') + '</h3>' +
        '<div class="config-field-row">' +
          field('min_merged_prs', 'Minimum merged PRs', '0 uses HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS, else 5.') +
          field('min_runs', 'Minimum runs', '0 uses HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS, else no minimum.') +
          field('half_life_days', 'Recency half-life (days)', '0 turns recency weighting off, so scores are unchanged. Otherwise each merged PR and run counts 0.5^(age/half-life) toward the score. The Operations and Governor views can override it for one request.', 365) +
        '</div>' +
        '<div class="config-field"><label>Router aliases ' + yamlHint('dashboard.effective_models.router_aliases') + '</label><textarea rows="3" placeholder="team/glm = glm-5.3" data-change-action="markDashboardRouterAliases" data-arg-types="v">' + esc(Object.entries(em.router_aliases || {}).map(([alias, model]) => alias + ' = ' + model).join('\n')) + '</textarea><div class="config-help">One per line: alias = model. Use this when a contributor works through a router or proxy, so the hive cannot see the real model. Every run and PR recorded under that alias, old and new, then counts for the model you name. A model the relay did report always wins. The relay is the program that connects a contributor\'s agent to this hive.</div></div>';
    }

    // dashboard.github_sign_in (#19721): an unset key reads as on. The note
    // names the hub link the login page falls back to when it is off. With no
    // link the switch is disabled while on (the server refuses that save too),
    // because turning it off would lock everyone out, the owner included.
    function renderGovDashboardGitHubSignIn(dash) {
      const on = dash.github_sign_in !== false;
      const link = dash.hub_sign_in_link || '';
      const locked = on && !link;
      const note = link
        ? ' <span class="text-muted">When off, the login page links to ' + esc(link) + '.</span>'
        : ' <span class="config-toggle-note-warn">' + (on
          ? 'Cannot be turned off yet. This hive has no hub sign-in link, so nobody could sign in. The hub is the service that connects hives. Set dashboard.hub_sign_in_url (or hub.url / HIVE_HUB_URL) and hive_id first.'
          : 'No hub sign-in link: the login page says hub sign-in is not configured. Turn this back on, or set dashboard.hub_sign_in_url (or hub.url / HIVE_HUB_URL) and hive_id.') + '</span>';
      return '<div class="config-toggle"><div class="config-toggle-switch' + (on ? ' on' : '') + (locked ? ' disabled' : '') + '" role="switch" aria-checked="' + (on ? 'true' : 'false') + '"' + (locked ? ' aria-disabled="true" data-disabled="true"' : '') + ' data-action="toggleConfigSwitch" data-section="dashboard" data-key="github_sign_in"></div><span class="config-toggle-label">GitHub sign-in ' + yamlHint('dashboard.github_sign_in') + ' ' + settingHelpMark('settings', 'dashboard', 'GitHub sign-in', 'Offers the "Sign in with GitHub" device flow on the login page. On by default. When off, the login page shows a "Sign in through the hub" link instead. The hub is the service that connects hives. The /api/gh-user-auth/start and /poll endpoints then refuse, and hivectl login to this hive stops working. It can only be turned off when the hive has a hub sign-in link. Applies without a restart.') + note + '</span></div>';
    }

    // dashboard.forager_launch (#28307): the owner's switch for the alpha
    // "Use Forager in your browser" section on the contributor page. Off by
    // default; the page reads the live setting, so it applies to the next
    // page load without a restart.
    function renderGovDashboardForagerLaunch(dash) {
      return '<div class="config-toggle"><div class="config-toggle-switch ' + (dash.forager_launch === true ? 'on' : '') + '" data-ux-tier="beginner" data-action="toggleConfigSwitch" data-section="dashboard" data-key="forager_launch" data-testid="forager-launch-toggle"></div><span class="config-toggle-label">Forager launch button on the contributor page (alpha) ' + yamlHint('dashboard.forager_launch') + ' ' + settingHelpMark('settings', 'dashboard', 'Forager launch button', 'Adds a &quot;Use Forager in your browser&quot; section, marked Alpha, to the Onboarding tab of the contributor page. It has a Launch in browser button, which opens an installed Forager at this hive. It also lists the steps to install Forager. The terminal commands stay below it. The link names only this hive: it joins, agrees to and starts nothing. Off by default; while it is off the contributor page is unchanged. Applies to the next page load without a restart. Do not turn it on yet. Forager&rsquo;s install command downloads only from a full Forager release. The only release so far, v0.1.0-rc1, is a pre-release without the forager-web program. Until a full release with forager-web is out, the install command cannot install anything.') + ' <span class="text-muted">Off by default. Do not turn it on before a full Forager release with forager-web is out. Until then, its install command cannot install anything.</span></span></div>';
    }

    function renderGovDashboard(dash) {
      const bands = dash.issue_bands || {};
      const authTokenText = dash.auth_token_configured ? 'Configured — enter a new token to rotate, or save an empty value to clear.' : 'Not configured.';
      return '<div class="config-section">' +
        '<h3>Dashboard runtime</h3>' +
        '<p class="text-muted fs-base">These are the <code>dashboard.*</code> settings in hive.yaml. A port, proxy or token change may need a restart. It may also make people sign in again.</p>' +
        '<div class="config-field-row">' +
          '<div class="config-field"><label>Port ' + yamlHint('dashboard.port') + '</label><input type="number" min="1" max="65535" value="' + esc(String(dash.port || 3001)) + '" data-change-action="markDirty" data-arg0="dashboard" data-arg1="port" data-arg-types="s,s,N"><div class="config-help">Requires restart.</div></div>' +
          '<div class="config-field"><label>Agent poll interval (seconds) ' + yamlHint('dashboard.agent_poll_interval_s') + '</label><input type="number" min="1" value="' + esc(String(dash.agent_poll_interval_s || 0)) + '" data-change-action="markDirty" data-arg0="dashboard" data-arg1="agent_poll_interval_s" data-arg-types="s,s,N"><div class="config-help">How often the hive refreshes each agent\'s status on the dashboard. The default is 10.</div></div>' +
        '</div>' +
        '<div class="config-toggle"><div class="config-toggle-switch ' + (dash.experiment_lab ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard" data-key="experiment_lab"></div><span class="config-toggle-label">Show Experiment Lab in the left menu ' + yamlHint('dashboard.experiment_lab') + ' <span class="text-muted">Adds the Experiment Lab (nous) section and its menu entry within a few seconds, without a reload. Off by default. Switching it off hides both and keeps the data.</span></span></div>' +
        experimentLabToggleHelpHTML(currentACMMLevelForSettings(), 'dashboard') +
        '<div class="config-toggle"><div class="config-toggle-switch ' + (dash.subscription_gauge_header ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard" data-key="subscription_gauge_header"></div><span class="config-toggle-label">Also show the usage gauge in the header ' + yamlHint('dashboard.subscription_gauge_header') + ' ' + settingHelpMark('settings', 'dashboard', 'Usage gauge in the header', 'By default the owner sees the usage fuel gauge on the Overview. It has a row for each provider the agents use, such as Claude or Copilot. This also shows it as a small chip in the header on every page. The needle points at the limit closest to empty. It reads the usage measurements hive already makes, so it adds no calls to any provider. Only the hive owner sees it. These are the plans this hive is signed in with, not the hive token budget. Off by default.') + '</span></div>' +
        renderGovDashboardForagerLaunch(dash) +
        '<div class="config-toggle"><div class="config-toggle-switch ' + (dash.hub_proxied ? 'on' : '') + '" data-action="toggleConfigSwitch" data-section="dashboard" data-key="hub_proxied"></div><span class="config-toggle-label">Hub-proxied auth ' + yamlHint('dashboard.hub_proxied') + ' <span class="text-muted">Sign-in goes through the hub, the service that connects hives. On hosted hives the hub sets this.</span></span></div>' +
        renderGovDashboardGitHubSignIn(dash) +
        renderGovDashboardSessions(dash) +
        renderGovDashboardEffectiveModels(dash) +
        '<div class="config-field"><label>Dashboard auth token ' + yamlHint('dashboard.auth_token') + '</label><input type="password" autocomplete="new-password" placeholder="' + esc(authTokenText) + '" data-change-action="markDirty" data-arg0="dashboard" data-arg1="auth_token" data-arg-types="s,s,v"><div class="config-help">Write-only: the current token is never shown.</div></div>' +
        '<h3>Access allowlist</h3>' +
        '<div class="config-field"><label>Authorized users ' + yamlHint('dashboard.authorized_users[]') + '</label><textarea rows="5" data-change-action="markDashboardList" data-arg0="authorized_users" data-arg-types="s,v">' + esc((dash.authorized_users || []).join('\n')) + '</textarea><div class="config-help">One user per line. Add <code>:read</code>, <code>:read-write</code> or <code>:owner</code> to give that user a role.</div></div>' +
        '<div class="config-field"><label>Authorized user display names ' + yamlHint('dashboard.authorized_user_names.<key>') + '</label><textarea rows="4" placeholder="ibmid:123=Jane Doe" data-change-action="markDashboardNames" data-arg-types="v">' + esc(settingsMapText(dash.authorized_user_names || {})) + '</textarea><div class="config-help">One per line: user = the name the dashboard shows for that user.</div></div>' +
        '<h3>Issue bands</h3>' +
        '<p class="text-muted fs-base">An issue band is a group of issues in a repository card on Projects. Bands only change what you see. They never change which work agents may take.</p>' +
        '<div class="config-field-row">' +
          '<div class="config-field"><label>Waiting labels ' + yamlHint('dashboard.issue_bands.waiting_labels[]') + '</label><textarea rows="4" data-change-action="markDashboardIssueBands" data-arg0="waiting_labels" data-arg-types="s,v">' + esc((bands.waiting_labels || []).join('\n')) + '</textarea></div>' +
          '<div class="config-field"><label>Done labels ' + yamlHint('dashboard.issue_bands.done_labels[]') + '</label><textarea rows="4" data-change-action="markDashboardIssueBands" data-arg0="done_labels" data-arg-types="s,v">' + esc((bands.done_labels || []).join('\n')) + '</textarea></div>' +
        '</div>' +
        '<div class="config-field"><label>Stale after days ' + yamlHint('dashboard.issue_bands.stale_days') + '</label><input type="number" min="0" value="' + esc(String(bands.stale_days || 0)) + '" data-change-action="markDashboardIssueBands" data-arg0="stale_days" data-arg-types="s,N"><div class="config-help">An issue with no activity for more than this many days is dimmed. 0 uses the default (14).</div></div>' +
      '</div>';
    }

    function renderDashboardTimezoneSettings() {
      const pref = dashboardTimeZonePreference();
      const serverTz = validDashboardTimeZone(_dashboardServerTimeZone) || '';
      const zones = supportedDashboardTimeZones();
      const selectedCustom = pref && ![DASHBOARD_TIMEZONE_BROWSER, DASHBOARD_TIMEZONE_SERVER, 'UTC'].includes(pref);
      const fixed = [
        [DASHBOARD_TIMEZONE_BROWSER, 'Browser local (default) — ' + (browserDashboardTimeZone() || 'unknown')],
        [DASHBOARD_TIMEZONE_SERVER, 'Hive server' + (serverTz ? ' (' + serverTz + ')' : '')],
        ['UTC', 'UTC'],
      ];
      const zoneOptions = zones.filter(z => z !== 'UTC').map(z => `<option value="${esc(z)}"${pref === z ? ' selected' : ''}>${esc(z)}</option>`).join('');
      const options = fixed.map(([value, label]) => `<option value="${esc(value)}"${pref === value ? ' selected' : ''}>${esc(label)}</option>`).join('') + zoneOptions;
      const clock = dashboardClockPreference();
      const clockOptions = [['', 'Browser locale (default)'], ['12', '12-hour (4:05 PM)'], ['24', '24-hour (16:05)']].map(([value, label]) => `<option value="${value}"${clock === value ? ' selected' : ''}>${esc(label)}</option>`).join('');
      const preview = formatDashboardDateTime(new Date());
      const datalist =zones.map(z => `<option value="${esc(z)}"></option>`).join('');
      return '<div class="config-section" id="dashboard-timezone-settings">' +
        '<h3>Display timezone</h3>' +
        '<p class="text-muted fs-base">Choose the timezone used for dashboard timestamps. Relative ages such as “1m ago” are unchanged.</p>' +
        '<div class="config-field-row"><div class="config-field"><label for="dashboard-timezone-select">Timezone</label>' +
        '<select id="dashboard-timezone-select" data-change-action="setDashboardTimeZonePreference" data-arg-types="v">' + options + '</select></div>' +
        '<div class="config-field"><label for="dashboard-timezone-custom">Search IANA timezone</label>' +
        '<input id="dashboard-timezone-custom" list="dashboard-timezone-list" value="' + esc(selectedCustom ? pref : '') + '" placeholder="America/Los_Angeles" data-change-action="setDashboardTimeZonePreference" data-arg-types="v">' +
        '<datalist id="dashboard-timezone-list">' + datalist + '</datalist></div>' +
        '<div class="config-field"><label for="dashboard-clock-select">Time format</label>' +
        '<select id="dashboard-clock-select" data-change-action="setDashboardClockPreference" data-arg-types="v">' + clockOptions + '</select></div></div>' +
        '<div class="text-muted fs-base">Preview: <strong id="dashboard-timezone-preview">' + esc(preview) + '</strong></div>' +
        '</div>';
    }

    function setDashboardTimeZonePreference(value) {
      const pref = value || DASHBOARD_TIMEZONE_BROWSER;
      if (pref !== DASHBOARD_TIMEZONE_BROWSER && pref !== DASHBOARD_TIMEZONE_SERVER && pref !== 'UTC' && !validDashboardTimeZone(pref)) {
        showToast('Unknown timezone: ' + pref, 'error');
        return;
      }
      try { localStorage.setItem(DASHBOARD_TIMEZONE_STORAGE_KEY, pref); } catch (e) {}
      _navbarClockTimeZone = selectedDashboardTimeZone();
      tickNavbarClock();
      if (window._lastStatus) render(window._lastStatus);
      const root = document.getElementById('theme-config-root');
      if (root) root.outerHTML = renderGovAppearance();
      showToast('Display timezone saved: ' + dashboardTimeZoneLabel(selectedDashboardTimeZone()), 'success');
    }

    function setDashboardClockPreference(value) {
      const pref = value === '12' || value === '24' ? value : '';
      try { if (pref) localStorage.setItem(DASHBOARD_CLOCK_STORAGE_KEY, pref); else localStorage.removeItem(DASHBOARD_CLOCK_STORAGE_KEY); } catch (e) {}
      tickNavbarClock();
      if (window._lastStatus) render(window._lastStatus);
      const root = document.getElementById('theme-config-root');
      if (root) root.outerHTML = renderGovAppearance();
      showToast('Time format saved: ' + (pref ? pref + '-hour' : 'browser locale'), 'success');
    }

    function renderGovAppearance() {
      if (!_themeState.loaded) return '<div id="theme-config-root"><div style="text-align:center;padding:28px;color:var(--muted)">Loading appearance…</div></div>';
      const current = _themeState.theme || 'hive';
      const overrides = _themeState.theme_overrides || {};
      const bg = overrides.background || {};
      const fonts = overrides.fonts || {};
      const tokens = overrides.tokens || {};
      const lightTokens = overrides.light_tokens || {};
      const customCSS = overrides.custom_css || '';
      const honeyOn = bg.image === HONEYCOMB_WATERMARK;
      const bgScope = bg.scope || 'page';
      const themeCard = (t) => {
        const tok = t.tokens || {};
        const colors = t.swatches || [tok['--surface-0'] || '#111', tok['--surface-2'] || '#222', tok['--accent'] || tok['--brand'] || tok['--status-info'] || '#80bfff', tok['--text'] || '#fff'];
        return '<div class="theme-card' + (t.id === current ? ' active' : '') + '" data-theme-id="' + esc(t.id) + '" data-mouseover-action="themePreview" data-mouseout-action="themePreviewClear">'
          + '<div class="theme-swatches">' + colors.map(c => '<span class="theme-swatch" style="background:' + esc(c) + '"></span>').join('') + '</div>'
          + '<div class="theme-title">' + esc(t.name || t.id) + (t.dark ? ' 🌙' : ' ☀') + '</div>'
          + '<div class="theme-desc">' + esc(t.description || '') + '</div>'
          + '<button class="hv-btn btn-secondary btn" data-action="applyThemePreset" data-theme-id="' + esc(t.id) + '" data-stop="1">Apply</button></div>';
      };
      const catalog = _themeState.catalog || [];
      const dashboardThemes = catalog.filter(t => !String(t.id || '').startsWith('contributor-'));
      const profileThemes = catalog.filter(t => String(t.id || '').startsWith('contributor-'));
      const cards = '<div class="theme-gallery-section"><div class="section-label">Dashboard themes</div><div class="theme-gallery">' + dashboardThemes.map(themeCard).join('') + '</div></div>'
        + (profileThemes.length ? '<div class="theme-gallery-section"><div class="section-label">Contributor profile styles</div><div class="theme-gallery">' + profileThemes.map(themeCard).join('') + '</div></div>' : '');
      return '<div id="theme-config-root">'
        + renderViewLevelSetting()
        + renderOneSectionSetting()
        + renderDashboardTimezoneSettings()
        + '<p style="font-size:.8rem;color:var(--muted);margin-bottom:var(--sp-5)">Choose a hive-wide dashboard theme. Owners can layer safe CSS tokens, a background image, and capped custom CSS on top of any preset.</p>'
        + '<div class="theme-actions"><button class="hv-btn btn-secondary btn" data-action="resetThemeToPreset">Reset to preset</button><button class="hv-btn btn-secondary btn" data-action="saveThemeOverrides">Apply background/CSS</button><span style="color:var(--muted);font-size:.76rem">Current: <code>' + esc(current) + '</code></span></div>'
        + cards
        + '<div class="config-field-row"><div class="config-field"><label>Background image URL ' + yamlHint('dashboard.theme_overrides.background.image') + '</label><input id="theme-bg-url" type="text" value="' + esc(bg.image || '') + '" placeholder="https://example.org/background.svg"></div>'
        + '<div class="config-field"><label>Background opacity: <span id="theme-bg-opacity-value">' + esc(String(bg.opacity || 0.08)) + '</span> ' + yamlHint('dashboard.theme_overrides.background.opacity') + '</label><input id="theme-bg-opacity" type="range" min="0" max="1" step="0.01" value="' + esc(String(bg.opacity || 0.08)) + '" data-input-action="updateThemeOpacityLabel"></div></div>'
        + '<div class="config-field-row4"><div class="config-field"><label for="theme-bg-scope">Watermark on ' + yamlHint('dashboard.theme_overrides.background.scope') + '</label><select id="theme-bg-scope"><option value="page"' + (bgScope === 'page' ? ' selected' : '') + '>Page</option><option value="cards"' + (bgScope === 'cards' ? ' selected' : '') + '>Cards</option><option value="both"' + (bgScope === 'both' ? ' selected' : '') + '>Both</option></select></div>'
        + '<div class="config-field"><label>Position ' + yamlHint('dashboard.theme_overrides.background.position') + '</label><input id="theme-bg-position" type="text" value="' + esc(bg.position || '') + '" placeholder="center center"></div>'
        + '<div class="config-field"><label>Size ' + yamlHint('dashboard.theme_overrides.background.size') + '</label><input id="theme-bg-size" type="text" value="' + esc(bg.size || '') + '" placeholder="cover"></div>'
        + '<div class="config-field"><label>Attachment ' + yamlHint('dashboard.theme_overrides.background.attachment') + '</label><select id="theme-bg-attachment"><option value=""' + (!bg.attachment ? ' selected' : '') + '>(default)</option><option value="fixed"' + (bg.attachment === 'fixed' ? ' selected' : '') + '>fixed</option><option value="scroll"' + (bg.attachment === 'scroll' ? ' selected' : '') + '>scroll</option></select></div></div>'
        + '<label class="config-toggle" style="margin:4px 0 14px"><span class="config-toggle-switch' + (honeyOn ? ' on' : '') + '" data-action="toggleHoneycombWatermark"></span><span class="config-toggle-label">Use honeycomb watermark</span></label>'
        + '<div class="config-field-row"><div class="config-field"><label>UI font ' + yamlHint('dashboard.theme_overrides.fonts.ui') + '</label><input id="theme-font-ui" type="text" value="' + esc(fonts.ui || '') + '" placeholder="Inter, system-ui, sans-serif"></div>'
        + '<div class="config-field"><label>Mono font ' + yamlHint('dashboard.theme_overrides.fonts.mono') + '</label><input id="theme-font-mono" type="text" value="' + esc(fonts.mono || '') + '" placeholder="JetBrains Mono, monospace"></div></div>'
        + '<div class="config-field"><label>CSS token overrides ' + yamlHint('dashboard.theme_overrides.tokens.<key>') + '</label><textarea id="theme-token-overrides" rows="5" placeholder="--accent=#e0a33a">' + esc(settingsMapText(tokens)) + '</textarea><div class="config-help">One allowlisted CSS token per line as <code>--token=value</code>.</div></div>'
        + '<div class="config-field"><label>Light-mode token overrides ' + yamlHint('dashboard.theme_overrides.light_tokens.<key>') + '</label><textarea id="theme-light-token-overrides" rows="5" placeholder="--surface-0=#fdfaf3">' + esc(settingsMapText(lightTokens)) + '</textarea><div class="config-help">Applied in light mode only, on top of the light palette of the selected preset. Dark presets derive light-mode surfaces, lines and text, so set those here.</div></div>'
        + '<div class="config-field"><label>Custom CSS ' + yamlHint('dashboard.theme_overrides.custom_css') + '</label><textarea id="theme-custom-css" rows="10" data-input-action="updateThemeByteCount" placeholder=".panel { border-radius: 2px; }">' + esc(customCSS) + '</textarea><div class="theme-byte-count"><span id="theme-css-bytes">' + utf8Bytes(customCSS) + '</span> / 32768 bytes</div></div>'
        + '<div id="theme-save-status" style="font-size:.76rem;color:var(--muted)"></div>'
        + '</div>';
    }

    async function loadThemeConfig() {
      const root = document.getElementById('theme-config-root');
      try {
        const res = await fetch('/api/config/dashboard/theme');
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || 'failed to load theme config');
        const listRes = await fetch('/api/themes?scope=dashboard');
        const listData = listRes.ok ? await listRes.json() : { themes: data.catalog || [] };
        _themeState = Object.assign({loaded:true}, data, { catalog: listData.themes || data.catalog || [] });
        if (_configState.tab === 'Appearance') document.getElementById('config-body').innerHTML = renderGovAppearance();
      } catch (err) {
        if (root) root.innerHTML = '<div style="color:var(--red);padding:var(--sp-7)">Failed to load appearance: ' + esc(err.message) + '</div>';
      }
    }
    function utf8Bytes(s) { return new TextEncoder().encode(String(s || '')).length; }
    function updateThemeByteCount() { const el=document.getElementById('theme-custom-css'); const out=document.getElementById('theme-css-bytes'); if(out) out.textContent = utf8Bytes(el ? el.value : '0'); }
    function updateThemeOpacityLabel() { const el=document.getElementById('theme-bg-opacity'); const out=document.getElementById('theme-bg-opacity-value'); if(out&&el) out.textContent = el.value; }
    function selectedThemeOverrides() {
      const bgURL = (document.getElementById('theme-bg-url') || {}).value || '';
      const opacity = parseFloat((document.getElementById('theme-bg-opacity') || {}).value || '0.08');
      const scope = (document.getElementById('theme-bg-scope') || {}).value || 'page';
      const position = ((document.getElementById('theme-bg-position') || {}).value || '').trim();
      const size = ((document.getElementById('theme-bg-size') || {}).value || '').trim();
      const attachment = ((document.getElementById('theme-bg-attachment') || {}).value || '').trim();
      const fontUI = ((document.getElementById('theme-font-ui') || {}).value || '').trim();
      const fontMono = ((document.getElementById('theme-font-mono') || {}).value || '').trim();
      const tokens = parseSettingsMap((document.getElementById('theme-token-overrides') || {}).value || '');
      const lightTokens = parseSettingsMap((document.getElementById('theme-light-token-overrides') || {}).value || '');
      const css = (document.getElementById('theme-custom-css') || {}).value || '';
      const overrides = { custom_css: css };
      if (Object.keys(tokens).length) overrides.tokens = tokens;
      if (Object.keys(lightTokens).length) overrides.light_tokens = lightTokens;
      if (fontUI || fontMono) overrides.fonts = { ui: fontUI, mono: fontMono };
      if (bgURL.trim()) overrides.background = { image: bgURL.trim(), scope: scope, opacity: Number.isFinite(opacity) ? opacity : 0.08, position: position, size: size, attachment: attachment || 'fixed' };
      return overrides;
    }
    async function putTheme(theme, overrides) {
      const res = await fetch('/api/config/dashboard/theme', { method:'PUT', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ theme, theme_overrides: overrides || {} }) });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || 'theme update failed');
      _themeState = Object.assign({loaded:true, catalog:_themeState.catalog || []}, data);
      const link = document.getElementById('hive-theme-css');
      if (link) {
        _themeBaseHref = '/api/theme.css?v=' + Date.now();
        link.href = _themeBaseHref;
      }
      if (_configState.tab === 'Appearance') {
        document.getElementById('config-body').innerHTML = renderGovAppearance();
      }
      return data;
    }
    async function applyThemePreset(event) { const id=(this && this.dataset && this.dataset.themeId) || (event && event.currentTarget && event.currentTarget.dataset.themeId); try { await putTheme(id, _themeState.theme_overrides || {}); showToast('Theme applied', 'success'); } catch(e) { showToast(e.message, 'error'); } }
    async function saveThemeOverrides() { try { await putTheme(_themeState.theme || 'hive', selectedThemeOverrides()); showToast('Appearance saved', 'success'); } catch(e) { showToast(e.message, 'error'); } }
    async function resetThemeToPreset() { try { await putTheme(_themeState.theme || 'hive', {}); showToast('Theme overrides reset', 'success'); } catch(e) { showToast(e.message, 'error'); } }
    function toggleHoneycombWatermark() { const input=document.getElementById('theme-bg-url'); if(!input) return; input.value = input.value === HONEYCOMB_WATERMARK ? '' : HONEYCOMB_WATERMARK; const bg = input.value ? { image: input.value, scope: (document.getElementById('theme-bg-scope') || {}).value || 'page', opacity: parseFloat((document.getElementById('theme-bg-opacity') || {}).value || '0.08'), attachment:'fixed' } : null; _themeState.theme_overrides = Object.assign({}, _themeState.theme_overrides || {}, bg ? {background:bg} : {background:null}); document.getElementById('config-body').innerHTML = renderGovAppearance(); }
    const _themePreviewHrefs = new Map();
    let _themeBaseHref = '/api/theme.css';
    function themeStylesheetHref(id) {
      const key = id || '';
      if (!key) return _themeBaseHref;
      if (!_themePreviewHrefs.has(key)) _themePreviewHrefs.set(key, '/api/theme.css?theme=' + encodeURIComponent(key));
      return _themePreviewHrefs.get(key);
    }
    function setThemeStylesheet(id) {
      const link = document.getElementById('hive-theme-css');
      if (!link) return;
      const href = themeStylesheetHref(id);
      const current = new URL(link.getAttribute('href') || '', window.location.href);
      const next = new URL(href, window.location.href);
      if (current.pathname === next.pathname && current.search === next.search) return;
      link.href = href;
    }
    // Hover previews are a pointer affordance: on the touch form factors
    // (phone, tablet — RFC #22969 S-20 "no hover previews") a hover is a
    // tap about to happen, and swapping the stylesheet on it would flash a
    // look the viewer never chose. The card's own click still applies.
    function themePreviewTouchBlocked() {
      const ff = typeof window.hiveFormFactorCurrent === 'function' ? window.hiveFormFactorCurrent() : '';
      return ff === 'phone' || ff === 'tablet';
    }
    function themePreview() { if (themePreviewTouchBlocked()) return; const id=this && this.dataset && this.dataset.themeId; document.querySelectorAll('.theme-card').forEach(c => c.classList.toggle('preview', c.dataset.themeId === id)); if(id) setThemeStylesheet(id); }
    function themePreviewClear() { if (themePreviewTouchBlocked()) return; document.querySelectorAll('.theme-card.preview').forEach(c => c.classList.remove('preview')); setThemeStylesheet(''); }

    // ---- Settings → Skins (RFC #22969 S-11, issue #23021) ----
    // One tab for the whole look layer. Gallery renders the catalogue
    // GET /api/skins already returns (built-ins, installed library skins and
    // saved documents) with hover preview and one-click apply. Layouts,
    // Policy and Advanced are owner-only: a non-owner sees the Gallery alone.
    // The Skin Studio mount moved here from Appearance.
    const SKIN_FORM_FACTORS = ['phone', 'tablet', 'desktop', 'wide', 'tv'];
    const SKIN_TIERS = ['community', 'curated', 'featured', 'built-in'];
    const SKIN_CHANNELS = ['stable', 'candidate', 'edge'];
    const SKIN_AUTO_UPDATES = ['none', 'patch', 'minor'];
    const SKIN_SOURCES = ['built-in', 'installed', 'marketplace'];
    let _skinsTab = { owner: false, policy: null, policyError: '' };

    function renderGovSkins() {
      return '<div id="skins-tab-root" class="config-section"><h3>Skins</h3><p class="text-muted fs-base">Loading skins…</p></div>';
    }

    function skinsTabPayload() { return (window.hiveSkinState && window.hiveSkinState.payload) || {}; }
    function skinsTabEsc(v) { return window.hiveSkinEsc ? window.hiveSkinEsc(v) : escapeHtml(v); }

    async function loadSkinsTab() {
      const root = document.getElementById('skins-tab-root');
      if (!root) return;
      _skinsTab.owner = typeof dashboardRoleAtLeast === 'function'
        ? dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')
        : window._hiveRole === 'owner';
      if (window.hiveSkinRefresh) {
        try { await window.hiveSkinRefresh(); } catch (e) { /* the shell renders the error state */ }
      }
      if (_skinsTab.owner) await loadSkinsPolicy();
      renderSkinsTab();
    }

    // loadSkinsPolicy reads the owner-only dashboard.skins policy block
    // through /api/config/dashboard. A 403 (or any failure) hides the Policy
    // section rather than the tab.
    async function loadSkinsPolicy() {
      _skinsTab.policy = null;
      _skinsTab.policyError = '';
      try {
        const res = await fetch('/api/config/dashboard', { headers: _inceptionAuthHeaders() });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        _skinsTab.policy = data.skins_policy || {};
      } catch (e) {
        _skinsTab.policyError = e.message || String(e);
      }
    }

    function skinsGalleryCardHTML(s, selected) {
      const esc = skinsTabEsc;
      const swatches = (s.swatches || []).map(c => '<span class="skin-swatch" data-skin-swatch="' + esc(c) + '"></span>').join('');
      return '<div class="skin-card skin-gallery-card' + (selected ? ' is-selected' : '') + '" data-skin-id="' + esc(s.id) + '"'
        + ' data-mouseover-action="hiveSkinGalleryPreview" data-mouseout-action="hiveSkinGalleryPreviewClear">'
        + '<div class="skin-card-head"><span class="skin-card-swatches">' + swatches + '</span><span class="skin-card-name">' + esc(s.name || s.id) + '</span></div>'
        + '<div class="skin-card-version">' + esc(s.id) + ' · v' + esc(s.version || '') + ' · ' + esc(s.source || '') + '</div>'
        + '<div class="skin-card-desc">' + esc(s.description || '') + '</div>'
        + '<div class="skin-card-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabApply" data-skin-id="' + esc(s.id) + '">' + (selected ? 'Reapply' : 'Apply') + '</button></div>'
        + '</div>';
    }

    function skinsGalleryHTML(payload) {
      const selected = (payload.selection && payload.selection.id) || '';
      const skins = (payload.skins || []).filter(s => s.valid !== false);
      const cards = skins.map(s => skinsGalleryCardHTML(s, s.id === selected)).join('');
      const defaultCard = '<div class="skin-card skin-gallery-card' + (selected ? '' : ' is-selected') + '" data-skin-id=""'
        + ' data-mouseover-action="hiveSkinGalleryPreview" data-mouseout-action="hiveSkinGalleryPreviewClear">'
        + '<div class="skin-card-head"><span class="skin-card-name">Hive default</span></div>'
        + '<div class="skin-card-version">the owner’s look for this hive</div>'
        + '<div class="skin-card-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabApply" data-skin-id="">' + (selected ? 'Use default' : 'Current') + '</button></div>'
        + '</div>';
      return '<div class="config-section"><h3>Gallery</h3>'
        + '<p class="text-muted fs-base">Every skin this hive offers: the built-in presets, installed library skins and saved documents. Hover a card to preview it; Apply makes it your look on this device.'
        + (payload.viewer_choice === false ? ' This hive pins every viewer to its default skin, so only the owner can change the look.' : '') + '</p>'
        + '<div class="skin-deck">' + defaultCard + cards + '</div></div>';
    }

    function skinsLayoutSummary(layout) {
      if (!layout) return 'no layout of its own';
      const order = Array.isArray(layout.order) ? layout.order.length : 0;
      const hide = Array.isArray(layout.hide) ? layout.hide.length : 0;
      const collapse = Array.isArray(layout.collapse) ? layout.collapse.length : 0;
      const bits = [order + ' section' + (order === 1 ? '' : 's') + ' ordered'];
      if (hide) bits.push(hide + ' hidden');
      if (collapse) bits.push(collapse + ' collapsed');
      if (layout.only) bits.push('only these shown');
      return bits.join(', ');
    }

    function skinsLayoutsHTML(payload) {
      const esc = skinsTabEsc;
      const byDevice = payload.by_device || {};
      const layouts = (payload.effective && payload.effective.layouts) || {};
      const lock = payload.lock_layout === true;
      const options = (selected) => '<option value=""' + (!selected ? ' selected' : '') + '>Hive default</option>'
        + (payload.skins || []).filter(s => s.valid !== false).map(s =>
          '<option value="' + esc(s.id) + '"' + (s.id === selected ? ' selected' : '') + '>' + esc(s.name || s.id) + ' (' + esc(s.source || '') + ')</option>').join('');
      const rows = SKIN_FORM_FACTORS.map(device => {
        const current = byDevice[device] || '';
        const layout = layouts[device] || layouts.base;
        return '<tr><td class="py-2-px-4"><strong>' + esc(device) + '</strong></td>'
          + '<td class="py-2-px-4"><select class="skin-tab-select" data-ux-tier="beginner" data-change-action="hiveSkinTabDeviceSkin" data-arg0="' + esc(device) + '" data-arg-types="sv"' + (lock ? ' disabled' : '') + '>'
          + options(current) + '</select></td>'
          + '<td class="py-2-px-4 text-muted">' + esc(skinsLayoutSummary(layout)) + '</td></tr>';
      }).join('');
      return '<div class="config-section"><h3>Layouts</h3>'
        + '<p class="text-muted fs-base">Which skin each form factor falls back to, for viewers with no personal pick. ' + yamlHint('dashboard.skins.by_device.<device>')
        + ' The summary column is the effective skin’s layout on that device.</p>'
        + (lock ? '<p class="fs-base text-muted">The owner locked layout, so per-device picks are disabled here.</p>' : '')
        + '<table class="skin-tab-table"><thead><tr><th class="skin-tab-th">Device</th><th class="skin-tab-th">Skin</th><th class="skin-tab-th">Effective layout</th></tr></thead><tbody>' + rows + '</tbody></table></div>';
    }

    function skinsPolicyHTML() {
      const esc = skinsTabEsc;
      if (_skinsTab.policyError) return '<div class="config-section"><h3>Policy</h3><p class="fs-base text-muted">Could not load the skins policy: ' + esc(_skinsTab.policyError) + '</p></div>';
      const p = _skinsTab.policy || {};
      const viewerChoice = p.viewer_choice !== false;
      const sources = p.allowed_sources && p.allowed_sources.length ? p.allowed_sources : SKIN_SOURCES.slice();
      const sourcesRow = SKIN_SOURCES.map(src =>
        '<label class="skin-policy-source"><input type="checkbox" id="skins-policy-source-' + esc(src) + '"' + (sources.indexOf(src) >= 0 ? ' checked' : '') + '> ' + esc(src) + '</label>').join('');
      const select = (id, values, current) => '<select id="' + id + '">'
        + values.map(v => '<option value="' + esc(v) + '"' + (v === (current || values[0]) ? ' selected' : '') + '>' + esc(v) + '</option>').join('') + '</select>';
      return '<div class="config-section"><h3>Policy</h3>'
        + '<p class="text-muted fs-base">The owner-facing rules of dashboard.skins — who may pick a skin and where skins may come from.</p>'
        + '<div class="config-field"><label class="config-toggle"><input type="checkbox" id="skins-policy-viewer-choice"' + (viewerChoice ? ' checked' : '') + '> Let each viewer pick their own skin (viewer_choice)</label>'
        + '<div class="config-help">Off pins every viewer to the hive default skin.</div></div>'
        + '<div class="config-field"><label>Where viewers may pick skins from ' + yamlHint('dashboard.skins.allowed_sources[]') + '</label>'
        + '<div>' + sourcesRow + '</div><div class="config-help">An empty selection restores the default: every source.</div></div>'
        + '<div class="config-field-row">'
        + '<div class="config-field"><label>Lowest allowed tier ' + yamlHint('dashboard.skins.min_tier') + '</label>' + select('skins-policy-min-tier', SKIN_TIERS, p.min_tier) + '</div>'
        + '<div class="config-field"><label>Release channel ' + yamlHint('dashboard.skins.channel') + '</label>' + select('skins-policy-channel', SKIN_CHANNELS, p.channel) + '</div>'
        + '<div class="config-field"><label>Auto-update ' + yamlHint('dashboard.skins.auto_update') + '</label>' + select('skins-policy-auto-update', SKIN_AUTO_UPDATES, p.auto_update) + '</div>'
        + '</div>'
        + '<div class="mt-6"><button type="button" class="hv-btn btn-primary btn-sm" data-ux-tier="beginner" data-action="saveSkinsPolicy">Save policy</button></div></div>';
    }

    function skinsAdvancedHTML(payload) {
      const esc = skinsTabEsc;
      const saved = (payload.skins || []).filter(s => s.source === 'saved');
      const rows = saved.map(s => {
        const problems = (s.problems || []).length;
        return '<tr><td class="py-2-px-4"><code>' + esc(s.id) + '</code> v' + esc(s.version || '') + '</td>'
          + '<td class="py-2-px-4 text-muted">' + esc(String(s.digest || '').slice(0, 19) || '—') + '</td>'
          + '<td class="py-2-px-4">' + (s.valid === false ? '<span class="skin-doc-bad">invalid (' + problems + ' problem' + (problems === 1 ? '' : 's') + ')</span>' : '<span class="skin-doc-ok">valid</span>') + '</td>'
          + '<td class="py-2-px-4"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabExport" data-skin-id="' + esc(s.id) + '">Export</button> '
          + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabDelete" data-skin-id="' + esc(s.id) + '">Delete</button></td></tr>';
      }).join('');
      return '<div class="config-section"><h3>Advanced</h3>'
        + '<div class="config-field"><label>Import a skin document into the library ' + yamlHint('/api/skins/import') + '</label>'
        + '<div class="skin-import-row"><input type="text" id="skins-import-url" class="skin-import-url" placeholder="owner/slug@1.0.0 or paste JSON below"><button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabImportUrl">Install from hub</button></div>'
        + '<textarea id="skins-import-json" rows="6" placeholder=\'{ "apiVersion": "skins.hivecommons.dev/v1", "kind": "Skin", ... }\'></textarea>'
        + '<div class="config-help">Pastes or loads are validated server side before anything is stored.</div>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabImport">Import JSON</button></div>'
        + '<div class="config-field"><label>Saved skin documents</label>'
        + (saved.length
          ? '<table class="skin-tab-table"><thead><tr><th class="skin-tab-th">Skin</th><th class="skin-tab-th">Digest</th><th class="skin-tab-th">Status</th><th class="skin-tab-th">Actions</th></tr></thead><tbody>' + rows + '</tbody></table>'
          : '<p class="fs-base text-muted">No saved documents yet. Make one in Skin Studio below.</p>')
        + '</div>'
        + '<div class="config-field"><label>Authoring contract</label>'
        + '<div class="config-help">The JSON Schema and the bounded prompt a person hands their own agent live at <a class="text-accent" href="/api/skins/authoring" target="_blank" rel="noopener">/api/skins/authoring</a>.</div>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-action="hiveSkinTabCopyPrompt">Copy authoring prompt</button></div>'
        + '</div>';
    }

    function renderSkinsTab() {
      const root = document.getElementById('skins-tab-root');
      if (!root) return;
      const payload = skinsTabPayload();
      let html = '';
      if ((window.hiveSkinState && window.hiveSkinState.error) && !payload.skins) {
        html += '<div class="config-section"><h3>Gallery</h3><p class="fs-base skin-doc-bad">Could not load the skin catalogue: ' + skinsTabEsc(window.hiveSkinState.error) + '</p></div>';
      } else {
        html += skinsGalleryHTML(payload);
      }
      if (_skinsTab.owner) {
        html += skinsLayoutsHTML(payload)
          + skinsPolicyHTML()
          + skinsAdvancedHTML(payload);
      }
      // The Skin Studio mount (moved from the Appearance tab in #23021): the
      // same editor, one tab over from the gallery it saves into.
      html += '<div class="config-section"><h3>Skin Studio</h3>'
        + '<p class="text-muted fs-base">The no-code editor: colours, fonts, density, per-device layout, widgets and charts, with live preview.</p>'
        + '<div id="skin-studio-root" class="skin-studio-root"></div></div>';
      root.innerHTML = html;
      if (window.hiveSkinPaintSwatches) window.hiveSkinPaintSwatches(root);
      if (typeof hiveSkinStudioMount === 'function') hiveSkinStudioMount();
    }

    // hiveSkinTabApply is the Gallery's one-click apply: the same selection
    // API the topbar switcher uses, then the tab re-renders with the new pick.
    async function hiveSkinTabApply() {
      const id = (this && this.dataset && this.dataset.skinId) || '';
      try {
        if (window.hiveSkinChooseSkin) await window.hiveSkinChooseSkin(id, 'person');
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    async function hiveSkinTabDeviceSkin(device, skinId) {
      try {
        const res = await fetch('/api/skins/selection', {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, _inceptionAuthHeaders()),
          body: JSON.stringify({ skin_id: skinId || '', scope: 'device', device: device })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
        showToast(skinId ? 'Skin applied to ' + device : 'Default look restored on ' + device, 'success');
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); renderSkinsTab(); }
    }

    async function saveSkinsPolicy() {
      const viewerChoice = document.getElementById('skins-policy-viewer-choice');
      const allowed = SKIN_SOURCES.filter(src => {
        const box = document.getElementById('skins-policy-source-' + src);
        return box && box.checked;
      });
      const tier = document.getElementById('skins-policy-min-tier');
      const channel = document.getElementById('skins-policy-channel');
      const auto = document.getElementById('skins-policy-auto-update');
      try {
        const res = await fetch('/api/config/dashboard', {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, _inceptionAuthHeaders()),
          body: JSON.stringify({
            skins_policy: {
              viewer_choice: viewerChoice ? viewerChoice.checked : true,
              allowed_sources: allowed,
              min_tier: tier ? tier.value : '',
              channel: channel ? channel.value : '',
              auto_update: auto ? auto.value : ''
            }
          })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast('Skins policy saved', 'success');
        await loadSkinsPolicy();
        if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    async function hiveSkinTabImport() {
      const box = document.getElementById('skins-import-json');
      const raw = box ? box.value.trim() : '';
      if (!raw) { showToast('Paste a skin document first', 'error'); return; }
      let doc;
      try { doc = JSON.parse(raw); } catch (e) { showToast('The pasted JSON is not valid: ' + e.message, 'error'); return; }
      try {
        const res = await fetch('/api/skins/import', {
          method: 'POST',
          headers: Object.assign({ 'Content-Type': 'application/json' }, _inceptionAuthHeaders()),
          body: JSON.stringify(doc)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          const problems = (data.problems || []).map(p => (p.code || '') + ' ' + (p.message || '')).join('; ');
          throw new Error(data.error + (problems ? ' — ' + problems : ''));
        }
        showToast('Skin imported into the library', 'success');
        if (box) box.value = '';
        if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    async function hiveSkinTabImportUrl() {
      const input = document.getElementById('skins-import-url');
      const ref = input ? input.value.trim() : '';
      if (!ref) { showToast('Name a skin to install, as owner/slug@version', 'error'); return; }
      const parts = ref.split('@');
      const id = parts[0];
      const version = parts[1] || '';
      const ownerSlug = id.split('/');
      if (ownerSlug.length !== 2 || !version) { showToast('Use owner/slug@version', 'error'); return; }
      try {
        const res = await fetch('/api/marketplace/skins/' + encodeURIComponent(ownerSlug[0]) + '/' + encodeURIComponent(ownerSlug[1]) + '/' + encodeURIComponent(version) + '/install', {
          method: 'POST',
          headers: _inceptionAuthHeaders()
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast('Skin installed from the hub', 'success');
        if (input) input.value = '';
        if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    // Export copies the canonical document JSON to the clipboard — the same
    // in-app affordance Skin Studio's export uses; served UI never forces a
    // browser download (no_native_dialogs_test.go ratchet).
    async function hiveSkinTabExport() {
      const id = (this && this.dataset && this.dataset.skinId) || '';
      if (!id) return;
      try {
        const res = await fetch('/api/skins/document?id=' + encodeURIComponent(id), { headers: _inceptionAuthHeaders() });
        const data = await res.json().catch(() => ({}));
        if (!res.ok || !data.document) throw new Error(data.error || ('HTTP ' + res.status));
        const body = JSON.stringify(data.document, null, 2);
        const done = ok => showToast(ok ? 'Skin JSON copied — paste it anywhere, or into Advanced → Import' : 'Could not copy the skin JSON', ok ? 'success' : 'error');
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(body).then(() => done(true), () => done(false));
        } else done(false);
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    async function hiveSkinTabDelete() {
      const id = (this && this.dataset && this.dataset.skinId) || '';
      if (!id) return;
      if (!(await hiveConfirm({ title: 'Delete the skin "' + id + '"?', message: 'Anyone using it goes back to the default look.', confirmLabel: 'Delete skin', danger: true }))) return;
      try {
        const res = await fetch('/api/skins/document?id=' + encodeURIComponent(id), { method: 'DELETE', headers: _inceptionAuthHeaders() });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast('Skin deleted', 'success');
        if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
        renderSkinsTab();
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    async function hiveSkinTabCopyPrompt() {
      try {
        const res = await fetch('/api/skins/authoring', { headers: _inceptionAuthHeaders() });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || 'could not load the authoring contract');
        const prompt = data.prompt || '';
        const done = ok => showToast(ok ? 'Authoring prompt copied' : 'Could not copy the prompt', ok ? 'success' : 'error');
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(prompt).then(() => done(true), () => done(false));
        } else done(false);
      } catch (e) { showToast(e.message || String(e), 'error'); }
    }

    // looksLikeApiKeyValue mirrors the server-side guardrail: env var
    // NAMES are short with underscores; key values start with sk- or run
    // long without any underscore. Catches keys pasted into the NAME/PATH
    // fields (which would bake the key into hive.yaml and resolve to an
    // empty key at runtime — a real leak that hit a hosted user).
    function looksLikeApiKeyValue(v) {
      const API_KEY_LIKE_LENGTH = 40; // matches apiKeyLikeLength server-side
      return v.startsWith('sk-') || (v.length > API_KEY_LIKE_LENGTH && !v.includes('_'));
    }

    // litellmKeySourceLabel turns the API's keySource ("file:<path>" /
    // "env:<NAME>") into human copy. Never contains the key value.
    function litellmKeySourceLabel(src) {
      if (!src) return '';
      if (src.startsWith('env:')) return `environment variable ${src.slice(4)}`;
      const path = src.startsWith('file:') ? src.slice(5) : src;
      if (path.startsWith('/data/')) return `dashboard-saved key (${path})`;
      if (path.startsWith('/secrets/')) return `Kubernetes Secret mount (${path})`;
      return `key file ${path}`;
    }

    // litellmProbeMessage formats a probe result ({ok, models} or
    // {ok:false, error}) from the save/test endpoints. Live results only —
    // the server never counts static fallback aliases here.
    function litellmProbeMessage(probe) {
      // probe.route (#9945): the request agents on the litellm backend will
      // really make (POST URL, key fingerprint, config source) and a warning
      // when it is not what this Test just exercised. Appended to every
      // outcome so "OK" is never shown without saying what it proves.
      const route = probe.route ? '\n' + probe.route : '';
      if (probe.ok && probe.modelsListBlocked) {
        // /v1/models was refused by a proxy in front of the gateway, but a
        // 1-token inference call with the default model succeeded (#9945).
        return { ok: true, msg: `LiteLLM OK — inference with ${probe.inferenceModel} works, but model listing is blocked: ${probe.warning}` + route };
      }
      if (probe.ok) {
        const base = `LiteLLM OK — ${probe.models} model${probe.models === 1 ? '' : 's'} available`;
        // probe.usable: the gateway advertises the full catalog but this key's
        // team is scoped to fewer (the rest 403 at inference). Show both counts
        // so the smaller usable number is not a surprise later.
        const usable = (typeof probe.usable === 'number' && probe.usable < probe.models)
          ? ` (${probe.usable} usable with your key)` : '';
        return { ok: true, msg: base + usable + route };
      }
      return { ok: false, msg: `LiteLLM connection failed: ${probe.error}` + route };
    }

    // showLiteLLMTestResult writes a probe result to the tab's inline
    // result line (when the LiteLLM tab is open) and returns the
    // formatted message for toasts.
    function showLiteLLMTestResult(probe) {
      const r = litellmProbeMessage(probe);
      const el = document.getElementById('litellm-test-result');
      if (el) {
        el.textContent = r.msg;
        el.style.display = 'block';
        el.style.color = r.ok ? 'var(--green)' : 'var(--red)';
      }
      return r;
    }

    function onLitellmKeyEnvChange(input) {
      const v = input.value.trim();
      if (v && looksLikeApiKeyValue(v)) {
        showToast('This looks like an API key — paste it in the API Key field above; this field takes an environment variable NAME (e.g. HIVE_LITELLM_API_KEY)', 'error');
        input.value = '';
        return;
      }
      markDirty('litellm', 'apiKeyEnv', v);
    }

    function onLitellmKeyFileChange(input) {
      const v = input.value.trim();
      if (v && !v.startsWith('/') && looksLikeApiKeyValue(v)) {
        showToast('This looks like an API key — paste it in the API Key field above; this field takes a file PATH (e.g. /secrets/litellm_api_key)', 'error');
        input.value = '';
        return;
      }
      markDirty('litellm', 'apiKeyFile', v);
    }

    // Sentinel value for the "type a custom id" option in the Default Model
    // select — chosen so it can never collide with a real model id.
    const LITELLM_CUSTOM_MODEL_SENTINEL = '__custom__';

    // litellmDefaultModelFieldHtml renders the Governor→LiteLLM "Default
    // Model" control. When discovery has returned models for the litellm
    // backend it renders a <select> of the discovered ids (verbatim,
    // prefixes intact) with the current value preselected, plus a
    // "Custom…" escape hatch that reveals a free-text input. When
    // discovery is empty/unconfigured it falls back to a plain text input
    // so the field is never a dead end.
    function litellmDefaultModelFieldHtml(current) {
      const models = modelsForBackend('litellm');
      const cur = current || '';
      if (!models.length) {
        return `<input type="text" value="${esc(cur)}" placeholder="e.g. gpt-4o" data-change-action="markDirty" data-arg0="litellm" data-arg1="defaultModel" data-arg-types="s,s,v">`;
      }
      const inList = cur && models.some(m => m.value === cur);
      const options = models.map(m =>
        `<option value="${esc(m.value)}"${m.value === cur ? ' selected' : ''}>${esc(m.value)}</option>`).join('');
      // Current value is set but not among discovered ids → preselect a
      // "(custom)" option carrying it so the selection is never lost.
      const customOptLabel = inList ? 'Custom…' : `${esc(cur)} (custom)`;
      const customSelected = cur && !inList;
      const emptyOpt = cur ? '' : '<option value="" selected disabled>Select a discovered model…</option>';
      return `
        <select data-change-action="onLitellmDefaultModelSelect" data-arg-types="t">
          ${emptyOpt}${options}
          <option value="${LITELLM_CUSTOM_MODEL_SENTINEL}"${customSelected ? ' selected' : ''}>${customOptLabel}</option>
        </select>
        <input type="text" value="${customSelected ? esc(cur) : ''}" placeholder="e.g. Azure/gpt-4o" style="margin-top:var(--sp-3);display:${customSelected ? 'block' : 'none'}" data-litellm-custom-model data-change-action="markDirty" data-arg0="litellm" data-arg1="defaultModel" data-arg-types="s,s,v">`;
    }

    // onLitellmDefaultModelSelect handles the discovered-model <select>:
    // picking a real id records it; picking "Custom…" reveals the free-text
    // input and defers the value to its onchange.
    function onLitellmDefaultModelSelect(sel) {
      const custom = sel.parentElement.querySelector('[data-litellm-custom-model]');
      if (sel.value === LITELLM_CUSTOM_MODEL_SENTINEL) {
        if (custom) { custom.style.display = 'block'; custom.focus({ preventScroll: true }); }
        return;
      }
      if (custom) custom.style.display = 'none';
      markDirty('litellm', 'defaultModel', sel.value);
    }

    // refreshLitellmDefaultModelField re-renders the Default Model control
    // in place after a fresh discovery lands (tab open / key save), so a
    // just-added key's models appear without a full reload. Preserves any
    // unsaved dirty value the user has already typed/picked.
    function refreshLitellmDefaultModelField() {
      const host = document.getElementById('litellm-default-model-field');
      if (!host) return;
      const dirtyVal = (_configState.dirty.litellm || {}).defaultModel;
      const saved = (_configState.data.litellm || {}).defaultModel;
      const current = dirtyVal !== undefined ? dirtyVal : (saved || '');
      host.innerHTML = litellmDefaultModelFieldHtml(current);
    }

    // ── Variables tab: operator-defined ${VAR} substitutions ──
    // Reads GET /api/config/variables (never returns secret values — only
    // name/type/scope/source + the exec/http gate flags). static and env
    // variables can be added/edited/deleted here; script and http variables are
    // shown read-only because they can execute code or reach the network and are
    // therefore seed-only (GitOps), enforced server-side.
    // ── Security tab / Access subsection: read-only view of who can log in to this hive ──
    // Reads GET /api/config/authorized-users. Access is granted on the HUB
    // (Manage Access) and propagated to the spoke via heartbeat, so this view is
    // intentionally read-only — it shows the current allowlist, not an editor.
    // ---- Bob tab -----------------------------------------------------------
    // The IBM bobshell ("bob") API key. This is hive-wide, not per-agent:
    // governor.bob.api_key_file is a single hive-scoped setting resolving to
    // ONE file, so every bob agent shares the same key. It lives here rather
    // than on an agent card so the scope the UI implies matches the scope the
    // storage actually has.
    function renderGovBob() {
      loadBobKeyStatus();
      return `
        <div style="font-size:var(--fs-base);color:var(--muted);margin-bottom:14px;line-height:1.5">
          The API key the <b>bob</b> (IBM bobshell) CLI backend authenticates with. It
          applies to the whole hive — every agent using the bob backend shares this one
          key. The key is stored in a private file on this hive and is never shown
          again, never written to hive.yaml, and never included in config downloads.
        </div>
        <div id="gov-bob-host"><div style="color:var(--muted);font-size:0.8rem">Loading…</div></div>`;
    }

    // loadBobKeyStatus fetches presence-only status and paints the bob panel.
    // The response carries `configured` (bool) and a safe `source` string
    // ("file:<path>" / "env:<NAME>") — never the key value.
    //
    // The DOM target is resolved AFTER the first await, never before: the
    // caller does `body.innerHTML = renderGovernorTab(tab)`, so this function
    // starts while the PREVIOUS tab is still mounted (see loadAuthorizedUsers).
    async function loadBobKeyStatus() {
      let host = null;
      try {
        const r = await fetch('/api/config/governor/bob');
        host = document.getElementById('gov-bob-host');
        if (!host) return;
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        renderBobKeyPanel(host, d.configured === true, d.source || '', d.keyName || '', d.sessionPrefix || '');
      } catch (e) {
        host = host || document.getElementById('gov-bob-host');
        if (host) host.innerHTML = '<div style="color:var(--red);font-size:0.8rem">Failed to load bob key status: ' + esc(e.message) + '</div>';
      }
    }

    // renderBobKeyPanel paints the bob credential card. `source` is the safe
    // source string only; the key value never reaches this function. `keyName`
    // is the operator-chosen LABEL for the key (also safe to show) — it lets a
    // manager see WHICH key this hive uses without the secret. Empty on hives
    // that never recorded a name, which we render as "(unnamed)".
    function renderBobKeyPanel(host, configured, source, keyName, sessionPrefix) {
      if (!host) return;
      const nameLabel = configured
        ? ' <strong class="text-default">' + esc(keyName || '(unnamed)') + '</strong>'
        : '';
      const statusLine = configured
        ? '<span class="text-success">✓ Key set</span>' + nameLabel + (source ? ' <span class="text-muted">(' + esc(source) + ')</span>' : '')
        : '<span class="text-muted">No key set — agents using bob cannot start.</span>';
      host.innerHTML = `
        <div style="border:1px solid var(--border);border-radius:8px;padding:14px;background:var(--surface);max-width:640px">
          <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:var(--sp-4)">
            <span style="font-weight:600;font-size:0.9rem">bob</span>
            <span style="font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:10px;border:1px solid #4589ff;color:#4589ff">IBM bobshell</span>
            <span style="flex:1"></span>
            ${configured ? '<button class="hv-btn btn-primary btn-sm" data-action="bobKeyTest" title="Validate the saved key against the bob backend — the key value never leaves this hive">Test</button>' : ''}
            ${configured ? '<button class="hv-btn btn-danger btn-sm" data-action="bobKeyClear">Clear key</button>' : ''}
            <button class="hv-btn btn-primary btn-sm" data-action="bobKeySet">${configured ? 'Replace key' : 'Set API key'}</button>
          </div>
          <div style="font-size:0.78rem;margin-bottom:var(--sp-4)">${statusLine}</div>
          <div class="config-field">
            <label>Bob session prefix ${settingHelpMark('backend-support-tiers', 'tagging-bob-sessions-for-bobalytics', 'Bob session prefix', `Optional prefix for Bob --instance-id labels shown by Bobalytics. It does not rename Hive agents.`)}</label>
            <input type="text" id="gov-bob-session-prefix" value="${esc(sessionPrefix || '')}" placeholder="e.g. hive-" data-change-action="markDirty" data-arg0="bob" data-arg1="sessionPrefix" data-arg-types="s,s,w">
            <div class="text-muted">Default off. When set, bob agents without their own label report as <code>${esc((sessionPrefix || 'hive-') + 'scanner')}</code> in Bobalytics; their Hive name, tmux session, HOME, workdir, beads, claims and token buckets do not change.</div>
          </div>
          <div class="muted-xs" style="line-height:1.5">
            bob cannot complete browser sign-in inside a pod (its callback resolves to
            the pod, not your machine) and offers no device-code flow, so an API key is
            its only headless credential. Saving a key takes effect immediately — no pod
            restart is needed — and any bob agent already parked for a missing key is
            restarted automatically as part of the save, in a fresh session that picks
            up the new key.
          </div>
          <div id="bob-key-inline-status" style="font-size:0.74rem;min-height:18px;margin-top:var(--sp-4)"></div>
        </div>`;

      // data-* + addEventListener rather than inline handlers. Bound here (not
      // via the agent-card dispatcher) because this panel is repainted on every
      // set/clear and owns its own buttons.
      const setBtn = host.querySelector('[data-action="bobKeySet"]');
      if (setBtn) setBtn.addEventListener('click', () => openBobKeyDialog(configured, source, keyName));
      const clearBtn = host.querySelector('[data-action="bobKeyClear"]');
      if (clearBtn) clearBtn.addEventListener('click', clearBobKey);
      // Test the SAVED key from the card: result goes to the card's inline
      // status line (green ok / red reason + backend detail).
      const testBtn = host.querySelector('[data-action="bobKeyTest"]');
      if (testBtn) testBtn.addEventListener('click', async () => {
        const statusEl = document.getElementById('bob-key-inline-status');
        const setStatus = (msg, color) => {
          if (statusEl) { statusEl.textContent = msg; statusEl.style.color = color || 'var(--muted)'; }
        };
        testBtn.disabled = true;
        await testBobKey('', setStatus);
        testBtn.disabled = false;
      });
    }

    function renderGovAccess() {
      loadAuthorizedUsers();
      return `
        <div class="var-intro">
          Users permitted to sign in to this hive, and their roles. This view is
          read-only.
        </div>
        <div id="access-hub-note" class="fs-sm mb-4" hidden></div>
        <div class="muted-xs mb-4" id="access-users-status"></div>
        <div id="access-users-list" tabindex="-1"><div class="var-empty">Loading…</div></div>`;
    }

    // renderAccessHubNote says where a hub-linked hive's access is changed. Only
    // an owner can use the hub's Manage Access, so only an owner gets the link.
    // A standalone hive sends no managed_note and shows nothing.
    function renderAccessHubNote(el, d, role) {
      if (!el) return;
      const note = String((d && d.managed_note) || '');
      const url = String((d && d.manage_access_url) || '');
      const link = role === 'owner' && /^https?:\/\//i.test(url)
        ? ' <a href="' + esc(url) + '" target="_blank" rel="noopener noreferrer">Manage access on the hub ↗</a>'
        : '';
      el.innerHTML = note ? esc(note) + link : '';
      el.hidden = !note;
    }

    async function loadAuthorizedUsers() {
      // Resolve the targets AFTER the first await, never before. The caller does
      // `body.innerHTML = renderGovernorTab(tab)`, so renderGovAccess() — and this
      // function with it — runs while the PREVIOUS tab is still mounted. Looking
      // the elements up synchronously captured null every time, so both the success
      // and the catch branch wrote into nothing and the panel sat on "Loading…"
      // forever regardless of what the API returned.
      let listEl = null, statusEl = null;
      try {
        const r = await fetch('/api/config/authorized-users');
        listEl = document.getElementById('access-users-list');
        statusEl = document.getElementById('access-users-status');
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        renderAccessHubNote(document.getElementById('access-hub-note'), d, window._hiveRole);
        if (statusEl) {
          statusEl.innerHTML = d.enforced
            ? 'This hive enforces the allowlist below on sign-in.'
            : 'Sign-in is gated by the hub proxy; the allowlist below is informational.';
        }
        const users = d.users || [];
        if (!users.length) {
          listEl.innerHTML = '<div class="var-empty">No authorized users.</div>';
          return;
        }
        listEl.innerHTML = users.map(function(u) {
          var roleCls = u.role === 'owner' ? 'role-owner' : u.role === 'merger' ? 'role-merger' : u.role === 'read-write' ? 'role-read-write' : 'role-read';
          // u.username is the raw identity key (the actual auth key / allowlist
          // match — NEVER altered here). u.display_name is an OPTIONAL cosmetic
          // name the hub resolved (see AuthorizedUserNames); absent for a user
          // who hasn't completed a login yet, or whose provider returned no
          // name claim, in which case the raw key is shown exactly as before.
          var hasName = !!(u.display_name && u.display_name !== u.username);
          var primary = hasName ? u.display_name : u.username;
          // The raw key stays reachable even when a friendly name is shown:
          // the avatar title carries it always, and a muted secondary line
          // shows it beside the name for support/debugging.
          var secondary = hasName
            ? '<span style="display:block;font-size:var(--fs-xs);color:var(--muted);word-break:break-word" title="Auth key">' + esc(u.username) + '</span>'
            : '';
          return '<div class="config-list-item var-row">' +
            accessRowAvatar(u.username, u.display_name || '', ACCESS_LIST_AVATAR_PX) +
            '<span style="flex:1;min-width:0;font-size:0.85rem" title="' + esc(u.username) + '">' + esc(primary) + secondary + '</span>' +
            '<span class="role-badge ' + roleCls + '" style="font-size:0.7rem">' + esc(u.role) + '</span>' +
            '</div>';
        }).join('');
      } catch (e) {
        // fetch() itself can reject before the lookups above ran, so re-resolve
        // here rather than trusting listEl to be set — otherwise a network failure
        // is indistinguishable from a hang.
        const el = listEl || document.getElementById('access-users-list');
        if (el) el.innerHTML = '<div class="text-muted fs-sm">Could not load authorized users.</div>';
      }
    }

    function renderGovVariables() {
      loadVariables();
      return `
        <div class="var-intro">
          Define your own <code>\${NAME}</code> substitutions for kick templates and config.
          Four types are supported: <b>static</b>, <b>env</b>, <b>script</b>, and <b>http</b>.
          <b>static</b> and <b>env</b> can be managed here; <b>script</b> and <b>http</b> (which run
          commands or fetch URLs) are seed-only — see <i>Advanced</i> below.
        </div>
        <div class="muted-xs mb-4" id="variables-status"></div>
        <div id="variables-list"><div class="var-empty">Loading variables…</div></div>
        <div class="var-section">
          <div class="var-heading">Add a variable</div>
          ${variableAddFormHtml('var', 'saveNewVariable', ['template', 'config', 'both'])}
        </div>
        <details class="var-section">
          <summary class="var-summary">Advanced — script &amp; http variables (seed config only)</summary>
          <div class="muted-xs mt-4" style="line-height:1.55">
            Two more variable types back a <code>\${NAME}</code> with a live value:
            <ul style="margin:6px 0 6px 18px;padding:var(--sp-0)">
              <li><b>script</b> — the trimmed stdout of a command (e.g. <code>git rev-parse</code>).</li>
              <li><b>http</b> — the body of an HTTP GET to an allowlisted web service.</li>
            </ul>
            These run commands / reach the network, so they are <b>off by default</b> and
            can only be enabled and defined in the <b>ConfigMap seed</b> — never the dashboard.
            <div style="background:color-mix(in srgb, var(--amber) 12%, transparent);border:1px solid color-mix(in srgb, var(--amber) 35%, transparent);border-radius:var(--r);padding:8px 10px;margin:var(--sp-4) var(--sp-0)">
              <b>Where this goes:</b> the platform <b>ConfigMap</b> that seeds <code>/etc/hive/hive.yaml</code>
              (edit it via GitOps / <code>kubectl</code> and roll the pod). It will <b>not</b> take effect if you
              put it in the dashboard-saved overlay (<code>/data/hive.yaml.dashboard</code> on the PVC) — the
              loader deliberately ignores <code>variables.security</code> and <code>script</code>/<code>http</code>
              definitions from the overlay, because that file is writable from the dashboard and enabling
              code execution there would be a security hole.
            </div>
            <b>To enable:</b>
            <ol style="margin:6px 0 6px 18px;padding:var(--sp-0)">
              <li>In the ConfigMap's <code>hive.yaml</code>, set <code>variables.security.allow_exec</code> and/or
                <code>allow_http: true</code> (and an <code>http_allowlist</code> for http).</li>
              <li>Add your <code>script</code>/<code>http</code> entries under <code>variables.defs</code>.</li>
              <li>Apply the ConfigMap and restart the hive pod. The variables then appear read-only in this
                tab, and the status line above shows <i>enabled</i>.</li>
            </ol>
            <pre style="background:var(--surface,#111);border:1px solid var(--border,#2a2a2a);border-radius:var(--r);padding:10px;overflow:auto;font-size:0.72rem;margin-top:var(--sp-4)"><code>variables:
  security:
    allow_exec: true              # gate; ConfigMap seed only
    allow_http: true
    http_allowlist: [vault.internal.example.com]
  defs:
    BUILD_SHA:
      type: script
      command: [git, rev-parse, --short, HEAD]
    DB_HOST:
      type: http
      url: "https://vault.internal.example.com/v1/config/db-host"
      headers: { Authorization: "Bearer \${HIVE_VAULT_TOKEN}" }</code></pre>
            <a class="text-accent" href="https://docs.hivecommons.dev/docs/hive/variable-substitution" target="_blank">Full documentation →</a>
          </div>
        </details>`;
    }

    // Shared "Add a variable" form for the hive-level Variables tab (prefix
    // 'var') and the per-agent editor's Variables tab (prefix 'agent-var').
    // Field ids are `${prefix}-add-*`; saveAction is the data-action the button
    // dispatches; scopes lists the allowed scope options (a per-agent variable
    // only feeds its kick prompt, so it has no 'config' scope).
    function variableAddFormHtml(prefix, saveAction, scopes) {
      const p = esc(prefix);
      const scopeOpts = scopes.map(sc => `<option value="${esc(sc)}">${esc(sc)}</option>`).join('');
      return `
          <div class="config-field-row">
            <div class="config-field"><label>Name</label><input id="${p}-add-name" placeholder="MY_VAR" class="var-upper"></div>
            <div class="config-field"><label>Type</label>
              <select id="${p}-add-type" data-change-action="onVarAddTypeChange" data-arg0="${p}">
                <option value="static">static (fixed value)</option>
                <option value="env">env (environment variable)</option>
              </select>
            </div>
            <div class="config-field"><label>Scope</label>
              <select id="${p}-add-scope">${scopeOpts}</select>
            </div>
          </div>
          <div class="config-field-row">
            <div class="config-field" id="${p}-add-value-field"><label>Value</label><input id="${p}-add-value" placeholder="production"></div>
            <div class="config-field" id="${p}-add-env-field" hidden><label>Env var name</label><input id="${p}-add-env" placeholder="HIVE_REGION"></div>
            <div class="config-field"><label>Default (optional)</label><input id="${p}-add-default" placeholder="fallback if unset"></div>
          </div>
          <button class="hv-btn config-btn btn-primary" data-action="${esc(saveAction)}">Add variable</button>`;
    }

    function onVarAddTypeChange(prefix) {
      const p = prefix || 'var';
      const t = document.getElementById(p + '-add-type').value;
      const vf = document.getElementById(p + '-add-value-field');
      const ef = document.getElementById(p + '-add-env-field');
      vf.hidden = t === 'env';
      ef.hidden = t !== 'env';
    }

    // Reads the shared add form into { name, body } for a PUT, or toasts and
    // returns null when the name is missing.
    function readVariableAddForm(prefix) {
      const name = (document.getElementById(prefix + '-add-name').value || '').trim().toUpperCase();
      const type = document.getElementById(prefix + '-add-type').value;
      const scope = document.getElementById(prefix + '-add-scope').value;
      const def = (document.getElementById(prefix + '-add-default').value || '').trim();
      if (!name) { showToast('Enter a variable name', 'error'); return null; }
      const body = { type, scope };
      if (def) body.default = def;
      if (type === 'env') body.env = (document.getElementById(prefix + '-add-env').value || '').trim() || name;
      else body.value = document.getElementById(prefix + '-add-value').value || '';
      return { name, body };
    }

    function resetVariableAddForm(prefix) {
      ['name', 'value', 'env', 'default'].forEach(f => {
        const el = document.getElementById(prefix + '-add-' + f);
        if (el) el.value = '';
      });
    }

    // One value-free variable row (name/type/scope/source) with caller-supplied
    // trailing actions; shared by the hive-level and per-agent lists.
    function variableRowHtml(v, actionsHtml) {
      return `<div class="config-list-item var-row">
          <code class="var-code">\${${esc(v.name)}}</code>
          <span class="var-meta">${esc(v.type)}</span>
          <span class="var-meta">${esc(v.scope)}</span>
          <span class="var-source" title="${esc(v.source)}">${esc(v.source)}</span>
          ${actionsHtml}
        </div>`;
    }

    async function loadVariables() {
      // Same ordering hazard as loadAuthorizedUsers(): renderGovVariables() calls
      // this before its markup is assigned into the DOM, so resolve after the await.
      let listEl = null, statusEl = null;
      try {
        const r = await fetch('/api/config/variables');
        listEl = document.getElementById('variables-list');
        statusEl = document.getElementById('variables-status');
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        if (statusEl) {
          statusEl.innerHTML = `script execution: <b>${d.exec_enabled ? 'enabled' : 'disabled'}</b> · http fetch: <b>${d.http_enabled ? 'enabled' : 'disabled'}</b> <span style="opacity:0.7">(seed-only)</span>`;
        }
        renderVariablesList(d.variables || []);
      } catch (e) {
        if (listEl) listEl.innerHTML = '<div class="text-muted fs-sm">Could not load variables.</div>';
      }
    }

    function renderVariablesList(vars) {
      const el = document.getElementById('variables-list');
      if (!el) return;
      if (vars.length === 0) {
        el.innerHTML = '<div class="var-empty">No variables defined.</div>';
        return;
      }
      el.innerHTML = vars.map(v => {
        const seedOnly = (v.type === 'script' || v.type === 'http');
        const del = seedOnly
          ? '<span class="var-badge" title="script/http variables are managed in the seed config">seed-managed</span>'
          : `<button class="hv-btn config-btn btn-danger btn-sm" data-action="deleteVariable" data-arg0="${esc(v.name)}">delete</button>`;
        return variableRowHtml(v, del);
      }).join('');
    }

    async function saveNewVariable() {
      const form = readVariableAddForm('var');
      if (!form) return;
      const name = form.name;
      try {
        const r = await fetch('/api/config/variables/' + encodeURIComponent(name), {
          method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(form.body)
        });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Failed (HTTP ' + r.status + ')'), 'error'); return; }
        showToast('Variable ${' + name + '} saved', 'success');
        resetVariableAddForm('var');
        loadVariables();
      } catch (e) { showToast('Failed to save variable', 'error'); }
    }

    async function deleteVariable(name) {
      try {
        const r = await fetch('/api/config/variables/' + encodeURIComponent(name), { method: 'DELETE' });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Failed (HTTP ' + r.status + ')'), 'error'); return; }
        showToast('Variable ${' + name + '} deleted', 'success');
        loadVariables();
      } catch (e) { showToast('Failed to delete variable', 'error'); }
    }

    // ── Per-agent editor → Variables tab (#11458) ──
    // Same model as the hive-level Variables tab above and the same shared
    // form/row helpers, backed by GET/PUT/DELETE
    // /api/config/agent/{name}/variables[/{var}]. The agent's own static/env
    // variables are editable; hive-level variables are listed read-only as
    // inherited, flagged when this agent overrides them (the agent's
    // definition wins in its kick prompt). Values are never returned.
    function renderAgentVariables() {
      loadAgentVariables();
      return `
        <div class="var-intro">
          <code>\${NAME}</code> substitutions for <b>this agent's</b> kick prompt only. An agent variable
          overrides a hive-level variable of the same name; everything else is inherited from the hive
          <i>Variables</i> tab. Only <b>static</b> and <b>env</b> variables can be set per agent.
        </div>
        <div class="var-heading">Agent variables</div>
        <div id="agent-variables-list"><div class="var-empty">Loading variables…</div></div>
        <div class="var-section">
          <div class="var-heading">Add or update an agent variable</div>
          ${variableAddFormHtml('agent-var', 'saveNewAgentVariable', ['template', 'both'])}
        </div>
        <div class="var-section">
          <div class="var-heading">Inherited from the hive (read-only)</div>
          <div id="agent-variables-inherited"></div>
        </div>`;
    }

    async function loadAgentVariables() {
      // Same ordering hazard as loadVariables(): the tab markup is assigned
      // into the DOM after this starts, so resolve the elements after the await.
      const agent = _configState.agent || '';
      let listEl = null;
      try {
        const r = await fetch('/api/config/agent/' + encodeURIComponent(agent) + '/variables');
        listEl = document.getElementById('agent-variables-list');
        if (!r.ok) throw new Error('HTTP ' + r.status);
        const d = await r.json();
        renderAgentVariablesList(d.variables || [], d.inherited || []);
      } catch (e) {
        if (listEl) listEl.innerHTML = '<div class="text-muted fs-sm">Could not load variables.</div>';
      }
    }

    function renderAgentVariablesList(vars, inherited) {
      const el = document.getElementById('agent-variables-list');
      const inhEl = document.getElementById('agent-variables-inherited');
      const empty = (msg) => `<div class="var-empty">${msg}</div>`;
      if (el) {
        el.innerHTML = vars.length === 0 ? empty('No agent variables — this agent uses the hive-level ones below.') : vars.map(v => {
          const envName = (v.type === 'env' && (v.source || '').startsWith('env:')) ? v.source.slice(4) : '';
          const actions = `<button class="hv-btn config-btn btn-sm" data-action="editAgentVariable" data-arg0="${esc(v.name)}" data-arg1="${esc(v.type)}" data-arg2="${esc(v.scope)}" data-arg3="${esc(envName)}">edit</button>
            <button class="hv-btn config-btn btn-danger btn-sm" data-action="deleteAgentVariable" data-arg0="${esc(v.name)}">delete</button>`;
          return variableRowHtml(v, actions);
        }).join('');
      }
      if (inhEl) {
        inhEl.innerHTML = inherited.length === 0 ? empty('No hive-level variables defined.') : inherited.map(v => {
          const tag = v.overridden
            ? '<span class="var-badge var-badge-warn" title="this agent defines a variable with the same name, which wins">overridden</span>'
            : '<span class="var-badge" title="edit on the hive Variables tab">inherited</span>';
          return variableRowHtml(v, tag);
        }).join('');
      }
    }

    // Prefills the add form from an existing agent variable. Values are never
    // returned by the API, so a static value has to be re-entered.
    function editAgentVariable(name, type, scope, envName) {
      const set = (f, v) => { const el = document.getElementById('agent-var-add-' + f); if (el) el.value = v; };
      set('name', name);
      set('type', type === 'env' ? 'env' : 'static');
      set('scope', scope === 'both' ? 'both' : 'template');
      set('env', envName || '');
      set('value', '');
      onVarAddTypeChange('agent-var');
      const focus = document.getElementById(type === 'env' ? 'agent-var-add-env' : 'agent-var-add-value');
      if (focus) focus.focus({ preventScroll: true });
      showToast('Editing ${' + name + '} — the current value is not shown; enter the new one', 'info');
    }

    async function saveNewAgentVariable() {
      const agent = _configState.agent || '';
      const form = readVariableAddForm('agent-var');
      if (!form) return;
      const name = form.name;
      try {
        const r = await fetch('/api/config/agent/' + encodeURIComponent(agent) + '/variables/' + encodeURIComponent(name), {
          method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(form.body)
        });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Failed (HTTP ' + r.status + ')'), 'error'); return; }
        showToast('Variable ${' + name + '} saved for ' + agent, 'success');
        resetVariableAddForm('agent-var');
        loadAgentVariables();
      } catch (e) { showToast('Failed to save variable', 'error'); }
    }

    async function deleteAgentVariable(name) {
      const agent = _configState.agent || '';
      try {
        const r = await fetch('/api/config/agent/' + encodeURIComponent(agent) + '/variables/' + encodeURIComponent(name), { method: 'DELETE' });
        const d = await r.json().catch(() => ({}));
        if (!r.ok) { showToast(d.error || ('Failed (HTTP ' + r.status + ')'), 'error'); return; }
        showToast('Variable ${' + name + '} deleted from ' + agent, 'success');
        loadAgentVariables();
      } catch (e) { showToast('Failed to delete variable', 'error'); }
    }

    // ---- Model Gateways manager ----------------------------------------
    // Manages MULTIPLE named, OpenAI-compatible model gateways (OpenRouter,
    // a LiteLLM proxy, vLLM, llm-d, custom). Self-contained CRUD: it fetches
    // /api/config/governor/gateways, and List/Test/Delete/Save go straight to
    // the gateway endpoints (not the generic dirty/saveConfig flow). A
    // legacy-only hive shows its synthesized "litellm" gateway as one row.

    // Preset endpoint + label per gateway kind. Blank endpoint means the user
    // fills it (self-hosted / custom). OpenRouter has a well-known base URL.
    const GATEWAY_PRESETS = [
      { kind: 'openrouter', label: 'OpenRouter', endpoint: 'https://openrouter.ai/api/v1' },
      { kind: 'groq',       label: 'Groq',       endpoint: 'https://api.groq.com/openai/v1' },
      { kind: 'litellm',    label: 'LiteLLM',    endpoint: '' },
      { kind: 'vllm',       label: 'vLLM',       endpoint: '' },
      { kind: 'llm-d',      label: 'llm-d',      endpoint: '' },
      // watsonx: the OpenAI-compatible model-gateway base. hive appends
      // /v1/models and /v1/chat/completions to reach .../ml/gateway/v1/...
      // Replace <region> with your watsonx region (us-south, eu-de, jp-tok, …).
      { kind: 'watsonx',    label: 'watsonx',    endpoint: 'https://us-south.ml.cloud.ibm.com/ml/gateway' },
      { kind: 'custom',     label: 'Custom',     endpoint: '' },
    ];

    // Human-facing badge label + accent color per kind.
    const GATEWAY_KIND_META = {
      openrouter: { label: 'OpenRouter', color: 'var(--cyan)' },
      groq:       { label: 'Groq',       color: 'var(--orange, #fb923c)' },
      litellm:    { label: 'LiteLLM',    color: 'var(--accent)' },
      vllm:       { label: 'vLLM',       color: 'var(--green)' },
      'llm-d':    { label: 'llm-d',      color: 'var(--purple, #a78bfa)' },
      watsonx:    { label: 'watsonx',    color: 'var(--blue, #3b82f6)' },
      custom:     { label: 'Custom',     color: 'var(--muted)' },
    };

    // Sentinel for the "type a custom id" option in the gateway Default Model
    // select — cannot collide with a real model id.
    const GATEWAY_CUSTOM_MODEL_SENTINEL = '__custom__';

    // In-memory list of gateways currently rendered (from the last fetch), and
    // the models discovered for the add/edit form's endpoint+key.
    let _gateways = [];
    let _gatewayFormModels = [];
    // Catalog details (prices, context) and curated suggestions the discover
    // probe returns for OpenRouter gateways; empty for other kinds.
    let _gatewayFormModelInfo = [];
    let _gatewayFormSuggested = [];
    const _gatewayProbeResults = {};
    // Set by maybeOpenMethodConfig when a method switch jumps the user here to
    // configure a missing gateway; consumed once by loadGateways to auto-open a
    // preset add-form. null when the tab was opened normally.
    let _pendingGatewayPresetKind = null;

    function gatewayKindMeta(kind) {
      return GATEWAY_KIND_META[kind] || GATEWAY_KIND_META.custom;
    }

    // ---- Forge App tab -----------------------------------------------------
    // Inventory of every forge App credential this spoke holds: the active
    // github config plus every per-app-id key file on the PVC. Fingerprints
    // and paths ONLY — private key material never reaches this page. Only the
    // config whose forge matches the forge this hive's repos live on is
    // editable; everything else renders read-only.
    function renderGovForgeApp() {
      return `
        <div style="font-size:var(--fs-base);color:var(--muted);margin-bottom:14px">
          Every forge App credential this hive holds. A forge is a code host, such as github.com.
          An App is a bot account the forge issues with its own key. The active config is editable
          only when its forge is the one this hive's repos live on. Everything else is read-only.
          Private keys appear as fingerprints — key material never leaves the hive.
        </div>
        <div id="forge-app-host"><div style="color:var(--muted);font-size:0.8rem">Loading forge Apps…</div></div>
        ${renderGovWebhooksSection()}`;
    }

    async function loadForgeApps() {
      const host = document.getElementById('forge-app-host');
      try {
        const res = await fetch('/api/config/github/forge-apps');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        renderForgeApps(await res.json());
      } catch (e) {
        if (host) host.innerHTML = `<div style="color:var(--red);font-size:0.8rem">Failed to load forge Apps: ${esc(e.message)}</div>`;
      }
    }

    /* GitHub PAT rotation (#19633): a masked, write-only field over the
       owner-only /api/github-token routes. The token is typed into a password
       input, sent once and cleared; the page only ever learns the fingerprint,
       the login and when the hive last verified it. A GitHub App hive has no
       PAT to rotate, so the panel is not drawn. Built from DOM nodes and
       textContent so nothing from the server is parsed as markup. */
    async function loadGitHubTokenPanel() {
      const host = document.getElementById('forge-pat-host');
      if (!host) return;
      try {
        const res = await fetch('/api/github-token', { headers: _inceptionAuthHeaders() });
        if (res.status === 403) {
          /* Not the owner, or the owner proof is missing: say so instead of
             leaving a silent gap, with the server's reason when it gives one. */
          host.textContent = '';
          host.appendChild(referenceRepoNode('div', 'fs-sm text-muted cfg-github-token-denied', githubTokenForbiddenText(await saveErrorMessage(res))));
          return;
        }
        if (!res.ok) throw new Error(await saveErrorMessage(res));
        renderGitHubTokenPanel(host, await res.json(), loadGitHubTokenPanel);
      } catch (e) {
        host.textContent = '';
        host.appendChild(referenceRepoNode('div', 'fs-sm text-danger', 'Failed to load the GitHub token status: ' + e.message));
      }
    }

    /* The 403 wording for the PAT panel: who may rotate the token, then the
       server's own reason (saveErrorMessage falls back to read-only advice). */
    function githubTokenForbiddenText(reason) {
      return 'Only the hive owner can view or rotate the GitHub token.' + (reason ? ' ' + reason : '');
    }

    function renderGitHubTokenPanel(host, st, onDone) {
      host.textContent = '';
      if (!st || st.mode === 'app') return; /* App mode: the credential is the App key */
      const card = referenceRepoNode('div', 'card-inset mt-5 cfg-github-token');
      card.appendChild(referenceRepoNode('div', 'settings-subsection-title', 'Personal access token'));
      const state = referenceRepoNode('div', 'fs-sm cfg-github-token-state');
      if (st.configured) {
        let line = 'In use: fingerprint ' + st.fingerprint;
        if (st.login) line += ', signed in as ' + st.login;
        line += st.verified_at ? ', last verified ' + formatDashboardDateTime(st.verified_at) : ', not verified since this hive started';
        state.textContent = line;
      } else {
        state.className += ' text-muted';
        state.textContent = 'No personal access token is configured.';
      }
      card.appendChild(state);
      const row = referenceRepoNode('div', 'config-list-item cfg-github-token-row');
      const input = referenceRepoNode('input', 'cfg-github-token-input');
      input.type = 'password';
      /* off, not new-password: a password manager should neither offer to
         generate a value here nor save the PAT. */
      input.autocomplete = 'off';
      input.setAttribute('data-1p-ignore', 'true');
      input.setAttribute('data-lpignore', 'true');
      input.placeholder = 'New personal access token';
      input.setAttribute('aria-label', 'New GitHub personal access token');
      const btn = referenceRepoNode('button', 'hv-btn btn-primary btn-sm', 'Verify and save');
      btn.title = 'Check the token against GitHub, then replace the current one without a restart.';
      const status = referenceRepoNode('div', 'fs-sm cfg-github-token-status text-muted');
      const setStatus = (msg, cls) => { status.textContent = msg; status.className = 'fs-sm cfg-github-token-status ' + (cls || 'text-muted'); };
      btn.addEventListener('click', async () => {
        const token = (input.value || '').trim();
        if (!token) { setStatus('Enter the new token first.', 'text-danger'); return; }
        btn.disabled = true;
        setStatus('Verifying with GitHub…');
        try {
          /* redirect: 'error' so no 3xx can carry the token to another URL. */
          const res = await fetch('/api/github-token', { method: 'PUT', headers: _inceptionAuthHeaders(), body: JSON.stringify({ token: token }), redirect: 'error' });
          if (!res.ok) {
            /* 422 token refused, 429 cooling down after a refusal, 409 on an App-mode install:
               the server's reason is shown and the current token stays. A 403 says who may
               rotate it before the reason. */
            const reason = await saveErrorMessage(res);
            throw new Error(res.status === 403 ? githubTokenForbiddenText(reason) : reason);
          }
          const d = await res.json();
          input.value = '';
          showToast('GitHub token rotated' + (d.login ? ' (signed in as ' + d.login + ')' : '') + (d.sealed === false ? '; stored as plaintext because no keystore is available' : ''), 'success');
          onDone();
        } catch (e) {
          btn.disabled = false;
          setStatus(e.message, 'text-danger');
        }
      });
      row.appendChild(input);
      row.appendChild(btn);
      card.appendChild(row);
      card.appendChild(status);
      card.appendChild(referenceRepoNode('div', 'config-help',
        'Write-only: the token is never shown again. It is verified against the configured API URL before it replaces the current one. The check signs in and reads every project repo with the scopes this hive needs. The current token keeps working if the check fails. Applies without a restart and is recorded in the audit log by fingerprint. Scripted rotation: hivectl github token set --stdin.'));
      host.appendChild(card);
    }

    function forgeAppRow(label, valueHtml) {
      return `<div style="display:flex;gap:10px;font-size:0.78rem;padding:3px 0"><span style="min-width:140px;color:var(--muted);flex-shrink:0">${esc(label)}</span><span style="word-break:break-all">${valueHtml}</span></div>`;
    }

    function renderForgeApps(data) {
      const host = document.getElementById('forge-app-host');
      if (!host) return;
      const a = data.active || {};
      // The classified auth state is a debugging surface: show the wire token
      // verbatim (not-installed / wrong-installation / key-invalid / ...).
      const stateHtml = a.auth_state
        ? `<code style="font-size:0.74rem;padding:1px 6px;border:1px solid ${a.auth_state === 'ok' ? 'var(--green)' : 'var(--yellow)'};border-radius:var(--r)">${esc(a.auth_state)}</code>`
        : '<span class="text-muted">— (not classified)</span>';
      const editBadge = a.editable
        ? '<span style="font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:10px;border:1px solid var(--green);color:var(--green)">editable</span>'
        : `<span style="font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:10px;border:1px solid var(--border);color:var(--muted)">read-only — repos are on ${esc(data.repos_forge || 'github.com')}</span>`;
      let html = `
        <div style="border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:var(--sp-5);background:var(--surface)">
          <div style="display:flex;align-items:center;gap:10px;margin-bottom:var(--sp-4);flex-wrap:wrap">
            <span style="font-weight:600;font-size:0.9rem">Active config — ${esc(a.forge || 'github.com')}</span>
            ${editBadge}
          </div>
          ${forgeAppRow('App ID', esc(String(a.app_id || 0)))}
          ${forgeAppRow('App slug', esc(a.app_slug || '—'))}
          ${forgeAppRow('API URL', esc(a.api_url || '—'))}
          ${forgeAppRow('Base URL', esc(a.base_url || '—'))}
          ${forgeAppRow('Installation ID', esc(String(a.installation_id || 0)))}
          ${forgeAppRow('Key file', esc(a.key_file || '—'))}
          ${forgeAppRow('Key fingerprint', a.key_fingerprint ? '<code style="font-size:0.74rem">' + esc(a.key_fingerprint) + '</code>' : '<span class="text-muted">— (no usable key)</span>')}
          ${forgeAppRow('Auth state', stateHtml)}
          ${forgeAppActions(a)}
          ${a.editable ? forgeAppEditForm(a) : ''}
        </div>`;
      html += '<div style="font-weight:600;font-size:0.85rem;margin:14px 0 6px">Per-app-id keys on disk</div>';
      const keys = data.held_keys || [];
      if (!keys.length) {
        html += '<div style="color:var(--muted);font-size:0.78rem">No per-app-id key files held on this hive.</div>';
      } else {
        html += keys.map(k => `
          <div style="border:1px solid var(--border);border-radius:8px;padding:var(--sp-4) var(--sp-5);margin-bottom:var(--sp-3);font-size:0.76rem;background:var(--surface)">
            <div style="display:flex;gap:10px;align-items:center;flex-wrap:wrap">
              <span style="font-weight:600">App ${esc(k.app_id)}</span>
              <span style="font-size:0.66rem;font-weight:600;padding:1px 7px;border-radius:10px;border:1px solid var(--border);color:var(--muted)">read-only</span>
            </div>
            <div style="color:var(--muted);word-break:break-all;margin-top:var(--sp-2)">${esc(k.path)}</div>
            <div class="mt-1">fingerprint: <code style="font-size:0.72rem">${esc(k.fingerprint)}</code></div>
          </div>`).join('');
      }
      html += renderForgeGitHubSettings(data.settings || {});
      html += '<div id="forge-pat-host"></div>';
      host.innerHTML = html;
      loadGitHubTokenPanel();
    }

    // renderForgeGitHubSettings shows the rest of the github: block. Identity
    // keys and the token are display-only: they decide which forge and
    // credentials the hive authenticates with, so they come from hub
    // provisioning (or hive.yaml on a standalone hive). The token is never
    // sent to the browser, only whether one is set.
    let _forgeGitHubSettings = {};
    function renderForgeGitHubSettings(st) {
      _forgeGitHubSettings = st;
      const d = st.defaults || {};
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const managedNote = st.hub_managed
        ? 'managed by the hub — change it from the hub dashboard'
        : 'set in hive.yaml; requires restart';
      const roRow = (label, path, valueHtml) => `<div class="config-field"><label>${esc(label)} ${yamlHint(path)}</label><div class="fs-sm break-all">${valueHtml} <span class="text-muted">— ${esc(managedNote)}</span></div></div>`;
      const shown = v => v ? '<code>' + esc(String(v)) + '</code>' : '<span class="text-muted">unset</span>';
      const num = (key, label, path, placeholder, help, restart, mark) => `
          <div class="config-field">
            <label for="forge-gh-${key}">${esc(label)} ${yamlHint(path)} ${mark}</label>
            <input id="forge-gh-${key}" type="number" min="0" step="1" value="${st[key] ? esc(String(st[key])) : ''}" placeholder="${esc(String(placeholder))}" ${owner ? '' : 'disabled'}>
            <div class="config-help">${help}${restart ? ' Requires restart.' : ' Applies without a restart.'}</div>
          </div>`;
      // agents.github_api_hourly_cap sits here beside the agent reserve floor
      // but differs from the num() fields: blank means the default (the key
      // is removed) and 0 is a real value, no cap.
      const capKey = 'agent_github_api_hourly_cap';
      const capDefault = d.agent_github_api_hourly_cap || 300;
      const fleetCapField = `
          <div class="config-field">
            <label for="forge-gh-${capKey}">Agent GitHub API hourly cap ${yamlHint('agents.github_api_hourly_cap')} ${settingHelpMark('operator-reference/runtime-and-quota', 'github-api-quota', 'Agent GitHub API hourly cap', 'How many charged GitHub API responses each agent may receive through the API proxy in a sliding hour. Past the cap the proxy answers 429. 0 removes the cap; blank uses the default. An agent with its own value on its General tab keeps it. Replicas and review heads use their base agent’s value. Every agent draws on the one hourly bucket of the App installation. A higher cap lets agents spend more of it. The agent reserve floor still refuses agent reads when that bucket runs low.')}</label>
            <input id="forge-gh-${capKey}" type="number" min="0" step="1" value="${st.agent_github_api_hourly_cap_set ? esc(String(st[capKey])) : ''}" placeholder="${esc(String(capDefault))}" ${owner ? '' : 'disabled'}>
            <div class="config-help">Charged GitHub API calls each agent may make through the proxy per sliding hour. 0 = no cap; blank = default (${esc(String(capDefault))}). Applies without a restart.</div>
          </div>`;
      const toggle = (key, label, path, help, restart, mark) => `
          <div class="config-toggle mt-3">
            <div id="forge-gh-${key}" class="config-toggle-switch ${st[key] ? 'on' : ''} ${owner ? '' : 'disabled'}" data-action="${owner ? 'forgeGitHubToggle' : ''}" data-arg-types="t" role="switch" aria-checked="${st[key] ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">${esc(label)} ${yamlHint(path)} ${mark} <span class="text-muted">— ${help}${restart ? ' Requires restart.' : ' Applies without a restart.'}</span></span>
          </div>`;
      return `
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Connection identity</div>
          ${roRow('Forge', 'github.forge', shown(st.forge))}
          ${roRow('API URL', 'github.api_url', shown(st.api_url))}
          ${roRow('Docs org installation ID', 'github.docs_installation_id', shown(st.docs_installation_id))}
          ${roRow('Login OAuth client ID', 'github.oauth_client_id', shown(st.oauth_client_id))}
          ${roRow('Personal access token', 'github.token', st.token_set ? '<span>set (hidden)</span>' : '<span class="text-muted">not set</span>')}
          <div class="config-help">The App private key path is <code>github.key_file</code>, edited above. An empty forge or API URL is derived from the App config.</div>
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">API quota, PR scans and authorship</div>
          <div class="config-field-row">
            ${num('api_reserve', 'API reserve', 'github.api_reserve', 800, 'Remaining core REST quota below which Hive skips optional sweeps (conserve mode). 0 uses the default (800).', true, settingHelpMark('operator-reference/sweeps-and-operations', 'github-api-budget-governor', 'API reserve', 'Below this many remaining core REST calls the governor enters conserve mode. The governor is the policy engine that paces the hive\'s work. In conserve mode, optional sweeps are skipped and the eval interval is multiplied. 0 restores the default (800).'))}
            ${num('api_critical', 'API critical floor', 'github.api_critical', 250, 'Lower floor where Hive enters critical mode and stretches the eval interval further. Must be below the reserve. 0 uses the default (250).', true, settingHelpMark('operator-reference/sweeps-and-operations', 'github-api-budget-governor', 'API critical floor', 'Below this many remaining calls the governor also sheds unstick steps and stretches the eval interval 4x. Must stay below the reserve; 0 restores the default (250).'))}
            ${num('agent_reserve_floor', 'Agent reserve floor', 'github.agent_reserve_floor', d.agent_reserve_floor || 400, 'Agent reads through the API proxy get a 429 once the shared core bucket drops below this. Daemon merge and scan work is never starved.', true, settingHelpMark('operator-reference/runtime-and-quota', 'github-api-quota', 'Agent reserve floor', 'Protects the shared core bucket from agent traffic. Once the rate-limit reading drops below the floor, agent reads through the API proxy get a 429. The refusal lasts until the bucket recovers. 0 uses the default.'))}
          </div>
          <div class="config-field-row">
            ${fleetCapField}
          </div>
          <div class="config-field-row">
            ${num('pr_detail_ttl_s', 'PR detail cache TTL (seconds)', 'github.pr_detail_ttl_s', d.pr_detail_ttl_s || 1800, 'Reuses a PR detail response while the head SHA and updated_at are unchanged. 0 uses the default.', false, settingHelpMark('operator-reference/README', 'notable-fields', 'PR detail cache TTL', 'How long a GET /pulls/{number} detail response is reused. The reuse holds while the cheap PR list still reports the same head SHA and updated_at. It also needs GitHub to have resolved mergeable_state. 0 uses the default.'))}
            ${num('graphql_pr_batch_page_size', 'GraphQL PR batch page size', 'github.graphql_pr_batch_page_size', d.graphql_pr_batch_page_size || 50, 'Page size for the batched pullRequests query, 1–100. 0 uses the default.', false, settingHelpMark('operator-reference/README', 'notable-fields', 'GraphQL PR batch page size', 'Page size for the GraphQL pullRequests(first:) batch query. Values above GitHub&#39;s maximum of 100 are rejected; 0 uses the default.'))}
          </div>
          <div class="config-field-row">
            ${num('etag_cache_max_mb', 'ETag cache size (MB)', 'github.etag_cache_max_mb', d.etag_cache_max_mb || 128, 'Memory for remembered GitHub responses so repeat GETs can be answered by a free 304. Bodies are gzip-compressed (about 7× effective). A cache that fills within hours evicts bodies other pollers are about to revalidate. Charged fetches then climb; raise the size. 0 uses the default (128); up to 2048.', false, settingHelpMark('operator-reference/README', 'notable-fields', 'ETag cache size (MB)', 'Upper bound on the gzip-compressed bodies the GitHub conditional-request cache keeps in memory. Each remembered body lets the next GET of the same resource be answered 304 Not Modified. GitHub does not charge a 304. Watch the fill level under Debug → GitHub API budget. At the cap, evictions turn free revalidations back into charged fetches. 0 restores the default (128 MB). The maximum is 2048. HIVE_GITHUB_ETAG_CACHE_MAX_MB overrides the file.'))}
            ${num('etag_cache_max_entries', 'ETag cache entries', 'github.etag_cache_max_entries', d.etag_cache_max_entries || 8192, 'Maximum number of remembered responses regardless of size. 0 uses the default (8192).', false, settingHelpMark('operator-reference/README', 'notable-fields', 'ETag cache entries', 'How many GitHub responses the conditional-request cache holds at most, whatever their size. A multi-repo hive with many small list pages can hit this before the MB bound. 0 restores the default (8192). HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES overrides the file.'))}
          </div>
          ${toggle('graphql_pr_batch', 'Batch open-PR scans with GraphQL', 'github.graphql_pr_batch', 'one paginated query per repo instead of per-PR detail and check-run reads.', false, settingHelpMark('operator-reference/README', 'notable-fields', 'Batch open-PR scans with GraphQL', 'On by default. One paginated GraphQL query per repository scan fills the PR detail and CI rollup caches. It replaces most per-PR detail and check-run reads. Off returns to the REST-only scan path.'))}
          ${toggle('app_authored_prs', 'Author agent PRs as the App bot', 'github.app_authored_prs', 'agents open PRs and commit as &lt;slug&gt;[bot] with the App installation token when project.ai_author is empty.', true, settingHelpMark('github-app-setup', '', 'Author agent PRs as the App bot', 'With a GitHub App installed, agents open PRs and commit as &lt;slug&gt;[bot]. They use the App installation token whenever project.ai_author is empty. PR authorship is then the App, not a personal account.'))}
          ${toggle('app_signed_commits', 'Re-author agent PRs as GitHub-signed commits', 'github.app_signed_commits', 'needed when a base branch requires signed commits; rewrites the agent branch before the PR opens.', false, settingHelpMark('github-app-setup', 'signed-commits-on-agent-prs-app_signed_commits', 'Re-author agent PRs as GitHub-signed commits', 'Opt-in; needs an installed App. Before a PR opens, the watcher squashes the agent branch into one commit. The commit is created through the GraphQL createCommitOnBranch mutation. GitHub signs it and shows it as Verified, so a required_signatures ruleset accepts it. Unsigned follow-up commits are reconciled the same way.'))}
          ${owner ? '<button class="hv-btn btn-primary mt-4" id="forge-gh-save-btn" data-action="saveForgeGitHubSettings">Save</button>' : '<div class="config-help mt-3">Owner role required to change these settings.</div>'}
        </div>`;
    }

    function forgeGitHubToggle(el) {
      if (!el || el.classList.contains('disabled')) return;
      const on = el.classList.toggle('on');
      el.setAttribute('aria-checked', on ? 'true' : 'false');
    }

    async function saveForgeGitHubSettings() {
      const st = _forgeGitHubSettings || {};
      const body = {};
      for (const key of ['api_reserve', 'api_critical', 'agent_reserve_floor', 'pr_detail_ttl_s', 'graphql_pr_batch_page_size', 'etag_cache_max_mb', 'etag_cache_max_entries']) {
        const el = document.getElementById('forge-gh-' + key);
        if (!el) continue;
        const raw = (el.value || '').trim();
        const v = raw === '' ? 0 : parseInt(raw, 10);
        if (isNaN(v) || v < 0) { showToast(key + ' must be a non-negative number', 'error'); return; }
        if (v !== (st[key] || 0)) body[key] = v;
      }
      // Blank removes agents.github_api_hourly_cap (null), so the default
      // applies; a number sets it, 0 included (no cap).
      const capEl = document.getElementById('forge-gh-agent_github_api_hourly_cap');
      if (capEl) {
        const raw = (capEl.value || '').trim();
        const wasSet = st.agent_github_api_hourly_cap_set === true;
        if (raw === '') {
          if (wasSet) body.agent_github_api_hourly_cap = null;
        } else {
          const v = Number(raw);
          if (!Number.isInteger(v) || v < 0) { showToast('Agent GitHub API hourly cap must be a whole number of at least 0, or blank for the default', 'error'); return; }
          if (!wasSet || v !== st.agent_github_api_hourly_cap) body.agent_github_api_hourly_cap = v;
        }
      }
      for (const key of ['graphql_pr_batch', 'app_authored_prs', 'app_signed_commits']) {
        const el = document.getElementById('forge-gh-' + key);
        if (!el) continue;
        const on = el.classList.contains('on');
        if (on !== !!st[key]) body[key] = on;
      }
      if (!Object.keys(body).length) { showToast('Nothing to save', 'error'); return; }
      const btn = document.getElementById('forge-gh-save-btn');
      if (btn) { btn.disabled = true; btn.textContent = 'Saving…'; }
      try {
        const res = await fetch('/api/config/github', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        const restart = ['api_reserve', 'api_critical', 'agent_reserve_floor', 'app_authored_prs'].some(k => k in body);
        showToast(restart ? 'GitHub settings saved — restart the hive to apply the quota floors or authorship change' : 'GitHub settings saved', 'success');
        loadForgeApps();
      } catch (e) {
        showToast('Save failed: ' + e.message, 'error');
      } finally {
        if (btn) { btn.disabled = false; btn.textContent = 'Save'; }
      }
    }

    // forgeAppNeedsInstall: PRIMARY rule, checked FIRST and sufficient BY
    // ITSELF — a real App (app_id set) with no installation_id needs
    // installing, full stop. No auth-state classification or recheck is
    // required before offering the link: a blank id after a "Reset Forge App"
    // must light the install affordance immediately on page load. The
    // classified states are an ADDITIONAL trigger for the case where an id
    // exists but names the wrong (or a vanished) installation.
    function forgeAppNeedsInstall(a) {
      if (a.app_id && !a.installation_id) return true;
      return a.auth_state === GH_APP_STATE_NOT_INSTALLED
        || a.auth_state === GH_APP_STATE_WRONG_INSTALLATION;
    }

    // forgeAppActions renders the install/settings affordance under the
    // Active config table, so the tab is never a dead end. The URL is the
    // SERVER-built install_url (config.AppInstallURL(), the same builder the
    // install banner uses) — the tab must never compose its own URL scheme.
    // When an installation is present and nothing is classified as broken, a
    // subtle "View App settings" link renders instead (GitHub redirects the
    // installations/new page to the App's settings when already installed —
    // the same behavior the banner's View App Settings action relies on).
    function forgeAppActions(a) {
      const hostLabel = esc(String(a.base_url || 'https://github.com').replace(/^https?:\/\//, ''));
      const recheckBtn = '<button class="hv-btn btn-primary btn-sm" type="button" data-action="forgeAppRecheck" data-arg-types="t">Re-check</button>';
      if (forgeAppNeedsInstall(a)) {
        if (a.install_url) {
          return `<div id="forge-app-actions" style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;border-top:1px solid var(--border);margin-top:10px;padding-top:10px">
              <a href="${esc(a.install_url)}" target="_blank" rel="noopener noreferrer" style="display:inline-block;padding:7px 16px;border:none;border-radius:var(--r);background:var(--cyan);color:var(--bg);font-weight:600;font-size:0.8rem;text-decoration:none">Install GitHub App on ${hostLabel}</a>
              ${recheckBtn}
              <span class="muted-xs">No installation is linked${a.installation_id ? '' : ' (Installation ID is 0)'} — install the App, then Re-check.</span>
            </div>`;
        }
        return `<div id="forge-app-actions" style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;border-top:1px solid var(--border);margin-top:10px;padding-top:10px">
            <span style="font-size:0.76rem;color:var(--yellow)">The GitHub App is not installed, and no install link can be built. The App slug for ${hostLabel} is not configured. Ask your hub operator to set github.app_slug for this cluster.</span>
            ${recheckBtn}
          </div>`;
      }
      if (a.install_url && a.installation_id) {
        return `<div id="forge-app-actions" style="border-top:1px solid var(--border);margin-top:10px;padding-top:10px">
            <a href="${esc(a.install_url)}" target="_blank" rel="noopener noreferrer" class="muted-xs" style="text-decoration:underline">View App settings on ${hostLabel}</a>
          </div>`;
      }
      return '';
    }

    // forgeAppRecheck reuses the banner's recheck endpoint, then re-renders
    // the tab from server truth (auth_state/installation_id may have moved).
    async function forgeAppRecheck(btn) {
      if (btn) { btn.disabled = true; btn.textContent = 'Checking…'; }
      try {
        await fetch('/api/github-app/recheck', { method: 'POST' });
      } catch (e) { /* the reload below reports current truth either way */ }
      loadForgeApps();
    }

    function forgeAppEditForm(a) {
      const inputStyle = 'width:100%;padding:var(--sp-3) var(--sp-4);border:1px solid var(--border);border-radius:var(--r);background:var(--bg);color:var(--fg);font-size:0.78rem;box-sizing:border-box';
      return `
        <div style="border-top:1px solid var(--border);margin-top:10px;padding-top:10px">
          <div style="font-size:0.78rem;font-weight:600;margin-bottom:var(--sp-4)">Edit active config</div>
          <div style="display:grid;grid-template-columns:1fr 1fr;gap:var(--sp-4);margin-bottom:var(--sp-4)">
            <label class="muted-xs">App ID<input id="forge-app-appid" type="number" value="${esc(String(a.app_id || ''))}" style="${inputStyle}"></label>
            <label class="muted-xs">Installation ID<input id="forge-app-instid" type="number" value="${esc(String(a.installation_id || ''))}" style="${inputStyle}"></label>
          </div>
          <label class="muted-xs">Key file path ${yamlHint('github.key_file')}<input id="forge-app-keyfile" type="text" value="${esc(a.key_file || '')}" style="${inputStyle};margin-bottom:var(--sp-4)"></label>
          <label class="muted-xs">Private key (PEM — write-only, replaces the key file; never displayed back)<textarea id="forge-app-pem" rows="3" placeholder="-----BEGIN RSA PRIVATE KEY----- (leave empty to keep the current key)" style="${inputStyle};font-family:monospace;margin-bottom:var(--sp-4)"></textarea></label>
          <button class="hv-btn btn-primary" id="forge-app-save-btn" data-action="saveForgeApp">Save</button>
        </div>`;
    }

    async function saveForgeApp() {
      const btn = document.getElementById('forge-app-save-btn');
      const numVal = id => {
        const el = document.getElementById(id);
        const v = (el && el.value || '').trim();
        return v === '' ? null : parseInt(v, 10);
      };
      const appId = numVal('forge-app-appid');
      const instId = numVal('forge-app-instid');
      const keyFileEl = document.getElementById('forge-app-keyfile');
      const pemEl = document.getElementById('forge-app-pem');
      const keyFile = (keyFileEl && keyFileEl.value || '').trim();
      const pem = (pemEl && pemEl.value || '').trim();
      const body = {};
      if (appId !== null) {
        if (isNaN(appId) || appId <= 0) { showToast('App ID must be a positive number', 'error'); return; }
        body.app_id = appId;
      }
      if (instId !== null) {
        if (isNaN(instId) || instId < 0) { showToast('Installation ID must be a non-negative number', 'error'); return; }
        body.installation_id = instId;
      }
      if (keyFile) body.key_file = keyFile;
      if (pem) body.private_key = pem;
      if (!Object.keys(body).length) { showToast('Nothing to save', 'error'); return; }
      if (btn) { btn.disabled = true; btn.textContent = 'Saving…'; }
      try {
        // The existing config-github handler: persists, then live-reinits the
        // GitHub client when the config becomes usable.
        const res = await fetch('/api/config/github', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast(data.reinit === 'ok' ? 'Forge App config saved and reconnected' : 'Forge App config saved', 'success');
        loadForgeApps();
      } catch (e) {
        showToast('Save failed: ' + e.message, 'error');
      } finally {
        if (btn) { btn.disabled = false; btn.textContent = 'Save'; }
      }
    }

    let _smartClassifierStatus = null;

    function renderGovSmartClassifier(c) {
      const jev = c.jev || {};
      const backend = (c.backend || 'keywords').toLowerCase();
      const decisions = Array.isArray(jev.decisions) && jev.decisions.length ? jev.decisions : ['lane', 'tier', 'triage'];
      const hasKey = _smartClassifierStatus && _smartClassifierStatus.key_source && _smartClassifierStatus.key_source !== 'none';
      const disabledJev = hasKey ? '' : ' disabled';
      const hint = hasKey ? 'Ready to save Jev as the backend.' : 'Connect OpenRouter or set JEV_API_KEY before enabling Jev.';
      const checked = (d) => decisions.includes(d) ? ' checked' : '';
      return `
        <div id="smart-classifier-section" class="smart-classifier-section">
          <div class="smart-classifier-card">
            <h3>Smart classifier (Jev)</h3>
            <p class="smart-classifier-copy">Jev never changes routing. It watches, measures how often the keyword rules disagree, and suggests rule updates you can approve. It compares lane routing, the tier/model family (haiku, sonnet, opus), and triage urgency. Estimated cost is about $0.00002 per issue, billed on input tokens only.</p>
            <div class="smart-classifier-checklist">
              <div class="smart-classifier-check">
                <span>OpenRouter connected with an API key</span>
                <span id="smart-classifier-openrouter-status" class="smart-classifier-status">checking…</span>
              </div>
              <div class="smart-classifier-check">
                <span>JEV_API_KEY environment key</span>
                <span id="smart-classifier-env-status" class="smart-classifier-status">checking…</span>
              </div>
            </div>
            <div class="smart-classifier-actions">
              <button id="smart-classifier-connect-openrouter" class="hv-btn btn-primary" data-action="openOpenRouterFund">Connect OpenRouter</button>
              <span id="smart-classifier-readiness-hint" class="smart-classifier-hint">${esc(hint)}</span>
            </div>
            <div id="openrouter-fund-host"></div>
          </div>

          <div class="smart-classifier-card">
            <h3>Controls</h3>
            <div class="config-field-row">
              <div class="config-field">
                <label for="smart-classifier-backend">Backend</label>
                <select id="smart-classifier-backend" data-change-action="smartClassifierBackendChanged" data-arg-types="v">
                  <option value="keywords"${backend === 'keywords' ? ' selected' : ''}>Keywords</option>
                  <option value="jev"${backend === 'jev' ? ' selected' : ''}${disabledJev}>Jev</option>
                </select>
                <div id="smart-classifier-backend-hint" class="smart-classifier-hint">${esc(hint)}</div>
              </div>
              <div class="config-field">
                <label for="smart-classifier-min-confidence">Min confidence</label>
                <input id="smart-classifier-min-confidence" type="number" min="0" max="1" step="0.01" value="${Number(jev.minConfidence || 0.8)}" data-change-action="markDirty" data-arg0="classifier" data-arg1="minConfidence" data-arg-types="s,s,N">
              </div>
            </div>
            <div class="config-field">
              <label>Decisions</label>
              <div class="smart-classifier-decisions">
                <label><input id="smart-classifier-decision-lane" type="checkbox"${checked('lane')} data-change-action="smartClassifierDecisionChanged"> Lane</label>
                <label><input id="smart-classifier-decision-tier" type="checkbox"${checked('tier')} data-change-action="smartClassifierDecisionChanged"> Tier</label>
                <label><input id="smart-classifier-decision-triage" type="checkbox"${checked('triage')} data-change-action="smartClassifierDecisionChanged"> Triage</label>
              </div>
            </div>
          </div>

          <div class="smart-classifier-card">
            <h3>Advisory stats</h3>
            <p class="smart-classifier-copy">Agreement counters compare Jev with deterministic keywords; fallback counts low-confidence, missing-key, timeout, and error fallbacks.</p>
            <div id="smart-classifier-stats" class="smart-classifier-stats">
              <div class="smart-classifier-stat"><strong>Loading…</strong><span>classifier stats</span></div>
            </div>
            <div id="smart-classifier-disagreements" class="smart-classifier-list"></div>
            <div id="smart-classifier-suggestions" class="smart-classifier-list"></div>
          </div>
        </div>`;
    }

    function smartClassifierBackendChanged(value) {
      if (value === 'jev' && (!_smartClassifierStatus || _smartClassifierStatus.key_source === 'none')) {
        showToast('Connect OpenRouter or set JEV_API_KEY before enabling Jev.', 'error');
        const sel = document.getElementById('smart-classifier-backend');
        if (sel) sel.value = 'keywords';
        return;
      }
      markDirty('classifier', 'backend', value);
    }

    function smartClassifierDecisionChanged() {
      const ids = [
        ['smart-classifier-decision-lane', 'lane'],
        ['smart-classifier-decision-tier', 'tier'],
        ['smart-classifier-decision-triage', 'triage'],
      ];
      const selected = ids.filter(([id]) => {
        const el = document.getElementById(id);
        return el && el.checked;
      }).map(([, value]) => value);
      markDirty('classifier', 'decisions', selected);
    }

    async function loadSmartClassifierStats() {
      try {
        const res = await fetch('/api/classifier/stats');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        _smartClassifierStatus = await res.json();
        updateSmartClassifierReadiness(_smartClassifierStatus);
        updateSmartClassifierStats(_smartClassifierStatus);
        updateSmartClassifierSuggestions(_smartClassifierStatus);
      } catch (e) {
        const stats = document.getElementById('smart-classifier-stats');
        if (stats) stats.innerHTML = '<div class="smart-classifier-stat"><strong>Unavailable</strong><span>' + esc(e.message) + '</span></div>';
      }
    }

    function updateSmartClassifierReadiness(status) {
      const open = !!(status && status.openrouter_connected);
      const env = !!(status && status.key_source === 'env');
      const keySource = (status && status.key_source) || 'none';
      const openEl = document.getElementById('smart-classifier-openrouter-status');
      const envEl = document.getElementById('smart-classifier-env-status');
      const backend = document.getElementById('smart-classifier-backend');
      const jevOption = backend ? backend.querySelector('option[value="jev"]') : null;
      const hint = document.getElementById('smart-classifier-backend-hint');
      const topHint = document.getElementById('smart-classifier-readiness-hint');
      if (openEl) {
        openEl.textContent = open ? '✓ connected' : '✗ not connected';
        openEl.className = 'smart-classifier-status ' + (open ? 'ok' : 'missing');
      }
      if (envEl) {
        envEl.textContent = env ? '✓ set' : '✗ not set';
        envEl.className = 'smart-classifier-status ' + (env ? 'ok' : 'missing');
      }
      const ready = keySource !== 'none';
      const msg = ready
        ? (keySource === 'env' ? 'Ready via JEV_API_KEY/env; Save applies this config.' : 'Ready via connected OpenRouter key; Save applies this config.')
        : 'Connect OpenRouter or set JEV_API_KEY before enabling Jev.';
      if (jevOption) jevOption.disabled = !ready;
      if (hint) hint.textContent = msg;
      if (topHint) topHint.textContent = msg;
    }

    function updateSmartClassifierStats(status) {
      const host = document.getElementById('smart-classifier-stats');
      if (!host) return;
      const decisions = (status && status.decisions) || {};
      const rows = ['lane', 'tier', 'triage'].map(name => {
        const d = decisions[name] || {};
        return '<div class="smart-classifier-stat"><strong>' + esc(name) + '</strong><span>agree ' + Number(d.agree || 0) + ' · disagree ' + Number(d.disagree || 0) + ' · fallback ' + Number(d.fallback || 0) + '</span></div>';
      });
      rows.push('<div class="smart-classifier-stat"><strong>' + formatNumber(Number((status && status.estimated_input_tokens) || 0)) + '</strong><span>estimated input tokens</span></div>');
      rows.push('<div class="smart-classifier-stat"><strong>$' + Number((status && status.estimated_spend_usd) || 0).toFixed(6) + '</strong><span>estimated spend</span></div>');
      host.innerHTML = rows.join('');
    }

    function updateSmartClassifierSuggestions(status) {
      const disagreementHost = document.getElementById('smart-classifier-disagreements');
      const suggestionHost = document.getElementById('smart-classifier-suggestions');
      if (!disagreementHost || !suggestionHost) return;
      const disagreements = (status && status.disagreements) || {};
      const examples = [];
      ['lane', 'tier', 'triage'].forEach(decision => {
        ((disagreements[decision] || []).slice(-3)).forEach(d => examples.push({ decision, item: d }));
      });
      disagreementHost.innerHTML = '<h4>Recent disagreements</h4>' + (examples.length
        ? examples.map(({ decision, item }) => '<div class="smart-classifier-list-item"><div class="smart-classifier-list-main"><strong>' + esc(decision) + ': ' + esc(item.keyword_answer || '') + ' → ' + esc(item.jev_answer || '') + '</strong><span>' + esc((item.repo || '') + '#' + Number(item.number || 0)) + ' · ' + esc(item.title || '') + ' · confidence ' + Number(item.confidence || 0).toFixed(2) + '</span></div></div>').join('')
        : '<div class="smart-classifier-list-item"><div class="smart-classifier-list-main"><strong>No disagreements recorded yet</strong><span>Enable Jev to collect advisory measurements during sweeps.</span></div></div>');
      const suggestions = (status && status.rule_suggestions) || [];
      suggestionHost.innerHTML = '<h4>Suggested deterministic rule updates</h4>' + (suggestions.length
        ? suggestions.map(s => '<div class="smart-classifier-list-item"><div class="smart-classifier-list-main"><strong>Add <code>' + esc(s.keyword || '') + '</code> to ' + esc(s.target || '') + '</strong><span>' + esc(s.support || 0) + ' disagreements where Jev answered ' + esc(s.answer || '') + '</span></div><button class="hv-btn btn-primary btn-sm" data-action="applySmartClassifierSuggestion" data-arg0="' + esc(s.decision || '') + '" data-arg1="' + esc(s.answer || '') + '" data-arg2="' + esc(s.keyword || '') + '">Apply</button></div>').join('')
        : '<div class="smart-classifier-list-item"><div class="smart-classifier-list-main"><strong>No suggestions yet</strong><span>Suggestions appear after repeated title-token patterns in disagreements.</span></div></div>');
    }

    async function applySmartClassifierSuggestion(decision, answer, keyword) {
      try {
        const res = await fetch('/api/config/governor/classifier', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ suggestion: { decision, answer, keyword } })
        });
        if (!res.ok) throw new Error(await res.text());
        showToast('Classifier rule suggestion applied.', 'success');
        await loadConfigData(true);
        await loadSmartClassifierStats();
      } catch (e) {
        showToast('Failed to apply suggestion: ' + e.message, 'error');
      }
    }

    function renderGovGateways() {
      // Container the async loadGateways() fills; the initial paint shows a
      // loading line so the tab is never blank while the fetch is in flight.
      return `
        <div style="font-size:var(--fs-base);color:var(--muted);margin-bottom:14px">
          Configure the OpenAI-compatible model gateways this hive can route through
          (OpenRouter, a LiteLLM proxy, vLLM, llm-d, or a custom endpoint). An agent
          uses a gateway by naming it as its backend. Keys are stored privately on this
          hive — never in hive.yaml, logs, or config downloads.
        </div>
        <div data-copilot-backend-help style="border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:14px;background:var(--surface);font-size:0.8rem;line-height:1.5">
          <div style="font-weight:600;color:var(--fg);margin-bottom:3px">Looking for Copilot, Claude, Codex, or Gemini?</div>
          <div class="text-muted">
            Copilot is a subscription CLI backend, not a Model Gateway, so it will not
            appear in this list — the same is true for Claude, Codex, Gemini, and other
            agent CLI backends. Open an agent's <strong>⚙ General</strong> tab, enable
            <strong>CLI Pinned</strong>, choose <strong>Copilot</strong> under
            <strong>CLI Pin Value</strong>, and save. Then use <strong>Login</strong> on
            that agent's card to authenticate this hive.
            <a href="https://github.com/hivecommons/hive/blob/v4/docs/inference-backends.md" target="_blank" rel="noopener noreferrer" style="color:var(--cyan);font-weight:600;white-space:nowrap">Copilot setup guide ↗</a>
          </div>
        </div>
        <div style="margin-bottom:var(--sp-5);display:flex;gap:var(--sp-4);flex-wrap:wrap">
          <button class="hv-btn btn-primary" data-action="openGatewayForm">+ Add gateway</button>
          <button class="hv-btn btn-primary" data-action="openOpenRouterFund">⚡ Fund this hive with OpenRouter</button>
        </div>
        <div id="openrouter-fund-host"></div>
        <div id="gateways-form-host"></div>
        <div id="gateways-list-host"><div style="color:var(--muted);font-size:0.8rem">Loading gateways…</div></div>
        <div id="inference-auth-host"><div style="color:var(--muted);font-size:0.8rem">Loading inference auth…</div></div>
        ${renderGovLegacyLiteLLM()}`;
    }

    // renderGovLegacyLiteLLM exposes the legacy governor.litellm block — the
    // "legacy endpoint" route diagnostics name — on the Model Gateways tab.
    // Its standalone LiteLLM tab was retired, which left that endpoint, key
    // and default model editable only in hive.yaml while Test results still
    // told operators to reconcile it.
    function renderGovLegacyLiteLLM() {
      const litellm = (_configState.data && _configState.data.litellm) || {};
      const diverged = legacyLiteLLMDivergence(litellm);
      return `
        <details id="legacy-litellm-section" class="card-inset mt-4"${diverged ? ' open' : ''}>
          <summary class="fw-semibold">${diverged ? '⚠ ' : ''}Legacy LiteLLM endpoint (governor.litellm)${litellm.endpoint ? ' — ' + esc(litellm.endpoint) : ' — not set'}</summary>
          <div id="legacy-litellm-divergence">${renderLegacyLiteLLMDivergence(diverged)}</div>
          <p class="text-muted fs-sm mt-2">
            The pre-gateways LiteLLM settings for the built-in <code>litellm</code> backend. When a gateway named
            <code>litellm</code> exists in the list above, agents use that gateway and this block only backs older
            code paths; saving that gateway with a new endpoint repoints this block too. Otherwise this is the
            endpoint, key and default model agents on the <code>litellm</code> backend use. The
            <code>HIVE_LITELLM_ENDPOINT</code> environment variable overrides the endpoint here. Clear the endpoint
            if it names a gateway you no longer use. Changes apply when you press Save.
          </p>
          ${renderGovLiteLLM(litellm)}
        </details>`;
    }

    // legacyLiteLLMDivergence returns {legacy, gateway} when a gateway named
    // "litellm" is configured AND the legacy governor.litellm.endpoint points
    // somewhere else — the #9945 state, where pre-#11794 builds sent the
    // gateway's key to the legacy URL. null when they agree, when either side
    // is unset, or when the gateway list has not loaded yet.
    function legacyLiteLLMDivergence(litellm) {
      const legacyURL = String(litellm && litellm.endpoint || '').trim();
      if (!legacyURL) return null;
      const gw = (_gateways || []).find(g => g && String(g.name || '').toLowerCase() === 'litellm');
      const gatewayURL = gw ? String(gw.endpoint || '').trim() : '';
      if (!gatewayURL) return null;
      const norm = u => u.replace(/\/+$/, '').toLowerCase();
      if (norm(legacyURL) === norm(gatewayURL)) return null;
      return { legacy: legacyURL, gateway: gatewayURL };
    }

    function renderLegacyLiteLLMDivergence(diverged) {
      if (!diverged) return '';
      return `<div class="fs-sm mt-2 text-danger" data-legacy-litellm-diverged>
            ⚠ This legacy endpoint (<code>${esc(diverged.legacy)}</code>) is not the <code>litellm</code> gateway listed above
            (<code>${esc(diverged.gateway)}</code>). Hives on builds before #11794 send the gateway's key to this legacy URL, so
            inference fails with a 401 even though the gateway's Test passes. Set the Endpoint URL below to
            <code>${esc(diverged.gateway)}</code> or clear it, then press Save.
          </div>`;
    }

    // refreshLegacyLiteLLMDivergence re-evaluates the warning once the async
    // gateway list arrives (renderGovLegacyLiteLLM paints before loadGateways
    // resolves) and after a gateway save repoints the legacy block.
    function refreshLegacyLiteLLMDivergence() {
      const section = document.getElementById('legacy-litellm-section');
      if (!section) return;
      const litellm = (_configState.data && _configState.data.litellm) || {};
      const diverged = legacyLiteLLMDivergence(litellm);
      const host = document.getElementById('legacy-litellm-divergence');
      if (host) host.innerHTML = renderLegacyLiteLLMDivergence(diverged);
      const summary = section.querySelector('summary');
      if (summary) {
        const text = summary.textContent.replace(/^⚠\s*/, '');
        summary.textContent = (diverged ? '⚠ ' : '') + text;
      }
      if (diverged) section.open = true;
    }

    // ---- vLLM / llm-d discovery auth (#4217) --------------------------------
    // governor.vllm / governor.llm-d (InferenceAuthConfig) were YAML-only while
    // LiteLLM auth is exposed above. These sections take key REFERENCES only —
    // a header NAME, an env var NAME, and an optional endpoint override — never
    // a key value, matching the server's secret-free overlay contract.
    async function loadInferenceAuth() {
      const host = document.getElementById('inference-auth-host');
      if (!host) return;
      try {
        const res = await fetch('/api/config/governor/inference-auth');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const data = await res.json();
        host.innerHTML = renderInferenceAuthSection('vllm', 'vLLM', data.vllm || {})
          + renderInferenceAuthSection('llmd', 'llm-d', data.llmd || {});
      } catch (e) {
        host.innerHTML = `<div style="color:var(--red);font-size:0.8rem">Failed to load inference auth: ${esc(e.message)}</div>`;
      }
    }

    function renderInferenceAuthSection(id, label, cfg) {
      const defEnv = id === 'vllm' ? 'VLLM_API_KEY' : 'LLMD_API_KEY';
      return `
        <div style="border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:10px;background:var(--surface)">
          <div style="font-weight:600;font-size:0.9rem;margin-bottom:var(--sp-2)">${esc(label)} discovery auth</div>
          <div class="muted-xs mb-4">
            Optional auth for the ${esc(label)} backend's <code>/v1/models</code> discovery. Plain ${esc(label)}
            servers need no key, but the endpoint may be a key-gated gateway. References only — the key value is
            never stored in config.
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>API key header ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'API key header', `Header NAME the key is sent in. Leave blank for the default (Authorization).`)}</label>
            <input type="text" value="${esc(cfg.api_key_header || '')}" placeholder="Authorization" data-change-action="saveInferenceAuthField" data-arg0="${esc(id)}" data-arg1="api_key_header" data-arg-types="s,s,v" style="width:100%">
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>API key env var ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'API key env var', `Environment variable NAME holding the key — never paste the key value here.`)}</label>
            <input type="text" value="${esc(cfg.api_key_env || '')}" placeholder="${esc(defEnv)}" data-change-action="saveInferenceAuthField" data-arg0="${esc(id)}" data-arg1="api_key_env" data-arg-types="s,s,v" style="width:100%">
          </div>
          <div class="config-field mb-2">
            <label>Endpoint override (optional) ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Endpoint override (optional)', `OpenAI-compatible base URL used instead of the default for this backend. Leave blank to keep the default.`)}</label>
            <input type="text" value="${esc(cfg.endpoint || '')}" placeholder="https://…/v1" data-change-action="saveInferenceAuthField" data-arg0="${esc(id)}" data-arg1="endpoint" data-arg-types="s,s,v" style="width:100%">
          </div>
        </div>`;
    }

    async function saveInferenceAuthField(backend, field, value) {
      const payload = {};
      payload[backend] = {};
      payload[backend][field] = value.trim();
      try {
        const res = await fetch('/api/config/governor/inference-auth', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(payload)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          showToast(data.error || ('Failed to save (HTTP ' + res.status + ')'), 'error');
          return;
        }
        showToast((backend === 'vllm' ? 'vLLM' : 'llm-d') + ' auth saved', 'success');
      } catch (e) {
        showToast('Failed to save: ' + e.message, 'error');
      }
    }

    // ---- OpenRouter scan-to-fund -------------------------------------------
    // Fund THIS hive: pick a default model, then scan a QR (or click the link)
    // to authorize on openrouter.ai via OAuth PKCE. On return the hive stores a
    // scoped OpenRouter key as the "openrouter" gateway. The QR image is a
    // same-origin Go-generated PNG (CSP-clean). We poll /api/openrouter/credit
    // to detect the connected key and show remaining credit.
    let _openrouterPoll = null;

    async function openOpenRouterFund() {
      const host = document.getElementById('openrouter-fund-host');
      if (!host) return;
      // Curated + live model options for the picker.
      let models = { suggested: [], models: [], default: '' };
      try {
        const r = await fetch('/api/openrouter/models');
        if (r.ok) models = await r.json();
      } catch (e) { /* fall back to manual entry */ }
      // Curated suggestions pinned on top (the server already hid any the
      // live catalog retired), then the full live catalog grouped by
      // provider with prices. Unreadable catalog: suggestions only, and the
      // typed text still works as a manual id.
      const sug = (models.suggested || []);
      const liveIds = Array.isArray(models.models) ? models.models : [];
      const ids = liveIds.length ? liveIds : sug.map(m => m.id);
      const picker = modelComboboxHtml({
        id: 'or-model-combo', inputId: 'or-model-input', ids,
        info: models.model_info, suggested: sug, current: models.default || (sug[0] && sug[0].id) || '',
        label: 'Default model for the new gateway', placeholder: 'Search models or type an id…',
      });
      host.innerHTML = `
        <div style="border:1px solid var(--cyan);border-radius:8px;padding:14px;margin-bottom:var(--sp-5);background:var(--surface)">
          <div style="font-weight:600;font-size:0.9rem;margin-bottom:var(--sp-2)">⚡ Fund this hive with OpenRouter</div>
          <div class="muted-xs mb-4">Scan the QR (or open the link) to authorize on OpenRouter. A scoped key funded from your OpenRouter credits is stored as the <code>openrouter</code> gateway — the key never leaves this hive.</div>
          <label for="or-model-input" class="d-block fs-sm text-muted mb-2">Default model for the new gateway</label>
          <div class="mb-4">${picker}</div>
          <div style="display:flex;gap:var(--sp-4);margin-top:var(--sp-2)">
            <button class="hv-btn btn-primary" data-action="orStartFlow">Generate QR</button>
            <button class="hv-btn btn-secondary" data-action="closeOpenRouterFund">Cancel</button>
          </div>
          <div class="mt-5" id="or-qr-area"></div>
          <div id="or-status" style="margin-top:var(--sp-4);font-size:0.78rem"></div>
        </div>`;
    }

    // orChosenModel is the funding picker's committed model id ('' lets the
    // server apply its default).
    function orChosenModel() {
      return modelComboValue('or-model-combo');
    }

    async function orStartFlow() {
      const model = orChosenModel();
      const qrArea = document.getElementById('or-qr-area');
      const status = document.getElementById('or-status');
      if (qrArea) qrArea.innerHTML = '<span style="color:var(--muted);font-size:0.78rem">Preparing…</span>';
      try {
        const res = await fetch('/api/openrouter/connect/start?model=' + encodeURIComponent(model));
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const data = await res.json();
        const authURL = data.authorize_url;
        const qrSrc = '/api/openrouter/qr?data=' + encodeURIComponent(authURL);
        if (qrArea) qrArea.innerHTML = `
          <div style="display:flex;gap:var(--sp-6);align-items:center;flex-wrap:wrap">
            <img src="${esc(qrSrc)}" alt="OpenRouter QR" width="180" height="180" style="border:6px solid #fff;border-radius:8px;background:#fff">
            <div style="font-size:0.78rem">
              <div class="mb-3">Scan with your phone, or on this device:</div>
              <a href="${esc(authURL)}" target="_blank" rel="noopener" style="color:var(--cyan);font-weight:600">Open OpenRouter authorization ↗</a>
            </div>
          </div>`;
        if (status) status.innerHTML = '<span class="text-muted">Waiting for authorization… this panel updates when the key is connected.</span>';
        orStartCreditPolling();
      } catch (e) {
        if (qrArea) qrArea.innerHTML = `<span style="color:var(--red);font-size:0.78rem">Failed to start: ${esc(e.message)}</span>`;
      }
    }

    function orStartCreditPolling() {
      if (_openrouterPoll) dashboardClearInterval('openrouter-credit');
      const OR_POLL_MS = 4000;
      _openrouterPoll = dashboardSetInterval('openrouter-credit', orCheckCredit, OR_POLL_MS);
    }

    async function orCheckCredit() {
      const status = document.getElementById('or-status');
      try {
        const res = await fetch('/api/openrouter/credit');
        if (!res.ok) return;
        const d = await res.json();
        if (!d.connected) return;
        if (_openrouterPoll) { dashboardClearInterval('openrouter-credit'); _openrouterPoll = null; }
        let creditLine = '';
        if (d.limit_remaining != null) creditLine = ' — $' + Number(d.limit_remaining).toFixed(2) + ' remaining';
        else if (d.limit == null) creditLine = ' — unlimited';
        if (status) status.innerHTML = '<span style="color:var(--green);font-weight:600">✓ Connected' + esc(creditLine) + '</span>';
        loadGateways();
      } catch (e) { /* keep polling */ }
    }

    function closeOpenRouterFund() {
      if (_openrouterPoll) { dashboardClearInterval('openrouter-credit'); _openrouterPoll = null; }
      const host = document.getElementById('openrouter-fund-host');
      if (host) host.innerHTML = '';
    }

    async function loadGateways() {
      const host = document.getElementById('gateways-list-host');
      try {
        const res = await fetch('/api/config/governor/gateways');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const data = await res.json();
        _gateways = data.gateways || [];
        // Keep the backend/method pickers' gateway list in sync with the tab.
        _configuredGateways = _gateways
          .map(g => g.name)
          .filter(name => name);
        renderGatewaysList();
        refreshLegacyLiteLLMDivergence();
        // Guided jump from a method switch (maybeOpenMethodConfig): if we were
        // sent here to configure a specific kind, open a fresh add-form already
        // preset to it (endpoint/preset filled) so the user lands on the form,
        // not the empty list. One-shot: cleared after consuming.
        if (_pendingGatewayPresetKind) {
          const presetKind = _pendingGatewayPresetKind;
          _pendingGatewayPresetKind = null;
          openGatewayForm(null);
          applyGatewayPreset(presetKind);
        }
      } catch (e) {
        if (host) host.innerHTML = `<div style="color:var(--red);font-size:0.8rem">Failed to load gateways: ${esc(e.message)}</div>`;
      }
    }

    function renderGatewaysList() {
      const host = document.getElementById('gateways-list-host');
      if (!host) return;
      if (!_gateways.length) {
        host.innerHTML = '<div style="color:var(--muted);font-size:0.8rem;padding:var(--sp-5) var(--sp-0)">No gateways configured yet. Click "+ Add gateway" to add one.</div>';
        return;
      }
      host.innerHTML = _gateways.map(function(gw) {
        const meta = gatewayKindMeta(gw.kind);
        // keyName is the operator-chosen LABEL for the key (safe to show, never
        // the secret). When a key is set we surface it — a recorded name, or
        // "(unnamed)" for gateways that never recorded one — so a manager can
        // tell WHICH key each gateway uses without seeing the value.
        const keyHash = gw.keySHA256 ? ` · SHA256: <span title="${esc(gw.keySHA256)}">${esc(gw.keySHA256.slice(0, 12))}</span>` : '';
        const keyLine = gw.hasKey
          ? `key set · Using key: ${esc(gw.keyName || '(unnamed)')}${keyHash}`
          : 'no key';
        const persistedProbe = _gatewayProbeResults[gw.name] || (gw.health ? { ok: false, error: gatewayHealthText(gw.health) } : null);
        const testDisplay = persistedProbe ? 'block' : 'none';
        return `
        <div style="border:1px solid var(--border);border-radius:8px;padding:12px 14px;margin-bottom:10px;background:var(--surface)">
          <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
            <span style="font-weight:600;font-size:0.9rem">${esc(gw.name)}</span>
            <span style="font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:10px;border:1px solid ${meta.color};color:${meta.color}">${esc(meta.label)}</span>
            <span style="flex:1"></span>
            <button class="hv-btn btn-primary btn-sm" data-action="testGateway" data-arg0="${esc(gw.name)}">Test</button>
            <button class="hv-btn btn-primary btn-sm" data-action="editGateway" data-arg0="${esc(gw.name)}">Edit</button>
            <button class="hv-btn btn-danger btn-sm" data-action="deleteGateway" data-arg0="${esc(gw.name)}">Delete</button>
          </div>
          <div class="muted-xs mt-4" style="word-break:break-all">
            <div>Endpoint: ${esc(gw.endpoint || '—')}</div>
            <div>Default model: ${esc(gw.default_model || '—')} · ${keyLine}</div>
          </div>
          <div id="gateway-test-result-${esc(gw.name)}" style="display:${testDisplay};font-size:0.74rem;margin-top:var(--sp-3);white-space:pre-wrap">${persistedProbe ? gatewayProbeHTML(persistedProbe) : ''}</div>
        </div>`;
      }).join('');
    }

    async function testGateway(name) {
      const el = document.getElementById('gateway-test-result-' + name);
      if (el) { el.style.display = 'block'; el.style.color = 'var(--muted)'; el.textContent = 'Testing…'; }
      try {
        const res = await fetch('/api/config/governor/gateways/' + encodeURIComponent(name) + '/test', {
          method: 'POST', headers: _inceptionAuthHeaders()
        });
        const data = await res.json().catch(() => ({}));
        const probe = data.probe || (res.ok ? null : { ok: false, error: data.error || ('HTTP ' + res.status) });
        _gatewayProbeResults[name] = probe;
        showGatewayProbe(el, probe);
      } catch (e) {
        _gatewayProbeResults[name] = { ok: false, error: e.message };
        showGatewayProbe(el, _gatewayProbeResults[name]);
      }
    }

    function gatewayHealthText(health) {
      if (!health) return 'unknown error';
      if (health.error_class === 'auth' && health.http_status) return `gateway rejected the configured key (HTTP ${health.http_status})`;
      if (health.error_class === 'dns' || health.error_class === 'connect') return `gateway unreachable (${health.error_class})`;
      if (health.error_class === '5xx') return 'gateway returned 5xx';
      if (health.error_class === 'budget') return 'gateway budget/rate limited (HTTP 429)';
      return health.detail || 'gateway failing';
    }

    function gatewayProbeHTML(probe) {
      if (probe && probe.diagnostic) {
        return `<span class="${probe.ok ? 'text-success' : 'text-danger'}">${esc(probe.diagnostic)}</span>`;
      }
      if (probe && probe.ok) {
        const n = probe.model_count || 0;
        return `<span class="text-success">OK — ${n} model${n === 1 ? '' : 's'} available</span>`;
      }
      return `<span class="text-danger">Connection failed: ${esc((probe && probe.error) || 'unknown error')}</span>`;
    }

    // showGatewayProbe formats a {ok, model_count} / {ok:false, error} probe.
    function showGatewayProbe(el, probe) {
      if (!el) return;
      el.style.display = 'block';
      el.innerHTML = gatewayProbeHTML(probe);
    }

    // refreshMethodModelsAfterGatewaySave re-runs live model discovery for the
    // method a just-saved gateway backs, then repaints the model dropdown of
    // every agent already using that method. This is the "once the key is
    // entered, auto-discovery and population occur" half of the onboarding flow:
    // without it the operator saves the key and still sees a stale/empty model
    // list until a manual refresh. Re-uses fetchInferenceModels (force=true to
    // bypass its TTL cache, since the key that makes discovery succeed was only
    // just written) and the existing updateModelDropdown repaint path.
    async function refreshMethodModelsAfterGatewaySave(kind, name) {
      // A gateway is reachable from an agent under its NAME, and the built-in
      // methods share their name with their kind — refresh both spellings.
      const methods = [];
      [kind, name].forEach(m => {
        if (m && INFERENCE_BACKENDS.includes(m) && !methods.includes(m)) methods.push(m);
      });
      if (!methods.includes(name) && name && includesNameCI(_configuredGateways, name)) methods.push(name);
      for (const method of methods) {
        let models = [];
        try {
          models = await fetchInferenceModels(method, true);
        } catch (e) { continue; }
        if (!models.length) continue;
        const cached = _inferenceModelCache[method];
        if (cached && cached.fallback) {
          // Discovery still is not working (bad key/region/project): say so
          // rather than letting unverified aliases masquerade as discovered.
          _gatewayProbeResults[method] = { ok: false, error: 'model discovery did not return a live list — check the key and click Test on the gateway card.' };
          showToast(`${method} gateway saved, but model discovery did not return a live list — check the key and click Test on the gateway card.`, 'error');
          continue;
        }
        showToast(`${method}: ${models.length} model${models.length === 1 ? '' : 's'} discovered`, 'success');
        // Repaint the dropdown for every agent on this method so a discovered
        // model can be picked right away.
        for (const a of (window._lastAgents || []).filter(x => x.cli === method)) {
          await updateModelDropdown(a.name, method);
        }
      }
    }

    // Inline feedback for the add/edit form's live model discovery, rendered in
    // the same #gw-form-result strip the save-time probe uses so a discovery
    // failure and a save failure look alike. Kept separate from showGatewayProbe
    // because discovery runs while typing (debounced) and must not claim the
    // gateway was saved.
    function showGatewayFormProbeError(msg) {
      const el = document.getElementById('gw-form-result');
      showGatewayProbe(el, { ok: false, error: msg });
    }

    function clearGatewayFormProbeError() {
      const el = document.getElementById('gw-form-result');
      if (!el) return;
      el.style.display = 'none';
      el.textContent = '';
    }

    async function deleteGateway(name) {
      if (!await hiveConfirm({title: 'Delete gateway?', message: 'Delete gateway "' + name + '"? Agents that route through it must be repointed first.', confirmLabel: 'Delete', danger: true})) return;
      try {
        const res = await fetch('/api/config/governor/gateways/' + encodeURIComponent(name), {
          method: 'DELETE', headers: _inceptionAuthHeaders()
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          // 409 → in use by agents; surface the server's agent list verbatim.
          showToast(data.error || ('Failed to delete (HTTP ' + res.status + ')'), 'error');
          return;
        }
        showToast('Gateway "' + name + '" deleted', 'success');
        loadGateways();
      } catch (e) {
        showToast('Failed to delete gateway: ' + e.message, 'error');
      }
    }

    function editGateway(name) {
      const gw = _gateways.find(g => g.name === name);
      openGatewayForm(gw || null);
    }

    // openGatewayForm renders the inline add/edit form. When `existing` is set
    // the form is in edit mode (name is read-only, fields prefilled). The API
    // Key input always starts empty — typing replaces the stored key, leaving
    // it blank keeps it.
    function openGatewayForm(existing) {
      _gatewayFormModels = [];
      _gatewayFormModelInfo = [];
      _gatewayFormSuggested = [];
      const host = document.getElementById('gateways-form-host');
      if (!host) return;
      const isEdit = !!existing;
      const gw = existing || { name: '', kind: 'custom', endpoint: '', default_model: '', hasKey: false, project_id: '', keyName: '' };
      const presetButtons = GATEWAY_PRESETS.map(function(p) {
        const active = gw.kind === p.kind;
        return `<button class="hv-btn btn-danger btn-sm" type="button" data-action="applyGatewayPreset" data-arg0="${p.kind}" data-gw-preset="${p.kind}" style="padding:5px 12px;border:1px solid ${active ? 'var(--cyan)' : 'var(--border)'};border-radius:var(--r);background:${active ? 'var(--cyan)' : 'var(--bg)'};color:${active ? 'var(--bg)' : 'var(--fg)'};cursor:pointer;font-size:0.74rem;font-weight:600">${esc(p.label)}</button>`;
      }).join('');
      host.innerHTML = `
        <div style="border:1px solid var(--cyan);border-radius:8px;padding:var(--sp-6);margin-bottom:14px;background:var(--surface)">
          <div style="font-weight:600;margin-bottom:var(--sp-5)">${isEdit ? 'Edit gateway: ' + esc(gw.name) : 'Add gateway'}</div>
          <div class="config-field mb-5">
            <label>Preset</label>
            <div style="display:flex;gap:var(--sp-3);flex-wrap:wrap">${presetButtons}</div>
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>Name</label>
            <input type="text" id="gw-name" value="${esc(gw.name)}" placeholder="e.g. openrouter, corp-litellm" ${isEdit ? 'readonly style="opacity:0.7"' : ''}>
          </div>
          <input type="hidden" id="gw-kind" value="${esc(gw.kind || 'custom')}">
          <div class="config-field" style="margin-bottom:10px">
            <label>Endpoint URL</label>
            <input type="text" id="gw-endpoint" value="${esc(gw.endpoint || '')}" placeholder="https://…/v1" data-change-action="onGatewayEndpointOrKeyChange">
          </div>
          <div class="config-field" id="gw-project-id-field" style="margin-bottom:10px;display:${(gw.kind === 'watsonx') ? 'block' : 'none'}">
            <label>watsonx Project ID</label>
            <input type="text" id="gw-project-id" value="${esc(gw.project_id || '')}" placeholder="e.g. 63dc4cf1-252f-424b-b52d-5cdd9814987f" data-change-action="onGatewayEndpointOrKeyChange">
            <div style="font-size:0.7rem;margin-top:3px;color:var(--muted)">Required for watsonx — sent as the X-IBM-Project-ID header. Your API key is exchanged for a short-lived IAM token; the raw key is never sent.</div>
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>API Key</label>
            <input type="password" id="gw-apikey" value="" autocomplete="new-password" placeholder="${gw.hasKey ? '(key is set — enter a new key to replace it)' : 'sk-…'}" data-change-action="onGatewayEndpointOrKeyChange">
            <div style="font-size:0.7rem;margin-top:3px;color:var(--muted)">Stored as a secret on this hive (owner-only file), never in config.</div>
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>Key name <span style="color:var(--muted);font-weight:400">(optional label, not the secret)</span></label>
            <input type="text" id="gw-key-name" value="${esc(gw.keyName || '')}" autocomplete="off" spellcheck="false" maxlength="128" placeholder="e.g. Team inference key">
            <div style="font-size:0.7rem;margin-top:3px;color:var(--muted)">A plaintext label that records WHICH key this is so you can tell keys apart later — never the value. Leave blank for "(unnamed)".</div>
          </div>
          <div class="config-field" style="margin-bottom:10px">
            <label>Default Model</label>
            <div id="gw-default-model-field">${gatewayDefaultModelFieldHtml(gw.default_model || '')}</div>
          </div>
          <div style="display:flex;gap:var(--sp-4);justify-content:flex-end;margin-top:14px">
            <button class="hv-btn btn-secondary btn-sm" type="button" data-action="closeGatewayForm">Cancel</button>
            <button class="hv-btn btn-secondary btn-sm" type="button" id="gw-form-test" data-action="testGatewayForm" title="Probe the endpoint with the values entered above (a blank key uses the stored key)">Test</button>
            <button class="hv-btn btn-primary btn-sm" type="button" data-action="saveGateway" data-arg0="${isEdit ? 'true' : 'false'}" data-arg-types="j">Save</button>
          </div>
          <div id="gw-form-result" style="display:none;font-size:var(--fs-sm);margin-top:10px;white-space:pre-wrap"></div>
        </div>`;
      // Populate the model dropdown if endpoint (and possibly a stored key) are
      // already present in edit mode.
      onGatewayEndpointOrKeyChange();
    }

    function closeGatewayForm() {
      const host = document.getElementById('gateways-form-host');
      if (host) host.innerHTML = '';
    }

    // applyGatewayPreset sets the kind and fills the endpoint for the picked
    // preset, then focuses the key field. OpenRouter fills its base URL; the
    // others leave the endpoint for the user (self-hosted / custom).
    function applyGatewayPreset(kind) {
      const preset = GATEWAY_PRESETS.find(p => p.kind === kind) || GATEWAY_PRESETS[GATEWAY_PRESETS.length - 1];
      const kindEl = document.getElementById('gw-kind');
      const epEl = document.getElementById('gw-endpoint');
      if (kindEl) kindEl.value = preset.kind;
      // Only overwrite the endpoint when the preset carries one, so switching
      // to Custom doesn't wipe a URL the user already typed.
      if (epEl && preset.endpoint) epEl.value = preset.endpoint;
      // Default the (still-empty) name to the kind so a guided add-form is
      // ready to save — a gateway named after its kind is exactly what an
      // agent whose backend is that method resolves to. Never clobbers a name
      // the user already typed, nor the readonly name in edit mode.
      const nameEl = document.getElementById('gw-name');
      if (nameEl && !nameEl.readOnly && !nameEl.value.trim() && preset.kind !== 'custom') {
        nameEl.value = preset.kind;
      }
      // The watsonx project-id field is only relevant for the watsonx kind.
      const projField = document.getElementById('gw-project-id-field');
      if (projField) projField.style.display = (preset.kind === 'watsonx') ? 'block' : 'none';
      // Re-render the preset button row so the active highlight follows.
      document.querySelectorAll('[data-gw-preset]').forEach(function(btn) {
        const active = btn.getAttribute('data-gw-preset') === preset.kind;
        btn.style.borderColor = active ? 'var(--cyan)' : 'var(--border)';
        btn.style.background = active ? 'var(--cyan)' : 'var(--bg)';
        btn.style.color = active ? 'var(--bg)' : 'var(--fg)';
      });
      const keyEl = document.getElementById('gw-apikey');
      if (keyEl) keyEl.focus({ preventScroll: true });
      onGatewayEndpointOrKeyChange();
    }

    // gatewayDefaultModelFieldHtml renders the Default Model control: a
    // <select> of discovered ids (once the endpoint has been probed) plus a
    // "Custom…" escape hatch, or a plain text input when none are discovered
    // (so the field is never a dead end).
    function gatewayDefaultModelFieldHtml(current) {
      const models = _gatewayFormModels;
      const cur = current || '';
      if (!models.length) {
        return `<input type="text" id="gw-default-model" value="${esc(cur)}" placeholder="e.g. deepseek/deepseek-v4.1-flash">`;
      }
      // Large catalogs (OpenRouter ~470 ids) get the searchable, grouped
      // combobox; its input is #gw-default-model, so the typed text is the
      // value and "Custom…" is simply typing an id the catalog lacks.
      if (models.length >= MODEL_COMBOBOX_MIN_OPTIONS || _gatewayFormModelInfo.length) {
        return modelComboboxHtml({
          id: 'gw-default-model-combo', inputId: 'gw-default-model', ids: models,
          info: _gatewayFormModelInfo, suggested: _gatewayFormSuggested, current: cur,
          label: 'Default model', placeholder: 'Search ' + models.length + ' models or type an id…',
        });
      }
      const inList = cur && models.indexOf(cur) !== -1;
      const options = models.map(m =>
        `<option value="${esc(m)}"${m === cur ? ' selected' : ''}>${esc(m)}</option>`).join('');
      const customOptLabel = inList ? 'Custom…' : (cur ? esc(cur) + ' (custom)' : 'Custom…');
      const customSelected = cur && !inList;
      const emptyOpt = cur ? '' : '<option value="" selected disabled>Select a discovered model…</option>';
      return `
        <select id="gw-default-model-select" data-change-action="onGatewayDefaultModelSelect" data-arg-types="t">
          ${emptyOpt}${options}
          <option value="${GATEWAY_CUSTOM_MODEL_SENTINEL}"${customSelected ? ' selected' : ''}>${customOptLabel}</option>
        </select>
        <input type="text" id="gw-default-model" value="${customSelected ? esc(cur) : (inList ? esc(cur) : '')}" placeholder="e.g. anthropic/claude-opus-4.8" style="margin-top:var(--sp-3);display:${customSelected ? 'block' : 'none'}" data-gw-custom-model>`;
    }

    function onGatewayDefaultModelSelect(sel) {
      const custom = document.querySelector('[data-gw-custom-model]');
      if (sel.value === GATEWAY_CUSTOM_MODEL_SENTINEL) {
        if (custom) { custom.style.display = 'block'; custom.focus({ preventScroll: true }); }
        return;
      }
      if (custom) { custom.style.display = 'none'; custom.value = sel.value; }
    }

    // gatewayCurrentDefaultModel reads whichever control (select vs custom
    // input) currently holds the chosen default model id.
    function gatewayCurrentDefaultModel() {
      const sel = document.getElementById('gw-default-model-select');
      const custom = document.getElementById('gw-default-model');
      if (sel && sel.value && sel.value !== GATEWAY_CUSTOM_MODEL_SENTINEL) return sel.value;
      return custom ? custom.value.trim() : '';
    }

    const GATEWAY_MODEL_PROBE_DEBOUNCE_MS = 500;
    let _gatewayModelProbeTimer = null;
    // onGatewayEndpointOrKeyChange debounces a live /v1/models probe of the
    // form's endpoint+key (via the discover endpoint, which never stores the
    // key) so the Default Model dropdown populates before the gateway is saved.
    // On failure the field stays a plain text input (manual-entry fallback), so
    // it is never a dead end.
    function onGatewayEndpointOrKeyChange() {
      if (_gatewayModelProbeTimer) clearTimeout(_gatewayModelProbeTimer);
      const epEl = document.getElementById('gw-endpoint');
      const endpoint = epEl ? epEl.value.trim() : '';
      if (!endpoint) return;
      _gatewayModelProbeTimer = setTimeout(function() {
        probeGatewayFormModels();
      }, GATEWAY_MODEL_PROBE_DEBOUNCE_MS);
    }

    // testGatewayForm is the form-level "Test": it probes the endpoint with
    // the values currently typed (a blank key falls back to the stored key of
    // this gateway, server-side) and reports OK/failure inline, so a bad key
    // or endpoint is diagnosable BEFORE saving. The card-level Test only
    // exists after a gateway is saved, which left the edit form with a toast
    // saying "try Test" and no Test to click (#9914).
    async function testGatewayForm() {
      const epEl = document.getElementById('gw-endpoint');
      if (!epEl || !epEl.value.trim()) { showGatewayFormProbeError('Enter an endpoint URL first.'); return; }
      const btn = document.getElementById('gw-form-test');
      const el = document.getElementById('gw-form-result');
      if (btn) btn.disabled = true;
      if (el) { el.style.display = 'block'; el.style.color = 'var(--muted)'; el.textContent = 'Testing…'; }
      try {
        const probe = await probeGatewayFormModels();
        if (el && (el.style.display !== 'block' || el.textContent === 'Testing…')) {
          el.style.display = 'block';
          el.style.color = '';
          // Prefer the server's diagnostic (#9945): it names the endpoint,
          // default model and key SHA that were actually tested plus the
          // route agents use, so success is never just "OK — N models".
          el.innerHTML = gatewayProbeHTML(probe && probe.ok ? probe : { ok: true, model_count: _gatewayFormModels.length });
        }
      } finally {
        if (btn) btn.disabled = false;
      }
    }

    // Resolves to the server's probe object ({ok, model_count, diagnostic,
    // route}) when discovery succeeded, else null.
    async function probeGatewayFormModels() {
      let probe = null;
      const nameEl = document.getElementById('gw-name');
      const epEl = document.getElementById('gw-endpoint');
      const keyEl = document.getElementById('gw-apikey');
      const kindEl = document.getElementById('gw-kind');
      const projEl = document.getElementById('gw-project-id');
      const endpoint = epEl ? epEl.value.trim() : '';
      if (!endpoint) return probe;
      // Preserve whatever the user has currently chosen before re-rendering.
      const current = gatewayCurrentDefaultModel();
      try {
        const res = await fetch('/api/config/governor/gateways/discover', {
          method: 'POST',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify({
            name: nameEl ? nameEl.value.trim() : '',
            endpoint: endpoint,
            api_key: keyEl ? keyEl.value.trim() : '',
            default_model: gatewayCurrentDefaultModel(),
            key_name: (document.getElementById('gw-key-name') || {}).value || '',
            // watsonx discovery needs the kind + project id to mint the IAM
            // token and set X-IBM-Project-ID; harmless for other kinds.
            kind: kindEl ? kindEl.value : '',
            project_id: projEl ? projEl.value.trim() : ''
          })
        });
        const data = await res.json().catch(() => ({}));
        _gatewayFormModels = (res.ok && data.ok && Array.isArray(data.models)) ? data.models : [];
        _gatewayFormModelInfo = (res.ok && data.ok && Array.isArray(data.model_info)) ? data.model_info : [];
        _gatewayFormSuggested = (res.ok && data.ok && Array.isArray(data.suggested)) ? data.suggested : [];
        // Never show an empty dropdown with no explanation: a bad key, wrong
        // region/project or an unreachable endpoint must say so, with the
        // server's own error text, rather than looking like "no models exist".
        if (!res.ok || !data.ok) {
          if (data.probe || data.diagnostic) {
            showGatewayProbe(document.getElementById('gw-form-result'), data.probe || { ok: false, error: data.error || 'Model discovery failed — check the endpoint and API key.', diagnostic: data.diagnostic });
          } else {
            showGatewayFormProbeError(data.error || 'Model discovery failed — check the endpoint and API key.');
          }
        } else if (!_gatewayFormModels.length) {
          showGatewayFormProbeError('Connected, but the gateway returned no models. Check the key\'s entitlements' + (kindEl && kindEl.value === 'watsonx' ? ' and the project id.' : '.'));
        } else {
          clearGatewayFormProbeError();
          if (data.probe && data.probe.ok) probe = data.probe;
        }
      } catch (e) {
        _gatewayFormModels = [];
        _gatewayFormModelInfo = [];
        _gatewayFormSuggested = [];
        showGatewayFormProbeError('Network error while discovering models: ' + e.message);
      }
      const host = document.getElementById('gw-default-model-field');
      if (host) host.innerHTML = gatewayDefaultModelFieldHtml(current);
      return probe;
    }

    // saveGateway PUTs the form. A typed key is sent as api_key and stored
    // server-side as a secret file (only the path lands in hive.yaml). On
    // success the list refreshes and the server's save-time probe result shows.
    async function saveGateway(isEdit) {
      const name = (document.getElementById('gw-name') || {}).value || '';
      const kind = (document.getElementById('gw-kind') || {}).value || 'custom';
      const endpoint = (document.getElementById('gw-endpoint') || {}).value || '';
      const apiKey = (document.getElementById('gw-apikey') || {}).value || '';
      const projectId = (document.getElementById('gw-project-id') || {}).value || '';
      const keyName = (document.getElementById('gw-key-name') || {}).value || '';
      const defaultModel = gatewayCurrentDefaultModel();
      const resultEl = document.getElementById('gw-form-result');
      if (!name.trim()) { showToast('Gateway name is required', 'error'); return; }
      if (!endpoint.trim()) { showToast('Endpoint is required', 'error'); return; }
      if (kind === 'watsonx' && !projectId.trim()) { showToast('watsonx requires a Project ID', 'error'); return; }
      const payload = {
        name: name.trim(),
        kind: kind,
        endpoint: endpoint.trim(),
        default_model: defaultModel,
        // Always sent so clearing the field on a non-watsonx gateway persists;
        // omitempty on the server keeps it out of hive.yaml when blank.
        project_id: projectId.trim(),
        // The optional plaintext LABEL for the key (never the value). Always
        // sent (even empty) so blanking the field clears a stale name; the
        // server trims and length-bounds it, and omitempty keeps it out of
        // hive.yaml when blank.
        key_name: keyName.trim(),
      };
      // Persist the watsonx region (the preset derives the endpoint from it and
      // the server can too when the endpoint is blank).
      if (kind === 'watsonx') {
        const regionForEndpoint = (endpoint.trim().match(/^https:\/\/([^.]+)\.ml\.cloud\.ibm\.com/) || [])[1];
        if (regionForEndpoint) payload.region = regionForEndpoint;
      }
      // Only send api_key when the user typed one (empty = keep existing key).
      if (apiKey.trim()) payload.api_key = apiKey.trim();
      try {
        const res = await fetch('/api/config/governor/gateways', {
          method: 'PUT',
          headers: _inceptionAuthHeaders(),
          body: JSON.stringify(payload)
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          showToast(data.error || ('Failed to save (HTTP ' + res.status + ')'), 'error');
          return;
        }
        // Surface the server's live save-time probe inline.
        if (data.probe) {
          _gatewayProbeResults[payload.name] = data.probe;
          if (resultEl) showGatewayProbe(resultEl, data.probe);
        }
        showToast('Gateway "' + payload.name + '" saved', 'success');
        closeGatewayForm();
        // The server carries the legacy governor.litellm block along with the
        // "litellm" gateway (gateways.go legacyFollowsGateway); mirror that in
        // the loaded config so the legacy section and its divergence warning
        // reflect the new endpoint without a page reload.
        if (payload.kind === 'litellm' && String(payload.name).toLowerCase() === 'litellm' && _configState.data) {
          _configState.data.litellm = Object.assign({}, _configState.data.litellm || {}, { endpoint: payload.endpoint });
          const legacyInput = document.querySelector('#legacy-litellm-section input[data-arg0="litellm"][data-arg1="endpoint"]');
          if (legacyInput) legacyInput.value = payload.endpoint;
        }
        loadGateways();
        // Close the loop back to the agent that sent the operator here: now
        // that the key is stored, re-run discovery for this method and push the
        // result into the agent model dropdowns, so a model can be picked
        // immediately with no manual refresh. Force-bypasses the TTL cache
        // because the key that makes discovery succeed was just written.
        refreshMethodModelsAfterGatewaySave(payload.kind, payload.name);
      } catch (e) {
        showToast('Failed to save gateway: ' + e.message, 'error');
      }
    }

    function renderGovLiteLLM(litellm) {
      // The server never returns the key VALUE — only hasKey, a masked
      // tail hint ("••••WMg"), and the store it resolved from. The API
      // Key input always starts EMPTY (never pre-filled): typing a value
      // replaces the stored key, leaving it blank keeps it.
      const keyHash = litellm.keySHA256 ? ` — SHA256: <span title="${esc(litellm.keySHA256)}">${esc(litellm.keySHA256.slice(0, 12))}</span>` : '';
      const keyLine = litellm.hasKey
        ? `Key detected: yes${keyHash} — from ${esc(litellmKeySourceLabel(litellm.keySource))}`
        : 'Key detected: no — paste your gateway key above';
      // Pre-guardrail leak remediation: a key VALUE previously pasted into
      // the env-name/file fields comes back MASKED from the server with a
      // LooksLikeKey flag. Render the input empty (never echo even the
      // masked form as an editable value) plus a warning to move the key.
      const keyEnvWarning = litellm.apiKeyEnvLooksLikeKey
        ? `<div style="font-size:0.72rem;margin-top:3px;color:var(--red)">The saved value here (${esc(litellm.apiKeyEnv || '')}) looks like a key VALUE, not an environment variable name — move it to the API Key field above and Save; storing a key clears this field automatically.</div>`
        : '';
      // hive#18533: a configured path outside the allowed secret dirs is never
      // read; say so and name the key source actually in use.
      const keyFileWarning = litellm.apiKeyFileLooksLikeKey
        ? `<div style="font-size:0.72rem;margin-top:3px;color:var(--red)">The saved value here (${esc(litellm.apiKeyFile || '')}) looks like a key VALUE, not a file path — move it to the API Key field above and Save.</div>`
        : (litellm.apiKeyFileAllowed === false
          ? `<div style="font-size:0.72rem;margin-top:3px;color:var(--red)">This path is outside the allowed secret dirs (${esc((litellm.allowedKeyFileDirs || []).join(', '))}) and is ignored: ${esc(litellm.keySourceDescription || '')}. Mount the Secret under an allowed dir and point this field at the file there.</div>`
          : '');
      const keyEnvValue = litellm.apiKeyEnvLooksLikeKey ? '' : (litellm.apiKeyEnv || '');
      const keyFileValue = litellm.apiKeyFileLooksLikeKey ? '' : (litellm.apiKeyFile || '');
      return `
        <div class="config-field">
          <label>Endpoint URL ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Endpoint URL', `Base URL of the LiteLLM proxy (e.g. https://litellm.example.com). Agents reach it through the hive's inference translator — the MITM proxy stays in the path. The HIVE_LITELLM_ENDPOINT env var overrides this at runtime.`)}</label>
          <input type="text" value="${esc(litellm.endpoint || '')}" placeholder="https://litellm.example.com" data-change-action="markDirty" data-arg0="litellm" data-arg1="endpoint" data-arg-types="s,s,v">
        </div>
        <div class="config-field">
          <label>API Key ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'API Key', `Paste the key from your gateway/provider. It is stored privately on this hive (owner-only file on the persistent volume, plus the hive's Kubernetes Secret when available) — never in hive.yaml, logs, or config downloads. Saving runs a live connection test.`)}</label>
          <input type="password" value="" placeholder="${litellm.hasKey ? '(key is set — enter a new key to replace it)' : 'sk-...'}" autocomplete="new-password" data-change-action="markDirty" data-arg0="litellm" data-arg1="apiKey" data-arg-types="s,s,w">
          <div style="font-size:0.72rem;margin-top:var(--sp-2);color:${litellm.hasKey ? 'var(--green)' : 'var(--red)'}">${keyLine}</div>
        </div>
        <div class="config-field">
          <label>Default Model ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Default Model', `Model used when an agent on the litellm backend has no model selected. Populated from the models discovered on the configured endpoint — choose "Custom…" to type an id the gateway does not list yet.`)}</label>
          <div id="litellm-default-model-field">${litellmDefaultModelFieldHtml(litellm.defaultModel || '')}</div>
        </div>
        <details style="margin:var(--sp-2) var(--sp-0) var(--sp-4)">
          <summary style="cursor:pointer;font-size:var(--fs-sm);color:var(--muted)">Advanced — self-hosted key sources &amp; proxy options</summary>
          <div class="config-field" style="margin-top:10px">
            <label>Read Key From Environment Variable ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Read Key From Environment Variable', `For self-hosted operators who manage the key outside the dashboard. Takes the NAME of an environment variable — never the key itself.`)}</label>
            <input type="text" value="${esc(keyEnvValue)}" placeholder="HIVE_LITELLM_API_KEY" data-change-action="onLitellmKeyEnvChange" data-arg-types="t">
            <div style="font-size:0.7rem;margin-top:3px;color:var(--muted)">Enter the NAME of an environment variable on the hive container that contains your key (self-hosted installs). Hosted users: paste your key in the API Key field above instead.</div>
            ${keyEnvWarning}
          </div>
          <div class="config-field">
            <label>Read Key From File Path ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Read Key From File Path', `For self-hosted operators. Path to a mounted file containing the key (e.g. a Kubernetes Secret mount).`)}</label>
            <input type="text" value="${esc(keyFileValue)}" placeholder="/secrets/litellm_api_key" data-change-action="onLitellmKeyFileChange" data-arg-types="t">
            <div style="font-size:0.7rem;margin-top:3px;color:var(--muted)">Path to a file that contains your key, such as a Kubernetes Secret mount (self-hosted installs). Hosted users: paste your key in the API Key field above instead.</div>
            ${keyFileWarning}
          </div>
          <div class="config-field">
            <label>CA Bundle Path ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'CA Bundle Path', `Optional PEM file for a private CA (e.g. an internal VPC endpoint). Certificate verification is never disabled — the CA is added to the trust pool.`)}</label>
            <input type="text" value="${esc(litellm.caBundle || '')}" placeholder="/secrets/litellm-ca.pem" data-change-action="markDirty" data-arg0="litellm" data-arg1="caBundle" data-arg-types="s,s,v">
          </div>
          <div class="config-toggle">
            <div class="config-toggle-switch ${litellm.localProxy ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="litellm" data-key="localProxy"></div>
            <span class="config-toggle-label">Local Proxy Fallback ${settingHelpMark('hosted-hub', 'configure-model-gateways-and-keys', 'Local Proxy Fallback', `Run the bundled litellm binary as a local translator (config at /data/litellm/config.yaml). Off by default — the hive's Go translator forwards directly to the remote endpoint.`)}</span>
          </div>
        </details>
        <div class="mt-5">
          <button class="hv-btn btn-primary btn-sm" data-action="testLiteLLMConnection">Test Connection</button>
          <div id="litellm-test-result" style="display:none;font-size:var(--fs-sm);margin-top:var(--sp-4);white-space:pre-wrap"></div>
        </div>`;
    }

    async function testLiteLLMConnection() {
      const toast = showToast('Testing LiteLLM connection…', 'info', true);
      try {
        // Live probe only (/v1/models with the same key resolution the
        // translator uses). The old /api/inference/models path silently
        // substituted the static fallback aliases, reporting "OK — 7
        // models" against gateways that 401'd everything.
        const resp = await fetch('/api/config/governor/litellm/test', {
          method: 'POST',
          headers: _inceptionAuthHeaders()
        });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) {
          dismissToast(toast, data.error || 'LiteLLM endpoint not configured — save the endpoint first', 'error');
          return;
        }
        const r = showLiteLLMTestResult(data.probe || { ok: false, error: 'no probe result returned' });
        dismissToast(toast, r.msg, r.ok ? 'success' : 'error');
      } catch (e) {
        dismissToast(toast, 'LiteLLM test failed: ' + e.message, 'error');
      }
    }

    /* renderHubDashboardURLField (#7451): hub.dashboard_url is a SETTING only
       on a spoke that owns its own hostname. On a hub-managed spoke the hub's
       ingress terminates the host and the heartbeat pushes the vanity URL, so
       an edit here is reverted by the next beat — and until it is, the value
       is the second-choice OAuth callback origin (oauth_origin.go): a typo
       locks the operator out of the dashboard they typed it into. The server
       says who owns it (dashboard_url_owner) and refuses a hub-owned change
       with 409; this renders it read-only with the provenance spelled out,
       the way the auto-update block does, and points at dashboard.public_url —
       the operator-owned field that already wins for OAuth and is never
       overwritten — for anyone who genuinely needs a different host. */
    function renderHubDashboardURLField(hub, dashUrl) {
      if (hub.dashboard_url_owner !== 'hub') {
        return `
        <div class="config-field">
          <label>Dashboard URL ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Dashboard URL', `Public URL of this hive's dashboard, as reported to the hub.`)}</label>
          <input type="text" value="${esc(dashUrl)}" data-change-action="markDirty" data-arg0="hub" data-arg1="dashboard_url" data-arg-types="s,s,v">
        </div>`;
      }
      const publicUrl = hub.public_url || '';
      return `
        <div class="config-field">
          <label>Dashboard URL ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Dashboard URL', `The public URL the hub serves this dashboard at. Owned by the hub: it is delivered on the heartbeat and any local edit is reverted by the next one. To serve the dashboard from a different host, set dashboard.public_url — it takes precedence for OAuth and is never overwritten.`)}</label>
          <input type="text" id="hub-dashboard-url" value="${esc(dashUrl)}" readonly disabled style="opacity:0.7">
          <div class="muted-xs mt-2">Owned by the hub (heartbeat) — read-only here.${publicUrl ? ' Local override in effect for OAuth: dashboard.public_url = ' + esc(publicUrl) : ''}</div>
        </div>`;
    }

    function contribRepoShortName(repoFull) {
      return String(repoFull || '').split('/').pop();
    }

    function contribRepoWildcardMatch(text, pattern) {
      text = String(text || '').toLowerCase();
      pattern = String(pattern || '').toLowerCase();
      if (pattern === '*') return true;
      if (pattern.indexOf('*') < 0) return text.indexOf(pattern) >= 0;
      var parts = pattern.split('*');
      var idx = 0;
      for (var i = 0; i < parts.length; i++) {
        var part = parts[i];
        if (!part) continue;
        var found = text.indexOf(part, idx);
        if (found < 0) return false;
        idx = found + part.length;
      }
      if (pattern.charAt(0) !== '*' && text.indexOf(parts[0]) !== 0) return false;
      var last = parts[parts.length - 1];
      if (pattern.charAt(pattern.length - 1) !== '*' && last && text.slice(-last.length) !== last) return false;
      return true;
    }

    function contribRepoIsRegexEntry(entry) {
      entry = String(entry || '').trim();
      return entry.length > 1 && entry.charAt(0) === '/' && entry.charAt(entry.length - 1) === '/';
    }

    // Mirrors config.RepoMatchesAny: a plain entry must equal the full or bare
    // name (case-insensitive); * globs and /regex/ entries match either form.
    function contribRepoDisabledEntryMatches(repoFull, entry) {
      const full = String(repoFull || '');
      const short = contribRepoShortName(full);
      entry = String(entry || '').trim();
      if (!entry) return false;
      if (contribRepoIsRegexEntry(entry)) {
        var re;
        try { re = new RegExp(entry.slice(1, -1), 'i'); } catch (e) { return false; }
        return re.test(full) || re.test(short);
      }
      if (entry.indexOf('*') >= 0) return contribRepoWildcardMatch(full, entry) || contribRepoWildcardMatch(short, entry);
      entry = entry.toLowerCase();
      return full.toLowerCase() === entry || short.toLowerCase() === entry;
    }

    function contribRepoMatchingDisabledEntries(repoFull, disabled) {
      return (disabled || []).filter(function(entry) { return contribRepoDisabledEntryMatches(repoFull, entry); });
    }
