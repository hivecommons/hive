    // Restart hive button on the Version panel (#21692). Owner only; the state
    // comes from GET /api/self-restart.
    const VERSION_RESTART_POLL_MS = 3000;
    const VERSION_RESTART_POLL_MAX = 200;

    function versionRestartHTML(st, role) {
      if (role !== 'owner' || !st) return { button: '', note: '' };
      const enabled = st.supported === true && !st.pending;
      const title = enabled ? 'Restart this hive on the image it already runs' : (st.pending ? 'A restart request is waiting for the host' : String(st.reason || 'restart is not available'));
      const button = '<button type="button" class="hv-btn btn-secondary btn-sm"' + (enabled ? ' data-action="restartHive"' : ' disabled aria-disabled="true"') + ' title="' + escapeHtml(title) + '">Restart hive</button>';
      const lines = [];
      if (st.supported !== true) {
        lines.push(escapeHtml(title) + (st.command ? ' Run: <code>' + escapeHtml(st.command) + '</code>' : ''));
      } else if (st.pending) {
        lines.push(escapeHtml(title));
      }
      if (st.result && st.result.result) {
        lines.push('Last restart request: ' + escapeHtml(st.result.result) + (st.result.at ? ' (' + escapeHtml(st.result.at) + ')' : ''));
      }
      return { button: button, note: lines.map(function(l) { return '<div class="oc-version-upgrade-note" role="note">' + l + '</div>'; }).join('') };
    }

    async function versionRestartRefresh() {
      if (window._hiveRole !== 'owner') return null;
      try {
        const res = await fetch('/api/self-restart');
        if (!res.ok) return null;
        window._versionRestart = await res.json();
      } catch (_) {
        return null;
      }
      renderVersionSurfaces(window._lastVersionData || {}, window._lastVersionContext || {});
      positionVersionMenuIfOpen();
      return window._versionRestart;
    }

    // The host publishes the result after hive is back, so failed polls while
    // it is down are expected.
    function versionRestartAwaitResult(previous, attempt) {
      if (attempt >= VERSION_RESTART_POLL_MAX) {
        showToast('No restart result from the host yet. Check it there with hive-upgrade-request.sh status', 'error');
        return;
      }
      setTimeout(async function() {
        const st = await versionRestartRefresh();
        const result = st && st.result;
        if (result && result.request !== previous) {
          showToast('Restart result: ' + result.result, String(result.result).indexOf('ok:') === 0 ? 'success' : 'error');
          return;
        }
        versionRestartAwaitResult(previous, attempt + 1);
      }, VERSION_RESTART_POLL_MS);
    }

    async function restartHive() {
      const st = window._versionRestart || {};
      const proceed = await hiveConfirm({
        title: 'Restart ' + versionHiveDisplayName(window._lastVersionData) + '?',
        message: 'This interrupts every running agent turn. Hive restarts on the image it already runs; nothing is upgraded.',
        confirmLabel: 'Restart hive',
        danger: true
      });
      if (!proceed) return;
      const previous = st.result ? st.result.request : '';
      try {
        const resp = await fetch('/api/self-restart', { method: 'POST' });
        const body = await resp.json().catch(function() { return {}; });
        if (!resp.ok) {
          showToast('Restart failed: ' + (body.error || resp.statusText), 'error');
          versionRestartRefresh();
          return;
        }
        showToast(body.message || 'Restart requested', 'info');
        versionRestartRefresh();
        if (body.status === 'accepted') versionRestartAwaitResult(previous, 0);
      } catch (e) {
        showToast('Restart error: ' + e.message, 'error');
      }
    }
