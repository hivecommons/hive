    // ── Settings reads: start together, share, keep for a moment ──
    // Each Settings tab reads its own endpoints. Some loaders read one after
    // the other, a tab that draws itself twice read everything twice, and
    // every return to a tab showed "Loading…" again. This list names what a
    // tab reads, copied by hand from the loaders themselves: an endpoint
    // renamed in a loader must be renamed here too, or that tab's reads
    // silently stop being warmed and shared (no test fails). Opening the tab
    // starts all of its reads at once; the loaders
    // then find the answer (or the request already on its way) here, so they
    // need no change. An answer is kept for CONFIG_READ_KEEP_MS and only while
    // nothing was changed: any write to the hive, and any button pressed
    // inside the dialog (Refresh, Retry, Test), drops everything kept.
    const CONFIG_READ_KEEP_MS = 30000;
    const CONFIG_TAB_READS = {
      'Appearance': ['/api/config/dashboard/theme', '/api/themes?scope=dashboard'],
      'Skins': ['/api/config/dashboard'],
      'Repos': ['/api/config/reference-repos', '/api/config/repos/parent-autoclose', '/api/github-owner-identity'],
      'Budget': ['/api/budget-ignore'],
      'Notifications': ['/api/notifications/pr-events', '/api/notifications/pr-prefs'],
      'Channels': ['/api/config/channels'],
      'Health': ['/api/config/escalation', '/api/watchdog/activity?days=30'],
      'Features': ['/api/linear/agent/status', '/api/config/advisor', '/api/upstream-watch', '/api/config/triggers',
        '/api/config/review-feedback/rules', '/api/config/review-feedback/retry', '/api/config/chat/config-assist',
        '/api/writeback/suppressed?limit=100'],
      'Extensions': ['/api/contribute/relay-peers'],
      'Skills': ['/api/config/skills'],
      'Knowledge': ['/api/config/knowledge/connectors', '/api/config/knowledge/connectors/status', '/api/config/knowledge/pipeline'],
      'Inbox': ['/api/inbox/settings'],
      'Meetings': ['/api/meetings/settings'],
      'Meeting attendee': ['/api/meetings/persona', '/api/meetings/calendar-emails', '/api/meetings/model'],
      'Smart classifier': ['/api/classifier/stats'],
      'Hub': ['/api/contribute/queue', '/api/contributors'],
      'Forge App': ['/api/config/github/forge-apps', '/api/config/github/webhooks'],
      'Model Gateways': ['/api/config/governor/gateways', '/api/config/governor/inference-auth'],
      'Security': ['/api/config/governor/backup', '/api/config/write-surface', '/api/config/prompt-sources',
        '/api/config/authorized-users', '/api/ioscan/classifier-outcomes?hours=24', '/api/sentinel', '/api/sentinel/refinements'],
      'Compliance': ['/api/compliance/status', '/api/compliance/attestations', '/api/compliance/posture/history?since=720h'],
    };
    const CONFIG_READ_URLS = new Set(Object.values(CONFIG_TAB_READS).flat());
    // The Prompt Template tab reads one prompt in two places.
    const CONFIG_READ_AGENT_PROMPT = /^\/api\/config\/agent\/[^\/?]+\/prompt$/;
    // Requests that are not a GET but change no setting: the presence heartbeat
    // and the previews (Skins asks for one as soon as it opens).
    const CONFIG_WRITES_NOTHING = /^\/api\/(presence|.+\/preview)(\?|$)/;
    const _configReads = new Map(); // url -> { at, response: Promise<Response> }

    function configReadShared(url, method) {
      return method === 'GET' && typeof url === 'string' && (CONFIG_READ_URLS.has(url) || CONFIG_READ_AGENT_PROMPT.test(url));
    }

    // configReadsDrop forgets every kept answer, and the settings kept from
    // the last time the dialog was open.
    function configReadsDrop() {
      _configReads.clear();
      configKnownDrop();
    }

    // configRead answers one read: from the request on its way, from an answer
    // young enough, or from the hive. Each caller gets its own copy of the
    // body. A refusal or a network error is given to whoever waited for it and
    // is never kept.
    function configRead(url, opts, send) {
      const have = _configReads.get(url);
      if (have && Date.now() - have.at < CONFIG_READ_KEEP_MS) return have.response.then(r => r.clone());
      const entry = { at: Date.now(), response: null };
      const forget = () => { if (_configReads.get(url) === entry) _configReads.delete(url); };
      entry.response = Promise.resolve(send(url, opts)).then(r => { if (!r.ok) forget(); return r; }, err => { forget(); throw err; });
      _configReads.set(url, entry);
      return entry.response.then(r => r.clone());
    }

    // configWarmTab starts all of a tab's reads at once. Owners only: another
    // role may not be allowed to read some of them, and its loaders ask for
    // exactly what they may see.
    function configWarmTab(tabId) {
      if (typeof viewerIsOwner !== 'function' || !viewerIsOwner()) return;
      for (const url of CONFIG_TAB_READS[tabId] || []) window.fetch(url).catch(() => {});
    }

    // ── The settings a dialog showed last ──
    // The dialog used to show "Loading…" until the whole config had been read,
    // every time it was opened. The last answer is kept, so the dialog draws
    // it at once and reads again behind it. Until the hive has answered, the
    // fields cannot be edited (`inert`), so nobody types into an old value.
    const _configKnown = new Map(); // config URL -> { text, at }
    const _configWarming = new Map(); // config URL -> the read on its way
    // An answer this young, read as the pointer reached the button, is the
    // answer: opening the dialog does not ask for it a second time.
    const CONFIG_WARM_FRESH_MS = 5000;
    function configKnownDrop() { _configKnown.clear(); _configWarming.clear(); }
    function configKnownKeep(url, data) { _configKnown.set(url, { text: JSON.stringify(data), at: Date.now() }); }
    function configKnownGet(url) {
      const have = _configKnown.get(url);
      return have ? have.text : null;
    }
    function configDataURL(type, agentName) {
      return type === 'governor' ? '/api/config/governor' : `/api/config/agent/${agentName}`;
    }
    // Read the settings when the pointer or the keyboard reaches a control
    // that opens the dialog, so the answer is often there before the click.
    function configWarmDialog(el) {
      if (!el || _configModalOpen) return;
      const type = el.dataset.configType || el.dataset.arg0 || 'agent';
      const agentName = type === 'governor' ? '' : (el.dataset.agent || '');
      if (type !== 'governor' && !agentName) return;
      const url = configDataURL(type, agentName);
      if (_configKnown.has(url) || _configWarming.has(url)) return;
      const read = window.fetch(url).then(r => (r.ok ? r.json() : null)).catch(() => null).then(data => {
        // A write that crossed this read makes it worthless.
        if (_configWarming.get(url) !== read) return null;
        _configWarming.delete(url);
        if (data) { configKnownKeep(url, data); _configKnown.get(url).warm = true; }
        return data;
      });
      _configWarming.set(url, read);
    }
    // configWarmAnswer gives an open the read the pointer started, or null
    // when there is none to use. `signal` ends the wait like any other load:
    // the race rejects on abort — an Error is never resolved — so the
    // caller's catch, not its `if (!data)`, sees the ended wait.
    async function configWarmAnswer(url, signal) {
      const read = _configWarming.get(url);
      if (read) return Promise.race([read, new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(new Error('aborted'))))]);
      const have = _configKnown.get(url);
      return have && have.warm && Date.now() - have.at < CONFIG_WARM_FRESH_MS ? JSON.parse(have.text) : null;
    }
    // While the shown settings wait for the hive's answer, a tab can be read,
    // scrolled and left, but not edited. A loader may replace what is in the
    // body meanwhile, so the body is watched until the answer is there.
    let _configCheckingWatch = null;
    function configMarkChecking(body) {
      const checking = !!_configState.checking;
      const lock = () => { for (const el of Array.from((body && body.children) || [])) el.inert = checking; };
      lock();
      if (_configCheckingWatch) { _configCheckingWatch.disconnect(); _configCheckingWatch = null; }
      if (checking && body && typeof MutationObserver === 'function') {
        _configCheckingWatch = new MutationObserver(lock);
        _configCheckingWatch.observe(body, { childList: true });
      }
      configCheckingNote(checking);
    }
    // Say why the fields are locked, once the wait is long enough to notice.
    const CONFIG_CHECKING_NOTE_MS = 600;
    let _configCheckingTimer = null;
    function configCheckingNote(on) {
      clearTimeout(_configCheckingTimer);
      const old = document.getElementById('config-checking');
      if (!on) { if (old) old.remove(); return; }
      if (old) return;
      _configCheckingTimer = setTimeout(() => {
        const footer = document.querySelector('#config-overlay .config-footer');
        if (!footer || !_configState.checking) return;
        const note = document.createElement('span');
        note.id = 'config-checking';
        note.className = 'fs-sm text-muted';
        note.setAttribute('role', 'status');
        note.style.margin = 'auto auto auto 0';
        note.textContent = 'Checking for newer settings. You can edit in a moment.';
        footer.prepend(note);
      }, CONFIG_CHECKING_NOTE_MS);
    }

    (function shareConfigReads() {
      if (typeof window === 'undefined' || typeof window.fetch !== 'function') return;
      const send = window.fetch;
      window.fetch = function(url, opts) {
        const method = String((opts && opts.method) || (url && url.method) || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD' && !CONFIG_WRITES_NOTHING.test(String((url && url.url) || url))) {
          // Dropped when the write starts and again when it is answered: a
          // read that crossed it may hold the old value.
          configReadsDrop();
          return Promise.resolve(send.call(window, url, opts)).finally(configReadsDrop);
        }
        // A read that carries its own headers sends them for a reason: the
        // Hub tab's model-exceptions loader reads /api/contributors with its
        // Authorization, and on a token-secured spoke a header-less warmed
        // request is refused. It does not join (or feed) the share.
        if (!configReadShared(url, method) || (opts && (opts.signal || opts.cache || opts.headers))) return send.call(window, url, opts);
        return configRead(url, opts, (u, o) => send.call(window, u, o));
      };
      if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('click', e => {
          const el = e.target && e.target.closest ? e.target.closest('#config-body [data-action], #config-body button') : null;
          if (el) _configReads.clear();
        }, true);
        const warm = e => configWarmDialog(e.target && e.target.closest ? e.target.closest('[data-action=openConfigDialog]') : null);
        document.addEventListener('pointerover', warm, { passive: true });
        document.addEventListener('focusin', warm);
      }
    })();
