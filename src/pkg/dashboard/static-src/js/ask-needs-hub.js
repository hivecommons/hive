    // Ask Hive on a self-hosted hive with no hub link (ask_needs_hub): the Help
    // items open this explainer instead of the panel. Kept out of ask.js, whose
    // loader carries no innerHTML (api_ask_panel_test.go).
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
        <div id="ask-needs-hub-title" class="hive-dialog-title">Ask Hive needs a key</div>
        <div class="hive-dialog-body long modal-scroll">
          <p>Registering this hive with the Hive Commons hub does not turn Ask Hive on by itself. It works through the hub only when that hub serves registered hives, and this hive opts in with <code>ask.enabled: true</code> and <code>ask.mode: hub</code> in hive.yaml. The Kapa.ai key stays on the hub.</p>
          <p class="config-help">The sure way today: use your own Kapa.ai key. Set <code>ask.kapa.api_key_file</code> in hive.yaml (see the Ask Hive section in Settings, Features). <a href="#" data-action="askOpenOwnKeySettings" data-prevent="1">Open Features</a></p>
        </div>
        <div class="hive-dialog-buttons">
          <a class="hv-btn btn-secondary hive-dialog-btn" href="${docs}" target="_blank" rel="noopener noreferrer">Read the docs</a>
          <button type="button" class="hv-btn btn-primary hive-dialog-btn primary" data-action="askOpenHubSettings" data-initial-focus>Register with the hub</button>
        </div></div>`;
      document.body.appendChild(overlay);
      hiveWireDialog(overlay, () => {}, undefined, '.nonexistent', null, close => close(), false);
    }
