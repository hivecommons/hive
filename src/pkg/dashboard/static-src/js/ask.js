    // ── Ask AI help (#19184) ─────────────────────────────────────────
    // Loads the shared panel component (pkg/askai/web, served from 'self'
    // at /ask-panel.js) only when /api/config says ask is on. With ask off
    // the page adds nothing and requests nothing. The panel sends only the
    // question and an id from the closed section vocabulary to this hive's
    // own /api/ask; the backend decides what, if anything, leaves.
    const ASK_PANEL_SCRIPT = '/ask-panel.js';
    const ASK_PANEL_STYLE = '/ask-panel.css';
    // The Help menu button. The header has no Ask button of its own (the
    // Help menu's Ask Hive item opens the panel), so closing the panel
    // returns focus here.
    const ASK_RETURN_FOCUS_ID = 'welcome-topbar-btn';
    // The Ask Hive items in the top bar Help menu and the sidebar Help group.
    // They start hidden and are shown only once the panel is built.
    const ASK_HELP_ITEM_IDS = ['ask-help-menu-item', 'ask-nav-item'];
    // A section counts as "current" once its top is above this fraction of
    // the viewport height.
    const ASK_SECTION_VIEWPORT_FRACTION = 3;
    let askPanelRequested = false;
    // True on a self-hosted hive with no hub link and Ask off: the Help items
    // open a "register with the hub" explainer instead of the panel.
    let askNeedsHub = false;

    // askCurrentSection names where the person is, from our own ids only:
    // the Settings tab when the dialog is open, else the dashboard section
    // nearest the top of the viewport.
    function askCurrentSection() {
      const overlay = document.getElementById('config-overlay');
      if (overlay && !overlay.classList.contains('hidden')) {
        return (typeof _configState !== 'undefined' && _configState && _configState.tab === 'features') ? 'settings-features' : 'settings';
      }
      let best = '';
      let bestTop = -Infinity;
      const limit = window.innerHeight / ASK_SECTION_VIEWPORT_FRACTION;
      Object.keys(DASHBOARD_SECTION_HELP).forEach(id => {
        const el = document.getElementById(id);
        if (!el || !el.offsetParent) return;
        const top = el.getBoundingClientRect().top;
        if (top <= limit && top > bestTop) { best = id; bestTop = top; }
      });
      return best;
    }

    // askCurrentDocsHref is the docs-link fallback for where the person is,
    // built by the same function as every "?" help mark.
    function askCurrentDocsHref() {
      const section = askCurrentSection();
      if (section === 'settings-features') return dashboardDocsHref('settings', 'features');
      if (section === 'settings') return dashboardDocsHref('settings', '');
      const entry = DASHBOARD_SECTION_HELP[section];
      return dashboardDocsHref(DASHBOARD_HELP_PAGE, entry ? dashboardSectionHelpAnchor(entry.heading) : '');
    }

    // askShowHelpItems shows or hides the Ask Hive Help items. They follow the
    // panel itself: shown only when ask_enabled loaded it and the backend
    // built it for this person, so an item never opens nothing.
    function askShowHelpItems(show) {
      ASK_HELP_ITEM_IDS.forEach(id => {
        const item = document.getElementById(id);
        if (item) item.style.display = show ? '' : 'none';
      });
    }

    // openAskFromHelp runs from either Ask Hive item (click, tap, or Enter
    // and Space on the sidebar entry): it closes the Help menu and the phone
    // navigation drawer, then opens the panel, which moves focus into it.
    function openAskFromHelp() {
      if (typeof closeHelpMenu === 'function') closeHelpMenu(false);
      if (typeof window.hiveCloseMobileDrawer === 'function') window.hiveCloseMobileDrawer();
      if (askNeedsHub) { askOpenNeedsHubModal(); return; }
      if (window.HiveAsk && typeof window.HiveAsk.open === 'function') window.HiveAsk.open();
    }

    // askOpenHubSettings opens Settings at the Hub tab, where the hive is
    // registered with the Hive Commons hub.
    function askOpenHubSettings() {
      const dlg = document.getElementById('ask-needs-hub-overlay');
      if (dlg && dlg.hiveDialogClose) dlg.hiveDialogClose();
      openConfigDialog('governor', null, 'Hub');
    }

    // askOpenOwnKeySettings opens Settings at Features, where the Ask Hive
    // section explains the bring-your-own-key (direct mode) configuration.
    function askOpenOwnKeySettings() {
      const dlg = document.getElementById('ask-needs-hub-overlay');
      if (dlg && dlg.hiveDialogClose) dlg.hiveDialogClose();
      openConfigDialog('governor', null, 'Features', 'Ask Hive');
    }

    function askOpenNeedsHubModal() {
      if (document.getElementById('ask-needs-hub-overlay')) return;
      const overlay = document.createElement('div');
      overlay.id = 'ask-needs-hub-overlay';
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      const docs = dashboardDocsHref('hub-deployment', 'registering-spokes-to-your-hub');
      overlay.innerHTML = `<div class="hive-dialog" role="dialog" aria-modal="true" aria-labelledby="ask-needs-hub-title">
        <div id="ask-needs-hub-title" class="hive-dialog-title">Ask Hive needs the hub</div>
        <div class="hive-dialog-body long modal-scroll">
          <p>To use Ask Hive, register this hive with the Hive Commons hub. Questions go through the hub, which keeps the Kapa.ai key: no key is distributed to, or stored on, this hive.</p>
          <p class="config-help">Bringing your own Kapa.ai project? <a href="#" data-action="askOpenOwnKeySettings" data-prevent="1">Use your own key</a> (set in hive.yaml; see the Ask Hive section in Settings, Features).</p>
        </div>
        <div class="hive-dialog-buttons">
          <a class="hv-btn btn-secondary hive-dialog-btn" href="${docs}" target="_blank" rel="noopener noreferrer">Read the docs</a>
          <button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-action="askOpenHubSettings" data-initial-focus>Register with the hub</button>
        </div></div>`;
      document.body.appendChild(overlay);
      hiveWireDialog(overlay, () => {}, undefined, '.nonexistent', null, close => close(), false);
    }

    function loadAskPanel(cfg) {
      askNeedsHub = !!cfg && cfg.ask_needs_hub === true && cfg.ask_enabled !== true;
      if (askNeedsHub) { askShowHelpItems(true); return; }
      if (!cfg || cfg.ask_enabled !== true || askPanelRequested) return;
      askPanelRequested = true;
      const style = document.createElement('link');
      style.rel = 'stylesheet';
      style.href = ASK_PANEL_STYLE;
      document.head.appendChild(style);
      const script = document.createElement('script');
      script.src = ASK_PANEL_SCRIPT;
      script.addEventListener('load', () => {
        if (window.HiveAsk && typeof window.HiveAsk.mount === 'function') {
          Promise.resolve(window.HiveAsk.mount({ opener: false, returnFocus: () => document.getElementById(ASK_RETURN_FOCUS_ID), base: '/api/ask', section: askCurrentSection, docsHref: askCurrentDocsHref }))
            .then(panel => askShowHelpItems(!!panel));
        }
      });
      document.head.appendChild(script);
    }
