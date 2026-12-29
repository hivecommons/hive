    // ── Config Interaction Helpers ──
    function markDirty(section, key, value) {
      if (!_configState.dirty[section]) _configState.dirty[section] = {};
      _configState.dirty[section][key] = value;
    }

    function toggleConfigSwitch(el, section, key) {
      if (!el || el.classList.contains('disabled') || el.dataset.disabled === 'true') return;
      const isOn = el.classList.toggle('on');
      if (el.hasAttribute('aria-checked')) el.setAttribute('aria-checked', isOn ? 'true' : 'false');
      if (section === 'merge-train') {
        el.setAttribute('aria-checked', String(isOn));
        markDirtyMergeTrain(key, isOn);
        return;
      }
      if (section === 'native-queue') {
        el.setAttribute('aria-checked', String(isOn));
        markDirtyNativeQueue(key, isOn);
        return;
      }
      if (section === 'train-pull-request') {
        markDirtyTrainPullRequest(key, isOn);
        return;
      }
      if (section === 'merge-train-stack') {
        el.setAttribute('aria-checked', String(isOn));
        markDirtyMergeTrainStack(key, isOn);
        return;
      }
      // dashboard.sessions.* is one nested block under the dashboard section.
      if (section === 'dashboard-sessions') {
        el.setAttribute('aria-checked', String(isOn));
        markDashboardSessions(key, isOn);
        return;
      }
      markDirty(section, key, isOn);
      if (section === 'dashboard' && key === 'experiment_lab') noteExperimentLabToggle(isOn);
      if (section === 'review' && (key === 'fan_out' || key === 'combined_perspectives')) refreshReviewerAgentSummary();
      if (section === 'general' && key === 'sandboxEnabled' && typeof onSandboxToggle === 'function') onSandboxToggle(isOn);
    }

    function markCSVDirty(section, key, value) {
      const arr = String(value || '').split(',').map(s => s.trim()).filter(Boolean);
      markDirty(section, key, arr);
    }

    function markBoolDirty(section, key, value) {
      markDirty(section, key, value === true || value === 'true');
    }

    function markDirtyMergeTrain(key, value) {
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).merge_train || {};
      markDirty('auto-merge', 'merge_train', Object.assign({}, staged, { [key]: value }));
    }

    function markDirtyNativeQueue(key, value) {
      if (key === 'repos' || key === 'bases') value = String(value).split(',').map(s => s.trim()).filter(Boolean);
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).native_merge_queue || {};
      markDirty('auto-merge', 'native_merge_queue', Object.assign({}, staged, { [key]: value }));
    }

    // Settings → Features → Auto-merge → Merge train → "Train pull request"
    // (hivecommons/hive#26688). Only the edited keys are staged, so a save
    // leaves the others as they are.
    function markDirtyTrainPullRequest(key, value) {
      if (key === 'repos' || key === 'bases') value = String(value).split(',').map(s => s.trim()).filter(Boolean);
      else if (key === 'batch_size' || key === 'max_builds') value = Math.max(0, Math.floor(Number(value) || 0));
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).train_pull_request || {};
      markDirty('auto-merge', 'train_pull_request', Object.assign({}, staged, { [key]: value }));
    }

    // Settings → Features → Auto-merge → Merge train → "tested as a stack"
    // (hivecommons/hive#26342). The stack block stages under
    // dirty['auto-merge'].merge_train.stack, so it rides the same PUT as the
    // merge-train toggle. Repos is the FULL desired opt-in list: a row edit
    // starts it from the saved list when nothing is staged yet.
    function _markDirtyMergeTrainStack(mutate) {
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).merge_train || {};
      const saved = ((((_configState.data || {}).auto_merge || {}).merge_train || {}).stack || {});
      const stack = Object.assign({}, staged.stack || {});
      if (!Array.isArray(stack.repos)) stack.repos = Array.isArray(saved.repos) ? saved.repos.map(r => ({ repo: r.repo, required_checks: (r.required_checks || []).slice(), depth: Number(r.depth) || 0 })) : [];
      mutate(stack);
      markDirty('auto-merge', 'merge_train', Object.assign({}, staged, { stack: stack }));
    }
    function markDirtyMergeTrainStack(key, value) {
      if (key === 'depth' || key === 'max_per_repo') value = Math.max(0, Math.floor(Number(value) || 0));
      _markDirtyMergeTrainStack(stack => { stack[key] = value; });
    }
    function markDirtyMergeTrainStackRepo(repo, field, value) {
      _markDirtyMergeTrainStack(stack => {
        const i = stack.repos.findIndex(r => String(r.repo).toLowerCase() === String(repo).toLowerCase());
        if (field === 'enabled') {
          // Toggling a repository off removes it from the desired list; the
          // server validates that one left on names at least one check.
          if (!value && i >= 0) stack.repos.splice(i, 1);
          else if (value && i < 0) stack.repos.push({ repo: repo, required_checks: [], depth: 0 });
          return;
        }
        const row = i >= 0 ? Object.assign({}, stack.repos[i]) : { repo: repo, required_checks: [], depth: 0 };
        if (field === 'required_checks') row.required_checks = String(value).split(',').map(s => s.trim()).filter(Boolean);
        else if (field === 'depth') row.depth = Math.max(0, Math.floor(Number(value) || 0));
        if (i >= 0) stack.repos[i] = row; else stack.repos.push(row);
      });
    }

    // Review label gate (Settings → Features → Review Gate → "Only review
    // labelled PRs"): the toggle shows/hides the label input; the saved value
    // is review.require_labels, where an empty list means off.
    function parseReviewRequireLabels(text) {
      const seen = new Set();
      return String(text || '').split(',').map(l => l.trim()).filter(l => {
        if (!l) return false;
        const k = l.toLowerCase();
        if (seen.has(k)) return false;
        seen.add(k);
        return true;
      });
    }
    function toggleReviewRequireLabels(el) {
      if (!el || el.classList.contains('disabled') || el.dataset.disabled === 'true') return;
      const isOn = el.classList.toggle('on');
      const field = document.getElementById('rv-require-labels-field');
      if (field) field.hidden = !isOn;
      const input = document.getElementById('rv-require-labels');
      markDirty('review', 'require_labels', isOn ? parseReviewRequireLabels(input && input.value) : []);
      if (isOn && input) input.focus({ preventScroll: true });
    }
    function markDirtyReviewRequireLabels(text) {
      markDirty('review', 'require_labels', parseReviewRequireLabels(text));
    }

    function markDirtyReviewFixerFallbackAgents(text) {
      markDirty('review', 'fixer_fallback_agents', String(text || '').split(',').map(s => s.trim()).filter(Boolean));
    }

    // review.spare_ci_pending (#21829): never (stored as unset), always, or
    // when_headroom_above:<pct>.
    function reviewSpareCIPendingParts(value) {
      const raw = String(value || '').trim().toLowerCase();
      const m = raw.match(/^when_headroom_above\s*:\s*([0-9.]+)$/);
      if (m) return { mode: 'when_headroom_above', pct: m[1] };
      return { mode: raw === 'always' ? 'always' : 'never', pct: '' };
    }
    function markDirtyReviewSpareCIPending() {
      const modeEl = document.getElementById('rv-spare-ci-pending-mode');
      const pctEl = document.getElementById('rv-spare-ci-pending-pct');
      const field = document.getElementById('rv-spare-ci-pending-pct-field');
      const mode = modeEl ? modeEl.value : 'never';
      const threshold = mode === 'when_headroom_above';
      if (field) field.hidden = !threshold;
      if (threshold && pctEl && pctEl.value === '') pctEl.value = '20';
      markDirty('review', 'spare_ci_pending', threshold ? 'when_headroom_above:' + Number(pctEl ? pctEl.value : 20) : mode);
    }

    // Reviewer agents pick-list (Settings → Features → Review Gate →
    // Reviewers, #13460). The checked rows become review.reviewer_agents; an
    // empty selection means "keyword scan", mirroring the server.
    function markDirtyReviewerAgents() {
      const names = Array.from(document.querySelectorAll('#rv-reviewer-agents .rv-reviewer-row'))
        .filter(row => { const cb = row.querySelector('.rv-reviewer-on'); return cb && cb.checked; })
        .map(row => row.dataset.reviewer).filter(Boolean);
      markDirty('review', 'reviewer_agents', names);
      refreshReviewerAgentSummary();
    }

    // reviewerAgentEligibility mirrors dashboardAgentReviewCapable: an
    // available agent is eligible when it is ticked, or when nothing is
    // ticked and it matches the "review" keyword scan.
    function reviewerAgentEligibility(rows) {
      const ticked = rows.filter(r => r.checked);
      const eligible = (ticked.length ? ticked : rows.filter(r => r.keyword)).filter(r => r.available);
      const engines = new Set(eligible.map(r => r.engine).filter(Boolean));
      return { explicit: ticked.length > 0, eligible, engines };
    }

    function refreshReviewerAgentSummary() {
      const root = document.getElementById('rv-reviewer-agents');
      if (!root) return;
      const rows = Array.from(root.querySelectorAll('.rv-reviewer-row')).map(row => {
        const cb = row.querySelector('.rv-reviewer-on');
        return { checked: !!(cb && cb.checked), engine: row.dataset.engine || '', available: row.dataset.available === '1', keyword: row.dataset.keyword === '1' };
      });
      const { explicit, eligible, engines } = reviewerAgentEligibility(rows);
      const isOn = key => { const sw = document.querySelector(`.config-toggle-switch[data-section="review"][data-key="${key}"]`); return !!(sw && sw.classList.contains('on')); };
      const fanOut = isOn('fan_out');
      const combined = isOn('combined_perspectives');
      const summary = root.querySelector('#rv-reviewer-summary');
      if (summary) {
        const n = eligible.length;
        const e = engines.size;
        summary.textContent = `${n} review-capable agent${n === 1 ? '' : 's'} ${explicit ? 'selected' : 'by keyword'} on ${e} engine${e === 1 ? '' : 's'}.`;
      }
      const warn = root.querySelector('#rv-reviewer-engine-warn');
      if (warn) warn.hidden = !(fanOut && eligible.length > 0 && engines.size < 2);
      const note = root.querySelector('#rv-reviewer-combined-note');
      if (note) note.hidden = !(fanOut && combined);
    }

    /* Sentinel dirty-tracking: the security PUT takes a nested `sentinel`
       object with "absent means unchanged" fields, so edits are merged into
       one bag rather than flattened into the security section. */
    function sentinelState() {
      const d = _configState.data || {};
      d.security = d.security || {};
      d.security.sentinel = d.security.sentinel || {};
      return d.security.sentinel;
    }
    function markSentinelDirty(key, value) {
      if (!_configState.dirty.security) _configState.dirty.security = {};
      const bag = _configState.dirty.security.sentinel || {};
      bag[key] = value;
      _configState.dirty.security.sentinel = bag;
      sentinelState()[key] = value;
    }
    function toggleSentinelEnabled(el) {
      if (!el) return;
      const isOn = el.classList.toggle('on');
      markSentinelDirty('enabled', isOn);
      renderConfigTab('Security');
    }
    function toggleSentinelBehavior(el) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      const sn = sentinelState();
      sn.behaviors = (sn.behaviors || []).map(b => b.name === el.dataset.rule ? Object.assign({}, b, { enabled: isOn }) : b);
      markSentinelDirty('disabledBehaviors', sn.behaviors.filter(b => !b.enabled).map(b => b.name));
    }
    function toggleSentinelTrustedAuthorsBlock(el) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      markSentinelDirty('trustedAuthorsBlock', isOn);
    }
    /* sentinel.auto_refine.enabled (#22248): opt-in, default off. Re-renders
       so the N and cap inputs follow the toggle. */
    function toggleSentinelAutoRefine(el) {
      if (!el || el.classList.contains('disabled')) return;
      const isOn = el.classList.toggle('on');
      markSentinelDirty('autoRefineEnabled', isOn);
      renderConfigTab('Security');
    }
    function resetSentinelPaths() {
      const sn = sentinelState();
      sn.sensitivePaths = (sn.defaultSensitivePaths || []).slice();
      sn.sensitivePathsDefault = true;
      /* An empty list tells the backend to drop the override. */
      markSentinelDirty('sensitivePaths', []);
      renderConfigTab('Security');
    }
    /* Security → Sentinel → Sensitive files per repository. Stages one
       repository's project.repo_policies[].sentinel_sensitive_paths under
       sentinel.repoSensitivePaths: hive-wide sends null (clears it), "flag
       no paths" sends [], own list sends the box's globs. It does not touch
       sentinelState(), whose repoSensitivePaths is the saved list. */
    function markSentinelRepoPathsRow(el) {
      const row = el && el.closest ? el.closest('.sn-repo-paths-row') : null;
      if (!row || !row.dataset.repo) return;
      const mode = row.querySelector('.sn-repo-paths-mode');
      const list = row.querySelector('.sn-repo-paths-list');
      const m = mode ? mode.value : 'hive';
      if (list) list.disabled = m !== 'own';
      const lines = list ? String(list.value || '').split('\n').map(l => l.trim()).filter(Boolean) : [];
      if (!_configState.dirty.security) _configState.dirty.security = {};
      const bag = _configState.dirty.security.sentinel || {};
      bag.repoSensitivePaths = Object.assign({}, bag.repoSensitivePaths || {}, { [row.dataset.repo]: m === 'hive' ? null : (m === 'none' ? [] : lines) });
      _configState.dirty.security.sentinel = bag;
    }
    function markSentinelPathsFromText(text) {
      const lines = String(text || '').split('\n').map(l => l.trim()).filter(Boolean);
      /* An emptied box restores defaults rather than disabling the rule. */
      markSentinelDirty('sensitivePaths', lines);
    }

    function toggleContributorPRBaseSync(el) {
      if (!el || el.classList.contains('disabled') || el.dataset.disabled === 'true') return;
      const isOn = el.classList.toggle('on');
      markDirty('review', 'contributor_prs', { base_sync: isOn });
    }

    function toggleOwnThreadsResolveFixedBlocking(el) {
      if (!el || el.classList.contains('disabled') || el.dataset.disabled === 'true') return;
      const isOn = el.classList.toggle('on');
      markDirty('review', 'own_threads', { resolve_fixed_blocking: isOn });
    }

    // markDirtyRecommendations reads the three Recommendations controls and
    // stages them as one object, because the server takes review
    // recommendations as a whole sub-object (an absent key there means "leave
    // the block alone", so a partial object would look like a deliberate
    // clear of the fields it omitted).
    // markDirtyPerspectives reads every perspective row and stages the
    // selection and the prompts as a pair. Selection is sent as the explicit
    // checked list; if every built-in is checked and nothing custom exists,
    // it is sent empty, which the server treats as "all built-ins" — so a hive
    // that never touched this keeps the default even after a save.
    // 'Severity & backlog' (#11088): review.severity and review.backlog are
    // sub-objects on the owner-only PUT /api/config/review. Presets only set
    // block_at; the destination selector offers, and shows the fields of,
    // the active work source only.
    const REVIEW_SEVERITY_PRESETS = [
      { blockAt: 'P2', label: 'Strict (P0–P2 block)' },
      { blockAt: 'P1', label: 'Ship fast (P0–P1 block)' },
      { blockAt: 'P3', label: 'Everything blocks' },
    ];
    const REVIEW_BACKLOG_DESTINATIONS = [
      { value: 'github_issue', label: 'GitHub issue', workSource: '' },
      { value: 'github_project', label: 'GitHub Projects column', workSource: 'github_projects' },
      { value: 'linear', label: 'Linear issue', workSource: 'linear' },
      { value: 'jira', label: 'Jira ticket', workSource: 'jira' },
    ];
    function reviewSeverityState() {
      const d = _configState.data || (_configState.data = {});
      d.review = d.review || {};
      d.review.severity = d.review.severity || {};
      d.review.backlog = d.review.backlog || {};
      return d.review;
    }
    function reviewBacklogDestinationsFor(workSource) {
      const ws = String(workSource || '').toLowerCase();
      return REVIEW_BACKLOG_DESTINATIONS.filter(o => !o.workSource || o.workSource === ws);
    }
    function renderReviewSeverityBacklog(rv) {
      const sev = (rv && rv.severity) || {};
      const bl = (rv && rv.backlog) || {};
      const ws = ((_configState.data || {}).work_source || {}).type || '';
      const canEdit = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = canEdit ? '' : ' disabled';
      const blockAt = sev.block_at || '';
      const commentBelow = sev.comment_below !== false;
      const backlogBelow = sev.backlog_below !== false;
      const dests = reviewBacklogDestinationsFor(ws);
      const dest = dests.some(o => o.value === bl.destination) ? bl.destination : 'github_issue';
      const labels = Array.isArray(bl.labels) ? bl.labels : ['origin/reviewer'];
      const minSeverity = ['P0', 'P1', 'P2', 'P3'].includes(String(bl.min_severity || '').toUpperCase()) ? String(bl.min_severity).toUpperCase() : '';
      const presetBtns = REVIEW_SEVERITY_PRESETS.map(p => `<button type="button" class="hv-btn ${blockAt === p.blockAt ? 'btn-primary' : 'btn-secondary'} btn-sm btn-small" data-action="applyReviewSeverityPreset" data-arg0="${p.blockAt}" aria-pressed="${blockAt === p.blockAt ? 'true' : 'false'}"${dis}>${esc(p.label)}</button>`).join(' ');
      const toggle = (key, on, label, tip) => `<div class="config-toggle mt-3">
              <div class="config-toggle-switch ${on ? 'on' : ''}${canEdit ? '' : ' disabled'}" data-action="toggleReviewSeverityFlag" data-arg0="${key}" data-arg-types="s" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">${label} ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', label, `${tip}`)}</span>
            </div>`;
      let destFields = '';
      if (dest === 'github_project') {
        destFields = `<div class="config-field mt-3"><label>Projects column (status option) id ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Projects column (status option) id', `review.backlog.project_column_id: the GitHub Projects v2 status option new backlog items land in. Required for this destination.`)}</label>
              <input type="text" id="review-backlog-project-column" value="${esc(bl.project_column_id || '')}" placeholder="e.g. f75ad846" data-change-action="markDirtyReviewBacklog" data-arg0="project_column_id" data-arg-types="s,w"${dis}></div>`;
      } else if (dest === 'linear') {
        destFields = `<div class="config-field mt-3"><label>Linear state ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Linear state', `review.backlog.linear_state: the workflow state new backlog issues are created in, on the work source&apos;s Linear team. Blank uses the team&apos;s default state.`)}</label>
              <input type="text" id="review-backlog-linear-state" value="${esc(bl.linear_state || '')}" placeholder="Backlog" data-change-action="markDirtyReviewBacklog" data-arg0="linear_state" data-arg-types="s,w"${dis}></div>`;
      } else if (dest === 'jira') {
        destFields = `<div class="config-field mt-3"><label>Jira status ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Jira status', `review.backlog.jira_status: the status new backlog tickets are moved to in the work source&apos;s Jira project. Blank leaves the project&apos;s initial status.`)}</label>
              <input type="text" id="review-backlog-jira-status" value="${esc(bl.jira_status || '')}" placeholder="To Do" data-change-action="markDirtyReviewBacklog" data-arg0="jira_status" data-arg-types="s,w"${dis}></div>`;
      }
      return `<div id="review-severity-backlog">
          <div class="config-subgroup">Severity &amp; backlog ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Severity & backlog', `The blocking line for review findings (review.severity) and where findings below it go (review.backlog). Findings at or above the line block merge; below it they can be posted as non-blocking comments and filed as follow-up work. block_at also sets the external review-bot minimum priority unless classification.review_bots.min_priority is set explicitly. Owner only.`)}</div>
          <div class="config-field">
            <label>Blocking line</label>
            <div id="review-severity-presets">${presetBtns}</div>
            <select id="review-severity-block-at" class="mt-3" data-change-action="applyReviewSeverityPreset" data-arg-types="v"${dis}>
              ${[['', 'Not set (unchanged behaviour)'], ['P1', 'P0–P1 block'], ['P2', 'P0–P2 block'], ['P3', 'P0–P3 block (everything)']].map(([v, l]) => `<option value="${v}"${blockAt === v ? ' selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
          ${toggle('comment_below', commentBelow, 'Post findings below the line as non-blocking comments', 'review.severity.comment_below (default on): findings below the blocking line are still shown on the PR, marked non-blocking.')}
          ${toggle('backlog_below', backlogBelow, 'File findings below the line to the backlog', 'review.severity.backlog_below (default on): findings below the blocking line become follow-up work in the destination below.')}
          <div class="config-field mt-3">
            <label>Backlog destination ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Backlog destination', `review.backlog.destination. Only destinations for the active work source (${esc(ws || 'github')}) are offered; GitHub issue is always available and is the fallback.`)}</label>
            <select id="review-backlog-destination" data-change-action="setReviewBacklogDestination" data-arg-types="v"${dis}>
              ${dests.map(o => `<option value="${o.value}"${dest === o.value ? ' selected' : ''}>${esc(o.label)}</option>`).join('')}
            </select>
          </div>
          ${destFields}
          <div class="config-field mt-3">
            <label>Backlog labels ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Backlog labels', `review.backlog.labels: comma-separated labels on every backlog item. Default origin/reviewer (the retired from-review and origin/review are accepted and mapped to it).`)}</label>
            <input type="text" id="review-backlog-labels" value="${esc(labels.join(', '))}" placeholder="origin/reviewer" data-change-action="markDirtyReviewBacklogLabels" data-arg-types="v"${dis}>
          </div>
          <div class="config-field mt-3">
            <label>Lowest severity filed as a backlog item ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Lowest severity filed as a backlog item', `review.backlog.min_severity: findings at or above this priority become backlog items; anything below is listed in the PR&apos;s Follow-ups comment instead. Default P2 (P3 files everything).`)}</label>
            <select id="review-backlog-min-severity" data-change-action="markDirtyReviewBacklog" data-arg0="min_severity" data-arg-types="s,v"${dis}>
              ${[['', 'Default (P0–P2)'], ['P0', 'P0 only'], ['P1', 'P0–P1'], ['P2', 'P0–P2'], ['P3', 'P0–P3 (everything)']].map(([v, l]) => `<option value="${v}"${minSeverity === v ? ' selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
          <div class="config-field mt-3">
            <label>Max backlog items per PR ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Max backlog items per PR', `review.backlog.max_per_pr: cap on items filed or re-raised from one PR over its lifetime. 0 or blank uses the default of 3 (or the retired review.backlog.max_per_pr_per_day if still set).`)}</label>
            <input type="number" id="review-backlog-max" min="0" value="${esc(String(bl.max_per_pr || ''))}" placeholder="3" data-change-action="markDirtyReviewBacklog" data-arg0="max_per_pr" data-arg-types="s,N"${dis}>
          </div>
          <div class="config-field mt-3">
            <label>Max backlog items per PR per day (retired) ${settingHelpMark('review-swarm', 'blocking-line-reviewseverity-reviewbacklog', 'Max backlog items per PR per day (retired)', `review.backlog.max_per_pr_per_day: the retired per-day cap. Still read as the lifetime cap when max_per_pr is unset. 0 or blank means not set.`)}</label>
            <input type="number" id="review-backlog-max-per-day" min="0" value="${esc(String(bl.max_per_pr_per_day || ''))}" placeholder="not set" data-change-action="markDirtyReviewBacklog" data-arg0="max_per_pr_per_day" data-arg-types="s,N"${dis}>
          </div>
        </div>`;
    }
    function rerenderReviewSeverityBacklog() {
      const host = document.getElementById('review-severity-backlog');
      if (host) host.outerHTML = renderReviewSeverityBacklog(reviewSeverityState());
    }
    function markDirtyReviewSeverity(key, value) {
      const rv = reviewSeverityState();
      rv.severity[key] = value;
      markDirty('review', 'severity', Object.assign({}, (_configState.dirty.review || {}).severity, { [key]: value }));
    }
    function applyReviewSeverityPreset(blockAt) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return;
      markDirtyReviewSeverity('block_at', blockAt || '');
      rerenderReviewSeverityBacklog();
    }
    function toggleReviewSeverityFlag(key) {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return;
      const rv = reviewSeverityState();
      markDirtyReviewSeverity(key, rv.severity[key] === false);
      rerenderReviewSeverityBacklog();
    }
    function markDirtyReviewBacklog(key, value) {
      const rv = reviewSeverityState();
      if (key === 'max_per_pr_per_day' || key === 'max_per_pr') value = Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
      if (key === 'min_severity') value = String(value || '').trim().toUpperCase();
      rv.backlog[key] = value;
      markDirty('review', 'backlog', Object.assign({}, (_configState.dirty.review || {}).backlog, { [key]: value }));
    }
    function markDirtyReviewBacklogLabels(value) {
      markDirtyReviewBacklog('labels', String(value || '').split(',').map(s => s.trim()).filter(Boolean));
    }
    function setReviewBacklogDestination(value) {
      markDirtyReviewBacklog('destination', value || 'github_issue');
      rerenderReviewSeverityBacklog();
    }

    // review.reviewers.autoscale (hivecommons/hive#14685) is a sub-object on
    // PUT /api/config/review, sent as reviewer_autoscale with only the edited
    // keys so an absent key leaves the file's value alone.
    const REVIEWER_AUTOSCALE_DEFAULTS = { min: 1, max: 4, target_backlog_per_reviewer: 2, scale_up_cycles: 2, scale_down_cycles: 5, cooldown: '5m', cpu_per_reviewer: 1, mem_per_reviewer_mb: 2048 };
    function reviewerAutoscaleState() {
      const d = _configState.data || (_configState.data = {});
      d.review = d.review || {};
      d.review.reviewers = d.review.reviewers || {};
      d.review.reviewers.autoscale = d.review.reviewers.autoscale || {};
      return d.review.reviewers.autoscale;
    }
    function markDirtyReviewerAutoscale(key, value) {
      const a = reviewerAutoscaleState();
      if (['min', 'max', 'target_backlog_per_reviewer', 'scale_up_cycles', 'scale_down_cycles', 'mem_per_reviewer_mb'].includes(key)) {
        value = Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
      } else if (key === 'cpu_per_reviewer') {
        value = Number.isFinite(value) && value > 0 ? value : 0;
      }
      a[key] = value;
      markDirty('review', 'reviewer_autoscale', Object.assign({}, (_configState.dirty.review || {}).reviewer_autoscale, { [key]: value }));
    }
    function toggleReviewerAutoscaleEnabled() {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return;
      const a = reviewerAutoscaleState();
      markDirtyReviewerAutoscale('enabled', !a.enabled);
      const host = document.getElementById('review-reviewer-autoscale');
      const fleet = document.getElementById('review-reviewer-fleet');
      if (host && fleet) fleet.remove();
      if (host) host.outerHTML = renderReviewerAutoscale((_configState.data || {}).review);
    }
    function renderReviewerAutoscale(rv) {
      const a = (rv && rv.reviewers && rv.reviewers.autoscale) || {};
      const canEdit = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = canEdit ? '' : ' disabled';
      const live = (window._lastStatus || {}).reviewerAutoscale;
      const liveLine = live && live.enabled
        ? `<p class="am-trusted-authors-note">Now: <strong>${live.current}</strong> reviewer${live.current === 1 ? '' : 's'} (target ${live.target}, band ${live.min}–${live.max})${live.draining && live.draining.length ? ', draining ' + live.draining.map(esc).join(', ') : ''}; backlog ${live.backlog}${live.oldestWait ? ', oldest ' + esc(live.oldestWait) : ''}${live.lastDecision ? ' — last: ' + esc(reviewerAutoscaleDecisionText(live.lastDecision)) : ''}</p>`
        : '';
      // Which agent the saved setting scales, as the server resolved it
      // (GET /api/config/review reviewer_autoscale). Hidden while an unsaved
      // edit to the switch or the agent would make it stale.
      const res = (rv && rv.reviewer_autoscale) || {};
      const laneHelp = settingHelpMark('review-swarm', 'reviewer-autoscale-reviewreviewersautoscale', 'Scaled agent', 'The agent whose replicas grow and shrink, as saved. With no lane agent named, the hive picks the first agent in the reviewer list, or with no list the first agent the &quot;review&quot; keyword scan admits. It never picks an agent the review gate sends no reviews to.');
      const laneLine = !(a.enabled && res.enabled) || (a.agent || '') !== (res.agent || '') ? ''
        : res.effective_agent
          ? `<p class="am-trusted-authors-note" id="review-reviewer-autoscale-lane">Scaling <strong>${esc(res.effective_agent)}</strong>${res.agent ? '' : ' (chosen by the hive)'} ${laneHelp}</p>`
          : `<p class="am-trusted-authors-note" id="review-reviewer-autoscale-lane">Not scaling any agent: ${esc(res.reason || 'no agent takes reviews from the review gate')} ${laneHelp}</p>`;
      const num = (key, yamlPath, label, help, step) => `<div class="config-field"><label>${label} ${yamlHint(yamlPath)} ${settingHelpMark('review-swarm', 'reviewer-autoscale-reviewreviewersautoscale', label, help)}</label>
              <input type="number" min="0"${step ? ' step="' + step + '"' : ''} value="${esc(String(a[key] || ''))}" placeholder="${esc(String(REVIEWER_AUTOSCALE_DEFAULTS[key]))}" data-change-action="markDirtyReviewerAutoscale" data-arg0="${key}" data-arg-types="s,N"${dis}></div>`;
      const fields = a.enabled ? `
            <div class="config-field-row mt-3">
              ${num('min', 'review.reviewers.autoscale.min', 'Min reviewers', 'The floor of active reviewer replicas. The base reviewer agent is never retired.')}
              ${num('max', 'review.reviewers.autoscale.max', 'Max reviewers', 'The ceiling of active reviewer replicas; capped at the fleet replica limit (5). Each replica is an ordinary reviewer-N agent with its own pane, token and cadence.')}
              ${num('target_backlog_per_reviewer', 'review.reviewers.autoscale.target_backlog_per_reviewer', 'Target backlog per reviewer', 'How many PRs may wait for a reviewer, per active reviewer, before the lane is behind. A PR counts as waiting when it has perspectives to review and every eligible reviewer is busy.')}
            </div>
            <div class="config-field-row mt-3">
              ${num('scale_up_cycles', 'review.reviewers.autoscale.scale_up_cycles', 'Scale-up cycles', 'Consecutive governor cycles the lane must be behind (backlog over target, or the oldest wait past the review-pending stage dwell) before a reviewer is added.')}
              ${num('scale_down_cycles', 'review.reviewers.autoscale.scale_down_cycles', 'Scale-down cycles', 'Consecutive idle cycles (nothing waiting and at least one reviewer free) before the highest replica is drained. A draining reviewer gets no new work and is retired only once its turn ends.')}
              <div class="config-field"><label>Cooldown ${yamlHint('review.reviewers.autoscale.cooldown')} ${settingHelpMark('review-swarm', 'reviewer-autoscale-reviewreviewersautoscale', 'Cooldown', 'Minimum gap between two scaling actions in either direction, e.g. 5m.')}</label>
                <input type="text" value="${esc(a.cooldown || '')}" placeholder="5m" data-change-action="markDirtyReviewerAutoscale" data-arg0="cooldown" data-arg-types="s,w"${dis}></div>
            </div>
            <div class="config-field-row mt-3">
              ${num('cpu_per_reviewer', 'review.reviewers.autoscale.cpu_per_reviewer', 'CPU per reviewer (cores)', 'The CPU one reviewer is assumed to need. A scale-up is refused when the pod cgroup has less than this free; unknown limits (no cgroup) never block.', '0.1')}
              ${num('mem_per_reviewer_mb', 'review.reviewers.autoscale.mem_per_reviewer_mb', 'Memory per reviewer (MiB)', 'The memory one reviewer is assumed to need. A scale-up is refused when the pod cgroup has less than this free.')}
              <div class="config-field"><label>Lane agent ${yamlHint('review.reviewers.autoscale.agent')} ${settingHelpMark('review-swarm', 'reviewer-autoscale-reviewreviewersautoscale', 'Lane agent', 'The base reviewer agent whose replicas scale. It must be a reviewer the review gate sends reviews to (see Reviewers above); any other agent is refused, because its replicas could not take a waiting PR. Empty picks the first agent in the reviewer list, or with no list the first agent the &quot;review&quot; keyword scan admits. Changing it retires the old agent&#39;s extra replicas and starts the new agent from its own replica count.')}</label>
                <input type="text" value="${esc(a.agent || '')}" placeholder="reviewer" data-change-action="markDirtyReviewerAutoscale" data-arg0="agent" data-arg-types="s,w"${dis}></div>
            </div>` : '';
      return `<div id="review-reviewer-autoscale" class="mt-4">
            <div class="config-toggle">
              <div class="config-toggle-switch ${a.enabled ? 'on' : ''}${canEdit ? '' : ' disabled'}" data-action="toggleReviewerAutoscaleEnabled" role="switch" aria-checked="${a.enabled ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Scale reviewers with the backlog ${yamlHint('review.reviewers.autoscale.enabled')} ${settingHelpMark('review-swarm', 'reviewer-autoscale-reviewreviewersautoscale', 'Scale reviewers with the backlog', `Off by default. On, the reviewer lane grows from Min to Max replicas while PRs wait for a free reviewer, and drains back when idle. Replicas added this way are ordinary reviewer-N agents (same role, prompt, scoped token, pane and cadence as a configured replica). Scale-ups are refused when the pod cgroup lacks CPU or memory for another reviewer, when the provider budget latch is on or provider headroom is under 10%, or when reviewer kicks are failing to reach the CLI input prompt — a saturated pod, not demand. Each decision is logged as &quot;reviewer autoscale: 2→3 reason=…&quot;. Owner only.`)}</span>
            </div>
            ${laneLine}${liveLine}${fields}
          </div>${renderReviewerFleet(rv)}`;
    }
    // review.reviewers.fleet (hivecommons/hive#27875): off unless switched on.
    function reviewerFleetState() {
      const d = _configState.data || (_configState.data = {});
      d.review = d.review || {};
      d.review.reviewers = d.review.reviewers || {};
      d.review.reviewers.fleet = d.review.reviewers.fleet || {};
      return d.review.reviewers.fleet;
    }
    function markDirtyReviewerFleet(key, value) {
      if (['min_scanners', 'max_share_percent', 'max_concurrent_reviews'].includes(key)) value = Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
      reviewerFleetState()[key] = value;
      markDirty('review', 'reviewer_fleet', Object.assign({}, (_configState.dirty.review || {}).reviewer_fleet, { [key]: value }));
    }
    function toggleReviewerFleetEnabled() {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return;
      markDirtyReviewerFleet('enabled', !reviewerFleetState().enabled);
      const host = document.getElementById('review-reviewer-fleet');
      if (host) host.outerHTML = renderReviewerFleet((_configState.data || {}).review);
    }
    function renderReviewerFleet(rv) {
      const f = (rv && rv.reviewers && rv.reviewers.fleet) || {};
      const on = !!f.enabled;
      const canEdit = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = canEdit ? '' : ' disabled';
      const help = (label, text) => settingHelpMark('review-swarm', 'idle-scanners-review-reviewreviewersfleet', label, text);
      const field = (key, yamlPath, label, text, type, placeholder, argType) => `<div class="config-field"><label>${label} ${yamlHint(yamlPath)} ${help(label, text)}</label>
              <input type="${type}"${type === 'number' ? ' min="0"' : ''} value="${esc(String(f[key] || ''))}" placeholder="${placeholder}" data-ux-tier="advanced" data-change-action="markDirtyReviewerFleet" data-arg0="${key}" data-arg-types="s,${argType}"${dis}></div>`;
      const fields = on ? `
            <div class="config-field-row mt-3">
              ${field('min_scanners', 'review.reviewers.fleet.min_scanners', 'Scanners kept scanning', 'How many of each contributor&#39;s scanner workers are never asked to review.', 'number', '1', 'N')}
              ${field('max_share_percent', 'review.reviewers.fleet.max_share_percent', 'Largest share that may review (%)', 'The largest share of each contributor&#39;s scanner workers that may review at the same time.', 'number', '50', 'N')}
              ${field('max_concurrent_reviews', 'review.reviewers.fleet.max_concurrent_reviews', 'Most reviews at once', 'When this many reviews are running on the hive, by its own reviewers, ClankeR reviewers and lent scanners together, no scanner is asked for one more.', 'number', '20', 'N')}
              ${field('check_every', 'review.reviewers.fleet.check_every', 'Check every', 'How often the waiting reviews are compared with the free reviewers, e.g. 1m. One check is one cycle.', 'text', '1m', 'w')}
            </div>` : '';
      return `<div id="review-reviewer-fleet" class="mt-4">
            <div class="config-toggle">
              <div class="config-toggle-switch ${on ? 'on' : ''}${canEdit ? '' : ' disabled'}" data-ux-tier="advanced" data-action="toggleReviewerFleetEnabled" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Idle ClankeR scanners review while reviews wait ${yamlHint('review.reviewers.fleet.enabled')} ${help('Idle ClankeR scanners review while reviews wait', 'Off by default. On, when pull requests wait and a contributor&#39;s reviewer workers are busy, that contributor&#39;s scanner workers with nothing to scan take reviews, and go back when the reviews are done. Only a contributor who holds the reviewer grant is asked. Owner only.')}</span>
            </div>${fields}
          </div>`;
    }
    function reviewerAutoscaleDecisionText(d) {
      if (!d) return '';
      const when = d.at ? ' at ' + formatDashboardTime(d.at, { hour:'2-digit', minute:'2-digit', timeZoneName:'short' }) : '';
      if (d.action === 'blocked') return `${d.from}→${d.to} blocked by ${d.reason}${when}`;
      if (d.agent) return `${d.from}→${d.to} ${d.action} ${d.agent} (${d.reason})${when}`;
      return `${d.from}→${d.to} ${d.action} (${d.reason})${when}`;
    }

    // scanner.autoscale (hivecommons/hive#21236, surfaced by #21296) is the
    // scanner-lane twin of review.reviewers.autoscale. It is a sub-object on
    // the owner-only PUT /api/config/scanner, sent with only the edited keys so
    // an absent key leaves the file's value alone.
    const SCANNER_AUTOSCALE_DEFAULTS = { min: 1, max: 4, target_backlog_per_scanner: 2, scale_up_cycles: 2, scale_down_cycles: 5, cooldown: '5m', cpu_per_scanner: 1, mem_per_scanner_mb: 2048 };
    function scannerAutoscaleState() {
      const d = _configState.data || (_configState.data = {});
      d.scanner = d.scanner || {};
      d.scanner.autoscale = d.scanner.autoscale || {};
      return d.scanner.autoscale;
    }
    function markDirtyScannerAutoscale(key, value) {
      const a = scannerAutoscaleState();
      if (['min', 'max', 'target_backlog_per_scanner', 'scale_up_cycles', 'scale_down_cycles', 'mem_per_scanner_mb'].includes(key)) {
        value = Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
      } else if (key === 'cpu_per_scanner') {
        value = Number.isFinite(value) && value > 0 ? value : 0;
      }
      a[key] = value;
      markDirty('scanner', 'autoscale', Object.assign({}, (_configState.dirty.scanner || {}).autoscale, { [key]: value }));
    }
    function toggleScannerAutoscaleEnabled() {
      if (!dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')) return;
      const a = scannerAutoscaleState();
      markDirtyScannerAutoscale('enabled', !a.enabled);
      const host = document.getElementById('scanner-autoscale');
      if (host) host.outerHTML = renderScannerAutoscale((_configState.data || {}).scanner);
    }
    function renderScannerAutoscale(sc) {
      const a = (sc && sc.autoscale) || {};
      const canEdit = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = canEdit ? '' : ' disabled';
      const live = (window._lastStatus || {}).scannerAutoscale;
      const liveLine = live && live.enabled
        ? `<p class="am-trusted-authors-note">Now: <strong>${live.current}</strong> scanner${live.current === 1 ? '' : 's'} (target ${live.target}, band ${live.min}–${live.max})${live.draining && live.draining.length ? ', draining ' + live.draining.map(esc).join(', ') : ''}; backlog ${live.backlog}${live.oldestWait ? ', oldest ' + esc(live.oldestWait) : ''}${live.lastDecision ? ' — last: ' + esc(scannerAutoscaleDecisionText(live.lastDecision)) : ''}</p>`
        : '';
      const num = (key, yamlPath, label, help, step) => `<div class="config-field"><label>${label} ${yamlHint(yamlPath)} ${settingHelpMark('review-swarm', 'scanner-autoscale-scannerautoscale', label, help)}</label>
              <input type="number" min="0"${step ? ' step="' + step + '"' : ''} value="${esc(String(a[key] || ''))}" placeholder="${esc(String(SCANNER_AUTOSCALE_DEFAULTS[key]))}" data-change-action="markDirtyScannerAutoscale" data-arg0="${key}" data-arg-types="s,N"${dis}></div>`;
      const fields = a.enabled ? `
            <div class="config-field-row mt-3">
              ${num('min', 'scanner.autoscale.min', 'Min scanners', 'The floor of active scanner replicas. The base scanner agent is never retired.')}
              ${num('max', 'scanner.autoscale.max', 'Max scanners', 'The ceiling of active scanner replicas; capped at the fleet replica limit (5). Each replica is an ordinary scanner-N agent with its own pane, token and cadence.')}
              ${num('target_backlog_per_scanner', 'scanner.autoscale.target_backlog_per_scanner', 'Target backlog per scanner', 'How many unclaimed stage/010-actionable issues may wait per active scanner before the lane is behind.')}
            </div>
            <div class="config-field-row mt-3">
              ${num('scale_up_cycles', 'scanner.autoscale.scale_up_cycles', 'Scale-up cycles', 'Consecutive governor cycles the lane must be behind (backlog over target, or the oldest wait past the actionable stage dwell) before a scanner is added.')}
              ${num('scale_down_cycles', 'scanner.autoscale.scale_down_cycles', 'Scale-down cycles', 'Consecutive idle cycles (nothing waiting and at least one scanner free) before the highest replica is drained. A draining scanner gets no new work and is retired only once its turn ends.')}
              <div class="config-field"><label>Cooldown ${yamlHint('scanner.autoscale.cooldown')} ${settingHelpMark('review-swarm', 'scanner-autoscale-scannerautoscale', 'Cooldown', 'Minimum gap between two scaling actions in either direction, e.g. 5m.')}</label>
                <input type="text" value="${esc(a.cooldown || '')}" placeholder="5m" data-change-action="markDirtyScannerAutoscale" data-arg0="cooldown" data-arg-types="s,w"${dis}></div>
            </div>
            <div class="config-field-row mt-3">
              ${num('cpu_per_scanner', 'scanner.autoscale.cpu_per_scanner', 'CPU per scanner (cores)', 'The CPU one scanner is assumed to need. A scale-up is refused when the pod cgroup has less than this free; unknown limits (no cgroup) never block.', '0.1')}
              ${num('mem_per_scanner_mb', 'scanner.autoscale.mem_per_scanner_mb', 'Memory per scanner (MiB)', 'The memory one scanner is assumed to need. A scale-up is refused when the pod cgroup has less than this free.')}
            </div>` : '';
      return `<div id="scanner-autoscale" class="mt-4">
            <div class="config-toggle">
              <div class="config-toggle-switch ${a.enabled ? 'on' : ''}${canEdit ? '' : ' disabled'}" data-action="toggleScannerAutoscaleEnabled" role="switch" aria-checked="${a.enabled ? 'true' : 'false'}"></div>
              <span class="config-toggle-label">Scale scanners with the backlog ${yamlHint('scanner.autoscale.enabled')} ${settingHelpMark('review-swarm', 'scanner-autoscale-scannerautoscale', 'Scale scanners with the backlog', `Off by default. On, the scanner lane grows from Min to Max replicas while actionable issues wait for a free scanner, and drains back when idle. Replicas added this way are ordinary scanner-N agents (same role, prompt, scoped token, pane and cadence as a configured replica). Scale-ups are refused when the pod cgroup lacks CPU or memory for another scanner, when the provider budget latch is on or provider headroom is under 10%, or when scanner kicks are failing to reach the CLI input prompt. Each decision is logged as &quot;scanner autoscale: 2→3 reason=…&quot;. Owner only.`)}</span>
            </div>
            ${liveLine}${fields}
          </div>`;
    }
    function scannerAutoscaleDecisionText(d) {
      if (!d) return '';
      const when = d.at ? ' at ' + formatDashboardTime(d.at, { hour:'2-digit', minute:'2-digit', timeZoneName:'short' }) : '';
      if (d.action === 'blocked') return `${d.from}→${d.to} blocked by ${d.reason}${when}`;
      if (d.agent) return `${d.from}→${d.to} ${d.action} ${d.agent} (${d.reason})${when}`;
      return `${d.from}→${d.to} ${d.action} (${d.reason})${when}`;
    }

    // review_bots is a sub-object on PUT /api/config/review; only
    // min_priority is editable from the dashboard (logins stay config-only).
    function markDirtyReviewBotsMinPriority(value) {
      markDirty('review', 'review_bots', { min_priority: value });
    }

    function markDirtyTrustedBots() {
      const list = Array.from(document.querySelectorAll('#am-trusted-bots .am-bot-row'))
        .filter(r => { const sw = r.querySelector('.am-bot-switch'); return sw && sw.classList.contains('on'); })
        .map(r => r.dataset.botLogin)
        .filter(Boolean);
      markDirty('auto-merge', 'trusted_bot_authors', list);
    }

    // Per-repo required CI checks (auto_merge.repos.<repo>.required_checks).
    // Staged edits travel as a repo -> list|null patch under
    // dirty['auto-merge'].repo_required_checks; null means "use the global list".
    function amRepoChecksStaged() {
      return ((_configState.dirty || {})['auto-merge'] || {}).repo_required_checks || {};
    }

    function amRepoChecksEffective() {
      const am = (_configState.data || {}).auto_merge || {};
      const out = {};
      Object.entries(am.repo_required_checks || {}).forEach(([repo, list]) => { out[repo] = list.slice(); });
      Object.entries(amRepoChecksStaged()).forEach(([repo, list]) => {
        Object.keys(out).filter(k => k.toLowerCase() === repo.toLowerCase()).forEach(k => { delete out[k]; });
        if (Array.isArray(list)) out[repo] = list.slice();
      });
      return out;
    }

    function amRepoChecksStage(repo, list) {
      const staged = Object.assign({}, amRepoChecksStaged());
      Object.keys(staged).filter(k => k.toLowerCase() === repo.toLowerCase()).forEach(k => { delete staged[k]; });
      staged[repo] = list;
      markDirty('auto-merge', 'repo_required_checks', staged);
      amRepoChecksRefresh();
    }

    function amRepoChecksParse(text) {
      return Array.from(new Set(String(text || '').split(',').map(s => s.trim()).filter(Boolean)));
    }

    function amRepoChecksHtml() {
      const data = _configState.data || {};
      const am = data.auto_merge || {};
      const staged = amRepoChecksStaged();
      const stagedKeys = new Set(Object.keys(staged).map(k => k.toLowerCase()));
      const effective = amRepoChecksEffective();
      const globalChecks = Array.isArray((((_configState.dirty || {})['auto-merge'] || {}).required_checks))
        ? _configState.dirty['auto-merge'].required_checks
        : (Array.isArray(am.required_checks) ? am.required_checks : []);
      const globalLabel = globalChecks.length ? globalChecks.map(c => `<code>${esc(c)}</code>`).join(', ') : '<em>none (merge lanes treat required checks as unknown)</em>';
      const repos = Object.keys(effective).sort();
      const rows = repos.map(repo => {
        const pending = stagedKeys.has(repo.toLowerCase()) ? ' <span class="config-help">(unsaved)</span>' : '';
        const chips = effective[repo].map(c => `<span class="am-rc-chip"><code>${esc(c)}</code> <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="amRepoChecksRemoveCheck" data-arg0="${esc(repo)}" data-arg1="${esc(c)}" data-arg-types="s,s" title="Remove ${esc(c)}">&times;</button></span>`).join(' ');
        return `<div class="am-rc-row" style="margin-top:6px"><code>${esc(repo)}</code>${pending} override: ${chips}
          <input type="text" placeholder="add check" size="18" data-change-action="amRepoChecksAddCheck" data-arg0="${esc(repo)}" data-arg-types="s">
          <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="amRepoChecksClear" data-arg0="${esc(repo)}" data-arg-types="s">use global</button></div>`;
      }).join('');
      const watched = (Array.isArray(data.repos) ? data.repos : []).filter(r => !repos.some(k => k.toLowerCase() === String(r).toLowerCase()));
      const options = watched.map(r => `<option value="${esc(r)}"></option>`).join('');
      return `<p class="config-help">Effective checks: repos without an override use the global list (${globalLabel}). A repo with an override uses only its own list.</p>
        ${rows || '<p class="config-help">No per-repo overrides.</p>'}
        <div class="am-rc-add" style="margin-top:8px">
          <input type="text" id="am-rc-repo" list="am-rc-repo-options" placeholder="owner/repo" spellcheck="false">
          <datalist id="am-rc-repo-options">${options}</datalist>
          <input type="text" id="am-rc-checks" placeholder="Validate wiki, build-gate" spellcheck="false">
          <button type="button" class="hv-btn btn-secondary btn-sm btn-small" data-action="amRepoChecksSet">set override</button>
        </div>`;
    }

    function amRepoChecksRefresh() {
      const el = document.getElementById('am-repo-checks');
      if (el) el.innerHTML = amRepoChecksHtml();
    }

    function amRepoChecksSet() {
      const repoEl = document.getElementById('am-rc-repo');
      const checksEl = document.getElementById('am-rc-checks');
      const repo = repoEl ? repoEl.value.trim() : '';
      const checks = amRepoChecksParse(checksEl ? checksEl.value : '');
      if (!/^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/.test(repo)) { if (repoEl) repoEl.focus({ preventScroll: true }); return; }
      if (!checks.length) { if (checksEl) checksEl.focus({ preventScroll: true }); return; }
      amRepoChecksStage(repo, checks);
    }

    function amRepoChecksAddCheck(repo) {
      const extra = amRepoChecksParse(this.value);
      if (!extra.length) return;
      const current = amRepoChecksEffective()[repo] || [];
      amRepoChecksStage(repo, Array.from(new Set(current.concat(extra))));
    }

    function amRepoChecksRemoveCheck(repo, check) {
      const next = (amRepoChecksEffective()[repo] || []).filter(c => c !== check);
      // An override cannot be empty; dropping the last check reverts to the global list.
      amRepoChecksStage(repo, next.length ? next : null);
    }

    function amRepoChecksClear(repo) {
      amRepoChecksStage(repo, null);
    }

    function markDirtyTrustedAuthors() {
      const enabled = document.getElementById('am-trusted-authors-enabled');
      const permission = document.getElementById('am-trusted-authors-require-github-permission');
      const role = document.getElementById('am-trusted-authors-require-role');
      const labels = document.getElementById('am-trusted-authors-exclude-labels');
      const repos = document.getElementById('am-trusted-authors-repos');
      markDirty('auto-merge', 'trusted_authors', {
        enabled: !!(enabled && enabled.classList.contains('on')),
        require_role: role ? role.value : 'merger',
        require_github_permission: !!(permission && permission.classList.contains('on')),
        exclude_labels: labels ? labels.value.split(',').map(s => s.trim()).filter(Boolean) : [],
        repos: repos ? Array.from(repos.selectedOptions).map(o => o.value).filter(Boolean) : []
      });
    }

    // Settings → Features → Auto-merge → Per-repository merge policy. Each
    // control stages its key in full: an empty selection clears the list and
    // a repo with no patterns drops out of auto_merge.human_merge_paths.
    function markDirtyAutoMergeRepoPolicy() {
      const selected = (id) => {
        const el = document.getElementById(id);
        return el ? Array.from(el.selectedOptions).map(o => o.value).filter(Boolean) : [];
      };
      if (this && this.id === 'am-require-current-base') markDirty('auto-merge', 'require_current_base', selected('am-require-current-base'));
      if (this && this.id === 'am-squash-only') markDirty('auto-merge', 'squash_only', selected('am-squash-only'));
      if (this && this.id === 'am-no-ci-ok') markDirty('auto-merge', 'no_ci_ok', selected('am-no-ci-ok'));
      if (this && this.id === 'am-allow-unprotected-base') markDirty('auto-merge', 'allow_unprotected_base', selected('am-allow-unprotected-base'));
      if (this && this.id === 'am-human-merge-owner-approval') markDirty('auto-merge', 'human_merge_owner_approval', selected('am-human-merge-owner-approval'));
      if (this && this.classList && this.classList.contains('am-human-merge-path-input')) {
        const paths = {};
        document.querySelectorAll('#am-human-merge-paths .am-human-merge-path-row').forEach(row => {
          const input = row.querySelector('.am-human-merge-path-input');
          const patterns = splitConfigLines(input ? input.value : '');
          if (row.dataset.repo && patterns.length) paths[row.dataset.repo] = patterns;
        });
        markDirty('auto-merge', 'human_merge_paths', paths);
      }
    }

    // Settings → Features → Auto-merge → Pin bumps that skip the hand merge.
    // Stages auto_merge.human_merge_pin_only in full, one entry per row; a
    // row that is off with nothing filled in drops out.
    function markDirtyAutoMergePinOnly() {
      const policies = {};
      document.querySelectorAll('#am-human-merge-pin-only .am-pin-only-row').forEach(row => {
        const enabled = row.querySelector('.am-pin-only-enabled');
        const paths = row.querySelector('.am-pin-only-paths');
        const authors = row.querySelector('.am-pin-only-authors');
        const entry = {
          enabled: !!(enabled && enabled.checked),
          paths: splitConfigLines(paths ? paths.value : ''),
          kinds: Array.from(row.querySelectorAll('.am-pin-only-kind')).filter(k => k.checked).map(k => k.value),
          trusted_authors: splitConfigLines(authors ? authors.value : '')
        };
        if (row.dataset.repo && (entry.enabled || entry.paths.length || entry.kinds.length || entry.trusted_authors.length)) policies[row.dataset.repo] = entry;
      });
      markDirty('auto-merge', 'human_merge_pin_only', policies);
    }

    // Settings → Features → Auto-merge → Branch promotions that merge
    // without a person. Stages auto_merge.promotions in full: every row
    // with anything filled in, grouped by repository; a repository with no
    // filled row drops out, which removes its rules. A half-filled row is
    // sent as is, so the server names what it is missing.
    function markDirtyAutoMergePromotions() {
      const rules = {};
      document.querySelectorAll('#am-promotions .am-promotion-row').forEach(row => {
        const val = (cls) => { const el = row.querySelector(cls); return el ? String(el.value || '').trim() : ''; };
        const rule = {
          source: val('.am-promotion-source'),
          target: val('.am-promotion-target'),
          head_ref_prefix: val('.am-promotion-prefix'),
          authors: splitConfigLines(val('.am-promotion-authors'))
        };
        if (!row.dataset.repo || (!rule.source && !rule.target && !rule.head_ref_prefix && !rule.authors.length)) return;
        (rules[row.dataset.repo] = rules[row.dataset.repo] || []).push(rule);
      });
      markDirty('auto-merge', 'promotions', rules);
    }

    function markDirtyContributorLane() {
      const enabled = document.getElementById('am-contributor-lane-enabled');
      const verdict = document.getElementById('am-contributor-lane-require-reviewer-verdict');
      const registry = document.getElementById('am-contributor-lane-registry-tiers-sufficient');
      const heldRuns = document.getElementById('am-contributor-lane-approve-held-runs');
      const workflowApproval = document.getElementById('am-contributor-lane-owner-approval-workflow-fence');
      const soak = document.getElementById('am-contributor-lane-soak-minutes');
      const labels = document.getElementById('am-contributor-lane-exclude-labels');
      const repos = document.getElementById('am-contributor-lane-repos');
      const tiers = document.getElementById('am-contributor-lane-require-tiers');
      const scope = document.getElementById('am-contributor-lane-auto-promotion-scope');
      const fenceScope = document.getElementById('am-contributor-lane-workflow-fence-scope');
      const soakMinutes = soak ? parseInt(soak.value, 10) : 30;
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).contributor_lane || {};
      markDirty('auto-merge', 'contributor_lane', Object.assign({
        enabled: !!(enabled && enabled.classList.contains('on')),
        soak_minutes: Number.isFinite(soakMinutes) && soakMinutes >= 0 ? soakMinutes : 30,
        require_reviewer_verdict: !!(verdict && verdict.classList.contains('on')),
        registry_tiers_sufficient: !!(registry && registry.classList.contains('on')),
        approve_held_runs_for_registry_trusted: !!(heldRuns && heldRuns.classList.contains('on')),
        owner_approval_releases_workflow_fence: !!(workflowApproval && workflowApproval.classList.contains('on')),
        auto_promotion_scope: scope && scope.value ? scope.value : 'hive',
        workflow_fence_scope: fenceScope && fenceScope.value ? fenceScope.value : 'all',
        exclude_labels: labels ? labels.value.split(',').map(s => s.trim()).filter(Boolean) : [],
        repos: repos ? Array.from(repos.selectedOptions).map(o => o.value).filter(Boolean) : [],
        require_tiers: tiers ? tiers.value.split(',').map(s => s.trim().toLowerCase()).filter(Boolean) : []
      }, staged.workflow_fence_scope_repos ? { workflow_fence_scope_repos: staged.workflow_fence_scope_repos } : {}));
    }

    // Settings → Features → Auto-merge → Workflow fence scope per repository.
    // Stages one repository's project.repo_policies[].workflow_fence_scope
    // inside contributor_lane: a scope sets it, '' (hive-wide) sends null,
    // which clears it. Only repositories changed here are sent.
    function markDirtyFenceScopeRepo(repo, value) {
      const staged = ((_configState.dirty || {})['auto-merge'] || {}).contributor_lane || {};
      const repos = Object.assign({}, staged.workflow_fence_scope_repos || {}, { [repo]: value ? value : null });
      markDirty('auto-merge', 'contributor_lane', Object.assign({}, staged, { workflow_fence_scope_repos: repos }));
    }

    // Settings → Features → Let hive decide → per-repository overrides. A row
    // edit is staged as {repo: true | false | null}; null means "follow the
    // hive-wide switch". decisionsDelegateSaveBody merges it into the saved map.
    function markDirtyDecisionsDelegateRepo(repo, value) {
      const staged = ((_configState.dirty || {})['decisions-delegate'] || {}).repos || {};
      const next = value === 'on' ? true : (value === 'off' ? false : null);
      markDirty('decisions-delegate', 'repos', Object.assign({}, staged, { [repo]: next }));
    }

    // decisionsDelegateSameRepo: owner/repo keys match case-insensitively, and
    // a bare name (hive.yaml may use one) matches the repository of that name.
    function decisionsDelegateSameRepo(a, b) {
      const x = String(a || '').toLowerCase();
      const y = String(b || '').toLowerCase();
      if (x === y) return true;
      if (x.includes('/') && y.includes('/')) return false;
      return x.slice(x.indexOf('/') + 1) === y.slice(y.indexOf('/') + 1);
    }

    // decisionsDelegateReposBody is the repos map a save sends. PUT
    // /api/config/decisions/delegate replaces the map whole, so it carries
    // every saved override plus the staged row edits, never the edited rows
    // alone; a row set back to hive-wide drops out.
    function decisionsDelegateReposBody(saved, staged) {
      const out = {};
      Object.entries(saved || {}).forEach(([repo, v]) => {
        if (v && typeof v.enabled === 'boolean') out[repo] = { enabled: v.enabled };
      });
      Object.entries(staged || {}).forEach(([repo, v]) => {
        Object.keys(out).forEach(k => { if (decisionsDelegateSameRepo(k, repo)) delete out[k]; });
        if (v === true || v === false) out[repo] = { enabled: v };
      });
      return out;
    }

    // decisionsDelegateEffectTimeoutValid mirrors the server's check: empty
    // (the default), or a Go duration above zero such as 30m, 1h30m or 2h.
    function decisionsDelegateEffectTimeoutValid(raw) {
      const s = String(raw || '').trim();
      if (!s) return true;
      if (!/^\+?(?:(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:ns|us|µs|μs|ms|s|m|h))+$/.test(s)) return false;
      return /[1-9]/.test(s);
    }

    // decisionsDelegateSaveBody builds the PUT body from the staged values.
    // Only staged fields are sent; an absent field is left alone by the server.
    function decisionsDelegateSaveBody(values, savedRepos) {
      const body = {};
      if (values.enabled !== undefined) body.enabled = values.enabled;
      if (values.llm_enabled !== undefined || values.llm_model !== undefined) {
        body.llm = {};
        if (values.llm_enabled !== undefined) body.llm.enabled = values.llm_enabled;
        if (values.llm_model !== undefined) body.llm.model = values.llm_model;
      }
      if (values.repos !== undefined) body.repos = decisionsDelegateReposBody(savedRepos, values.repos);
      if (values.effect_timeout !== undefined) {
        const raw = String(values.effect_timeout || '').trim();
        if (!decisionsDelegateEffectTimeoutValid(raw)) throw new Error('Let hive decide effect timeout must be a duration above zero, such as 30m or 2h, or empty for the default (30m)');
        body.effect_timeout = raw;
      }
      return body;
    }

    // Settings → Features → Code scanning issues → per-repository sweep. A row
    // edit is staged as {repo: true | false | null | 'drop'}: null means
    // "follow the hive-wide switch", and 'drop' removes a saved override for
    // a repository that is no longer in project.repos. codeScanningSaveBody
    // merges it into the saved map.
    function markDirtyCodeScanningRepo(repo, value) {
      const staged = ((_configState.dirty || {})['code-scanning'] || {}).repos || {};
      const next = value === 'on' ? true : (value === 'off' ? false : (value === 'drop' ? 'drop' : null));
      markDirty('code-scanning', 'repos', Object.assign({}, staged, { [repo]: next }));
    }

    // codeScanningReposBody is the repos map a save sends. PUT
    // /api/config/code-scanning replaces the map whole, so it carries every
    // saved override plus the staged row edits, never the edited rows alone.
    // A row edit changes only that repository's enabled: its severity, tool,
    // rule and cap overrides go back exactly as they were saved. The server
    // drops an entry that sets nothing at all.
    function codeScanningReposBody(saved, staged) {
      const out = {};
      Object.entries(saved || {}).forEach(([repo, v]) => {
        if (v && typeof v === 'object') out[repo] = Object.assign({}, v);
      });
      Object.entries(staged || {}).forEach(([repo, v]) => {
        const key = Object.keys(out).find(k => decisionsDelegateSameRepo(k, repo)) || repo;
        if (v === 'drop') {
          delete out[key];
          return;
        }
        out[key] = Object.assign({}, out[key] || {}, { enabled: v === true || v === false ? v : null });
      });
      return out;
    }

    // codeScanningSaveBody builds the PUT body from the staged values. Only
    // staged fields are sent; an absent field is left alone by the server,
    // which checks every value the way hive.yaml loading does.
    function codeScanningSaveBody(values, savedRepos) {
      const body = {};
      ['enabled', 'min_severity', 'include_tools', 'exclude_rules'].forEach(k => {
        if (values[k] !== undefined) body[k] = values[k];
      });
      if (values.max_new_issues_per_run !== undefined) {
        const cap = Number(values.max_new_issues_per_run);
        if (!Number.isInteger(cap)) throw new Error('Code scanning max new issues per pass must be a whole number (0 or empty uses the default)');
        body.max_new_issues_per_run = cap;
      }
      if (values.interval !== undefined) body.interval = String(values.interval || '').trim();
      if (values.repos !== undefined) body.repos = codeScanningReposBody(savedRepos, values.repos);
      return body;
    }

    function markDirtyPerspectives() {
      const rows = Array.from(document.querySelectorAll('#rv-perspectives .rv-perspective'));
      const builtin = ((_configState.data || {}).review || {}).builtin_perspectives || [];
      const builtinNames = builtin.map(b => b.name);
      const selected = [], prompts = {};
      for (const row of rows) {
        const name = row.dataset.perspective;
        const on = row.querySelector('.rv-perspective-on');
        const ta = row.querySelector('.rv-perspective-focus');
        if (on && on.checked) selected.push(name);
        const text = ta ? ta.value.trim() : '';
        if (text) prompts[name] = text;
      }
      const allBuiltinOnly = selected.length === builtinNames.length && builtinNames.every(n => selected.includes(n));
      markDirty('review', 'perspectives', allBuiltinOnly ? [] : selected);
      markDirty('review', 'perspective_prompts', prompts);
    }

    function markDirtyRecommendations() {
      const sw = document.getElementById('rec-enabled-switch');
      const reposEl = document.getElementById('rec-repos-input');
      const minEl = document.getElementById('rec-minready-input');
      markDirty('review', 'recommendations', {
        enabled: !!(sw && sw.classList.contains('on')),
        repos: reposEl ? reposEl.value.split(',').map(s => s.trim()).filter(Boolean) : [],
        min_ready_to_open: minEl ? (Number(minEl.value) || 0) : 0
      });
    }

    // loadReviewOutcomes fetches the review-outcome ledger summary and
    // renders the reviewed-vs-unreviewed comparison in place. It is the
    // queue-reduction evidence for the review gate: same cohort split the
    // metrics endpoint publishes, read here on demand.
    async function loadReviewOutcomes() {
      const out = document.getElementById('review-outcomes-summary');
      if (!out) return;
      out.textContent = 'Loading…';
      try {
        const res = await fetch('/api/review/outcomes?days=30');
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const d = await res.json();
        const total = (d.reviewed?.prs || 0) + (d.unreviewed?.prs || 0);
        if (!total) {
          out.textContent = 'No outcomes recorded yet — the ledger fills one row per open PR per eval cycle and resolves them as they merge or close, so give it a day.';
          return;
        }
        const hrs = v => (v && v > 0) ? `${v.toFixed(1)}h` : '—';
        const pct = (n, dnm) => dnm ? `${Math.round(100 * n / dnm)}%` : '—';
        const row = (label, g) => `<tr><td style="padding:var(--sp-1) var(--sp-4) var(--sp-1) var(--sp-0)"><strong>${esc(label)}</strong></td><td class="py-1-px-4">${g.prs}</td><td class="py-1-px-4">${g.merged} (${pct(g.merged, g.prs)})</td><td class="py-1-px-4">${g.closed}</td><td class="py-1-px-4">${g.open}</td><td class="py-1-px-4">${hrs(g.median_hours_seen_to_merge)}</td><td class="py-1-px-4">${pct(g.merged_within_72h, g.prs)}</td></tr>`;
        let html = `<table style="border-collapse:collapse;margin-top:var(--sp-2)"><thead><tr style="text-align:left"><th></th><th class="py-1-px-4">PRs</th><th class="py-1-px-4">merged</th><th class="py-1-px-4">closed</th><th class="py-1-px-4">open</th><th class="py-1-px-4">median seen→merge</th><th class="py-1-px-4">merged ≤72h</th></tr></thead><tbody>`;
        html += row('Reviewed by hive', d.reviewed || {});
        html += row('Not reviewed (control)', d.unreviewed || {});
        html += '</tbody></table>';
        const parts = [];
        if (d.reviewed?.median_hours_review_to_merge > 0) parts.push(`median review→merge ${hrs(d.reviewed.median_hours_review_to_merge)}`);
        if (d.agent_authored?.prs) parts.push(`agent-authored reviewed: ${d.agent_authored.merged}/${d.agent_authored.prs} merged`);
        if (d.human_authored?.prs) parts.push(`human-authored reviewed: ${d.human_authored.merged}/${d.human_authored.prs} merged`);
        const snaps = Array.isArray(d.snapshots) ? d.snapshots : [];
        if (snaps.length >= 2) {
          const first = snaps[0], last = snaps[snaps.length - 1];
          parts.push(`open queue ${first.open} → ${last.open} over ${snaps.length} days`);
        }
        if (parts.length) html += `<div class="mt-2">${esc(parts.join(' · '))}</div>`;
        html += `<div class="mt-2">Window: PRs first seen in the last ${d.window_days} days. Reviewed means the hive posted a review before the PR merged or closed; a review after the fact counts as control.</div>`;
        out.innerHTML = html;
      } catch (e) {
        out.textContent = `Could not load outcomes: ${e.message}`;
      }
    }

    // loadConvergenceSoak fetches the owner-only fixed-commit soak telemetry
    // (#4263) and renders a per-(commit, mode) summary so an operator can
    // compare off/shadow/enforce treatments of the same workload at a glance.
    async function loadConvergenceSoak() {
      const out = document.getElementById('convergence-soak-summary');
      if (!out) return;
      out.textContent = 'Loading…';
      try {
        const res = await fetch('/api/convergence/soak');
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const data = await res.json();
        const entries = Array.isArray(data.entries) ? data.entries : [];
        if (!entries.length) {
          out.textContent = data.mode === 'off'
            ? 'No soak telemetry: mode is off, which records no evidence by design. Switch to shadow to start collecting it.'
            : 'No soak telemetry recorded yet — it accumulates one row per eval cycle, so give it a few cycles.';
          return;
        }

        const groups = {};
        for (const e of entries) {
          const k = `${e.commit || '?'} / ${e.mode || '?'} (gen ${e.generation || 0})`;
          if (!groups[k]) groups[k] = { passes: 0, admitted: 0, blocked: 0, unknown: 0, differ: 0, latency: 0 };
          const g = groups[k];
          g.passes++; g.admitted += e.admitted || 0; g.blocked += e.blocked || 0;
          g.unknown += e.unknown || 0; g.differ += e.would_differ ? 1 : 0;
          g.latency += e.decision_latency_ms || 0;
        }
        const rows = Object.entries(groups).map(([k, g]) =>
          `<div><strong>${esc(k)}</strong>: ${g.passes} passes, ${g.admitted} admitted, ${g.blocked} blocked, ${g.unknown} unknown, ${g.differ} would-differ, avg latency ${(g.latency / g.passes).toFixed(1)}ms</div>`
        );
        // Promotion hint (#7260). The whole point of shadow is to answer one
        // question -- "would enforcing have changed anything?" -- so answer it
        // directly instead of leaving the operator to infer it from counts.
        // Only offered for a FULL ring: a handful of clean passes is not
        // evidence, and this must never talk someone into enforce early.
        const totalPasses = entries.length;
        const totalDiffer = entries.reduce((n, e) => n + (e.would_differ ? 1 : 0), 0);
        const maxEntries = data.max_entries || 0;
        if (data.mode === 'shadow') {
          if (totalDiffer > 0) {
            rows.push(`<div class="mt-2">Enforcement would have differed on <strong>${totalDiffer}</strong> of ${totalPasses} passes. Review the withheld candidates in the log before switching to enforce.</div>`);
          } else if (maxEntries > 0 && totalPasses >= maxEntries) {
            rows.push('<div class="mt-2 text-success">Safe to enforce: a full soak ring with no pass where enforcement would have differed.</div>');
          } else {
            rows.push(`<div class="mt-2">No pass would have differed so far (${totalPasses} of ${maxEntries || '?'} rows). Let the ring fill before promoting to enforce.</div>`);
          }
        }
        out.innerHTML = rows.join('');
      } catch (err) {
        out.textContent = `Failed to load soak telemetry: ${err.message}`;
      }
    }

    async function loadIntegrationOrchestration() {
      const out = document.getElementById('integration-orchestration-summary');
      if (!out) return;
      out.textContent = 'Loading authoritative observations…';
      try {
        const res = await fetch('/api/integration-orchestration', { headers: _inceptionAuthHeaders() });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const data = await res.json();
        const preparation = await fetch('/api/stage-tracker', { headers: _inceptionAuthHeaders() });
        if (preparation.ok) {
          const tracker = await preparation.json();
          data.preparation = {
            source: '/api/stage-tracker.base_preparation',
            state: Array.isArray(tracker.base_preparation) ? 'observed' : 'unavailable',
            queues: Array.isArray(tracker.base_preparation) ? tracker.base_preparation : null,
            meaning: 'Merge-train ownership/backlog only; not green or approved seats, and not native queue membership.'
          };
        } else {
          data.preparation = { state: 'unavailable', reason: `Tracker HTTP ${preparation.status}` };
        }
        // The journal compacts itself; a warning means compaction is failing
        // and observations will be (or already are) refused (#24590).
        const journal = data.journal || {};
        let warning = '';
        if (journal.warning) {
          warning = `WARNING: ${journal.warning} (${journal.records} of ${journal.record_limit} records).`;
          if (journal.compaction_error) warning += ` Last compaction error: ${journal.compaction_error}`;
          warning += '\n\n';
        }
        out.textContent = warning + JSON.stringify(data, null, 2);
      } catch (e) {
        out.textContent = `Integration observations unknown: ${e.message}`;
      }
    }

    // ── Upstream watch editor + divergence view (#9969, #11211) ─────────────
    // loadUpstreamWatch paints the editor (on/off, poll interval, add fork,
    // per-fork settings) and the per-repo divergence table from
    // /api/upstream-watch: upstream followed, watermark and last run,
    // surfaced/ported/dismissed counts, and the recent upstream refs with their
    // fork issue. Each recent PR row offers "port this" — the upstream patch
    // the fixer agent is handed when it picks the issue up. A fork with
    // upstream candidates on also lists the merged hive fix PRs the upstream
    // still lacks (#23142). Edits go to the owner-only PUT
    // /api/config/upstream-watch.
    async function loadUpstreamWatch() {
      const out = document.getElementById('upstream-watch-panel');
      if (!out) return;
      out.textContent = 'Loading…';
      try {
        const res = await fetch('/api/upstream-watch');
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const data = await res.json();
        const rows = [];
        const repos = Array.isArray(data.repos) ? data.repos : [];
        rows.push(upstreamWatchControls(data, repos));
        if (!data.configured) {
          rows.push('<div class="mt-2">No forks watched yet — pick a repo under <strong>Add fork</strong> to start following its upstream (see docs/upstream-watch.md).</div>');
          out.innerHTML = rows.join('');
          return;
        }
        if (!data.enabled) rows.push('<div class="text-warn">Configured but switched off — turn the watch on above to resume polling. The figures below are the last recorded state.</div>');
        if (data.state_error) rows.push(`<div class="text-danger">State unreadable: ${esc(data.state_error)}</div>`);
        const when = t => t ? formatDashboardDateTime(t) : '—';
        for (const repo of repos) {
          rows.push(`<div class="mt-2"><strong>${esc(repo.repo)}</strong> follows ${repo.upstream ? `<code>${esc(repo.upstream)}</code>` : '<span class="text-warn">an unresolved upstream</span>'}</div>`);
          rows.push(upstreamWatchRepoEditor(repo));
          rows.push(`<div>Watermark ${esc(when(repo.watermark))} · last run ${esc(when(repo.last_run_at))} · surfaced ${repo.surfaced || 0} · ported ${repo.ported || 0} · dismissed ${repo.dismissed || 0} · skipped ${repo.skipped || 0}</div>`);
          rows.push(upstreamCandidatesView(repo, when));
          const recent = Array.isArray(repo.recent) ? repo.recent : [];
          if (!recent.length) {
            rows.push('<div>No upstream items recorded yet.</div>');
            continue;
          }
          const cells = recent.map(it => {
            const ref = it.upstream_url ? `<a class="text-accent" href="${esc(it.upstream_url)}" target="_blank" rel="noopener">${esc(it.upstream_ref || it.ref)}</a>` : esc(it.upstream_ref || it.ref);
            const issue = it.issue_number ? (it.issue_url ? `<a class="text-accent" href="${esc(it.issue_url)}" target="_blank" rel="noopener">#${it.issue_number}</a>` : `#${it.issue_number}`) : '—';
            const port = it.diff_url ? `<a class="text-accent" href="${esc(it.diff_url)}" target="_blank" rel="noopener">port this</a>` : '—';
            return `<tr><td>${ref}</td><td>${issue}</td><td>${esc(it.state || '')}</td><td>${esc(when(it.recorded_at))}</td><td>${port}</td></tr>`;
          }).join('');
          rows.push(`<table class="hv-upstream-watch-table"><thead><tr><th>Upstream</th><th>Fork issue</th><th>State</th><th>Recorded</th><th>Patch</th></tr></thead><tbody>${cells}</tbody></table>`);
        }
        out.innerHTML = rows.join('');
      } catch (err) {
        out.textContent = `Failed to load upstream watch: ${err.message}`;
      }
    }

    // upstreamCandidatesView renders a fork's upstream candidates (#23142):
    // the labelled merged hive fix PRs the upstream still lacks, newest merge
    // first, then the latest checks of every other outcome with the reason.
    function upstreamCandidatesView(repo, when) {
      const cand = repo.candidates;
      if (!cand) return '';
      const counts = cand.counts || {};
      const mode = cand.enabled ? (cand.backfilling ? 'on, backfilling' : 'on') : 'off';
      const link = (url, text) => url ? `<a class="text-accent" href="${esc(url)}" target="_blank" rel="noopener">${esc(text)}</a>` : esc(text);
      const row = it => {
        const issue = it.issue ? link(it.issue_url, `#${it.issue}`) : '—';
        const via = it.upstream_pr ? ` (${link(it.upstream_pr_url, it.upstream_pr)})` : '';
        const at = it.upstream_sha ? `<code>${esc(it.upstream_branch || '')}@${esc(String(it.upstream_sha).slice(0, 12))}</code>` : '—';
        return `<tr><td>${link(it.pr_url, `#${it.pr}`)} ${esc(it.title || '')}</td><td>${issue}</td><td>${esc(when(it.merged_at))}${it.backfill ? ' (backfill)' : ''}</td><td>${esc(it.status || '')}</td><td>${esc(it.reason || '')}${via}</td><td>${at}</td><td>${esc(when(it.checked_at))}</td></tr>`;
      };
      const head = '<thead><tr><th>Fork PR</th><th>Issue</th><th>Merged</th><th>Status</th><th>Result</th><th>Checked against</th><th>Checked</th></tr></thead>';
      const parts = [`<div class="mt-2"><strong>Upstream candidates</strong> (${esc(mode)}) · label <code>${esc(cand.label || 'upstream-candidate')}</code> · scanned through ${esc(when(cand.cursor))} · last run ${esc(when(cand.last_run_at))} · candidates ${counts.candidate || 0} · already upstream ${counts.upstream || 0} · sent ${counts.sent || 0} · does not apply ${counts.does_not_apply || 0} · no code ${counts.no_code || 0}</div>`];
      const open = Array.isArray(cand.open) ? cand.open : [];
      parts.push(open.length
        ? `<table class="hv-upstream-watch-table">${head}<tbody>${open.map(row).join('')}</tbody></table>`
        : `<div>${cand.last_run_at ? 'No open upstream candidates.' : 'Not checked yet — the next watch pass scans the merged fix PRs.'}</div>`);
      const recent = (Array.isArray(cand.recent) ? cand.recent : []).filter(it => !(it.status === 'candidate' && it.labeled));
      if (recent.length) parts.push(`<details data-keep="upstream-watch:recent"><summary>Recent checks (${recent.length})</summary><table class="hv-upstream-watch-table">${head}<tbody>${recent.map(row).join('')}</tbody></table></details>`);
      return parts.join('');
    }

    // upstreamWatchBare drops an org prefix so a YAML key spelled "org/repo"
    // and the bare project.repos entry compare equal.
    function upstreamWatchBare(name) {
      const s = String(name || '');
      return s.includes('/') ? s.slice(s.lastIndexOf('/') + 1).toLowerCase() : s.toLowerCase();
    }

    // upstreamWatchControls renders the global switch, the poll interval and
    // the "Add fork" picker. The picker lists only project.repos entries not
    // already watched, because the server rejects any other key.
    function upstreamWatchControls(data, repos) {
      const interval = String(data.interval || '').replace(/(\D)0s$/, '$1').replace(/(\D)0m$/, '$1');
      const watched = new Set(repos.map(r => upstreamWatchBare(r.repo)));
      const addable = (Array.isArray(data.project_repos) ? data.project_repos : []).filter(r => !watched.has(upstreamWatchBare(r)));
      const options = addable.map(r => `<option value="${esc(r)}">${esc(r)}</option>`).join('');
      return `<div class="config-toggle mt-2">
          <div class="config-toggle-switch ${data.enabled ? 'on' : ''}" data-action="upstreamWatchToggle"></div>
          <span class="config-toggle-label">Watch enabled</span>
        </div>
        <div class="config-field mt-2">
          <label for="upstream-watch-interval">Poll interval</label>
          <input id="upstream-watch-interval" type="text" value="${esc(interval)}" placeholder="6h" title="How often the watch polls, e.g. 6h or 30m. Blank = 6h.">
          <button class="hv-btn btn-secondary btn" data-action="upstreamWatchSaveInterval">Save interval</button>
        </div>
        <div class="config-field mt-2">
          <label for="upstream-watch-add">Add fork</label>
          ${addable.length
            ? `<select id="upstream-watch-add" class="hv-btn btn-secondary btn">${options}</select>
          <button class="hv-btn btn-secondary btn" data-action="upstreamWatchAddFork">Add fork</button>`
            : '<span class="text-muted">Every repo in this hive is already watched — add repos in the Repos tab first.</span>'}
        </div>`;
    }

    // upstreamWatchRepoEditor renders one fork's settings. A blank upstream
    // means "resolve from the GitHub fork parent", which the watch already does.
    function upstreamWatchRepoEditor(repo) {
      const c = repo.config || {};
      const sources = Array.isArray(c.sources) && c.sources.length ? c.sources : ['releases', 'prs'];
      const labels = Array.isArray(c.pr_labels) ? c.pr_labels.join(', ') : '';
      const excludes = Array.isArray(c.exclude_paths) ? c.exclude_paths.join(', ') : '';
      const box = (v, label) => `<label><input type="checkbox" data-uw-field="source" value="${v}" ${sources.includes(v) ? 'checked' : ''}> ${label}</label>`;
      return `<div class="hv-upstream-watch-edit config-field" data-repo="${esc(repo.repo)}">
          <label>Upstream <input type="text" data-uw-field="upstream" value="${esc(c.upstream || '')}" placeholder="fork parent" title="owner/repo this fork follows. Blank = the GitHub fork parent."></label>
          ${box('releases', 'Releases')} ${box('prs', 'Merged PRs')} ${box('commits', 'Direct commits')}
          <label>Branch <input type="text" data-uw-field="branch" value="${esc(c.branch || '')}" placeholder="upstream default branch" title="Branch the Direct commits source watches. Blank = the upstream's default branch."></label>
          <label>PR labels <input type="text" data-uw-field="pr_labels" value="${esc(labels)}" placeholder="all merged PRs" title="Comma-separated. Only merged PRs carrying one of these labels are surfaced. Blank = all."></label>
          <label>Exclude paths <input type="text" data-uw-field="exclude_paths" value="${esc(excludes)}" placeholder="none" title="Comma-separated path globs (macos/** for a whole directory) for upstream files this fork keeps but does not support. Matching files do not count toward applicability, so an upstream PR touching only them is skipped. Blank = none."></label>
          <label>Max issues per run <input type="number" min="0" data-uw-field="max_issues_per_run" value="${c.max_issues_per_run || 0}" title="0 = no cap"></label>
          <label>Issue label <input type="text" data-uw-field="label" value="${esc(c.label || '')}" placeholder="upstream/port"></label>
          <label title="Label merged hive fix PRs in this fork whose code-only diff still applies cleanly to the upstream default branch as upstream-candidate. Nothing is sent upstream."><input type="checkbox" data-uw-field="candidates" ${c.candidates ? 'checked' : ''}> Upstream candidates</label>
          <label>Candidates since <input type="date" data-uw-field="candidates_since" value="${esc(c.candidates_since || '')}" title="Merge date the candidates backfill starts from. Blank = start_from, else the fork point. Changing it restarts the scan from the new date."></label>
          <button class="hv-btn btn-secondary btn" data-action="upstreamWatchSaveRepo" data-repo="${esc(repo.repo)}">Save</button>
          <button class="hv-btn btn-secondary btn" data-action="upstreamWatchRemoveRepo" data-repo="${esc(repo.repo)}">Remove</button>
        </div>`;
    }

    // putUpstreamWatch sends one partial edit; absent keys stay unchanged
    // server-side. The panel reloads on success so it always shows what was
    // persisted, and on failure so a half-typed edit is not mistaken for saved.
    async function putUpstreamWatch(body, okMsg) {
      try {
        const res = await fetch('/api/config/upstream-watch', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
        showToast(okMsg, 'success');
      } catch (err) {
        showToast(`Upstream watch not saved: ${err.message}`, 'error');
      }
      loadUpstreamWatch();
    }

    function upstreamWatchToggle(el) {
      if (!el) return;
      const on = !el.classList.contains('on');
      putUpstreamWatch({ enabled: on }, on ? 'Upstream watch enabled' : 'Upstream watch disabled');
    }

    function upstreamWatchSaveInterval() {
      const input = document.getElementById('upstream-watch-interval');
      putUpstreamWatch({ interval: input ? input.value.trim() : '' }, 'Upstream watch interval saved');
    }

    function upstreamWatchAddFork() {
      const sel = document.getElementById('upstream-watch-add');
      if (!sel || !sel.value) return;
      putUpstreamWatch({ repos: { [sel.value]: {} } }, `Now watching ${sel.value}`);
    }

    function upstreamWatchSaveRepo(el) {
      const row = el && el.closest('.hv-upstream-watch-edit');
      const repo = el && el.dataset.repo;
      if (!row || !repo) return;
      const field = name => row.querySelector(`[data-uw-field="${name}"]`);
      const sources = Array.from(row.querySelectorAll('[data-uw-field="source"]')).filter(b => b.checked).map(b => b.value);
      if (!sources.length) {
        showToast('Pick at least one source (releases, merged PRs or direct commits)', 'error');
        return;
      }
      const cap = parseInt(field('max_issues_per_run').value, 10);
      putUpstreamWatch({ repos: { [repo]: {
        upstream: field('upstream').value.trim(),
        sources,
        branch: field('branch').value.trim(),
        pr_labels: field('pr_labels').value.split(',').map(v => v.trim()).filter(Boolean),
        exclude_paths: field('exclude_paths').value.split(',').map(v => v.trim()).filter(Boolean),
        max_issues_per_run: Number.isFinite(cap) ? cap : 0,
        label: field('label').value.trim(),
        candidates: field('candidates').checked,
        candidates_since: field('candidates_since').value.trim(),
      } } }, `Saved upstream watch for ${repo}`);
    }

    async function upstreamWatchRemoveRepo(el) {
      const repo = el && el.dataset.repo;
      if (!repo) return;
      if (!await hiveConfirm({ title: `Stop watching ${repo}?`, message: 'The watch stops polling its upstream. Recorded state and issues already filed are kept.', confirmLabel: 'Stop watching', danger: true })) return;
      putUpstreamWatch({ repos: { [repo]: null } }, `Stopped watching ${repo}`);
    }
