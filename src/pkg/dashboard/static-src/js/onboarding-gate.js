    // ── Getting-started gate (RFC #22969, ADR-0102 section 6) ───────────
    // The first-time skin: until the forge app is configured, every available
    // agent has a method and a model, and a model provider is signed in, the
    // dashboard shows only the setup path. The state comes from
    // GET /api/onboarding/status and from the `onboarding` block of every
    // status frame, so a step completing opens the gate without a reload.
    // Presentation only: agents, the CLI, hivectl and every API keep working.
    var _onboardingGateState = 'unknown';
    var _onboardingGateStatus = null;
    var _onboardingGateRole = '';
    var _onboardingGateCelebrated = false;
    var _onboardingGateReclaimTimer = null;

    // FIRST_TIME_SKIN_ID is the built-in first-time skin (skins/launch/
    // first-time.yaml). Its stylesheet is loaded under its own id so it can
    // never collide with js/skins.js's runtime style element.
    var FIRST_TIME_SKIN_ID = 'hive/first-time';
    var FIRST_TIME_LINK_ID = 'hive-first-time-css';
    // FIRST_RUN_MARKER_PREFIX scopes the "first run completed" marker to one
    // person on one hive. localStorage is per browser/profile, which is the
    // right scope for "do not override my own later skin choice".
    var FIRST_RUN_MARKER_PREFIX = 'hive.first-run.completed.v1:';
    var RECLAIM_TICK_MS = 30000;

    function hiveOnboardingGateModes() {
      return !(window.HIVE_KIOSK || window.HIVE_POPOUT || window.HIVE_DISPLAY || window.HIVE_READER);
    }
    // Pure state transition: open, gated, or unknown (the payload has not
    // arrived). Unknown never changes the current state, so a stale or partial
    // status frame cannot flash the dashboard open mid-setup.
    function hiveOnboardingGateState(status) {
      if (!status || typeof status.done !== 'boolean') return 'unknown';
      return status.done ? 'open' : 'gated';
    }
    function hiveOnboardingGateRoleIsRead(role) {
      return String(role || '').trim() === 'read';
    }
    function hiveOnboardingGateCanAct(role) {
      var normalized = String(role || '').trim();
      return normalized === 'owner' || normalized === 'read-write';
    }
    function hiveOnboardingGateStepTitle(id) {
      switch (id) {
        case 'github-app': return 'Install the Forge App (GitHub App)';
        case 'methods': return 'Pick a method and model for each agent';
        case 'models': return 'Choose models';
        case 'logins': return 'Sign in to your AI provider';
        default: return String(id || 'Setup step').replace(/[-_]/g, ' ');
      }
    }
    function hiveOnboardingGateStepIcon(id) {
      switch (id) {
        case 'github-app': return '🔧';
        case 'methods': return '🧭';
        case 'models': return '🧠';
        case 'logins': return '🔑';
        default: return '•';
      }
    }
    function _onboardingEsc(value) {
      if (typeof escapeHtml === 'function') return escapeHtml(value);
      return String(value == null ? '' : value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    }
    function hiveOnboardingGateStepActions(stepOrId, owner) {
      if (!owner) return '';
      var id = typeof stepOrId === 'string' ? stepOrId : (stepOrId && stepOrId.id) || '';
      var agent = (stepOrId && typeof stepOrId === 'object' && stepOrId.agent) ? String(stepOrId.agent).trim() : '';
      if (id === 'github-app') {
        return '<div class="onboarding-gate-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary btn-sm" data-action="welcomeInstallGitHubApp">Install GitHub App</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="welcomeRecheckGitHubApp" data-arg-types="e">Re-check</button>' +
          '</div>';
      }
      if (id === 'methods' || id === 'models') {
        var agentAttr = agent ? ' data-arg0="' + _onboardingEsc(agent) + '"' : '';
        return '<div class="onboarding-gate-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary btn-sm" data-action="welcomeShowAgentCard"' + agentAttr + '>Pick a method and model</button>' +
          '</div>';
      }
      if (id === 'logins') {
        return '<div class="onboarding-gate-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary btn-sm" data-action="welcomeShowLogin">Sign in</button>' +
          '</div>';
      }
      return '';
    }

    // ── Reclaim countdown ────────────────────────────────────────────────
    // Remaining time is derived ONLY from the server's reclaim_deadline. No
    // client-side TTL, no guessed start: an absent or unparseable deadline
    // returns null and the timer does not render.
    function hiveOnboardingGateReclaimRemaining(deadline, now) {
      var raw = String(deadline == null ? '' : deadline).trim();
      if (!raw) return null;
      var until = Date.parse(raw);
      if (!isFinite(until)) return null;
      var ms = until - (typeof now === 'number' ? now : Date.now());
      if (ms <= 0) return { expired: true, ms: 0, text: '' };
      return { expired: false, ms: ms, text: hiveOnboardingGateFormatRemaining(ms) };
    }
    function hiveOnboardingGateFormatRemaining(ms) {
      var totalMinutes = Math.floor(ms / 60000);
      var hours = Math.floor(totalMinutes / 60);
      var minutes = totalMinutes % 60;
      if (hours > 0) return hours + 'h ' + (minutes < 10 ? '0' + minutes : minutes) + 'm';
      if (totalMinutes > 0) return totalMinutes + 'm';
      return 'less than a minute';
    }
    function hiveOnboardingGateRenderReclaim(status) {
      var el = document.getElementById('onboarding-gate-reclaim');
      if (!el) return;
      var remaining = hiveOnboardingGateReclaimRemaining(status && status.reclaim_deadline, Date.now());
      if (!remaining) {
        // Fail-safe copy: no deadline means no claim about a countdown or a
        // reclaim. Neutral, and nothing is shown.
        el.hidden = true;
        el.textContent = '';
        return;
      }
      el.hidden = false;
      if (remaining.expired) {
        // Never promise deletion the server has not performed. This hive's
        // provisioner left a deadline; say the window ended and keep the
        // steps front and center.
        el.textContent = 'This hive was provisioned with a setup window that has ended. Finish the steps to keep it active.';
        return;
      }
      el.textContent = 'Time left to finish setup: ' + remaining.text;
    }
    function hiveOnboardingGateStartReclaimTimer() {
      if (_onboardingGateReclaimTimer) return;
      // Rides the shared dashboard interval registry (paused while the tab
      // is hidden) rather than adding a bare setInterval.
      _onboardingGateReclaimTimer = true;
      dashboardSetInterval('onboarding-gate-reclaim', function () {
        if (_onboardingGateState !== 'gated') return;
        hiveOnboardingGateRenderReclaim(_onboardingGateStatus);
      }, RECLAIM_TICK_MS);
    }
    function hiveOnboardingGateStopReclaimTimer() {
      if (!_onboardingGateReclaimTimer) return;
      dashboardClearInterval('onboarding-gate-reclaim');
      _onboardingGateReclaimTimer = null;
    }

    // ── The first-time skin stylesheet ───────────────────────────────────
    function hiveOnboardingGateSkinFormFactor() {
      var ff = '';
      try {
        if (typeof window.hiveFormFactorCurrent === 'function') ff = window.hiveFormFactorCurrent();
        if (!ff) ff = document.documentElement.getAttribute('data-ff') || '';
      } catch (e) { ff = ''; }
      return ff;
    }
    function hiveOnboardingGateApplyFirstTimeSkin() {
      var link = document.getElementById(FIRST_TIME_LINK_ID);
      if (!link) {
        link = document.createElement('link');
        link.id = FIRST_TIME_LINK_ID;
        link.rel = 'stylesheet';
        var head = document.head || document.getElementsByTagName('head')[0];
        if (!head) return;
        head.appendChild(link);
      }
      var href = '/api/skin.css?skin=' + encodeURIComponent(FIRST_TIME_SKIN_ID) + '&surface=spoke';
      var ff = hiveOnboardingGateSkinFormFactor();
      if (ff) href += '&ff=' + encodeURIComponent(ff);
      if (link.getAttribute('href') !== href) link.setAttribute('href', href);
      document.documentElement.setAttribute('data-skin-first-time', 'on');
    }
    function hiveOnboardingGateRemoveFirstTimeSkin() {
      var link = document.getElementById(FIRST_TIME_LINK_ID);
      if (link && link.parentNode) link.parentNode.removeChild(link);
      document.documentElement.removeAttribute('data-skin-first-time');
    }

    // ── Auto-switch, once and only once ──────────────────────────────────
    // When the three conditions first become true, hand the hive back to the
    // beginner experience tier at its ACMM level: persist a per-person
    // "first run completed" choice through the existing selection API, set the
    // personal tier to beginner, and lift the gate. A person who already has
    // a personal skin pick is never overridden, and the marker makes the
    // switch idempotent across reloads.
    function hiveOnboardingGateHiveKey(status) {
      try {
        if (typeof hiveExperienceHiveID === 'function') {
          var id = hiveExperienceHiveID(status || window._lastStatus || {});
          if (id) return id;
        }
      } catch (e) {}
      var s = status || window._lastStatus || {};
      return String((s && s.hiveId) || 'local');
    }
    function hiveFirstRunMarkerKey(status) {
      return FIRST_RUN_MARKER_PREFIX + hiveOnboardingGateHiveKey(status);
    }
    function hiveFirstRunCompleted(status) {
      try { return localStorage.getItem(hiveFirstRunMarkerKey(status)) === '1'; } catch (e) { return false; }
    }
    function hiveFirstRunMarkCompleted(status) {
      try { localStorage.setItem(hiveFirstRunMarkerKey(status), '1'); } catch (e) {}
    }
    // Pure guard: switch only when this person has not completed first run and
    // has no personal skin pick. An explicit pick always wins.
    function hiveFirstRunShouldSwitch(source, status) {
      if (hiveFirstRunCompleted(status)) return false;
      return String(source || '') !== 'person';
    }
    async function hiveFirstRunAutoSwitch(status) {
      if (hiveFirstRunCompleted(status)) return false;
      // A personal pick is an explicit choice: never override it.
      var source = '';
      try {
        var res = await fetch('/api/skins', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } });
        var payload = res && res.ok ? await res.json() : null;
        source = (payload && payload.effective && payload.effective.source) || '';
      } catch (e) { source = ''; }
      if (!hiveFirstRunShouldSwitch(source, status)) {
        hiveFirstRunMarkCompleted(status);
        return false;
      }
      // The beginner experience tier for this hive's ACMM level. The
      // experience layer decides what shows at that level; the skin returns
      // to the hive default look.
      try {
        if (typeof hiveExperienceStartTier === 'function') hiveExperienceStartTier('beginner', status || window._lastStatus || {});
      } catch (e) {}
      try {
        await fetch('/api/skins/selection', {
          method: 'PUT',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
          // Empty skin_id clears this person's selection so the hive default
          // (the beginner tier's look) applies. Persisting the choice is what
          // makes the switch survive a reload.
          body: JSON.stringify({ skin_id: '', scope: 'person' })
        });
      } catch (e) {}
      hiveFirstRunMarkCompleted(status);
      return true;
    }

    function hiveOnboardingGateRender(status) {
      var target = document.getElementById('onboarding-gate');
      if (!target || !status) return;
      var esc = _onboardingEsc;
      var steps = Array.isArray(status.steps) ? status.steps : [];
      var done = steps.filter(function (step) { return step && step.done === true; }).length;
      var total = steps.length || 3;
      var owner = hiveOnboardingGateCanAct(_onboardingGateRole);
      var hiveID = hiveExperienceHiveID(status);
      var title = document.getElementById('onboarding-gate-hive-name');
      if (title) title.textContent = hiveID || 'Your hive';
      var progressText = document.getElementById('onboarding-gate-progress-text');
      if (progressText) progressText.textContent = done + ' of ' + total + ' setup steps done';
      var progress = document.getElementById('onboarding-gate-progress-bar');
      if (progress) {
        progress.max = total;
        progress.value = done;
        progress.setAttribute('aria-valuetext', done + ' of ' + total + ' setup steps done');
      }
      var note = document.getElementById('onboarding-gate-role-note');
      if (note) {
        note.textContent = owner
          ? 'Finish these steps to open your hive. Agents keep working while this gate is up.'
          : 'This hive is still being set up. An owner finishes the steps below; the dashboard opens for everyone when they are done.';
      }
      hiveOnboardingGateRenderReclaim(status);
      hiveOnboardingGateRenderOptional(status, owner);
      var list = document.getElementById('onboarding-gate-steps');
      if (!list) return;
      list.innerHTML = steps.map(function (step) {
        if (!step || !step.id) return '';
        var isDone = step.done === true;
        return '<div class="onboarding-gate-step' + (isDone ? ' done' : '') + '" data-step="' + esc(step.id) + '">' +
          '<div class="onboarding-gate-step-head">' +
            '<span class="onboarding-gate-step-icon" aria-hidden="true">' + (isDone ? '✓' : hiveOnboardingGateStepIcon(step.id)) + '</span>' +
            '<h3>' + esc(hiveOnboardingGateStepTitle(step.id)) + '</h3>' +
            '<span class="onboarding-gate-step-state">' + (isDone ? 'Done' : 'Waiting') + '</span>' +
          '</div>' +
          '<p>' + esc(step.reason || '') + '</p>' +
          hiveOnboardingGateStepActions(step, owner) +
        '</div>';
      }).join('');
    }
    // Optional step hook; the budget step registers itself from
    // js/onboarding-budget.js so this file stays about the three conditions.
    function hiveOnboardingGateRenderOptional(status, owner) {
      if (typeof window.hiveOnboardingBudgetRender === 'function') {
        window.hiveOnboardingBudgetRender(status, owner);
      }
    }

    function hiveOnboardingGateOpen() {
      var gate = document.getElementById('onboarding-gate');
      if (gate) gate.hidden = false;
      // The gate owns the first screen; the Getting Started dialog would
      // duplicate the same steps on top of it. Close it only on the way in:
      // every gated status frame lands here, and a guide opened from the Help
      // menu after that must stay open.
      if (!window.hiveOnboardingGateActive && typeof closeWelcomeDialog === 'function') closeWelcomeDialog();
      // Not named after this function: the script is one classic <script>, so
      // window.hiveOnboardingGateOpen would overwrite it.
      window.hiveOnboardingGateActive = true;
      document.body.classList.add('onboarding-gate-open');
      hiveOnboardingGateApplyFirstTimeSkin();
      hiveOnboardingGateStartReclaimTimer();
    }
    function hiveOnboardingGateClose(wasGated) {
      var gate = document.getElementById('onboarding-gate');
      if (gate) gate.hidden = true;
      window.hiveOnboardingGateActive = false;
      document.body.classList.remove('onboarding-gate-open');
      hiveOnboardingGateStopReclaimTimer();
      hiveOnboardingGateRemoveFirstTimeSkin();
      if (wasGated && !_onboardingGateCelebrated) {
        _onboardingGateCelebrated = true;
        document.body.classList.add('onboarding-just-opened');
        setTimeout(function () { document.body.classList.remove('onboarding-just-opened'); }, 4000);
        if (typeof showToast === 'function') {
          showToast('Setup complete - welcome to your hive.', 'success');
        }
        // Switch to the beginner experience at this hive's ACMM level, then
        // repaint the stored look once the server no longer forces the
        // first-time look. No reload.
        hiveFirstRunAutoSwitch(_onboardingGateStatus).then(function () {
          if (typeof window.hiveSkinRefresh === 'function') window.hiveSkinRefresh();
        });
      }
    }
    function hiveRenderDescriptionPrompts(status, state) {
      var role = window._hiveRole || _onboardingGateRole;
      var missing = _descriptionSavedHere === null ? !!status && status.description_missing === true : !_descriptionSavedHere;
      var show = role === 'owner' && status && missing;
      var setup = document.getElementById('onboarding-description-prompt');
      var reminder = document.getElementById('hive-description-reminder');
      if (setup) setup.hidden = !(show && state === 'gated');
      // Shown only once this viewer is known not to have dismissed it, so a
      // dismissed reminder never flashes up on a reload.
      if (reminder) reminder.hidden = !(show && state === 'open' && status.public_hive === true && _descriptionReminderDismissed === false);
    }
    // Whether this viewer dismissed the reminder (hivecommons/hive#28175):
    // null until GET /api/onboarding/status answers. The status stream is the
    // same for every viewer, so its frames say nothing about it.
    var _descriptionReminderDismissed = null;
    // What this tab last saved as the description, null when it saved none:
    // it stands over a status frame built before the save.
    var _descriptionSavedHere = null;
    // The hive keeps the dismissal under the viewer's login, so it holds in
    // every browser and through a restart. The reminder goes on the click; only
    // a save that keeps failing brings it back (js/save-retry.js).
    async function dismissHiveDescriptionReminder() {
      _descriptionReminderDismissed = true;
      hiveRenderDescriptionPrompts(_onboardingGateStatus, _onboardingGateState);
      try {
        await hiveSaveWithRetry('/api/banner-dismissed', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: 'hive-description' }) });
        if (typeof showToast === 'function') showToast('Dismissed. You can add a description any time in Settings, General.', 'info');
      } catch (e) {
        _descriptionReminderDismissed = false;
        hiveRenderDescriptionPrompts(_onboardingGateStatus, _onboardingGateState);
        if (typeof showToast === 'function') showToast('Could not dismiss this: ' + e.message, 'error');
      }
    }
    function hiveDescriptionSaved(value) {
      _descriptionSavedHere = !!value;
      hiveRenderDescriptionPrompts(_onboardingGateStatus, _onboardingGateState);
    }

    function hiveApplyOnboardingGate(status) {
      if (!hiveOnboardingGateModes()) return 'open';
      _onboardingGateStatus = status || _onboardingGateStatus;
      var state = hiveOnboardingGateState(_onboardingGateStatus);
      if (state === 'unknown') return _onboardingGateState;
      var previous = _onboardingGateState;
      _onboardingGateState = state;
      hiveRenderDescriptionPrompts(_onboardingGateStatus, state);
      if (state === 'gated') {
        hiveOnboardingGateRender(_onboardingGateStatus);
        hiveOnboardingGateOpen();
      } else {
        hiveOnboardingGateClose(previous === 'gated');
        if (typeof hiveApplyExperienceLayer === 'function') hiveApplyExperienceLayer(window._lastStatus || _onboardingGateStatus);
      }
      return state;
    }
    async function hiveLoadOnboardingStatus() {
      if (!hiveOnboardingGateModes()) return null;
      try {
        var responses = await Promise.all([
          fetch('/api/onboarding/status', { credentials: 'same-origin' }),
          (window._hiveRole ? Promise.resolve(null) : fetch('/api/role', { credentials: 'same-origin' }))
        ]);
        var statusResponse = responses[0];
        var roleResponse = responses[1];
        if (!statusResponse || !statusResponse.ok) return null;
        var status = await statusResponse.json();
        if (!window._hiveRole && roleResponse && roleResponse.ok) {
          try {
            var rolePayload = await roleResponse.json();
            if (rolePayload && rolePayload.role) _onboardingGateRole = rolePayload.role;
          } catch (e) { /* role is optional; owner controls hide when unknown */ }
        } else if (window._hiveRole) {
          _onboardingGateRole = window._hiveRole;
        }
        _descriptionReminderDismissed = status.description_reminder_dismissed === true;
        hiveApplyOnboardingGate(status);
        if (_onboardingGateState === 'gated') hiveOnboardingGateRender(status);
        return status;
      } catch (e) {
        return null;
      }
    }
    // ── Optional budget step ─────────────────────────────────────────────
    // Recommended, never required: it is rendered outside #onboarding-gate-
    // steps and never contributes to onboarding.done. The presets and their
    // token numbers come from the server (budget_presets), and saving uses the
    // existing owner-only PUT /api/config/governor/budget. When the budget is
    // exhausted the governor suspends agent kicks until the window resets
    // (budget-ignore agents keep running); it does not kill running agents.
    var _onboardingBudgetPresets = [];
    function hiveOnboardingBudgetRender(status, owner) {
      var host = document.getElementById('onboarding-gate-optional');
      if (!host) return;
      var presets = status && Array.isArray(status.budget_presets) ? status.budget_presets : [];
      _onboardingBudgetPresets = presets;
      if (!presets.length) { host.hidden = true; host.innerHTML = ''; return; }
      host.hidden = false;
      var esc = _onboardingEsc;
      var header = '<div class="onboarding-gate-optional-head">' +
        '<h3>Set a budget <span class="onboarding-gate-optional-tag">optional, recommended</span></h3>' +
        '<p>The governor suspends agent kicks when the token budget for the window runs out, and resumes when the window resets. Agents on the budget-ignore list keep running. You can change this any time in Settings &rarr; Budget.</p>' +
        '</div>';
      if (!owner) {
        host.innerHTML = header + '<p class="onboarding-gate-optional-readonly">An owner can set the budget for this hive.</p>';
        return;
      }
      var buttons = presets.map(function (p) {
        return '<button type="button" data-ux-tier="beginner" class="hv-btn ' + (p.recommended ? 'btn-primary' : 'btn-secondary') + ' btn-sm" data-action="hiveOnboardingBudgetChoose" data-arg0="' + esc(p.id) + '">' +
          esc(p.label) + ' &middot; ' + esc(String(p.totalTokens)) + ' tokens / ' + esc(String(p.periodDays)) + 'd' +
          (p.recommended ? ' (recommended)' : '') +
          '</button>';
      }).join(' ');
      host.innerHTML = header +
        '<div class="onboarding-gate-actions">' + buttons + '</div>' +
        '<p class="onboarding-gate-optional-readonly">Prefer an exact number or a dollar cap? Use Settings &rarr; Budget. <button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="hiveOnboardingBudgetSkip">Skip for now</button></p>';
    }
    function onboardingBudgetFindPreset(id) {
      for (var i = 0; i < _onboardingBudgetPresets.length; i++) {
        if (_onboardingBudgetPresets[i] && _onboardingBudgetPresets[i].id === id) return _onboardingBudgetPresets[i];
      }
      return null;
    }
    window.hiveOnboardingBudgetChoose = async function () {
      var preset = onboardingBudgetFindPreset(this && this.dataset ? this.dataset.arg0 : '');
      if (!preset) return;
      try {
        var res = await fetch('/api/config/governor/budget', {
          method: 'PUT',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
          body: JSON.stringify({ totalTokens: preset.totalTokens, periodDays: preset.periodDays })
        });
        if (!res.ok) {
          var data = await res.json().catch(function () { return null; });
          if (typeof showToast === 'function') showToast((data && (data.error || data.message)) || 'Could not save the budget', 'error');
          return;
        }
        if (window._lastStatus && window._lastStatus.budget) {
          window._lastStatus.budget.BUDGET_WEEKLY = preset.totalTokens;
        }
        if (typeof showToast === 'function') showToast('Budget set to ' + preset.label + ' (' + preset.totalTokens + ' tokens / ' + preset.periodDays + ' days).', 'success');
      } catch (e) {
        if (typeof showToast === 'function') showToast('Could not save the budget', 'error');
      }
    };
    window.hiveOnboardingBudgetSkip = function () {
      var host = document.getElementById('onboarding-gate-optional');
      if (host) { host.hidden = true; host.innerHTML = ''; }
    };
    window.hiveOnboardingBudgetRender = hiveOnboardingBudgetRender;

    document.addEventListener('DOMContentLoaded', function () {
      if (!hiveOnboardingGateModes()) return;
      hiveLoadOnboardingStatus();
      (window._hiveRoleListeners = window._hiveRoleListeners || []).push(function () {
        if (window._hiveRole) {
          _onboardingGateRole = window._hiveRole;
          if (_onboardingGateState === 'gated') hiveOnboardingGateRender(_onboardingGateStatus);
        }
        hiveRenderDescriptionPrompts(_onboardingGateStatus, _onboardingGateState);
      });
    });
