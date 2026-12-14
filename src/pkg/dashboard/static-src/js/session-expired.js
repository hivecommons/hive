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
    // The hop is rate-limited here (sessionStorage) and counted server-side
    // (sso_hop / maxSSOHops in api_auth.go), so a failed hop cannot loop.
    (function () {
      const SESSION_EXPIRED_EVENT = 'hive:session-expired';
      const BANNER_ID = 'hive-session-expired-banner';
      const SIGN_IN_BUTTON_ID = 'hive-session-expired-sign-in';
      const HOP_ATTEMPT_STORAGE_KEY = 'hive.session.hop.at';
      // A failed hop can bounce the browser straight back onto this page;
      // one attempt per window is enough. The affordance stays clickable
      // afterwards, and the SSO handoff's own hop counter is the backstop.
      const HOP_RATE_LIMIT_MS = 15000;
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

      // hopAllowed records and rate-limits sign-in navigations. The timestamp
      // lives in sessionStorage so a bounce-back within the window (a failed
      // SSO handoff that returns to the dashboard) cannot immediately hop
      // again; the affordance remains for a deliberate retry after it.
      function hopAllowed() {
        let last = 0;
        try { last = Number(localStorage.getItem(HOP_ATTEMPT_STORAGE_KEY) || 0) || 0; } catch (e) {}
        const now = Date.now();
        if (now - last < HOP_RATE_LIMIT_MS) return false;
        try { localStorage.setItem(HOP_ATTEMPT_STORAGE_KEY, String(now)); } catch (e) {}
        return true;
      }

      // Full navigation, not fetch: the browser follows the gate's 302 to the
      // login host with the current page as the redirect target, or the spoke
      // answers with its own sign-in page carrying the current path back.
      function signIn() {
        if (!hopAllowed()) return false;
        if (typeof window.location.reload === 'function') window.location.reload();
        else window.location.href = window.location.href;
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
