    /* Linux desktop widgets (#23679). The avatar menu's "Linux widgets" row
       opens an in-app dialog: pick a desktop (KDE Plasma or GNOME), the
       widgets, the skin mode and a key name, then copy one install command
       per widget and paste it into a terminal. Each widget gets its own named
       Linux widget key, so a Linux export never disconnects another widget
       (Linux, macOS or iPhone). The same dialog lists the Linux keys and
       revokes any one after an in-app confirmation. Copy-based like every
       other export: no browser download, no native dialog. The
       "⬇ macOS widgets" and iPhone entries keep their own code. */
    const LINUX_WIDGET_IDS = ['hive-status', 'activity', 'activity-detail', 'contributors', 'cost', 'customers', 'governor'];
    const LINUX_WIDGET_LABELS = {
      'hive-status': 'Hive status', 'activity': 'Activity', 'activity-detail': 'Activity detail',
      'contributors': 'Contributors', 'cost': 'Cost', 'customers': 'Customers', 'governor': 'Governor',
    };
    // Card opacity steps (KDE only). Pinned to the widget core and the export
    // API by TestOpacityRulesMatchTheCoreAndDialog in the linuxwidget package.
    const LINUX_WIDGET_OPACITY_STEPS = [100, 90, 80, 70, 60, 50, 40];
    const LINUX_WIDGET_DESKTOPS = { kde: 'KDE Plasma', gnome: 'GNOME' };
    const LINUX_WIDGET_DOCS_URL = 'https://github.com/hivecommons/hive/blob/v6/src/docs/linux-desktop-widgets.md';
    let linuxWidgetsLastExport = null;

    function linuxWidgetsEsc(value) { return escapeHtml(String(value == null ? '' : value)); }
    function linuxWidgetsWhen(iso) {
      if (!iso) return 'never';
      return formatDashboardDateTime(iso, undefined, String(iso));
    }

    function openLinuxWidgetsDialog() {
      hiveCloseGHUserMenu();
      if (document.getElementById('linux-widgets-overlay')) return;
      const overlay = document.createElement('div');
      overlay.id = 'linux-widgets-overlay';
      overlay.className = 'config-overlay';
      hiveRememberModalOpen(overlay);
      const widgetBoxes = LINUX_WIDGET_IDS.map(id =>
        `<label class="linux-widgets-choice"><input type="checkbox" name="linux-widgets-widget" value="${id}" checked> ${linuxWidgetsEsc(LINUX_WIDGET_LABELS[id])}</label>`).join(' ');
      const desktops = Object.keys(LINUX_WIDGET_DESKTOPS).map((id, i) =>
        `<label class="linux-widgets-choice"><input type="radio" name="linux-widgets-target" value="${id}"${i === 0 ? ' checked' : ''}> ${linuxWidgetsEsc(LINUX_WIDGET_DESKTOPS[id])}</label>`).join(' ');
      overlay.innerHTML = `<div class="config-modal linux-widgets-modal" role="dialog" aria-modal="true" aria-labelledby="linux-widgets-title-h">
        <header class="feedback-header">
          <div><h2 id="linux-widgets-title-h" class="config-title">Linux widgets</h2><p class="feedback-intro">Hive widgets for KDE Plasma 6 and GNOME Shell 45+. Each widget you export gets its own read-only key, so creating or revoking one never disconnects any other widget.</p></div>
          <button data-ux-tier="beginner" class="config-close" data-action="closeLinuxWidgetsDialog" aria-label="Close Linux widgets dialog">&times;</button>
        </header>
        <div class="feedback-body modal-scroll">
          <fieldset class="linux-widgets-group"><legend>Desktop</legend>${desktops}</fieldset>
          <fieldset class="linux-widgets-group"><legend>Widgets</legend>${widgetBoxes}</fieldset>
          <fieldset class="linux-widgets-group"><legend>Skin</legend>
            <label class="linux-widgets-choice"><input type="radio" name="linux-widgets-skin" value="follow" checked> Follow the hive's look</label>
            <label class="linux-widgets-choice"><input type="radio" name="linux-widgets-skin" value="pin"> Pin the current skin</label>
          </fieldset>
          <fieldset class="linux-widgets-group" id="linux-widgets-opacity-group"><legend>Card opacity (KDE)</legend>
            <select id="linux-widgets-opacity" aria-label="Card opacity">${LINUX_WIDGET_OPACITY_STEPS.map(n => `<option value="${n}">${n === 100 ? '100% (opaque)' : n + '%'}</option>`).join('')}</select>
            <span class="muted-xs">The default for the card background; changeable later in the widget's settings. Text gets a shadow below 80%.</span>
          </fieldset>
          <label class="linux-widgets-group">Key name <input type="text" id="linux-widgets-name" maxlength="64" placeholder="KDE" autocomplete="off"></label>
          <label class="linux-widgets-group">Hive label <input type="text" id="linux-widgets-label" maxlength="24" placeholder="this hive's name" autocomplete="off"></label>
          <p class="iphone-widget-note">The label is shown small on every card, so widgets from several hives are easy to tell apart. Leave it empty to use the hive's name.</p>
          <p class="iphone-widget-note">Keys are named "&lt;name&gt; · &lt;widget&gt;". Leave the name empty to use the desktop's name.</p>
          <button data-ux-tier="intermediate" type="button" class="hv-btn btn-primary btn-sm" id="linux-widgets-create" data-action="linuxWidgetsCreate">Create keys + commands</button>
          <div id="linux-widgets-results" class="linux-widgets-results" aria-live="polite"></div>
          <h3 class="modal-h">Linux widget keys</h3>
          <p class="iphone-widget-note">The macOS and iPhone widgets keep their own key; it is not listed here and nothing here changes it. <a href="${LINUX_WIDGET_DOCS_URL}" target="_blank" rel="noopener noreferrer">Guide ↗</a></p>
          <div id="linux-widgets-keys" class="linux-widgets-keys">Loading…</div>
        </div>
      </div>`;
      overlay.addEventListener('click', (e) => { if (e.target === overlay) closeLinuxWidgetsDialog(); });
      overlay.addEventListener('change', (e) => {
        if (e.target && e.target.name === 'linux-widgets-target') {
          const name = document.getElementById('linux-widgets-name');
          if (name) name.placeholder = e.target.value === 'gnome' ? 'GNOME' : 'KDE';
          const op = document.getElementById('linux-widgets-opacity-group');
          if (op) op.hidden = e.target.value === 'gnome';
        }
      });
      document.body.appendChild(overlay);
      linuxWidgetsRefreshKeys();
    }
    function closeLinuxWidgetsDialog() {
      const el = document.getElementById('linux-widgets-overlay');
      if (el) el.remove();
      linuxWidgetsLastExport = null;
    }

    async function linuxWidgetsErrorText(resp, fallback) {
      let msg = fallback + ' (' + resp.status + ')';
      try { const d = await resp.json(); if (d && d.error) msg = d.error; } catch (e) { /* non-JSON body */ }
      return msg;
    }

    async function linuxWidgetsCreate() {
      const overlay = document.getElementById('linux-widgets-overlay');
      if (!overlay) return;
      const btn = document.getElementById('linux-widgets-create');
      if (btn && btn.dataset.busy === '1') return;
      const target = (overlay.querySelector('input[name="linux-widgets-target"]:checked') || {}).value || 'kde';
      const widgets = Array.from(overlay.querySelectorAll('input[name="linux-widgets-widget"]:checked')).map(el => el.value);
      if (!widgets.length) { showToast('Pick at least one widget', 'error'); return; }
      const params = new URLSearchParams();
      params.set('target', target);
      params.set('widgets', widgets.join(','));
      const skinMode = (overlay.querySelector('input[name="linux-widgets-skin"]:checked') || {}).value || 'follow';
      if (skinMode === 'pin') {
        const skin = (typeof window.hiveSkinCurrent === 'function' && window.hiveSkinCurrent()) || '';
        if (skin) params.set('skin', skin);
        else showToast('No skin to pin: the widgets will follow the hive\'s look', 'info');
      }
      const opacityEl = document.getElementById('linux-widgets-opacity');
      if (target === 'kde' && opacityEl && opacityEl.value !== '100') params.set('opacity', opacityEl.value);
      const nameEl = document.getElementById('linux-widgets-name');
      const name = nameEl ? nameEl.value.trim() : '';
      if (name) params.set('name', name);
      const labelEl = document.getElementById('linux-widgets-label');
      const hiveLabel = labelEl ? labelEl.value.trim() : '';
      if (hiveLabel) params.set('label', hiveLabel);
      if (btn) btn.dataset.busy = '1';
      let resp;
      try {
        resp = await fetch('/api/widget/export?' + params.toString(), { credentials: 'same-origin', cache: 'no-store' });
      } catch (e) {
        showToast('Linux widget export failed: network error', 'error');
        if (btn) btn.dataset.busy = '';
        return;
      }
      if (btn) btn.dataset.busy = '';
      if (!resp.ok) {
        showToast(await linuxWidgetsErrorText(resp, 'Linux widget export failed'), 'error');
        return;
      }
      const data = await resp.json();
      if (!data || !Array.isArray(data.widgets) || !data.widgets.length) {
        showToast('Linux widget export returned no widgets', 'error');
        return;
      }
      linuxWidgetsLastExport = data;
      linuxWidgetsRenderResults(data);
      linuxWidgetsRefreshKeys();
    }

    function linuxWidgetsRenderResults(data) {
      const box = document.getElementById('linux-widgets-results');
      if (!box) return;
      const desktop = LINUX_WIDGET_DESKTOPS[data.target] || data.target;
      const after = data.target === 'gnome'
        ? 'On Wayland, log out and back in before a new extension loads; it then shows in the top bar.'
        : 'Then right-click the desktop or a panel, choose Add Widgets, and search for "Hive".';
      const rows = data.widgets.map((w, i) => `<li class="linux-widgets-result">
          <strong>${linuxWidgetsEsc(LINUX_WIDGET_LABELS[w.widget] || w.widget)}</strong> <span class="muted-xs">key "${linuxWidgetsEsc(w.keyName)}"</span><br>
          <button data-ux-tier="intermediate" type="button" class="hv-btn btn-primary btn-sm" data-action="linuxWidgetsCopyCommand" data-arg0="${i}">Copy install command</button>
          <button data-ux-tier="intermediate" type="button" class="hv-btn btn-secondary btn-sm" data-action="linuxWidgetsShowCommand" data-arg0="${i}">Show command</button>
          <button data-ux-tier="intermediate" type="button" class="hv-btn btn-secondary btn-sm" data-action="linuxWidgetsShowFiles" data-arg0="${i}">Files</button>
        </li>`).join('');
      box.innerHTML = `<p class="iphone-widget-note">Paste each command into a terminal on your ${linuxWidgetsEsc(desktop)} desktop. ${linuxWidgetsEsc(after)} Each key is shown only now; to replace a lost key, export the widget again.</p><ol class="linux-widgets-list">${rows}</ol>`;
    }

    function linuxWidgetsPicked(index) {
      const data = linuxWidgetsLastExport;
      const i = Number(index);
      return data && Array.isArray(data.widgets) ? data.widgets[i] : null;
    }

    function linuxWidgetsShowCommand(index) {
      const w = linuxWidgetsPicked(index);
      if (!w) return;
      hiveExportViewer({
        title: (LINUX_WIDGET_LABELS[w.widget] || w.widget) + ' install command',
        text: w.installCommand,
        note: 'Paste this one line into a terminal on the desktop. It installs the widget with the desktop\'s own tool; nothing else to edit.',
      });
    }

    function linuxWidgetsCopyCommand(index) {
      const w = linuxWidgetsPicked(index);
      if (!w) return;
      if (!(navigator.clipboard && navigator.clipboard.writeText)) { linuxWidgetsShowCommand(index); return; }
      navigator.clipboard.writeText(w.installCommand).then(
        () => showToast('Install command copied: paste it into a terminal', 'success'),
        () => linuxWidgetsShowCommand(index));
    }

    function linuxWidgetsShowFiles(index) {
      const w = linuxWidgetsPicked(index);
      if (!w) return;
      const text = (w.files || []).map(f => '==> ' + f.name + ' <==\n' + f.contents).join('\n');
      hiveExportViewer({
        title: w.packageName,
        filename: w.packageName,
        text: text,
        note: 'The package files, for review. The install command already contains them; the archive is also available from GET /api/widget/export?target=' + (linuxWidgetsLastExport && linuxWidgetsLastExport.target) + '&widgets=' + w.widget + '&format=zip.',
      });
    }

    async function linuxWidgetsRefreshKeys() {
      const box = document.getElementById('linux-widgets-keys');
      if (!box) return;
      let resp;
      try {
        resp = await fetch('/api/widget/keys', { credentials: 'same-origin', cache: 'no-store' });
      } catch (e) {
        box.textContent = 'Could not load the Linux widget keys (network error).';
        return;
      }
      if (!resp.ok) {
        box.textContent = await linuxWidgetsErrorText(resp, 'Could not load the Linux widget keys');
        return;
      }
      const data = await resp.json();
      const keys = (data && Array.isArray(data.keys)) ? data.keys : [];
      if (!keys.length) {
        box.innerHTML = '<p class="iphone-widget-note">No Linux widget keys yet.</p>';
        return;
      }
      const rows = keys.map(k => `<tr>
          <td>${linuxWidgetsEsc(k.name)}</td>
          <td>${linuxWidgetsEsc(LINUX_WIDGET_DESKTOPS[k.target] || k.target)}</td>
          <td>${linuxWidgetsEsc(linuxWidgetsWhen(k.createdAt))}</td>
          <td>${linuxWidgetsEsc(linuxWidgetsWhen(k.lastUsedAt))}</td>
          <td><button data-ux-tier="intermediate" type="button" class="hv-btn btn-secondary btn-sm" data-action="linuxWidgetsRevoke" data-arg0="${linuxWidgetsEsc(k.id)}" data-arg1="${linuxWidgetsEsc(k.name)}">Revoke</button></td>
        </tr>`).join('');
      box.innerHTML = `<p class="iphone-widget-note">${keys.length} of ${Number(data.max) || 20} Linux widget keys in use.</p>
        <table class="linux-widgets-table"><thead><tr><th>Name</th><th>Desktop</th><th>Created</th><th>Last used</th><th></th></tr></thead><tbody>${rows}</tbody></table>`;
    }

    async function linuxWidgetsRevoke(id, name) {
      if (!id) return;
      const ok = await hiveConfirm({
        title: 'Revoke Linux widget key',
        message: 'Revoke "' + (name || id) + '"? Widgets using this key stop updating. Every other Linux key and the macOS/iPhone widget key keep working.',
        confirmLabel: 'Revoke',
        danger: true,
      });
      if (!ok) return;
      let resp;
      try {
        resp = await fetch('/api/widget/keys/' + encodeURIComponent(id), { method: 'DELETE', credentials: 'same-origin', cache: 'no-store' });
      } catch (e) {
        showToast('Revoke failed: network error', 'error');
        return;
      }
      if (!resp.ok) {
        showToast(await linuxWidgetsErrorText(resp, 'Revoke failed'), 'error');
        return;
      }
      showToast('Linux widget key revoked', 'success');
      linuxWidgetsRefreshKeys();
    }

    window.openLinuxWidgetsDialog = openLinuxWidgetsDialog;
    window.closeLinuxWidgetsDialog = closeLinuxWidgetsDialog;
    window.linuxWidgetsCreate = linuxWidgetsCreate;
    window.linuxWidgetsCopyCommand = linuxWidgetsCopyCommand;
    window.linuxWidgetsShowCommand = linuxWidgetsShowCommand;
    window.linuxWidgetsShowFiles = linuxWidgetsShowFiles;
    window.linuxWidgetsRevoke = linuxWidgetsRevoke;

