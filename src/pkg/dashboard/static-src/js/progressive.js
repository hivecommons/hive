    const DASHBOARD_BACKGROUND_CONCURRENCY = 2;
    // A job still running after this gives its slot back: two requests that a
    // restart left hanging must not stop every other refresh (#28040).
    const DASHBOARD_BACKGROUND_JOB_MAX_MS = 60000;
    const DASHBOARD_IDLE_TIMEOUT_MS = 1000;
    const DASHBOARD_YIELD_MS = 32;
    const DASHBOARD_BACKGROUND_DELAY_MS = 350;
    const DASHBOARD_TASK_SECTIONS = Object.freeze({
      'backend-discovery': ['debug-section'],
      'stat-sources': ['agents-section'],
      'cost': ['cost-panel'],
      'hive-advice': ['advisory-section'],
      'acmm-reco': ['advisory-section'],
      'lifecycle': ['advisory-section'],
      'pr-throughput': ['pr-throughput-section'],
      'approvals': ['approvals-section'],
      'fact-history': ['knowledge-section'],
      'overview-kpi-history': ['overview-section'],
      'history': ['overview-section', 'repos-section'],
      'budget-ignore': ['repos-section'],
      'budget-history': ['governor'],
      'nous-status': ['nous-section'],
      'public-knowledge': ['knowledge-section'],
      'knowledge-stats': ['knowledge-section'],
      'audit-log': ['audit-section'],
      'review-queue': ['review-queue-section'],
      'review-pipeline': ['review-queue-section'],
      'stage-tracker': ['activity-monitor-section'],
      'hive-news': ['hive-news-section'],
      'hive-news-feed': ['hive-news-section'],
      'contributors': ['contributors-section'],
      'leaderboard': ['contributors-section'],
      'git-version': ['debug-section'],
      'acmm-evaluation': ['acmm-eval-section'],
      'version-check': ['debug-section'],
      'version-reload-check': ['debug-section'],
      'weekly-trends': ['overview-section'],
      'timeline': ['governor'],
      'agent-logs': ['logs-section'],
      'debug-section': ['debug-section'],
      'chat-capabilities': [],
      'chat-presence': [],
      'welcome-gh-auth': [],
      'welcome-claude-auth': [],
      'gh-auth-banner': [],
    });
    const _dashboardBackgroundJobs = new Map();
    const _dashboardRenderJobs = new Map();
    let _dashboardBackgroundRunning = 0;
    let _dashboardBackgroundScheduled = false;
    let _dashboardRenderScheduled = false;
    let _dashboardBackgroundReady = false;

    function dashboardWorkPriority(sections) {
      let priority = 2;
      for (const id of sections || []) {
        if (window.location.hash === '#section-' + id) return 0;
        const el = document.getElementById(id);
        if (!el || !el.getClientRects().length) continue;
        const rect = el.getBoundingClientRect();
        if (rect.bottom >= 0 && rect.top <= window.innerHeight) priority = 1;
      }
      return priority;
    }
    function dashboardNextWork(jobs) {
      let next;
      let priority = Infinity;
      for (const job of jobs.values()) {
        if (job.running || (typeof oneSectionHoldsWork === 'function' && oneSectionHoldsWork(job))) continue;
        const rank = dashboardWorkPriority(job.sections);
        if (rank < priority) { next = job; priority = rank; }
      }
      return next;
    }
    function dashboardIdle(callback) {
      if (typeof window.requestIdleCallback === 'function') {
        window.requestIdleCallback(callback, { timeout: DASHBOARD_IDLE_TIMEOUT_MS });
      } else {
        setTimeout(callback, DASHBOARD_YIELD_MS);
      }
    }
    // The next job there is a slot for. The section on screen has one more than
    // the rest: two requests a starting hive leaves hanging would otherwise
    // hold it back for a minute (hivecommons/hive#28340).
    function dashboardNextBackground() {
      const job = dashboardNextWork(_dashboardBackgroundJobs);
      const own = !!job && typeof oneSectionWantsWork === 'function' && oneSectionWantsWork(job);
      return _dashboardBackgroundRunning < DASHBOARD_BACKGROUND_CONCURRENCY + (own ? 1 : 0) ? job : undefined;
    }
    function dashboardWakeBackground() {
      if (!_dashboardBackgroundReady || document.hidden || _dashboardBackgroundScheduled ||
          !dashboardNextBackground()) return;
      _dashboardBackgroundScheduled = true;
      dashboardIdle(function() {
        _dashboardBackgroundScheduled = false;
        if (document.hidden) return;
        const job = dashboardNextBackground();
        if (!job) return;
        job.running = true;
        _dashboardBackgroundRunning++;
        let done = false;
        const overdue = setTimeout(function() { finished(false); job.resolve(); }, DASHBOARD_BACKGROUND_JOB_MAX_MS);
        function finished(answer) {
          if (done) return;
          done = true;
          clearTimeout(overdue);
          _dashboardBackgroundJobs.delete(job.key);
          _dashboardBackgroundRunning--;
          if (typeof oneSectionRan === 'function') oneSectionRan(job.key, answer);
          dashboardWakeBackground();
        }
        Promise.resolve().then(job.fn).then(function(value) {
          finished(value); job.resolve(value);
        }, function(err) {
          finished(false); job.reject(err);
        });
        dashboardWakeBackground();
      });
    }
    // Keep a slot through JSON decoding and rendering, not just response headers.
    // Repeated timer ticks share the same flight rather than adding stale work.
    function dashboardScheduleWork(key, fn) {
      const existing = _dashboardBackgroundJobs.get(key);
      if (existing) return existing.promise;
      let resolve, reject;
      const promise = new Promise(function(ok, fail) { resolve = ok; reject = fail; });
      _dashboardBackgroundJobs.set(key, {
        key, fn, promise, resolve, reject, running: false,
        sections: DASHBOARD_TASK_SECTIONS[key] || [],
      });
      dashboardWakeBackground();
      return promise;
    }
    function dashboardWakeRender() {
      if (document.hidden || _dashboardRenderScheduled || !_dashboardRenderJobs.size) return;
      // Defer renders while the feedback modal is open to prevent the
      // description field from losing focus during background refreshes.
      if (window._feedbackModalOpen) return;
      _dashboardRenderScheduled = true;
      dashboardIdle(function() {
        _dashboardRenderScheduled = false;
        if (document.hidden) return;
        if (window._feedbackModalOpen) return;
        const job = dashboardNextWork(_dashboardRenderJobs);
        if (!job) return;
        _dashboardRenderJobs.delete(job.key);
        if (job.snapshot && !dashboardStatusCanRender(job.snapshot)) {
          dashboardWakeRender();
          return;
        }
        const anchor = typeof captureScrollAnchor === 'function' ? captureScrollAnchor() : null;
        try {
          job.fn();
          job.sections.forEach(function(id) {
            if (typeof applySectionCollapse === 'function') applySectionCollapse(id);
          });
          if (typeof refreshDashboardSectionSummaries === 'function') refreshDashboardSectionSummaries();
        } catch (err) {
          console.error('dashboard render ' + job.key + ' failed', err);
        } finally {
          if (anchor && typeof restoreScrollAnchor === 'function' &&
              (typeof _hashScrollPending === 'undefined' || !_hashScrollPending)) restoreScrollAnchor(anchor);
          dashboardWakeRender();
        }
      });
    }
    // Latest snapshot wins. Paint one section per idle turn so input and
    // navigation can run between large cards, even when SSE arrives in a burst.
    function dashboardRenderSection(key, sections, fn, snapshot) {
      _dashboardRenderJobs.set(key, { key, sections, fn, snapshot });
      dashboardWakeRender();
    }
    function dashboardProgressiveWake() {
      dashboardWakeBackground();
      dashboardWakeRender();
    }
    document.addEventListener('visibilitychange', dashboardProgressiveWake);
    setTimeout(function() {
      _dashboardBackgroundReady = true;
      dashboardWakeBackground();
    }, DASHBOARD_BACKGROUND_DELAY_MS);
