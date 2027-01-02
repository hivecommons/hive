    // GitHub Device Flow Auth
    let ghPollTimer = null;
    let ghPollIntervalMs = 6000;
    // The opaque per-flow secret /api/gh-user-auth/start mints. #5748 made it
    // MANDATORY on every poll — a poll that cannot prove it started the flow is
    // refused 400 and never gets the session cookie — but this page was missed
    // in that change and kept polling with an empty body, so the overlay spun on
    // "Waiting for authorization..." forever while GitHub reported the device
    // activated (#6216). Keep it here for the same reason the standalone login
    // page threads it through poll(): it is the only thing that identifies this
    // browser as the one that asked.
    let ghFlowID = '';
    const GH_AUTH_CHECK_INTERVAL_MS = 300000;
    // /api/role is retried on network errors and 5xx before the viewer is
    // treated as read-only: 3 attempts, waiting 0.5 s then 1 s between them.
    const HIVE_ROLE_FETCH_ATTEMPTS = 3;
    const HIVE_ROLE_RETRY_BASE_MS = 500;
    const HIVE_ROLE_SERVER_ERROR_STATUS = 500;
    const GH_AUTH_SUCCESS_DISMISS_MS = 1500;
    // While the hive boots or restarts (the readiness gate is still closed),
    // the allowlist a session is checked against has not loaded yet, so
    // /api/role and /api/gh-user-auth/status answer "signed out" for a session
    // that is fine (#29446). The banner then says "Hive is restarting" instead
    // of offering a sign-in, and the check runs again with a backoff that
    // starts at 2 s and doubles up to 30 s.
    const HIVE_READY_PATH = '/api/readyz';
    const HIVE_NOT_READY_STATUS = 503;
    // A sidecar outage alone also closes the gate, but it does not stop the
    // session check from answering, so it is not a restart.
    const HIVE_READY_NON_BOOT_REASONS = ['crux runtime unavailable'];
    const HIVE_RECONNECT_BASE_MS = 2000;
    const HIVE_RECONNECT_MAX_MS = 30000;
    const HIVE_RECONNECTING_MSG = 'Hive is restarting. Reconnecting…';
    let hiveReconnectDelayMs = 0;
    let hiveReconnectTimer = null;

    function copyDeviceCode() {
      const el = document.getElementById('gh-device-code');
      const code = (el.textContent || '').trim();
      const btn = document.getElementById('gh-copy-btn');
      const range = document.createRange();
      range.selectNodeContents(el);
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      let ok = false;
      try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
      if (!ok && navigator.clipboard) {
        navigator.clipboard.writeText(code).catch(() => {});
        ok = true;
      }
      btn.textContent = ok ? 'Copied!' : 'Selected — press Cmd+C';
      btn.style.background = 'var(--green)';
      setTimeout(() => { btn.textContent = 'Copy'; btn.style.background = 'var(--green)'; }, 2000);
    }

    /* Data-URI SVG avatar showing the person's initial — used for OIDC
       identities ("ibmid:5500…") that have no GitHub avatar to fetch. */
    function initialsAvatarURI(name) {
      var base = String(name || '?');
      var colon = base.indexOf(':');
      if (colon !== -1 && colon + 1 < base.length) base = base.slice(colon + 1);
      var ch = (base.trim().charAt(0) || '?').toUpperCase();
      var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="56" height="56">' +
        '<rect width="56" height="56" rx="28" fill="#30363d"/>' +
        '<text x="28" y="37" font-family="system-ui,sans-serif" font-size="26" fill="#e6edf3" text-anchor="middle">' +
        ch.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;') + '</text></svg>';
      return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg);
    }

    /* The viewer's identity is known once showGHAuthState has run on either
       path (or checkGHAuth gave up). Until then the stage tracker treats the
       viewer as unknown rather than 'read' (stageTrackerAuthPending), so a
       hard reload does not flash the decision pills disabled; when the
       answer lands, repaint the tracker once — only if something changed. */
    function hiveAuthResolved() {
      const signature = () => [window._hiveAuthKnown, window._hiveUser, window._hiveRole, window._hiveGitHubLogin].join('|');
      const before = signature();
      window._hiveAuthKnown = true;
      return function() {
        if (signature() === before) return;
        if (typeof renderStageTracker === 'function' && typeof _stageTracker !== 'undefined' && _stageTracker) renderStageTracker();
      };
    }

    /* True while the hive is booting, restarting or shutting down:
       /api/readyz answers 503 for a reason other than a sidecar outage, or
       does not answer at all. Any other answer (200, or a 404 from a static
       host or an older hive without the endpoint) means the auth answer can
       be trusted. */
    async function hiveIsRestarting() {
      let resp;
      try { resp = await fetch(HIVE_READY_PATH, { cache: 'no-store' }); } catch (e) { return true; }
      if (resp.status !== HIVE_NOT_READY_STATUS) return false;
      let reasons = [];
      try {
        const body = await resp.json();
        if (body && Array.isArray(body.reasons)) reasons = body.reasons;
      } catch (e) { return true; }
      if (!reasons.length) return true;
      return reasons.some(function(r) { return HIVE_READY_NON_BOOT_REASONS.indexOf(String(r)) === -1; });
    }

    /* Show the restarting state in place of the sign-in prompt, keep the rest
       of the page as it was, and check again after the next backoff step. */
    function hiveShowReconnecting() {
      const banner = document.getElementById('gh-auth-banner');
      const msg = document.getElementById('gh-auth-msg');
      const btn = document.getElementById('gh-auth-btn');
      if (banner) {
        banner.classList.add('gh-auth-reconnecting');
        banner.setAttribute('role', 'status');
        banner.style.display = 'flex';
      }
      if (msg) {
        if (msg.dataset.signinText === undefined) msg.dataset.signinText = msg.textContent;
        msg.textContent = HIVE_RECONNECTING_MSG;
      }
      if (btn) btn.style.display = 'none';
      hiveReconnectDelayMs = hiveReconnectDelayMs
        ? Math.min(hiveReconnectDelayMs * 2, HIVE_RECONNECT_MAX_MS)
        : HIVE_RECONNECT_BASE_MS;
      if (hiveReconnectTimer) clearTimeout(hiveReconnectTimer);
      hiveReconnectTimer = setTimeout(function() {
        hiveReconnectTimer = null;
        checkGHAuth();
      }, hiveReconnectDelayMs);
    }

    /* Leave the restarting state: the banner goes back to its sign-in text
       and button, and the next check follows the normal schedule. */
    function hiveClearReconnecting() {
      hiveReconnectDelayMs = 0;
      if (hiveReconnectTimer) { clearTimeout(hiveReconnectTimer); hiveReconnectTimer = null; }
      const banner = document.getElementById('gh-auth-banner');
      if (!banner || !banner.classList.contains('gh-auth-reconnecting')) return;
      banner.classList.remove('gh-auth-reconnecting');
      banner.removeAttribute('role');
      banner.style.display = 'none';
      const msg = document.getElementById('gh-auth-msg');
      if (msg && msg.dataset.signinText !== undefined) msg.textContent = msg.dataset.signinText;
      const btn = document.getElementById('gh-auth-btn');
      if (btn) btn.style.display = '';
    }

    function showGHAuthState(loggedIn, username, avatarURL, role, displayName, linkedLogin) {
      if (typeof hiveClearReconnecting === 'function') hiveClearReconnecting();
      const repaintTracker = hiveAuthResolved();
      if (username) window._hiveUser = username;
      const login = String(username || '').replace(/^github:/i, '');
      window._hiveGitHubLogin = loggedIn ? linkedLogin || (/^[\w-]+$/.test(login) ? login : '') : '';
      if (role) window._hiveRole = role;
      if (typeof subscriptionGaugeRefresh === 'function') subscriptionGaugeRefresh();
      if (typeof accountIdentityRefresh === 'function') accountIdentityRefresh();
      // The breaker chip first renders at DOMContentLoaded, before the role is
      // known, so an owner saw a disabled "paused" chip with no way to resume
      // until the next status poll (#19778). Repaint it for the real role.
      if (typeof refreshFleetBreakerState === 'function') refreshFleetBreakerState();
      const banner = document.getElementById('gh-auth-banner');
      const topBtn = document.getElementById('oc-gh-login-btn');
      const avatarWrap = document.getElementById('oc-gh-avatar-wrap');
      /* OIDC identity keys carry a provider prefix ("ibmid:…", "google:…").
         They have no github.com avatar or profile page, and the menu should
         show the person's display name, not the opaque key. Every permission
         check elsewhere still runs on the raw key. */
      const isProviderKey = !!(username && String(username).indexOf(':') !== -1);
      const shownName = displayName || username;
      if (loggedIn) {
        banner.style.display = 'none';
        if (topBtn) topBtn.style.display = 'none';
        if (avatarWrap) {
          avatarWrap.hidden = false;
          const img = document.getElementById('oc-gh-avatar');
          if (avatarURL) {
            img.src = avatarURL + (avatarURL.includes('?') ? '&' : '?') + 's=56';
            img.alt = shownName;
          } else if (isProviderKey) {
            img.src = initialsAvatarURI(shownName);
            img.alt = shownName;
          }
          document.getElementById('oc-gh-menu-user').textContent = shownName;
          /* Point the menu's profile entry at the signed-in account, and show it
             only once there is a login to point at. href is assigned as a
             property (not interpolated into markup), so encodeURIComponent on
             the path segment is the whole escaping story here. OIDC keys have
             no forge profile page — hide the entry entirely. */
          const profEl = document.getElementById('oc-gh-menu-profile');
          if (profEl) {
            if (username && !isProviderKey) {
              profEl.href = ghProfileURL(username);
              profEl.hidden = false;
            } else {
              profEl.hidden = true;
            }
          }
          const roleEl = document.getElementById('oc-gh-menu-role');
          if (roleEl) {
            roleEl.textContent = role ? ' · ' + role : '';
          }
          const isOwner = role === 'owner';
          const dlEl = document.getElementById('oc-gh-menu-download');
          if (dlEl) dlEl.hidden = !isOwner;
          const exportEl = document.getElementById('oc-gh-menu-config-export');
          if (exportEl) exportEl.hidden = !isOwner;
          const exportLabel = document.getElementById('oc-gh-menu-export-label');
          if (exportLabel) exportLabel.hidden = false;
          const bkEl = document.getElementById('oc-gh-menu-backup');
          if (bkEl) bkEl.hidden = !isOwner;
          const bkDivider = document.getElementById('oc-gh-menu-backup-divider');
          if (bkDivider) bkDivider.hidden = !isOwner;
          const bkLabel = document.getElementById('oc-gh-menu-backup-label');
          if (bkLabel) bkLabel.hidden = !isOwner;
        }
      } else {
        banner.style.display = 'flex';
        if (topBtn) topBtn.style.display = '';
        if (avatarWrap) avatarWrap.hidden = true;
      }
      if (typeof renderPublicKnowledgeControls === 'function') renderPublicKnowledgeControls();
      repaintTracker();
    }

    /* renderMyHivesMenuItem (#9696): point the user menu's "My hives" entry at
       the hub's My Hives page, or hide it when this hive has no hub link. The
       URL comes from our own /api/config (server-validated), is re-checked to
       be http(s) here, and is assigned as a property, never interpolated into
       markup. Called from the boot /api/config fetch; the entry sits in the
       signed-in-only menu, so no auth state is needed here. */
    function renderMyHivesMenuItem() {
      const el = document.getElementById('oc-gh-menu-my-hives');
      if (!el) return;
      const url = String(window._myHivesURL || '');
      if (/^https?:\/\//i.test(url)) {
        el.href = url;
        el.hidden = false;
      } else {
        el.removeAttribute('href');
        el.hidden = true;
      }
    }

    function hiveSyncGHUserMenuTrigger() {
      const menu = document.getElementById('oc-gh-user-menu');
      const btn = document.getElementById('oc-gh-avatar-btn');
      if (menu && btn) btn.setAttribute('aria-expanded', menu.hidden ? 'false' : 'true');
    }

    function toggleGHUserMenu() {
      const menu = document.getElementById('oc-gh-user-menu');
      menu.hidden = !menu.hidden;
      hiveSyncGHUserMenuTrigger();
    }

    /* Top bar "? Help" menu. Same .avatar-menu dropdown as the account menu;
       its items mirror the sidebar Help group. Enter/Space on the trigger
       toggle it (native button click), ArrowDown/ArrowUp open it on the first
       or last item and move between items, Home/End jump, Escape closes it and
       returns focus to the trigger (the capture-phase hiveDismissTopOverlay
       handler), and Tab, a click outside or a click on an item closes it. */
    function hiveHelpMenuItems() {
      const menu = document.getElementById('oc-help-menu');
      if (!menu) return [];
      return Array.from(menu.querySelectorAll('[role="menuitem"]')).filter(el => el.style.display !== 'none' && !el.hidden);
    }
    function hiveSyncHelpMenuTrigger() {
      const menu = document.getElementById('oc-help-menu');
      const btn = document.getElementById('welcome-topbar-btn');
      if (menu && btn) btn.setAttribute('aria-expanded', menu.hidden ? 'false' : 'true');
    }
    function openHelpMenu(focusWhich) {
      const menu = document.getElementById('oc-help-menu');
      if (!menu) return;
      menu.hidden = false;
      hiveSyncHelpMenuTrigger();
      const items = hiveHelpMenuItems();
      if (focusWhich && items.length) (focusWhich === 'last' ? items[items.length - 1] : items[0]).focus({ preventScroll: true });
    }
    function closeHelpMenu(returnFocus) {
      const menu = document.getElementById('oc-help-menu');
      if (!menu || menu.hidden) return;
      menu.hidden = true;
      hiveSyncHelpMenuTrigger();
      if (returnFocus) {
        const btn = document.getElementById('welcome-topbar-btn');
        if (btn) btn.focus({ preventScroll: true });
      }
    }
    function toggleHelpMenu() {
      const menu = document.getElementById('oc-help-menu');
      if (!menu) return;
      if (menu.hidden) openHelpMenu(null); else closeHelpMenu(false);
    }
    document.addEventListener('click', function(e) {
      const wrap = document.getElementById('oc-help-menu-wrap');
      const menu = document.getElementById('oc-help-menu');
      if (!wrap || !menu || menu.hidden) return;
      if (!wrap.contains(e.target)) { closeHelpMenu(false); return; }
      // Choosing an item runs its action (delegated handler) and closes the menu.
      if (e.target.closest && e.target.closest('#oc-help-menu [role="menuitem"]')) closeHelpMenu(false);
    });
    document.addEventListener('keydown', function(e) {
      const menu = document.getElementById('oc-help-menu');
      const btn = document.getElementById('welcome-topbar-btn');
      if (!menu || !btn) return;
      if (e.target === btn && menu.hidden && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
        e.preventDefault();
        openHelpMenu(e.key === 'ArrowUp' ? 'last' : 'first');
        return;
      }
      if (menu.hidden || (!menu.contains(document.activeElement) && document.activeElement !== btn)) return;
      if (e.key === 'Tab') { closeHelpMenu(false); return; }
      const items = hiveHelpMenuItems();
      if (!items.length) return;
      const idx = items.indexOf(document.activeElement);
      let next = -1;
      if (e.key === 'ArrowDown') next = (idx + 1) % items.length;
      else if (e.key === 'ArrowUp') next = idx <= 0 ? items.length - 1 : idx - 1;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = items.length - 1;
      if (next < 0) return;
      e.preventDefault();
      items[next].focus({ preventScroll: true });
    });

    document.addEventListener('click', function(e) {
      const wrap = document.getElementById('oc-gh-avatar-wrap');
      if (wrap && !wrap.contains(e.target)) {
        document.getElementById('oc-gh-user-menu').hidden = true;
        hiveSyncGHUserMenuTrigger();
      }
    });

    document.addEventListener('click', function(e) {
      const wrap = document.getElementById('oc-git-version');
      const menu = document.getElementById('oc-version-menu');
      if (wrap && !wrap.contains(e.target) && !(menu && menu.contains(e.target))) closeVersionMenu();
    });
    window.addEventListener('resize', positionVersionMenuIfOpen);
    window.addEventListener('scroll', positionVersionMenuIfOpen, true);

    document.addEventListener('keydown', function(e) {
      const menu = document.getElementById('oc-version-menu');
      const chip = document.getElementById('oc-version-chip');
      if (!menu || menu.hidden) return;
      if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
      const items = Array.from(menu.querySelectorAll('button:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])'));
      if (!items.length) return;
      e.preventDefault();
      const idx = items.indexOf(document.activeElement);
      const next = e.key === 'ArrowDown' ? (idx + 1) % items.length : (idx <= 0 ? items.length - 1 : idx - 1);
      items[next].focus({ preventScroll: true });
    });

    /* Owner-only self-service backup.
       POSTs (not a plain link) because the response body carries GitHub App
       private keys: keeping it fetch-only keeps it off the cross-origin
       navigation path. The archive arrives already encrypted with this hive's
       backup encryption key — set in Settings → Security → Backup, or
       supplied by the deployment as HIVE_BACKUP_KEY. The browser never sees
       that key, and it is NOT in the file, so the owner must have it escrowed
       to restore. With no key configured the server refuses (412) rather than
       producing an unencrypted archive. */
    /* Übersicht widget export (RFC #22969 S-51). The avatar menu's ⬇ macOS
       widgets row opens the export dialog at once (#28844): minting a widget
       token rotates the hive's single token, so a previously exported widget
       stops updating until it is re-exported — the dialog says so up front,
       before anything is minted, and the token is created only when the
       person presses Export widget. The request is a POST (it is a write),
       shows its progress in the dialog's status line, and the resulting file
       lands in the in-app export viewer (copy-based, like every other
       export — the dashboard does not synthesize browser file downloads).
       Per-panel and pinned-skin variants come from the same endpoint:
       ?per_panel=1 and ?skin=<ref>. */
    async function openWidgetExport() {
      hiveCloseGHUserMenu();
      const skin = (typeof window.hiveSkinCurrent === 'function' && window.hiveSkinCurrent()) || '';
      const overlay = document.createElement('div');
      overlay.className = 'hive-dialog-overlay';
      hiveRememberModalOpen(overlay);
      overlay.innerHTML = `<div class="hive-dialog hive-export-dialog" role="dialog" aria-modal="true" aria-labelledby="hive-widget-export-title">
        <div id="hive-widget-export-title" class="hive-dialog-title">macOS widgets</div>
        <div class="hive-dialog-body long">
          <p class="hive-export-note">Exports a ready Übersicht widget for this hive: its URL, a read-only widget token${skin ? ' and the pinned skin' : ' and the current look'} baked in.</p>
          <p class="hive-export-note"><strong>Exporting creates a new widget token.</strong> A widget you exported earlier stops updating until you export it again.</p>
        </div>
        <p class="hive-export-status muted-xs" role="status" aria-live="polite"></p>
        <div class="hive-dialog-buttons">
          <button type="button" class="hv-btn btn-secondary hive-dialog-btn hive-widget-export-cancel">Cancel</button>
          <button type="button" class="hv-btn btn-primary hive-dialog-btn hive-widget-export-go" data-initial-focus>Export widget</button>
        </div></div>`;
      document.body.appendChild(overlay);
      const status = overlay.querySelector('.hive-export-status');
      const go = overlay.querySelector('.hive-widget-export-go');
      hiveWireDialog(overlay, function () {}, undefined, '.hive-widget-export-go', '.hive-widget-export-cancel', async function (close) {
        if (go.dataset.busy === '1') return;
        go.dataset.busy = '1';
        go.style.opacity = '0.6';
        status.textContent = 'Creating a widget token and rendering the widget…';
        const reset = function () {
          go.dataset.busy = '';
          go.style.opacity = '';
          status.textContent = '';
        };
        let resp;
        try {
          resp = await fetch('/api/widget/export' + (skin ? ('?skin=' + encodeURIComponent(skin)) : ''), { method: 'POST', credentials: 'same-origin', cache: 'no-store' });
        } catch (e) {
          reset();
          showToast('Widget export failed: network error', 'error');
          return;
        }
        if (!resp.ok) {
          let msg = 'Widget export failed (' + resp.status + ')';
          try { const d = await resp.json(); if (d && d.error) msg = d.error; } catch (e) { /* non-JSON body */ }
          reset();
          showToast(msg, 'error');
          return;
        }
        const data = await resp.json();
        if (!data || !Array.isArray(data.files) || !data.files.length) {
          reset();
          showToast('Widget export returned no files', 'error');
          return;
        }
        if (!overlay.isConnected) return; /* cancelled while the export was in flight */
        const file = data.files[0];
        close();
        hiveExportViewer({
          title: 'Übersicht widget',
          filename: file.name,
          text: file.contents,
          note: 'Copy this once into ~/Library/Application Support/Übersicht/widgets/' + String(file.name || '').split('/')[0] + '/. After that it updates itself in place (at most once a day) from GET /api/widget/source/<name>, keeping your configuration; set AUTOUPDATE = false inside it to opt out. One widget per panel or a pinned skin: POST /api/widget/export?per_panel=1 (and &skin=<id>).',
        });
      });
    }
    window.openWidgetExport = openWidgetExport;

    async function downloadHiveBackup() {
      const btn = document.getElementById('oc-gh-menu-backup');
      if (btn && btn.dataset.busy === '1') return;
      if (btn) {
        btn.dataset.busy = '1';
        btn.style.opacity = '0.6';
        const label = btn.querySelector('.avatar-menu-backup-label');
        if (label) label.textContent = 'Backing up…';
      }
      hiveCloseGHUserMenu();
      showToast('Building encrypted backup — this can take a moment…', 'info');
      let url = null;
      try {
        const resp = await fetch('/api/backup', { method: 'POST' });
        if (!resp.ok) {
          let msg = 'Backup failed (' + resp.status + ')';
          try { const d = await resp.json(); if (d && d.error) msg = d.error; } catch (e) { /* non-JSON body */ }
          showToast(msg, 'error');
          /* 412 is the fail-closed refusal: no encryption key is configured.
             Take the owner straight to the setting they can change themselves
             instead of leaving them with an error about a deployment they may
             have no access to. */
          if (resp.status === 412 && typeof welcomeShowConfigTab === 'function') {
            welcomeShowConfigTab('Security');
          }
          return;
        }
        /* The archive is binary; do not synthesize a browser save. */
        let name = 'hive-spoke-backup.tar.gz.enc';
        const cd = resp.headers.get('Content-Disposition') || '';
        const m = cd.match(/filename="([^"]+)"/);
        if (m && m[1]) name = m[1];
        const beadDirs = resp.headers.get('X-Hive-Backup-Bead-Dirs') || '0';
        const files = resp.headers.get('X-Hive-Backup-Files') || '0';
        hiveBinaryExportNotice(name, 'Encrypted backup archive prepared (' + files + ' files, ' + beadDirs + ' bead ledgers), but it is a binary file.');
      } catch (e) {
        showToast('Backup failed: ' + (e && e.message ? e.message : 'network error'), 'error');
      } finally {
        /* Revoke on the next tick so the click has already been dispatched. */
        if (url) setTimeout(function () { URL.revokeObjectURL(url); }, 60000);
        if (btn) {
          btn.dataset.busy = '';
          btn.style.opacity = '';
          const label = btn.querySelector('.avatar-menu-backup-label');
          if (label) label.textContent = 'Back up this hive';
        }
      }
    }

    async function ghLogout() {
      hiveCloseGHUserMenu();
      try {
        await fetch('/api/gh-user-auth/logout', { method: 'POST' });
      } catch (e) { /* ignore */ }
      showGHAuthState(false);
      showToast('Signed out of GitHub', 'info');
    }

    /* One /api/role attempt. Network errors and 5xx are marked retryable; an
       answer that is not (4xx, an HTML 404 from a static host) is final. */
    async function hiveFetchRoleOnce() {
      let resp;
      try { resp = await fetch('/api/role'); } catch (e) { e.retryable = true; throw e; }
      if (resp.status >= HIVE_ROLE_SERVER_ERROR_STATUS) {
        const err = new Error('HTTP ' + resp.status);
        err.retryable = true;
        throw err;
      }
      return await resp.json();
    }

    /* The role is "settled" once /api/role answered or gave up. Sections that
       gate on it (the Inbox) hold a neutral loading state until then and
       subscribe via window._hiveRoleListeners; they are notified the first
       time and whenever the role or the failed flag changes. This is separate
       from _hiveAuthKnown so the tracker never waits on the retries below. */
    function hiveRoleSettled(failed) {
      const sig = String(window._hiveRole || '') + '|' + (failed ? 'failed' : 'ok');
      const changed = !window._hiveRoleSettled || window._hiveRoleSig !== sig;
      window._hiveRoleFailed = !!failed;
      window._hiveRoleSettled = true;
      window._hiveRoleSig = sig;
      if (!changed) return;
      (window._hiveRoleListeners || []).forEach(function(fn) { try { fn(); } catch (e) { console.error(e); } });
    }

    function hiveApplyRoleData(roleData) {
      if (roleData.sentinel_label) window._hiveSentinelLabel = roleData.sentinel_label;
      if (!roleData.user) return false;
      if (roleData.automerge_label) window._hiveAutoMergeLabel = roleData.automerge_label;
      /* OIDC identity keys ("ibmid:5500…") are not GitHub logins — don't
         fabricate a github.com/<key>.png avatar for them; showGHAuthState
         falls back to an initials avatar and the server-resolved
         display_name. */
      var ghAvatar = roleData.user.indexOf(':') === -1
        ? ghAvatarURL(roleData.user)
        : '';
      showGHAuthState(true, roleData.user, ghAvatar, roleData.role, roleData.display_name, roleData.github_login);
      return true;
    }

    /* Background retries after a retryable first failure, with exponential
       backoff. If they all fail the viewer stays read-only and the Inbox says
       so. */
    async function hiveRetryRole() {
      if (window._hiveRoleRetrying) return;
      window._hiveRoleRetrying = true;
      try {
        for (let attempt = 1; attempt < HIVE_ROLE_FETCH_ATTEMPTS; attempt++) {
          await new Promise(function(resolve) { setTimeout(resolve, HIVE_ROLE_RETRY_BASE_MS * Math.pow(2, attempt - 1)); });
          try {
            const roleData = await hiveFetchRoleOnce();
            hiveApplyRoleData(roleData);
            hiveRoleSettled(false);
            return;
          } catch (e) { if (!e.retryable) break; }
        }
        hiveRoleSettled(true);
      } finally { window._hiveRoleRetrying = false; }
    }

    async function checkGHAuth() {
      try {
        const roleData = await hiveFetchRoleOnce();
        const applied = hiveApplyRoleData(roleData);
        hiveRoleSettled(false);
        if (applied) return;
      } catch (e) {
        if (e && e.retryable) hiveRetryRole(); else hiveRoleSettled(true);
      }
      try {
        const resp = await fetch('/api/gh-user-auth/status');
        const data = resp.ok ? await resp.json() : null;
        /* A "signed out" answer, or no answer, while the hive restarts says
           nothing about the session (#29446): show the restarting state and
           ask again once the hive is up. */
        if ((!data || !data.logged_in) && await hiveIsRestarting()) {
          hiveShowReconnecting();
          return;
        }
        if (!data) throw new Error('HTTP ' + resp.status);
        showGHAuthState(data.logged_in, data.username, data.avatar_url);
      } catch (e) {
        /* Neither endpoint answered: the viewer is anonymous as far as the
           page can tell. Say so, or the tracker waits on auth forever. */
        hiveAuthResolved()();
      }
    }

    function showSetupDetails(which) {
      document.getElementById('setup-details-public').style.display = which === 'public' ? 'block' : 'none';
      document.getElementById('setup-details-custom').style.display = which === 'custom' ? 'block' : 'none';
    }

    async function startGHLogin() {
      try {
        const resp = await fetch('/api/gh-user-auth/start', { method: 'POST' });
        const data = await resp.json();
        if (data.error) {
          if (data.error.includes('oauth_client_id')) {
            var ghBase = window._lastStatus && window._lastStatus.githubBaseURL || 'https://github.com';
            var isGHE = ghBase !== 'https://github.com';
            var publicOption = document.getElementById('setup-option-public');
            if (publicOption) publicOption.style.display = isGHE ? 'none' : '';
            var customLink = document.getElementById('setup-custom-apps-link');
            if (customLink) { customLink.href = ghBase + '/settings/apps/new'; customLink.textContent = ghBase.replace('https://', '') + '/settings/apps/new'; }
            document.getElementById('gh-setup-overlay').style.display = 'flex';
            hiveRememberModalOpen(document.getElementById('gh-setup-overlay'));
            document.getElementById('setup-details-public').style.display = 'none';
            document.getElementById('setup-details-custom').style.display = isGHE ? 'block' : 'none';
          } else {
            showToast('Login error: ' + data.error, 'error');
          }
          return;
        }
        ghFlowID = data.flow_id || '';
        document.getElementById('gh-device-code').textContent = data.user_code;
        document.getElementById('gh-verify-link').href = data.verification_uri;
        document.getElementById('gh-poll-status').textContent = 'Waiting for authorization...';
        document.getElementById('gh-poll-status').style.color = 'var(--muted)';
        document.getElementById('gh-auth-modal-overlay').style.display = 'flex';
        hiveRememberModalOpen(document.getElementById('gh-auth-modal-overlay'));
        ghPollIntervalMs = data.interval ? (data.interval + 1) * 1000 : 6000;
        if (ghPollTimer) clearInterval(ghPollTimer);
        ghPollTimer = setInterval(pollGHAuth, ghPollIntervalMs);
      } catch (e) {
        showToast('Login error: ' + e.message, 'error');
      }
    }

    // Paint a terminal failure into the overlay and stop polling. Shared by the
    // server's own {"status":"error"} and by the unrecognized-response branch
    // below, so both look the same to the operator.
    function failGHAuth(msg) {
      if (ghPollTimer) { clearInterval(ghPollTimer); ghPollTimer = null; }
      ghFlowID = '';
      const status = document.getElementById('gh-poll-status');
      status.textContent = 'Error: ' + (msg || 'unknown');
      status.style.color = 'var(--red)';
    }

    async function pollGHAuth() {
      try {
        // flow_id proves this poll belongs to the flow WE started; without it
        // the server refuses every poll with 400 and the login can never
        // complete (#6216). Same contract as the standalone login page.
        const resp = await fetch('/api/gh-user-auth/poll', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ flow_id: ghFlowID }),
        });
        const data = await resp.json();
        if (data.status === 'complete') {
          clearInterval(ghPollTimer);
          ghPollTimer = null;
          const status = document.getElementById('gh-poll-status');
          status.textContent = 'Signed in as ' + data.username;
          status.style.color = 'var(--green)';
          status.style.fontWeight = '700';
          document.getElementById('gh-device-code').textContent = data.username;
          document.getElementById('gh-device-code').style.color = 'var(--green)';
          ghFlowID = '';
          setTimeout(() => {
            document.getElementById('gh-auth-modal-overlay').style.display = 'none';
            document.getElementById('gh-device-code').style.color = '';
            showGHAuthState(true, data.username, data.avatar_url);
          }, GH_AUTH_SUCCESS_DISMISS_MS);
          showToast('Signed in as ' + data.username, 'success');
        } else if (data.status === 'slow_down') {
          clearInterval(ghPollTimer);
          const SLOWDOWN_BACKOFF_MS = 5000;
          ghPollIntervalMs += SLOWDOWN_BACKOFF_MS;
          ghPollTimer = setInterval(pollGHAuth, ghPollIntervalMs);
        } else if (data.status === 'error') {
          failGHAuth(data.error);
        } else if (data.status === 'pending') {
          // The expected steady state while the operator is still at
          // github.com/login/device — keep the timer running.
        } else if (!resp.ok || data.error) {
          // Any other shape is terminal: an HTTP error body carries {"ok":false,
          // "error":"..."} and no `status` at all, so it matched none of the
          // branches above and the loop just fired again. That is exactly how
          // #6216 presented — an eternal spinner and no message, from #5748
          // through v4.18.1. Surface it, so the next protocol change shows up
          // as a visible error rather than a silent hang.
          failGHAuth(data.error || ('login failed (HTTP ' + resp.status + ')'));
        }
      } catch (e) {
        // network hiccup — keep polling
      }
    }

    function cancelGHLogin() {
      if (ghPollTimer) { clearInterval(ghPollTimer); ghPollTimer = null; }
      // Drop the abandoned flow's secret rather than carrying it into whatever
      // the operator does next.
      ghFlowID = '';
      document.getElementById('gh-auth-modal-overlay').style.display = 'none';
    }

    // ESC for GH auth/setup handled by consolidated keydown listener above

    // --- Claude Code OAuth login ---
    // loginAgent dispatches to the right login flow based on CLI backend.
    function loginAgent(agentName, cli) {
      if (cli === 'claude') {
        startClaudeLogin();
      } else if (cli === 'copilot') {
        startCopilotLogin();
      } else {
        showToast('Manual login required for ' + cli + ' — open the terminal and run /login', 'info');
      }
    }

    const COPILOT_AUTH_POLL_MS = 3000;

    async function startCopilotLogin() {
      try {
        var resp = await fetch('/api/copilot-auth/start', { method: 'POST' });
        var data = await resp.json();
        if (data.error) {
          showToast('Copilot login error: ' + data.error, 'error');
          return;
        }
        showCopilotDeviceModal(data.user_code, data.verification_uri);
      } catch (e) {
        showToast('Copilot login error: ' + e.message, 'error');
      }
    }

    function showCopilotDeviceModal(userCode, verificationUri) {
      var overlay = document.getElementById('copilot-auth-overlay');
      if (overlay) { overlay.remove(); }
      overlay = document.createElement('div');
      overlay.id = 'copilot-auth-overlay';
      overlay.className = 'gh-auth-overlay cred-dialog-overlay';
      overlay.innerHTML = '<div class="gh-auth-modal" style="max-width:480px;text-align:center">' +
        '<h3 class="hive-dialog-title">Login GitHub Copilot</h3>' +
        '<p style="color:var(--muted);font-size:0.85rem;margin:var(--sp-5) var(--sp-0)">Enter this one-time code at github.com/login/device:</p>' +
        '<div id="copilot-user-code" style="font-size:var(--fs-3xl);font-weight:700;letter-spacing:4px;color:var(--green);' +
          'background:#f0fdf4;border:1px solid #bbf7d0;border-radius:8px;padding:14px;margin:var(--sp-5) var(--sp-0);cursor:pointer" ' +
          'title="Click to copy" data-action="copyCopilotCode">' + userCode + '</div>' +
        '<div id="copilot-auth-status" style="color:var(--muted);font-size:0.8rem;min-height:20px;margin:var(--sp-4) var(--sp-0)">Waiting for authorization…</div>' +
        '<div class="hive-dialog-buttons">' +
          '<button data-action="cancelCopilotLogin" class="hv-btn btn-secondary">Cancel</button>' +
          '<button data-action="ghOpenUrl" data-arg0="' + esc(verificationUri) + '" class="hv-btn btn-primary">Open GitHub</button>' +
        '</div>' +
      '</div>';
      document.body.appendChild(overlay);
      overlay.style.display = 'flex';
      overlay._pollInterval = setInterval(pollCopilotAuth, COPILOT_AUTH_POLL_MS);
    }

    function copyCopilotCode() {
      var el = document.getElementById('copilot-user-code');
      if (!el) return;
      navigator.clipboard.writeText(el.textContent.trim()).then(function() {
        showToast('Code copied to clipboard', 'success');
      });
    }

    async function pollCopilotAuth() {
      var statusEl = document.getElementById('copilot-auth-status');
      try {
        var resp = await fetch('/api/copilot-auth/status');
        var data = await resp.json();
        if (data.error) {
          if (statusEl) { statusEl.textContent = data.error; statusEl.style.color = 'var(--red)'; }
          cancelCopilotLogin(true);
          return;
        }
        if (data.logged_in && !data.pending) {
          showCopilotSeatVerdict(statusEl, data.seat);
        }
      } catch (e) { /* keep polling */ }
    }

    // A stored token is not an entitlement: activation can fail server-side and
    // org policy can refuse the integration, both of which leave a token behind
    // that looks like a working login (issue 7309). The dialog therefore reports
    // the verified seat verdict, not the mere presence of a token.
    function showCopilotSeatVerdict(statusEl, seat) {
      var state = (seat && seat.state) || 'unknown';
      if (state === 'active') {
        if (statusEl) { statusEl.textContent = 'Logged in — Copilot seat verified'; statusEl.style.color = 'var(--green)'; }
        showToast('GitHub Copilot authenticated and seat verified', 'success');
        setTimeout(function() { cancelCopilotLogin(); }, 1500);
        return;
      }
      if (state === 'unknown') {
        if (statusEl) { statusEl.textContent = 'Logged in — seat not yet verified'; statusEl.style.color = 'var(--muted)'; }
        showToast('GitHub Copilot authenticated', 'success');
        setTimeout(function() { cancelCopilotLogin(); }, 1500);
        return;
      }
      // Verified failure: keep the dialog open with the actionable detail.
      // Closing here is what previously sent adopters away believing the
      // backend worked.
      var warn = (state === 'unreachable') ? 'var(--muted)' : 'var(--red)';
      if (statusEl) {
        statusEl.innerHTML = '<strong>Login saved, but this account cannot run inference yet.</strong>' +
          '<div style="margin-top:var(--sp-4);text-align:left;line-height:1.45">' + esc(seat.detail || '') + '</div>' +
          (seat.credential ? '<div style="margin-top:var(--sp-4);text-align:left;color:var(--muted)">Verified: ' +
            esc(seat.credential) + '</div>' : '') +
          '<button data-action="recheckCopilotSeat" style="margin-top:10px;background:var(--green);color:var(--bg);' +
            'border:none;padding:var(--sp-3) var(--sp-6);border-radius:var(--r);font-weight:600;cursor:pointer">Re-verify</button>';
        statusEl.style.color = warn;
      }
      cancelCopilotLogin(true);
    }

    // Re-verify from the login dialog, repainting it in place so an adopter who
    // has just activated a seat or had a policy lifted sees the new verdict
    // without restarting the device flow.
    async function recheckCopilotSeat() {
      var statusEl = document.getElementById('copilot-auth-status');
      if (statusEl) { statusEl.textContent = 'Verifying…'; statusEl.style.color = 'var(--muted)'; }
      var seat = await verifyCopilotSeat();
      if (seat) showCopilotSeatVerdict(document.getElementById('copilot-auth-status'), seat);
    }

    // Re-run verification on demand; used by the "Verify login" affordance so an
    // adopter can self-check after fixing a seat or an org policy, without
    // logging out and back in.
    async function verifyCopilotSeat() {
      try {
        var resp = await fetch('/api/copilot-auth/verify', { method: 'POST' });
        var data = await resp.json();
        var seat = data.seat || {};
        if (seat.state === 'active') {
          showToast('Copilot seat verified — inference is available', 'success');
        } else if (seat.state === 'unknown') {
          showToast('No Copilot credential to verify — log in first', 'info');
        } else {
          showToast(seat.detail || 'Copilot seat could not be verified', 'error');
        }
        return seat;
      } catch (e) {
        showToast('Copilot verification failed: ' + e.message, 'error');
      }
    }

    function cancelCopilotLogin(keepOverlay) {
      var overlay = document.getElementById('copilot-auth-overlay');
      if (!overlay) return;
      if (overlay._pollInterval) clearInterval(overlay._pollInterval);
      if (!keepOverlay) overlay.remove();
    }

    // --- bob (IBM bobshell) API key ---
    // bob cannot complete its browser SSO flow inside a pod: the callback is
    // http://localhost:35227/bob-callback, which resolves to the pod rather
    // than the operator's machine, and the CLI exposes no device-code flow.
    // The API key is therefore the only headless credential.
    //
    // The key is hive-wide, not per-agent — governor.bob.api_key_file is a
    // single hive-scoped setting resolving to one file — so this dialog is
    // reached from the governor's Bob tab, not from an agent card. The key is
    // PUT once and never read back; the dashboard only ever learns WHETHER one
    // is configured and the safe source string.
    //
    // `configured` / `source` are passed in by the caller (the Bob tab already
    // fetched them) so opening the dialog does not re-round-trip.
    // Where an operator obtains a bob API key. Named constants rather than
    // inline literals so the three links stay in one place if IBM moves them.
    //
    // NOTE ON SCOPE: IBM's own docs disagree. The API-keys page describes
    // General as usable across services, while the bob Shell setup page says
    // "Create an API key with Scope set to Inference". The Shell page is the
    // authoritative one for this CLI, so the dialog says Inference and links
    // BOTH pages so the operator can check if a key is rejected.
    var BOB_PORTAL_URL = 'https://bob.ibm.com';
    var BOB_API_KEY_MANAGE_URL = 'https://bob.ibm.com/admin/apikeys';
    var BOB_API_KEY_DOCS_URL = 'https://bob.ibm.com/docs/ide/account/api-keys';
    var BOB_SHELL_SETUP_DOCS_URL = 'https://bob.ibm.com/docs/shell/getting-started/install-and-setup';

    // testBobKey POSTs to the bob key-test endpoint and reports the verdict
    // via setStatus. `pastedKey` non-empty tests THAT key (pre-save); empty
    // tests the SAVED key — the server resolves it, the value never reaches
    // the browser. Shared by the key dialog and the Bob tab card.
    async function testBobKey(pastedKey, setStatus) {
      setStatus(pastedKey ? 'Testing pasted key…' : 'Testing saved key…');
      try {
        var resp = await fetch('/api/config/governor/bob/test', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(pastedKey ? { apiKey: pastedKey } : {})
        });
        var data = await resp.json().catch(function() { return {}; });
        if (!resp.ok) {
          setStatus(data.error || ('Test failed (HTTP ' + resp.status + ')'), 'var(--red)');
        } else if (data.status === 'ok') {
          setStatus('✓ ' + (data.detail || 'The bob backend accepted the key.'), 'var(--green)');
        } else {
          setStatus('✗ ' + (data.detail || data.reason || 'Test failed'), 'var(--red)');
        }
      } catch (e) {
        setStatus('Test failed: ' + e.message, 'var(--red)');
      }
    }

    function openBobKeyDialog(configured, source, keyName) {
      var overlay = document.getElementById('bob-key-overlay');
      if (overlay) { overlay.remove(); }
      overlay = document.createElement('div');
      overlay.id = 'bob-key-overlay';
      overlay.className = 'gh-auth-overlay cred-dialog-overlay';
      overlay.innerHTML = '<div class="gh-auth-modal" style="max-width:520px;text-align:left">' +
        '<h3 class="hive-dialog-title">bob API key</h3>' +
        '<p style="color:var(--muted);font-size:0.85rem;margin:var(--sp-5) var(--sp-0)">' +
          'bob cannot sign in with a browser inside this hive, so it authenticates with an API key. ' +
          'The key applies to every agent using the bob backend. It is stored in a private file ' +
          'on this hive and is never shown again.</p>' +
        (configured
          ? '<div style="color:var(--green);font-size:0.8rem;margin:var(--sp-4) var(--sp-0)">✓ A key is currently set' +
              (source ? ' (' + esc(source) + ')' : '') + '. Entering a new one replaces it.</div>'
          : '<div style="color:var(--muted);font-size:0.8rem;margin:var(--sp-4) var(--sp-0)">No key is set — agents using bob cannot start.</div>') +
        /* Where to get a key. Without this the dialog assumes the operator
           already knows the portal flow, and the scope choice is easy to get
           wrong: an Inference-scoped key is what bob Shell documents, and a
           key is shown exactly once, so a mis-scoped key means starting over. */
        '<div style="background:rgba(69,137,255,0.08);border:1px solid rgba(69,137,255,0.25);' +
          'border-radius:var(--r);padding:10px 12px;margin:var(--sp-5) var(--sp-0);font-size:0.8rem;color:var(--muted)">' +
          '<div style="color:var(--text);font-weight:600;margin-bottom:var(--sp-3)">How to get a key</div>' +
          '<ol style="margin:var(--sp-0);padding-left:18px;line-height:1.6">' +
            '<li>Sign in at <a href="' + BOB_PORTAL_URL + '" target="_blank" rel="noopener noreferrer" ' +
              'style="color:var(--accent)">bob.ibm.com</a> and open your subscription instance.</li>' +
            '<li>Go to <a href="' + BOB_API_KEY_MANAGE_URL + '" target="_blank" rel="noopener noreferrer" ' +
              'style="color:var(--accent)">API key management</a> and create a key with <strong>Scope: Inference</strong>.</li>' +
            '<li>Copy it immediately — IBM shows the value only once.</li>' +
          '</ol>' +
          '<div class="mt-4">' +
            '<a href="' + BOB_API_KEY_DOCS_URL + '" target="_blank" rel="noopener noreferrer" ' +
              'style="color:var(--accent)">API key docs</a> · ' +
            '<a href="' + BOB_SHELL_SETUP_DOCS_URL + '" target="_blank" rel="noopener noreferrer" ' +
              'style="color:var(--accent)">bob Shell setup</a>' +
          '</div>' +
        '</div>' +
        /* Optional label. Not a secret — it records WHICH key this is
           (e.g. "Team inference key") so managers can tell keys apart later
           without ever seeing the value. Pre-filled with the current name so
           a plain "Replace key" keeps it. */
        '<label for="bob-key-name-input" style="display:block;font-size:0.78rem;color:var(--muted);margin:var(--sp-4) var(--sp-0) var(--sp-2)">' +
          'Key name <span class="text-muted">(optional label, not the secret)</span></label>' +
        '<input id="bob-key-name-input" type="text" autocomplete="off" spellcheck="false" maxlength="128" ' +
          'placeholder="e.g. Team inference key" value="' + esc(keyName || '') + '" ' +
          'style="width:100%;box-sizing:border-box;padding:var(--sp-4);border-radius:var(--r);border:1px solid var(--border);' +
          'background:var(--panel);color:var(--fg);margin:var(--sp-0) var(--sp-0) var(--sp-4)">' +
        '<input id="bob-key-input" type="password" autocomplete="off" spellcheck="false" ' +
          'placeholder="Paste the bob API key" ' +
          'style="width:100%;box-sizing:border-box;padding:var(--sp-4);border-radius:var(--r);border:1px solid var(--border);' +
          'background:var(--panel);color:var(--fg);font-family:monospace;margin:var(--sp-4) var(--sp-0)">' +
        '<div id="bob-key-status" style="color:var(--muted);font-size:0.8rem;min-height:20px;margin:var(--sp-2) var(--sp-0)"></div>' +
        '<div class="hive-dialog-buttons">' +
          '<button id="bob-key-cancel" class="hv-btn btn-secondary">Cancel</button>' +
          '<button id="bob-key-test" class="hv-btn btn-secondary" ' +
            'title="Validate against the bob backend without saving: tests the pasted key if the field is non-empty, else the saved key">Test key</button>' +
          '<button id="bob-key-save" class="hv-btn btn-primary">Save key</button>' +
        '</div>' +
      '</div>';
      document.body.appendChild(overlay);
      overlay.style.display = 'flex';

      var input = document.getElementById('bob-key-input');
      var statusEl = document.getElementById('bob-key-status');
      if (input) input.focus({ preventScroll: true });

      function closeDialog() {
        // Drop the secret from the DOM before removing the node.
        if (input) input.value = '';
        overlay.remove();
      }
      function setStatus(msg, color) {
        if (statusEl) { statusEl.textContent = msg; statusEl.style.color = color || 'var(--muted)'; }
      }

      var cancelBtn = document.getElementById('bob-key-cancel');
      if (cancelBtn) cancelBtn.addEventListener('click', closeDialog);

      // Test key: pre-save validation of the pasted value, or of the saved
      // key when the field is empty. The pasted value goes only to the test
      // endpoint (never persisted); the result renders inline.
      var testBtn = document.getElementById('bob-key-test');
      if (testBtn) testBtn.addEventListener('click', async function() {
        var pasted = (input && input.value || '').trim();
        if (!pasted && !configured) {
          setStatus('Paste a key to test — none is saved yet.', 'var(--red)');
          return;
        }
        testBtn.disabled = true;
        await testBobKey(pasted, setStatus);
        testBtn.disabled = false;
      });

      var saveBtn = document.getElementById('bob-key-save');
      if (saveBtn) saveBtn.addEventListener('click', async function() {
        var key = (input && input.value || '').trim();
        if (!key) { setStatus('Paste a key first.', 'var(--red)'); return; }
        // The name is an optional plaintext label sent alongside the key. Always
        // sending the field (even empty) lets the operator clear a stale name by
        // blanking it; the server trims and length-bounds it.
        var nameInput = document.getElementById('bob-key-name-input');
        var keyName = (nameInput && nameInput.value || '').trim();
        saveBtn.disabled = true;
        setStatus('Saving…');
        try {
          var resp = await fetch('/api/config/governor/bob', {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ apiKey: key, keyName: keyName })
          });
          var data = await resp.json().catch(function() { return {}; });
          if (!resp.ok) {
            setStatus(data.error || ('Save failed (' + resp.status + ')'), 'var(--red)');
            saveBtn.disabled = false;
            return;
          }
          closeDialog();
          // The hive reads the key at each agent launch, so no pod restart is
          // needed — and the save also relaunches any bob agent that was parked
          // for a missing key. Report the count the server actually relaunched
          // rather than telling the user to go start agents by hand.
          var relaunched = Number(data.relaunched) || 0;
          showToast(relaunched > 0
            ? 'bob API key saved — no restart needed; relaunched ' + relaunched +
              ' bob agent' + (relaunched === 1 ? '' : 's') + ' that was waiting for a key'
            : 'bob API key saved — no restart needed', 'success');
          refreshBobKeyPanel();
        } catch (e) {
          setStatus('Save failed: ' + e.message, 'var(--red)');
          saveBtn.disabled = false;
        }
      });
    }

    // clearBobKey revokes the stored key from the governor's Bob tab. Clearing
    // is idempotent server-side; if an admin-managed Secret or env var still
    // supplies a key the response says so, and we report that rather than
    // falsely claiming the key was removed.
    async function clearBobKey() {
      if (!await hiveConfirm({title: 'Remove bob API key?', message: 'Agents using bob will stop being able to start.', confirmLabel: 'Remove key', danger: true})) return;
      var statusEl = document.getElementById('bob-key-inline-status');
      function setStatus(msg, color) {
        if (statusEl) { statusEl.textContent = msg; statusEl.style.color = color || 'var(--muted)'; }
      }
      setStatus('Clearing…');
      try {
        var resp = await fetch('/api/config/governor/bob', { method: 'DELETE' });
        var data = await resp.json().catch(function() { return {}; });
        if (!resp.ok) {
          setStatus(data.error || ('Clear failed (' + resp.status + ')'), 'var(--red)');
          return;
        }
        setStatus('');
        if (data.configured) {
          showToast('Stored key removed, but a key is still provided by ' + (data.source || 'another source'), 'info');
        } else {
          showToast('bob API key cleared', 'success');
        }
        refreshBobKeyPanel();
      } catch (e) {
        setStatus('Clear failed: ' + e.message, 'var(--red)');
      }
    }

    // refreshBobKeyPanel repaints the Bob tab after a set/clear, but only if
    // that tab is still mounted — the user may have switched tabs or closed
    // the dialog in the meantime.
    function refreshBobKeyPanel() {
      if (document.getElementById('gov-bob-host')) loadBobKeyStatus();
    }

    async function checkClaudeAuth() {
      // No UI elements to update — the agent cards show login state
      // via needsLogin from the SSE status stream. This just keeps
      // the status endpoint warm for the paste-modal flow.
      try { await fetch('/api/claude-auth/status'); } catch (e) { /* ignore */ }
    }

    const CLAUDE_AUTH_TAB_DELAY_MS = 5000;

    async function startClaudeLogin() {
      try {
        var resp = await fetch('/api/claude-auth/start', { method: 'POST' });
        var data = await resp.json();
        if (data.error) {
          showToast('Claude login error: ' + data.error, 'error');
          return;
        }
        // Show the paste-back modal with countdown, then open the auth tab
        showClaudePasteModal(data.authorize_url);
      } catch (e) {
        showToast('Claude login error: ' + e.message, 'error');
      }
    }

    function showClaudePasteModal(authorizeUrl) {
      var overlay = document.getElementById('claude-auth-overlay');
      if (overlay) { overlay.remove(); }
      overlay = document.createElement('div');
      overlay.id = 'claude-auth-overlay';
      overlay.className = 'gh-auth-overlay cred-dialog-overlay';
      var countdownSec = CLAUDE_AUTH_TAB_DELAY_MS / 1000;
      overlay.innerHTML = '<div class="gh-auth-modal" style="max-width:560px;text-align:left">' +
        '<h3 class="hive-dialog-title">Sign in Claude for all agents</h3>' +
        '<p style="color:var(--muted);font-size:0.85rem;text-align:center;margin:var(--sp-2) var(--sp-0)">This is the fleet-wide sign-in: it replaces the one shared Claude login every claude agent uses, then resumes the agents the login detector paused.</p>' +
        '<div id="claude-countdown" style="text-align:center;color:#d97706;font-weight:600;font-size:0.9rem;margin:var(--sp-4) var(--sp-0)">' +
          'Opening Claude login in ' + countdownSec + 's…</div>' +
        '<ol style="color:var(--muted);font-size:0.85rem;line-height:1.8;padding-left:1.5em;margin:var(--sp-5) var(--sp-0)">' +
          '<li>A new tab will open with the Claude authorization page</li>' +
          '<li>Click <strong>Authorize</strong></li>' +
          '<li>Copy the <strong>authorization code</strong> shown on the next page and paste it below</li>' +
        '</ol>' +
        '<input id="claude-callback-input" type="text" placeholder="Paste the authorization code here" ' +
          'style="width:100%;padding:10px;border:1px solid #d1d5db;border-radius:var(--r);font-size:0.9rem;margin:var(--sp-5) var(--sp-0);box-sizing:border-box">' +
        '<div id="claude-exchange-status" style="color:var(--muted);font-size:0.8rem;min-height:20px;margin-bottom:var(--sp-4)"></div>' +
        '<div class="hive-dialog-buttons">' +
          '<button data-action="cancelClaudeLogin" class="hv-btn btn-secondary">Cancel</button>' +
          '<button class="hv-btn btn-primary" data-action="submitClaudeCode">Submit</button>' +
        '</div>' +
      '</div>';
      document.body.appendChild(overlay);
      overlay.style.display = 'flex';
      // Countdown timer
      var remaining = countdownSec;
      var cdEl = document.getElementById('claude-countdown');
      var countdownInterval = setInterval(function() {
        remaining--;
        if (remaining <= 0) {
          clearInterval(countdownInterval);
          if (cdEl) cdEl.textContent = 'Claude login tab opened';
          if (authorizeUrl) {
            hiveExportViewer({title:'Claude authorization URL', text:authorizeUrl, sourceURL:authorizeUrl, allowOpen:true});
          }
        } else if (cdEl) {
          cdEl.textContent = 'Opening Claude login in ' + remaining + 's…';
        }
      }, 1000);
      // Store interval ID so cancel can clear it
      overlay._countdownInterval = countdownInterval;
      // Allow pressing Enter to submit
      var input = document.getElementById('claude-callback-input');
      if (input) input.addEventListener('keydown', function(e) { if (e.key === 'Enter') submitClaudeCode(); });
    }

    async function submitClaudeCode() {
      var input = document.getElementById('claude-callback-input');
      var statusEl = document.getElementById('claude-exchange-status');
      if (!input || !input.value.trim()) {
        if (statusEl) { statusEl.textContent = 'Please paste the callback URL'; statusEl.style.color = 'var(--red)'; }
        return;
      }
      var value = input.value.trim();
      // Accept either a full URL or just the code
      var payload = {};
      if (value.startsWith('http')) {
        payload.callback_url = value;
      } else {
        payload.code = value;
      }
      if (statusEl) { statusEl.textContent = 'Exchanging code for token...'; statusEl.style.color = 'var(--muted)'; }
      try {
        var resp = await fetch('/api/claude-auth/exchange', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload)
        });
        var data = await resp.json();
        if (data.error) {
          if (statusEl) { statusEl.textContent = data.error; statusEl.style.color = 'var(--red)'; }
          return;
        }
        if (statusEl) { statusEl.textContent = 'Authenticated!'; statusEl.style.color = 'var(--green)'; }
        showToast('Claude Code authenticated!', 'success');
        var CLAUDE_SUCCESS_DISMISS_MS = 1500;
        setTimeout(function() {
          var overlay = document.getElementById('claude-auth-overlay');
          if (overlay) overlay.style.display = 'none';
          checkClaudeAuth();
        }, CLAUDE_SUCCESS_DISMISS_MS);
      } catch (e) {
        if (statusEl) { statusEl.textContent = 'Error: ' + e.message; statusEl.style.color = 'var(--red)'; }
      }
    }

    function cancelClaudeLogin() {
      var overlay = document.getElementById('claude-auth-overlay');
      if (overlay) {
        if (overlay._countdownInterval) clearInterval(overlay._countdownInterval);
        overlay.remove();
      }
    }

    async function logoutClaude() {
      try {
        await fetch('/api/claude-auth/logout', { method: 'POST' });
        showToast('Claude Code logged out', 'success');
        checkClaudeAuth();
      } catch (e) {
        showToast('Logout error: ' + e.message, 'error');
      }
    }

