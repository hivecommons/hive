    // ── Skin Coach (RFC #22969, ADR-0102 section 9) ──────────────────────
    // A short interview plus a local signal collector proposes a personal
    // look and an experience layer, and auto-tunes a full skin document the
    // person previews and accepts in Skin Studio. Nothing applies until the
    // person confirms: Apply for the quick path, or "Tune in Skin Studio"
    // for the auto-tuned document, which lands as a Studio draft and is
    // validated and saved through the Studio's own preview flow. Signals
    // are counts only (sections used, device classes, density changes),
    // stay in localStorage on this spoke, and are never sent anywhere. This
    // file contains no fetch call: there is no external telemetry path.
    var SKIN_COACH_QUESTIONS = [
      { key: 'focus', title: 'What do you mostly do here?', options: [
        { value: 'watch', label: 'Watch agents' },
        { value: 'review', label: 'Review and merge' },
        { value: 'cost', label: 'Cost and models' },
        { value: 'fleet', label: 'Run the fleet' }
      ] },
      { key: 'where', title: 'Where do you look most?', options: [
        { value: 'phone', label: 'Phone' },
        { value: 'tablet', label: 'Tablet' },
        { value: 'laptop', label: 'Laptop' },
        { value: 'monitor', label: 'Big monitor' },
        { value: 'tv', label: 'TV' }
      ] },
      { key: 'amount', title: 'How much on screen?', options: [
        { value: 'essentials', label: 'Essentials' },
        { value: 'balanced', label: 'Balanced' },
        { value: 'everything', label: 'Everything' }
      ] },
      { key: 'vibe', title: 'Pick a vibe', options: [
        { value: 'calm', label: 'Calm' },
        { value: 'dark', label: 'Dark' },
        { value: 'retro', label: 'Retro' },
        { value: 'bright', label: 'Bright' },
        { value: 'compact', label: 'Compact' },
        { value: 'bold', label: 'Bold' }
      ] }
    ];
    var SKIN_COACH_VIBE_THEME = {
      calm: 'hive-light',
      dark: 'hive-dark',
      retro: 'terminal',
      bright: 'sandstone',
      compact: 'contributor-minimal',
      bold: 'cyberpunk'
    };
    var _coachStage = 'home';
    var _coachAnswers = {};
    var _coachProposal = null;

    function hiveSkinCoachHiveID() {
      return typeof hiveExperienceHiveID === 'function' ? hiveExperienceHiveID(null) : '';
    }
    function hiveSkinCoachKey(name) {
      return 'hive.skin.coach.' + name + '.' + hiveSkinCoachHiveID();
    }
    function hiveSkinCoachSignalsKey() {
      return 'hive.experience.signals.' + hiveSkinCoachHiveID();
    }
    function hiveSkinCoachReadJSON(key) {
      try {
        var raw = localStorage.getItem(key);
        return raw ? JSON.parse(raw) : null;
      } catch (e) { return null; }
    }
    function hiveSkinCoachWriteJSON(key, value) {
      try { localStorage.setItem(key, JSON.stringify(value)); return true; } catch (e) { return false; }
    }
    function hiveSkinCoachRecord() {
      return hiveSkinCoachReadJSON(hiveSkinCoachKey('record')) || {};
    }
    function hiveSkinCoachSignals() {
      var signals = hiveSkinCoachReadJSON(hiveSkinCoachSignalsKey());
      if (!signals || typeof signals !== 'object') signals = {};
      if (!signals.sections || typeof signals.sections !== 'object') signals.sections = {};
      if (!signals.devices || typeof signals.devices !== 'object') signals.devices = {};
      signals.densityChanges = parseInt(signals.densityChanges, 10) || 0;
      return signals;
    }
    function hiveSkinCoachSaveSignals(signals) {
      signals.updatedAt = new Date().toISOString();
      hiveSkinCoachWriteJSON(hiveSkinCoachSignalsKey(), signals);
      return signals;
    }
    function hiveSkinCoachRecordSection(sectionID) {
      if (!sectionID || typeof sectionID !== 'string') return null;
      if (window.HIVE_KIOSK || window.HIVE_POPOUT || window.HIVE_DISPLAY || window.HIVE_READER) return null;
      var signals = hiveSkinCoachSignals();
      var entry = signals.sections[sectionID] || { opens: 0 };
      entry.opens = (parseInt(entry.opens, 10) || 0) + 1;
      signals.sections[sectionID] = entry;
      return hiveSkinCoachSaveSignals(signals);
    }
    function hiveSkinCoachDeviceClass() {
      if (window.HIVE_DISPLAY) return 'tv';
      var width = (window.innerWidth || 0);
      var coarse = !!(window.matchMedia && window.matchMedia('(pointer: coarse)').matches);
      if (width > 0 && width < 640) return 'phone';
      if (coarse && width < 1366) return 'tablet';
      if (width >= 1920) return 'wide';
      return 'desktop';
    }
    function hiveSkinCoachRecordDevice() {
      var signals = hiveSkinCoachSignals();
      var device = hiveSkinCoachDeviceClass();
      signals.devices[device] = (parseInt(signals.devices[device], 10) || 0) + 1;
      return hiveSkinCoachSaveSignals(signals);
    }
    function hiveSkinCoachRecordDensityChange() {
      if (window.HIVE_DISPLAY) return null;
      var signals = hiveSkinCoachSignals();
      signals.densityChanges += 1;
      return hiveSkinCoachSaveSignals(signals);
    }
    function hiveSkinCoachTopSections(signals, limit) {
      var sections = (signals && signals.sections) || {};
      var ranked = Object.keys(sections).map(function (id) {
        return { id: id, opens: parseInt(sections[id] && sections[id].opens, 10) || 0 };
      }).filter(function (item) { return item.opens > 0; });
      ranked.sort(function (a, b) { return b.opens - a.opens || (a.id < b.id ? -1 : 1); });
      return ranked.slice(0, limit || 3);
    }
    function hiveSkinCoachFocusFromSignals(signals) {
      var ids = Object.keys((signals && signals.sections) || {});
      function any(list) { return list.some(function (id) { return ids.indexOf(id) >= 0; }); }
      if (any(['cost-panel', 'token-panel'])) return 'cost';
      if (any(['governor', 'repos-section'])) return 'fleet';
      if (any(['pr-throughput-section', 'review-queue-section'])) return 'review';
      return 'watch';
    }
    function hiveSkinCoachWhereFromSignals(signals) {
      var devices = (signals && signals.devices) || {};
      var ranked = Object.keys(devices).sort(function (a, b) {
        return (parseInt(devices[b], 10) || 0) - (parseInt(devices[a], 10) || 0);
      });
      var top = ranked[0] || 'desktop';
      if (top === 'wide') return 'monitor';
      if (top === 'desktop') return 'laptop';
      return top;
    }
    function hiveSkinCoachAmountFromSignals(signals) {
      var used = Object.keys((signals && signals.sections) || {}).length;
      if (used <= 3) return 'essentials';
      if (used <= 9) return 'balanced';
      return 'everything';
    }
    function hiveSkinCoachVibeFromSignals(signals) {
      if ((signals && signals.densityChanges) >= 3) return 'compact';
      try {
        return localStorage.getItem('hive-layout-mode') === 'light' ? 'calm' : 'dark';
      } catch (e) { return 'calm'; }
    }
    // hiveSkinCoachPropose is pure: it reads only its arguments and returns a
    // proposal. It writes nothing, so nothing applies without confirmation.
    function hiveSkinCoachPropose(answers, signals) {
      var a = answers || {};
      var s = signals || {};
      var focus = a.focus || hiveSkinCoachFocusFromSignals(s);
      var where = a.where || hiveSkinCoachWhereFromSignals(s);
      var amount = a.amount || hiveSkinCoachAmountFromSignals(s);
      var vibe = a.vibe || hiveSkinCoachVibeFromSignals(s);
      var tier = amount === 'everything' ? 'advanced' : amount === 'essentials' ? 'beginner' : 'intermediate';
      var density = (where === 'phone' || where === 'tablet') ? 'compact' : where === 'tv' ? 'roomy' : 'cozy';
      var theme = SKIN_COACH_VIBE_THEME[vibe] || 'hive-light';
      var reasons = [];
      var focusText = {
        watch: 'You mostly watch agents, so the activity monitor and agent cards lead.',
        review: 'You mostly review and merge, so PR throughput and the review queue lead.',
        cost: 'You mostly follow cost and models, so the token and cost panels lead.',
        fleet: 'You run the fleet, so the governor and repositories lead.'
      };
      if (focusText[focus]) reasons.push(focusText[focus]);
      var whereText = {
        phone: 'You look on a phone, so the compact density and a shorter section list fit better.',
        tablet: 'You look on a tablet, so the compact density keeps targets easy to hit.',
        laptop: 'You look on a laptop, so the balanced density fits a normal window.',
        monitor: 'You look on a big monitor, so a roomier layout uses the space.',
        tv: 'You look on a TV, so the wallboard density and larger type fit the distance.'
      };
      if (whereText[where]) reasons.push(whereText[where]);
      var amountText = {
        essentials: 'You asked for essentials, so the beginner layer hides specialist sections.',
        balanced: 'You asked for a balanced view, so the intermediate layer adds supporting sections.',
        everything: 'You asked for everything, so the advanced layer opens the full console for your hive level.'
      };
      if (amountText[amount]) reasons.push(amountText[amount]);
      reasons.push('The ' + vibe + ' vibe maps to the ' + theme + ' look.');
      var top = hiveSkinCoachTopSections(s, 3);
      if (top.length) {
        reasons.push('You opened ' + top.map(function (item) {
          return item.id.replace('-section', '') + ' ' + item.opens + (item.opens === 1 ? ' time' : ' times');
        }).join(', ') + ' recently.');
      }
      return {
        v: 1,
        skin: 'hive/' + theme,
        theme: theme,
        tier: tier,
        density: density,
        focus: focus,
        where: where,
        amount: amount,
        vibe: vibe,
        reasons: reasons,
        generatedAt: new Date().toISOString()
      };
    }
    function hiveSkinCoachSetProposal(proposal) {
      _coachProposal = proposal || null;
      return _coachProposal;
    }
    function hiveSkinCoachGetProposal() {
      return _coachProposal;
    }
    // hiveSkinCoachApplyProposal is the only writer. The UI calls it from the
    // Apply button, and the tests call it explicitly; merely proposing never
    // reaches this function.
    function hiveSkinCoachApplyProposal(proposal) {
      var p = proposal || _coachProposal;
      if (!p || !p.skin || !p.tier) return null;
      var hiveID = hiveSkinCoachHiveID();
      try { localStorage.setItem('hive.skin.selected.' + hiveID, p.skin); } catch (e) { /* storage blocked */ }
      if (typeof hiveExperienceSetTier === 'function') hiveExperienceSetTier(p.tier, window._lastStatus || null);
      try { localStorage.setItem('hive.experience.density.' + hiveID, p.density || 'cozy'); } catch (e) { /* storage blocked */ }
      hiveSkinCoachWriteJSON(hiveSkinCoachKey('record'), {
        appliedAt: new Date().toISOString(),
        proposal: p
      });
      if (typeof showToast === 'function') {
        showToast('Skin Coach applied: ' + hiveExperienceTierLabel(p.tier, hiveExperienceLevel(window._lastStatus || null)) +
          ' view, and saved ' + p.theme + ' as your look.', 'success');
      }
      hiveSkinCoachClose();
      return p;
    }
    // ── Auto-tune: a tuned skin document for Skin Studio (#23049) ───────
    // hiveSkinCoachKnownSections mirrors the section list Skin Studio reads,
    // so a tuned document orders real sections even before the dashboard
    // markup is present (for example in tests).
    function hiveSkinCoachKnownSections() {
      var ids = [];
      Array.prototype.forEach.call(document.querySelectorAll('[data-dashboard-section]'), function (el) {
        if (el.id && ids.indexOf(el.id) < 0) ids.push(el.id);
      });
      if (!ids.length) {
        ids = ['overview-section', 'governor', 'pr-throughput-section', 'repos-section', 'activity-monitor-section', 'inventory-section', 'cost-panel', 'faq-section'];
      }
      return ids;
    }
    function hiveSkinCoachUserPrefix() {
      if (typeof window.hiveSkinStudioUserID === 'function') return window.hiveSkinStudioUserID();
      var payload = (window.hiveSkinState && window.hiveSkinState.payload) || {};
      var user = String(payload.user || 'local').toLowerCase().replace(/[^a-z0-9-]/g, '-').replace(/^-+|-+$/g, '');
      if (!user) user = 'local';
      if (user.length > 39) user = user.slice(0, 39);
      return user;
    }
    function hiveSkinCoachTopDevice(signals) {
      var devices = (signals && signals.devices) || {};
      var ranked = Object.keys(devices).sort(function (a, b) {
        return (parseInt(devices[b], 10) || 0) - (parseInt(devices[a], 10) || 0);
      });
      return ranked[0] || '';
    }
    // hiveSkinCoachTunedDocument is pure: it turns a proposal plus the local
    // signals into a complete skin document for Skin Studio. Top sections
    // move first, untouched sections collapse (never hide), and a
    // phone-heavy viewer gets a shorter phone layout. It writes nothing and
    // applies nothing; the Studio draft is confirmed by the person there.
    function hiveSkinCoachTunedDocument(proposal, signals) {
      var p = proposal || {};
      if (!p.theme || !p.tier) return null;
      var s = signals || hiveSkinCoachSignals();
      var known = hiveSkinCoachKnownSections();
      var top = hiveSkinCoachTopSections(s, 3).map(function (item) { return item.id; })
        .filter(function (id) { return known.indexOf(id) >= 0; });
      var order = top.concat(known.filter(function (id) { return top.indexOf(id) < 0; }));
      var collapse = [];
      if (Object.keys(s.sections || {}).length) {
        collapse = known.filter(function (id) {
          return id !== 'overview-section' && !s.sections[id];
        });
      }
      var layouts = { base: { order: order, collapse: collapse } };
      var device = hiveSkinCoachTopDevice(s);
      if (device === 'phone' || device === 'tablet') {
        layouts.phone = { order: order.slice(0, 4), only: true };
      }
      return {
        apiVersion: 'skins.hivecommons.dev/v1',
        kind: 'Skin',
        metadata: {
          id: hiveSkinCoachUserPrefix() + '/coach-tune',
          name: 'Coach tune',
          version: '1.0.0',
          license: 'CC-BY-4.0',
          surfaces: ['spoke'],
          author: hiveSkinCoachUserPrefix()
        },
        spec: {
          theme: { base: p.theme, tokens: {}, light_tokens: {}, fonts: { ui: '', mono: '' } },
          feel: { density: p.density || 'cozy' },
          layouts: { spoke: layouts }
        }
      };
    }
    // hiveSkinCoachPreviewInStudio hands the tuned document to Skin Studio
    // and opens Settings, Appearance, where the Studio lives. The draft is
    // only a draft: the Studio validates it against the preview API and
    // nothing is saved or applied until the person clicks Save there.
    function hiveSkinCoachPreviewInStudio() {
      var doc = hiveSkinCoachTunedDocument(_coachProposal, hiveSkinCoachSignals());
      if (!doc) return null;
      if (typeof window.hiveSkinStudioImportDraft === 'function') {
        window.hiveSkinStudioImportDraft(doc, { source: 'coach' });
      } else {
        window.__hiveSkinStudioPendingDraft = doc;
      }
      hiveSkinCoachClose();
      if (typeof openConfigDialog === 'function') openConfigDialog('governor', null, 'Appearance');
      return doc;
    }
    function hiveSkinCoachDismiss() {
      var record = hiveSkinCoachRecord();
      record.dismissedAt = new Date().toISOString();
      hiveSkinCoachWriteJSON(hiveSkinCoachKey('record'), record);
      hiveSkinCoachClose();
    }
    function hiveSkinCoachNever() {
      var record = hiveSkinCoachRecord();
      record.off = true;
      record.dismissedAt = new Date().toISOString();
      hiveSkinCoachWriteJSON(hiveSkinCoachKey('record'), record);
      hiveSkinCoachClose();
      if (typeof showToast === 'function') showToast('Skin Coach suggestions turned off for this hive.', 'info');
    }
    function hiveSkinCoachEsc(value) {
      return String(value == null ? '' : value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
    }
    function hiveSkinCoachRenderHome() {
      var body = document.getElementById('skin-coach-body');
      if (!body) return;
      var signals = hiveSkinCoachSignals();
      var top = hiveSkinCoachTopSections(signals, 3);
      var hasSignals = top.length > 0 || (signals.densityChanges > 0);
      var intro = hasSignals
        ? 'I can use what this browser has learned locally: ' + top.map(function (item) {
            return item.id.replace('-section', '') + ' (' + item.opens + ')';
          }).join(', ') + (signals.densityChanges ? ', plus ' + signals.densityChanges + ' density change' + (signals.densityChanges === 1 ? '' : 's') : '') + '.'
        : 'Answer four quick questions and I will propose a look and a layer.';
      body.innerHTML =
        '<p class="skin-coach-intro">' + hiveSkinCoachEsc(intro) + '</p>' +
        '<div class="skin-coach-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary" data-action="skinCoachStartInterview">Answer the questions</button>' +
          (hasSignals ? '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary" data-action="skinCoachUseSignals">Use what I have learned</button>' : '') +
        '</div>' +
        '<p class="skin-coach-fine">Signals are counts only and stay in this browser on this spoke. Nothing is sent to the hub.</p>';
    }
    function hiveSkinCoachRenderInterview() {
      var body = document.getElementById('skin-coach-body');
      if (!body) return;
      var index = SKIN_COACH_QUESTIONS.findIndex(function (question) {
        return !Object.prototype.hasOwnProperty.call(_coachAnswers, question.key);
      });
      if (index < 0) { hiveSkinCoachBuild(); return; }
      var question = SKIN_COACH_QUESTIONS[index];
      body.innerHTML =
        '<div class="skin-coach-progress">Question ' + (index + 1) + ' of ' + SKIN_COACH_QUESTIONS.length + '</div>' +
        '<h3 class="skin-coach-question">' + hiveSkinCoachEsc(question.title) + '</h3>' +
        '<div class="skin-coach-options">' + question.options.map(function (option) {
          return '<button type="button" data-ux-tier="beginner" class="skin-coach-option" data-action="skinCoachAnswer" data-arg0="' +
            hiveSkinCoachEsc(question.key) + '" data-arg1="' + hiveSkinCoachEsc(option.value) + '" data-arg-types="s,s">' +
            hiveSkinCoachEsc(option.label) + '</button>';
        }).join('') + '</div>' +
        '<div class="skin-coach-nav">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="skinCoachBack">Back</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="skinCoachSkip">Skip this one</button>' +
        '</div>';
    }
    function hiveSkinCoachRenderProposal(editing) {
      var body = document.getElementById('skin-coach-body');
      if (!body || !_coachProposal) return;
      var p = _coachProposal;
      var tierChoices = ['beginner', 'intermediate', 'advanced'];
      var densityChoices = ['compact', 'cozy', 'roomy'];
      var edit = editing
        ? '<div class="skin-coach-tweak">' +
            '<label>Layer <select id="skin-coach-tier">' + tierChoices.map(function (tier) {
              return '<option value="' + tier + '"' + (p.tier === tier ? ' selected' : '') + '>' +
                hiveSkinCoachEsc(hiveExperienceTierLabel(tier, hiveExperienceLevel(window._lastStatus || null))) + '</option>';
            }).join('') + '</select></label>' +
            '<label>Density <select id="skin-coach-density">' + densityChoices.map(function (density) {
              return '<option value="' + density + '"' + (p.density === density ? ' selected' : '') + '>' + density + '</option>';
            }).join('') + '</select></label>' +
            '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary btn-sm" data-action="skinCoachRefreshProposal">Update proposal</button>' +
          '</div>'
        : '';
      body.innerHTML =
        '<div class="skin-coach-proposal">' +
          '<div class="skin-coach-swatch skin-coach-swatch--' + hiveSkinCoachEsc(p.vibe) + '" aria-hidden="true"></div>' +
          '<div class="skin-coach-summary">' +
            '<div><span class="skin-coach-label">Look</span> <strong>' + hiveSkinCoachEsc(p.theme) + '</strong></div>' +
            '<div><span class="skin-coach-label">Layer</span> <strong>' +
              hiveSkinCoachEsc(hiveExperienceTierLabel(p.tier, hiveExperienceLevel(window._lastStatus || null))) + '</strong></div>' +
            '<div><span class="skin-coach-label">Density</span> <strong>' + hiveSkinCoachEsc(p.density) + '</strong></div>' +
          '</div>' +
          '<h3>Why this fits</h3>' +
          '<ul class="skin-coach-reasons">' + p.reasons.map(function (reason) {
            return '<li>' + hiveSkinCoachEsc(reason) + '</li>';
          }).join('') + '</ul>' +
          edit +
        '</div>' +
        '<div class="skin-coach-actions">' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-primary" data-action="skinCoachApply">Apply</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary" data-action="skinCoachPreviewStudio">Tune in Skin Studio</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary" data-action="skinCoachTweak">Tweak</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary" data-action="skinCoachDismiss">Not now</button>' +
          '<button type="button" data-ux-tier="beginner" class="hv-btn btn-secondary" data-action="skinCoachNever">Never</button>' +
        '</div>';
    }
    function hiveSkinCoachRender() {
      if (_coachStage === 'interview') hiveSkinCoachRenderInterview();
      else if (_coachStage === 'proposal') hiveSkinCoachRenderProposal(false);
      else if (_coachStage === 'tweak') hiveSkinCoachRenderProposal(true);
      else hiveSkinCoachRenderHome();
    }
    function hiveSkinCoachOpen() {
      var overlay = document.getElementById('skin-coach-overlay');
      if (!overlay) return;
      _coachStage = 'home';
      _coachAnswers = {};
      _coachProposal = null;
      overlay.classList.remove('hidden');
      overlay.hidden = false;
      // Registers with the shared Escape/LIFO machinery (config-dialog.js):
      // hiveDismissTopOverlay closes the coach with every other dialog.
      hiveRememberModalOpen(overlay);
      hiveSkinCoachRender();
      var close = document.getElementById('skin-coach-close');
      if (close) close.focus({ preventScroll: true });
    }
    function hiveSkinCoachClose() {
      var overlay = document.getElementById('skin-coach-overlay');
      if (!overlay) return;
      overlay.classList.add('hidden');
      overlay.hidden = true;
    }
    function hiveSkinCoachStartInterview() {
      _coachStage = 'interview';
      _coachAnswers = {};
      hiveSkinCoachRender();
    }
    function hiveSkinCoachAnswer(key, value) {
      if (!key || !value) return;
      _coachAnswers[key] = value;
      hiveSkinCoachRender();
    }
    function hiveSkinCoachBack() {
      var answered = Object.keys(_coachAnswers);
      if (!answered.length) { _coachStage = 'home'; hiveSkinCoachRender(); return; }
      delete _coachAnswers[answered[answered.length - 1]];
      hiveSkinCoachRender();
    }
    function hiveSkinCoachSkip() {
      var index = SKIN_COACH_QUESTIONS.findIndex(function (question) {
        return !Object.prototype.hasOwnProperty.call(_coachAnswers, question.key);
      });
      if (index >= 0) _coachAnswers[SKIN_COACH_QUESTIONS[index].key] = '';
      hiveSkinCoachRender();
    }
    function hiveSkinCoachBuild() {
      _coachProposal = hiveSkinCoachPropose(_coachAnswers, hiveSkinCoachSignals());
      _coachStage = 'proposal';
      hiveSkinCoachRender();
      return _coachProposal;
    }
    function hiveSkinCoachUseSignals() {
      _coachAnswers = {};
      return hiveSkinCoachBuild();
    }
    function hiveSkinCoachTweak() {
      _coachStage = 'tweak';
      hiveSkinCoachRender();
    }
    function hiveSkinCoachRefreshProposal() {
      var tier = document.getElementById('skin-coach-tier');
      var density = document.getElementById('skin-coach-density');
      if (_coachProposal) {
        if (tier && tier.value) _coachProposal.tier = tier.value;
        if (density && density.value) _coachProposal.density = density.value;
        if (tier && tier.value) {
          _coachProposal.reasons.push('You chose the ' + hiveExperienceTierLabel(tier.value, hiveExperienceLevel(window._lastStatus || null)) + ' layer.');
        }
      }
      _coachStage = 'proposal';
      hiveSkinCoachRender();
    }
    function hiveSkinCoachApply() {
      return hiveSkinCoachApplyProposal(_coachProposal);
    }
    // data-action entry points. Function declarations in this classic script
    // are window properties; these thin wrappers keep the action names stable.
    function openSkinCoach() { hiveSkinCoachOpen(); }
    function skinCoachClose() { hiveSkinCoachClose(); }
    function skinCoachStartInterview() { hiveSkinCoachStartInterview(); }
    function skinCoachUseSignals() { hiveSkinCoachUseSignals(); }
    function skinCoachAnswer(key, value) { hiveSkinCoachAnswer(key, value); }
    function skinCoachBack() { hiveSkinCoachBack(); }
    function skinCoachSkip() { hiveSkinCoachSkip(); }
    function skinCoachApply() { return hiveSkinCoachApply(); }
    function skinCoachPreviewStudio() { return hiveSkinCoachPreviewInStudio(); }
    function skinCoachTweak() { hiveSkinCoachTweak(); }
    function skinCoachDismiss() { hiveSkinCoachDismiss(); }
    function skinCoachNever() { hiveSkinCoachNever(); }
    function skinCoachRefreshProposal() { hiveSkinCoachRefreshProposal(); }
    function setExperienceTier(tier) { return hiveExperienceSetTierFromControl(tier); }
    document.addEventListener('DOMContentLoaded', function () {
      if (window.HIVE_KIOSK || window.HIVE_POPOUT || window.HIVE_DISPLAY || window.HIVE_READER) return;
      hiveSkinCoachRecordDevice();
      var resizeTimer = null;
      window.addEventListener('resize', function () {
        if (resizeTimer) clearTimeout(resizeTimer);
        resizeTimer = setTimeout(function () { resizeTimer = null; hiveSkinCoachRecordDevice(); }, 1500);
      });
    });
