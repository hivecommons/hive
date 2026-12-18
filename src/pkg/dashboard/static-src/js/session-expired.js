    // The dashboard's single session-expired state.
    //
    // core.js already turns the auth gate's 302 into a readable synthetic 401
    // per call (#7433), but with an expired session every one of the dozens
    // of fetches a dashboard load makes still failed on its own: the shell
    // rendered, every panel stayed data-dead, and nothing visible said why.
    // core.js now latches the FIRST opaqueredirect, emits one
    // 'hive:session-expired' event and answers further guarded /api calls
    // locally. This module is that event's single listener:
    //
    //   - it stops the dashboard's polling interval registry, so pollers that
    //     go through dashboardSetInterval stop ticking at all (the ones that
    //     manage their own timers are gated at the fetch layer instead);
    //   - it shows ONE persistent sign-in affordance, in the toast container
    //     so it looks like every other dashboard notice.
    //
    // Sign-in is a full-page navigation to the current URL, never an XHR:
    // fetch cannot follow the gate's cross-origin 302 to the login host, a
    // navigation can, and both recovery paths carry the current page as the
    // return target - the hosted gate as its redirect parameter, the spoke's
    // own sign-in page as its post-login return path (data-next, #21120).
    // The hop is recorded here and counted server-side (sso_hop / maxSSOHops in
    // api_auth.go), so a failed hop cannot loop; the client never blocks a
    // deliberate click.
    (function () {
      const SESSION_EXPIRED_EVENT = 'hive:session-expired';
      const BANNER_ID = 'hive-session-expired-banner';
      const SIGN_IN_BUTTON_ID = 'hive-session-expired-sign-in';
      const HOP_ATTEMPT_STORAGE_KEY = 'hive.session.hop.at';
      const SESSION_EXPIRED_MESSAGE = 'Your session expired - sign in again';

      // stopDashboardPollers clears the shared interval registry
      // (window.__dashboardIntervals, js/history-sparklines.js): every
      // dashboardSetInterval poller stops ticking and is removed so a later
      // re-registration after sign-in starts from a clean slate.
      function stopDashboardPollers() {
        const intervals = window.__dashboardIntervals;
        if (!intervals) return 0;
        const keys = Object.keys(intervals);
        keys.forEach(function (key) {
          const entry = intervals[key];
          delete intervals[key];
          if (entry && entry.timer) clearInterval(entry.timer);
        });
        return keys.length;
      }

      // hopAllowed records the last sign-in navigation. It is diagnostic only:
      // an EXPLICIT click is never silently dropped. A user who sees the toast
      // clicked "Sign in" and nothing happening is the bug this replaced; the
      // server-side SSP hop counter (sso_hop / maxSSOHops) is the loop backstop,
      // not a client timer that swallows the operator's click.
      function recordHop() {
        try { localStorage.setItem(HOP_ATTEMPT_STORAGE_KEY, String(Date.now())); } catch (e) {}
      }

      // Full navigation, not fetch: the browser follows the gate's 302 to the
      // login host with the current page as the redirect target, or the spoke
      // answers with its own sign-in page carrying the current path back. A
      // signed-in owner who landed here from the terminal-prep probe (a false
      // expiry) navigates back to the same page and the dashboard reloads
      // normally; a genuinely expired session gets the hub login.
      function signIn() {
        recordHop();
        const target = window.location.href;
        if (typeof window.location.assign === 'function') window.location.assign(target);
        else window.location.href = target;
        return true;
      }

      // One banner for the whole page. It deliberately does NOT go through
      // showToast: no dismissal path (the x button, a rewrite, the progress
      // timer) may remove the page's only sign-in affordance while the
      // session is expired.
      function showSignInAffordance() {
        if (document.getElementById(BANNER_ID)) return;
        let container = document.getElementById('toast-container');
        if (!container) container = document.body;
        if (!container) return;
        const el = document.createElement('div');
        el.id = BANNER_ID;
        el.className = 'toast error';
        el.setAttribute('role', 'alert');
        el.textContent = SESSION_EXPIRED_MESSAGE;
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.id = SIGN_IN_BUTTON_ID;
        btn.className = 'nav-chip nav-chip--action toast-action';
        btn.textContent = 'Sign in';
        btn.addEventListener('click', function (ev) { ev.stopPropagation(); signIn(); });
        el.appendChild(btn);
        container.appendChild(el);
      }

      function onSessionExpired() {
        stopDashboardPollers();
        showSignInAffordance();
      }

      window.addEventListener(SESSION_EXPIRED_EVENT, onSessionExpired);
      // Surface for tests and for other modules (the session funnel in
      // js/tooltips-dialogs.js) to ask or re-run the state transition.
      window.hiveSessionExpired = {
        event: SESSION_EXPIRED_EVENT,
        signIn: signIn,
        refresh: onSessionExpired
      };
    })();
