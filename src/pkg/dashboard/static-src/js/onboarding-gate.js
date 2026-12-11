    // ── Getting-started gate (RFC #22969, ADR-0102 section 6) ───────────
    // Until the forge app is configured and a model provider is signed in,
    // the dashboard shows only the setup path. The state comes from
    // GET /api/onboarding/status and from the `onboarding` block of every
    // status frame, so a step completing opens the gate without a reload.
    // Presentation only: agents, the CLI, hivectl and every API keep working.
    var _onboardingGateState = 'unknown';
    var _onboardingGateStatus = null;
    var _onboardingGateRole = '';
    var _onboardingGateCelebrated = false;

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
        case 'logins': return 'Sign in to a model provider';
        default: return String(id || 'Setup step').replace(/[-_]/g, ' ');
      }
    }
    function hiveOnboardingGateStepIcon(id) {
      switch (id) {
        case 'github-app': return '🔧';
        case 'logins': return '🔑';
        default: return '•';
      }
    }
    function hiveOnboardingGateStepActions(id, owner) {
      if (!owner) return '';
      if (id === 'github-app') {
        return '<div class="onboarding-gate-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary btn-sm" data-action="welcomeInstallGitHubApp">Install GitHub App</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="welcomeRecheckGitHubApp" data-arg-types="e">Re-check</button>' +
          '</div>';
      }
      if (id === 'logins') {
        return '<div class="onboarding-gate-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary btn-sm" data-action="welcomeShowLogin">Show me</button>' +
          '</div>';
      }
      return '';
    }
    function hiveOnboardingGateRender(status) {
      var target = document.getElementById('onboarding-gate');
      if (!target || !status) return;
      var esc = typeof escapeHtml === 'function' ? escapeHtml : function (value) {
        return String(value == null ? '' : value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
      };
      var steps = Array.isArray(status.steps) ? status.steps : [];
      var done = steps.filter(function (step) { return step && step.done === true; }).length;
      var total = steps.length || 2;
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
          ? 'Finish these steps to open the dashboard. Agents keep working while this gate is up.'
          : 'This hive is still being set up. An owner finishes the steps below; the dashboard opens for everyone when they are done.';
      }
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
          hiveOnboardingGateStepActions(step.id, owner) +
        '</div>';
      }).join('');
    }
    function hiveOnboardingGateOpen() {
      var gate = document.getElementById('onboarding-gate');
      if (gate) gate.hidden = false;
      window.hiveOnboardingGateOpen = true;
      document.body.classList.add('onboarding-gate-open');
      // The gate owns the first screen; the Getting Started dialog would
      // duplicate the same steps on top of it.
      if (typeof closeWelcomeDialog === 'function') closeWelcomeDialog();
    }
    function hiveOnboardingGateClose(wasGated) {
      var gate = document.getElementById('onboarding-gate');
      if (gate) gate.hidden = true;
      window.hiveOnboardingGateOpen = false;
      document.body.classList.remove('onboarding-gate-open');
      if (wasGated && !_onboardingGateCelebrated) {
        _onboardingGateCelebrated = true;
        document.body.classList.add('onboarding-just-opened');
        setTimeout(function () { document.body.classList.remove('onboarding-just-opened'); }, 4000);
        if (typeof showToast === 'function') {
          showToast('Setup complete - welcome to your hive.', 'success');
        }
      }
    }
    function hiveApplyOnboardingGate(status) {
      if (!hiveOnboardingGateModes()) return 'open';
      _onboardingGateStatus = status || _onboardingGateStatus;
      var state = hiveOnboardingGateState(_onboardingGateStatus);
      if (state === 'unknown') return _onboardingGateState;
      var previous = _onboardingGateState;
      _onboardingGateState = state;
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
        hiveApplyOnboardingGate(status);
        if (_onboardingGateState === 'gated') hiveOnboardingGateRender(status);
        return status;
      } catch (e) {
        return null;
      }
    }
    document.addEventListener('DOMContentLoaded', function () {
      if (!hiveOnboardingGateModes()) return;
      hiveLoadOnboardingStatus();
      (window._hiveRoleListeners = window._hiveRoleListeners || []).push(function () {
        if (window._hiveRole) {
          _onboardingGateRole = window._hiveRole;
          if (_onboardingGateState === 'gated') hiveOnboardingGateRender(_onboardingGateStatus);
        }
      });
    });
