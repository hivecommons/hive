    // ── Sessions section ──
    // Named, grouped, shared CLI-agent terminal sessions. When the spoke has
    // `GET /api/sessions` -> {enabled:true} (the default) this section is shown
    // as "Inception (spek)"; it replaced the Inception wizard UI. Disabled, the
    // section stays hidden. The server
    // is the source of truth; localStorage only remembers the selected tab and
    // collapsed groups as a convenience. Each session gets one lazily created
    // ttyd iframe that is kept alive (just hidden) while another tab is shown.
    const SESSIONS_API = '/api/sessions';
    const SESSIONS_POLL_MS = 5000;
    const SESSIONS_LOG_POLL_MS = 3000;
    const SESSIONS_LOG_LINES = 500;
    // View as text asks for the most the log API returns (sessionsLogMaxLines
    // in api_sessions.go), so a spec that spans many screens fits in one view.
    const SESSIONS_TEXT_VIEW_LINES = 5000;
    // How to copy out of the live terminal (#23444). The CLI owns the mouse, so
    // a plain drag is its own selection, which it copies with an OSC 52 escape
    // that tmux drops for sessions (set-clipboard off: a session must never
    // write a viewer's clipboard). xterm.js forces its own selection with Shift,
    // or on macOS with Option (enabled by the terminal clipboard script).
    const SESSIONS_COPY_HINT = 'To copy, hold Shift (Option ⌥ on macOS) while you drag to select, then press Ctrl+Shift+C (⌘C on macOS). A plain drag is the CLI\'s own selection and does not reach your clipboard. For more than one screen, use View as text.';
    const SESSIONS_ASSERTION_RENEW_MS = 600000;
    const SESSIONS_TMUX_PREFIX = 'hive-sess-';
    const SESSIONS_UNGROUPED = '';
    const SESSIONS_UNGROUPED_LABEL = 'Ungrouped';
    // A jam session is the meeting persona's shared design session; the server
    // files it under this group (jamSessionGroup in api_sessions_jam.go).
    const SESSIONS_JAM_GROUP = 'meetings';
    const SESSIONS_SELECTED_KEY = 'hive.sessions.selected';
    const SESSIONS_COLLAPSED_KEY = 'hive.sessions.collapsedGroups';
    // The CLI vendor of the last session this browser started; the Inbox's
    // Share → Hive → spek… dialog preselects it (inbox.js reads the same key).
    const SESSIONS_LAST_VENDOR_KEY = 'hive.sessions.lastVendor';
    const SESSIONS_WRITE_ROLES = Object.freeze(['owner', 'read-write']);
    const SESSIONS_STATUS_RUNNING = 'running';
    const SESSIONS_STATUS_ENDED = 'ended';
    // A session is `preparing` from the create (202) until the background
    // start (workspace clone on the first session, spek init, tmux) finishes;
    // then `running`, or `failed` with the error on the record.
    const SESSIONS_STATUS_PREPARING = 'preparing';
    const SESSIONS_STATUS_FAILED = 'failed';
    // A session is `deleting` from the DELETE (202) until the hive's
    // background job has removed its files, which can take a minute or more;
    // then the record is gone, or the previous status is back with
    // `delete_error` saying why the delete failed.
    const SESSIONS_STATUS_DELETING = 'deleting';
    const SESSIONS_DELETING_TEXT = 'Deleting this session… Its files are being removed, which can take a minute or more for a session with large caches. The tab closes by itself when it is done; you can leave this page.';
    // While a session is preparing the list is polled faster than the regular
    // SESSIONS_POLL_MS so the tab flips to a terminal soon after it starts.
    const SESSIONS_PREPARING_POLL_MS = 2000;
    const SESSIONS_PREPARING_HINT = 'this can take a couple of minutes on the first session of a hive, while the project repository is cloned.';
    const SESSIONS_TYPING_NOTE = 'Number of browsers attached to this terminal. One person at a time holds the keyboard; everyone else watches read-only. Typing is attributed to the keyboard holder, Send to whoever queued it.';
    const SESSIONS_HEADER_CONTENT_TYPE = 'Content-Type';
    // Keyboard lease (POST /api/sessions/{id}/keyboard): the one writable
    // terminal. The creator and owners can always take it; another writer only
    // once the holder released it or has been idle for the server's grace.
    const SESSIONS_KEYBOARD_TAKE = 'take';
    const SESSIONS_KEYBOARD_RELEASE = 'release';
    // Voice notes: the browser's Web Speech API dictates into the Send
    // textarea as an editable preview. Nothing is sent until Send / Send and
    // run, and the audio never reaches Hive: the browser vendor's speech
    // service transcribes it. One utterance per click (silence ends it).
    const SESSIONS_VOICE_NOTICE_KEY = 'hive.sessions.voiceNoticeSeen';
    const SESSIONS_VOICE_NOTICE = 'Voice notes are transcribed by your browser vendor\'s speech service (Chrome sends the audio to Google), not by Hive.';
    const SESSIONS_VOICE_TITLE = 'Dictate into the text box (click again or pause to stop). Nothing is sent until you press Send.';
    const SESSIONS_VOICE_STOP_TITLE = 'Stop dictating';
    const SESSIONS_VOICE_UNSUPPORTED = 'Voice notes are unavailable: this browser has no Web Speech API (for example Firefox).';
    const SESSIONS_VOICE_LABEL = 'Voice';
    const SESSIONS_VOICE_STOP_LABEL = 'Stop';
    const SESSIONS_VOICE_ERRORS = Object.freeze({
      'not-allowed': 'Microphone permission was denied. Allow the microphone for this site to use voice notes.',
      'service-not-allowed': 'The browser\'s speech service is not allowed here, so voice notes are unavailable.',
      'no-speech': 'No speech was heard. Click Voice and try again.',
      'audio-capture': 'No microphone was found.',
      'network': 'The browser\'s speech service could not be reached (network error).',
      'aborted': 'Voice note stopped before any text was recognised.'
    });

    let _sessionsData = { enabled: false, sessions: [], vendors: [], limits: {}, workspace: {}, publish: false };
    let _sessionsRole = '';
    let _sessionsUser = '';
    let _sessionsSelected = '';
    let _sessionsCollapsed = {};
    let _sessionsLoaded = false;
    let _sessionsNewOpen = false;
    // Whether the "Archived (N)" expander lists every archived session (it
    // starts closed, showing only an archived session that is selected).
    let _sessionsArchivedOpen = false;
    let _sessionsLogTimerOn = false;
    let _sessionsAssertionTimerOn = false;
    let _sessionsPrepPollOn = false;
    let _sessionsVoice = null;
    const _sessionsFrames = {};
    // Sessions whose delete this browser started (id -> name), so the outcome
    // is announced when the list shows it.
    const _sessionsDeleting = {};
    const _sessionsFrameFailed = {};
    // Extension slot for the input bar: other features (for example future
    // "Seed from..." providers) register {id, label, title, run(ctx)} here and
    // get an entry in the bar's "More" menu. Empty registry renders no menu.
    const SESSIONS_INPUT_ACTIONS = [];
    // Publish (POST /api/sessions/{id}/publish-request, #22045): the session
    // hands its RFC over as .hive/outbound/publish-NAME.json and the person
    // clicking Publish in the dashboard is the confirmation. Offered only when
    // GET /api/sessions says dashboard.sessions.publish is on; off, the
    // guidance keeps the manual path (`spektacular publish <name>` with the
    // person's own login) and the dashboard offers nothing.
    const SESSIONS_PUBLISH_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
    const SESSIONS_PUBLISH_NAME_MAX = 100;
    // SESSIONS_PUBLISH_HANDOVER_SCHEMA is the same JSON as
    // sessionPublishHandoverExample in api_sessions_guidance.go, and must stay
    // valid as written (#23702). \u003c keeps a literal comment opener out of
    // the page's script.
    const SESSIONS_PUBLISH_HANDOVER_SCHEMA = '{"kind":"rfc","rfc":{"title":"RFC: Widget export","body":"The spec.\\n\\n\u003c!-- spek:publish name=widget-export artifact_id=hive/spec/widget-export target=github -->"},"plan":[{"id":"t1","title":"Add the export API","body":"Return the report as CSV.","acceptance":["the API returns CSV"]},{"id":"t2","title":"Add the export button","body":"Download the CSV from the report page.","depends_on":["t1"],"acceptance":["the button downloads the CSV"]}],"labels":["v6"]}';
    const SESSIONS_PUBLISH_HANDOVER_KIND = '"kind" is one string: "rfc" (the default) files an RFC for discussion, and the hive files its plan\'s tasks only after a maintainer approves it; "feature" releases the work at once and files a multi-task plan as ordered children. Keep the spec\'s spek:publish umbrella marker (target=github, no task=) in rfc.body, and make every depends_on name the id of another task in the same plan.';
    const SESSIONS_PUBLISH_HANDOVER_LIMITS = 'Use `plan` if the work must wait for RFC approval. Publishing an RFC files `children` immediately, without waiting for approval. Each child accepts only `title`, `body` and optional `blocked_by`; `blocked_by` uses 0-based positions in `children`, not IDs. `plan`, `labels` and `children` are optional; `plan` and `children` are mutually exclusive; at most 20 tasks, titles one line of at most 200 runes, bodies at most 48 KiB, the RFC body plus the embedded plan together at most 60 KiB, optional labels (spektacular\'s publish.github.labels, at most 10) applied when the repository has them, the file at most 1 MiB, and no other fields';
    const SESSIONS_PUBLISH_KINDS = [
      { value: 'rfc', label: 'RFC (plan waits for approval)' },
      { value: 'feature', label: 'Feature issue (worked once published)' }
    ];
    function sessionsPublishKind(kind) { return kind === 'feature' ? 'feature' : 'rfc'; }
    function sessionsPublishKindLabel(kind) { return sessionsPublishKind(kind) === 'feature' ? 'Feature issue' : 'RFC'; }

    // ── Pure helpers (unit-tested) ──
    function sessionsRoleCanWrite(role) {
      return SESSIONS_WRITE_ROLES.indexOf(String(role || '')) >= 0;
    }
    function sessionsGroupLabel(group) {
      return group ? String(group) : SESSIONS_UNGROUPED_LABEL;
    }
    function sessionsGroupSessions(sessions) {
      const byGroup = {};
      (sessions || []).forEach(function(s) {
        if (!s || !s.id) return;
        const g = s.group || SESSIONS_UNGROUPED;
        (byGroup[g] = byGroup[g] || []).push(s);
      });
      const names = Object.keys(byGroup).sort(function(a, b) {
        if (a === SESSIONS_UNGROUPED) return 1;
        if (b === SESSIONS_UNGROUPED) return -1;
        return a.localeCompare(b);
      });
      return names.map(function(g) { return { group: g, label: sessionsGroupLabel(g), sessions: byGroup[g] }; });
    }
    function sessionsExistingGroups(sessions) {
      return sessionsGroupSessions(sessions).map(function(g) { return g.group; }).filter(Boolean);
    }
    // Archive (#23858): an archived session (archived_at set) leaves the strip
    // and its group heading for the "Archived (N)" expander; its record,
    // files and scrollback stay. Only an ended or failed session is archived,
    // and Unarchive (or a resume) puts it back in the group it kept.
    function sessionsIsArchived(s) { return !!(s && s.archived_at); }
    function sessionsCanArchive(s) {
      return !!s && (s.status === SESSIONS_STATUS_ENDED || s.status === SESSIONS_STATUS_FAILED);
    }
    function sessionsSplitArchived(sessions) {
      const out = { active: [], archived: [] };
      (sessions || []).forEach(function(s) {
        if (s && s.id) (sessionsIsArchived(s) ? out.archived : out.active).push(s);
      });
      return out;
    }
    function sessionsArchivedLabel(n) { return 'Archived (' + n + ')'; }
    // The wanted tab while it exists. Once it is gone (closed, deleted, or a
    // stale id), prefer a live session so the view never silently lands on
    // an ended one (whose Start again could then be mistaken for New session);
    // with nothing live, select none and the pane says so. With nothing
    // wanted at all, the first session is fine.
    function sessionsPickSelected(sessions, wanted) {
      const list = (sessions || []).filter(Boolean);
      if (wanted && list.some(function(s) { return s.id === wanted; })) return wanted;
      const live = list.find(function(s) { return sessionsIsLive(s); });
      if (live) return live.id;
      if (wanted) return '';
      const first = list.find(function(s) { return !sessionsIsArchived(s); });
      return first ? first.id : '';
    }
    // What to say when the tab being viewed left the list without the user
    // deleting it here ('' when nothing needs saying), so a switch of tab is
    // never silent.
    function sessionsSelectionGoneText(prev, sessions, next) {
      if (!prev || !prev.id || prev.status === SESSIONS_STATUS_DELETING) return '';
      const list = (sessions || []).filter(Boolean);
      if (list.some(function(s) { return s.id === prev.id; })) return '';
      const gone = 'Session ' + (prev.name || prev.id) + ' is no longer listed';
      const to = list.find(function(s) { return s.id === next; });
      return to ? gone + '; now showing ' + (to.name || to.id) + '.' : gone + '. Pick a tab or start a new session.';
    }
    // Start again copies these settings from the ended session; the confirm
    // dialog names each of them (sharing especially) before anything starts.
    function sessionsRestartText(s) {
      const share = s.shared ? 'shared with the team (read-write users can watch and type)' : 'private to you and the hive owners';
      return 'This creates a new ' + (s.vendor || 'CLI') + ' session copying this ended session\'s settings: name ' + (s.name || s.id)
        + ', ' + (s.group ? 'group ' + s.group : 'no group') + ', ' + share + '. The ended session and its scrollback stay. To choose different settings, use + New session instead.';
    }
    // Flat tab order as rendered (group order, then session order, then the
    // archived sessions the Archived expander shows), used for arrow keys.
    function sessionsTabOrder(sessions, collapsed, selected, archivedOpen) {
      const out = [];
      const split = sessionsSplitArchived(sessions);
      sessionsGroupSessions(split.active).forEach(function(g) {
        g.sessions.forEach(function(s) {
          if (collapsed && collapsed[g.group] && s.id !== selected) return;
          out.push(s.id);
        });
      });
      split.archived.forEach(function(s) {
        if (archivedOpen || s.id === selected) out.push(s.id);
      });
      return out;
    }
    function sessionsNextTab(order, current, key) {
      if (!order || !order.length) return '';
      const i = Math.max(0, order.indexOf(current));
      if (key === 'ArrowRight' || key === 'ArrowDown') return order[(i + 1) % order.length];
      if (key === 'ArrowLeft' || key === 'ArrowUp') return order[(i + order.length - 1) % order.length];
      if (key === 'Home') return order[0];
      if (key === 'End') return order[order.length - 1];
      return '';
    }
    // Every role that can see a running session gets the live terminal: the
    // keyboard holder writable, everyone else read-only (decided by the
    // server, never here). Scrollback is the fallback when the iframe fails.
    function sessionsViewMode(role, session) {
      if (!session) return 'none';
      if (session.status === SESSIONS_STATUS_ENDED) return 'ended';
      if (session.status === SESSIONS_STATUS_PREPARING) return 'preparing';
      if (session.status === SESSIONS_STATUS_FAILED) return 'failed';
      if (session.status === SESSIONS_STATUS_DELETING) return 'deleting';
      return 'terminal';
    }
    // A running session whose terminal handoff failed in this browser shows
    // the read-only scrollback until the user retries or re-selects its tab.
    function sessionsPaneMode(role, session, frameFailed) {
      const mode = sessionsViewMode(role, session);
      return mode === 'terminal' && frameFailed ? 'scrollback' : mode;
    }
    // Send (and upload) need a write role; the read role only watches.
    function sessionsCanSend(role, session) {
      return sessionsRoleCanWrite(role) && !!session && session.status === SESSIONS_STATUS_RUNNING;
    }
    // Which keyboard action the pane header offers: release for the holder,
    // take for any other writer (the server answers 409 while the holder is
    // active), nothing for the read role or a session that is not running.
    function sessionsKeyboardAction(role, session) {
      if (!sessionsCanSend(role, session)) return '';
      return session.keyboard_mine ? SESSIONS_KEYBOARD_RELEASE : SESSIONS_KEYBOARD_TAKE;
    }
    // "keyboard: andy · watching: bob, carol" from the server's viewers list.
    function sessionsPresenceText(session) {
      const viewers = (session && Array.isArray(session.viewers)) ? session.viewers.filter(function(v) { return v && v.user; }) : [];
      const holder = (session && session.keyboard_holder) || '';
      const watching = viewers.filter(function(v) { return v.user !== holder; }).map(function(v) { return v.user; });
      const holderAttached = viewers.some(function(v) { return v.user === holder; });
      const parts = [];
      if (holder) parts.push('keyboard: ' + holder + (holderAttached ? '' : ' (away)'));
      else parts.push('keyboard: free');
      if (watching.length) parts.push('watching: ' + watching.join(', '));
      return parts.join(' · ');
    }
    // The Send button label: "Send" or "Send · queued behind N".
    function sessionsQueueLabel(base, queue) {
      const n = Number(queue && queue.length) || 0;
      return n > 0 ? base + ' · queued behind ' + n : base;
    }
    // The toast after a 202 from /input.
    function sessionsQueuedToast(name, queued) {
      const pos = Number(queued && queued.position) || 1;
      return pos <= 1 ? 'Sent to ' + name + ' (delivered when the prompt is idle).' : 'Queued for ' + name + ' at position ' + pos + '.';
    }
    // A queued send the hive popped without typing it (queue.undelivered,
    // #23430): "dropped" (no idle prompt) or "failed" (typing it failed).
    function sessionsUndeliveredText(u) {
      const what = (u && u.submit ? 'send and run' : 'send') + ' · ' + sessionsFormatBytes(Number(u && u.bytes) || 0);
      return (u && u.outcome === 'dropped' ? 'Dropped' : 'Not delivered') + ': ' + what + (u && u.reason ? ' (' + u.reason + ')' : '');
    }
    // Toasts for your own undelivered sends not toasted before in this tab;
    // seen (an object keyed by session id and item id) is updated in place.
    function sessionsUndeliveredToasts(sessions, seen) {
      const out = [];
      (sessions || []).forEach(function(s) {
        const list = (s && s.queue && Array.isArray(s.queue.undelivered)) ? s.queue.undelivered : [];
        list.forEach(function(u) {
          const key = s.id + ':' + (u && u.id);
          if (!u || !u.mine || seen[key]) return;
          seen[key] = true;
          out.push(sessionsUndeliveredText(u) + ' in ' + (s.name || s.id) + '. Send it again if it is still needed.');
        });
      });
      return out;
    }
    // Running and preparing sessions both hold (or are about to hold) a slot.
    function sessionsIsLive(s) {
      return !!s && (s.status === SESSIONS_STATUS_RUNNING || s.status === SESSIONS_STATUS_PREPARING);
    }
    // sessionsNavLiveState reports whether a jam session is active: a shared
    // meeting design session that is running or still preparing.
    function sessionsNavLiveState(sessions) {
      let count = 0;
      (sessions || []).forEach(function(s) {
        if (s && s.group === SESSIONS_JAM_GROUP && sessionsIsLive(s)) count++;
      });
      return { live: count > 0, count: count };
    }
    // sessionsApplyNavLive paints the Inception nav entry's "live" badge from
    // the sessions the shared poll already loaded, so the sidebar and the
    // section never disagree and there is no second poll. nav is a test seam:
    // the real call resolves the sidebar item from the document.
    function sessionsApplyNavLive(sessions, nav) {
      nav = nav || (typeof document !== 'undefined' ? document.querySelector('.oc-nav-item[data-section="sessions-section"]') : null);
      if (!nav) return false;
      const live = sessionsNavLiveState(sessions).live;
      const badge = typeof nav.querySelector === 'function' ? nav.querySelector('.oc-nav-live') : null;
      if (badge) badge.hidden = !live;
      if (nav.classList && typeof nav.classList.toggle === 'function') nav.classList.toggle('oc-nav-item--live', live);
      // Only touch the attribute when it changes: nav-groups.js watches
      // .oc-nav-item attributes and a per-poll rewrite would re-run its order
      // refresh for nothing.
      const label = 'Inception (spek), a jam session is running';
      const current = typeof nav.getAttribute === 'function' ? nav.getAttribute('aria-label') : null;
      if (live && current !== label) nav.setAttribute('aria-label', label);
      else if (!live && current === label) nav.removeAttribute('aria-label');
      return live;
    }
    function sessionsHasPreparing(sessions) {
      return (sessions || []).some(function(s) { return s && s.status === SESSIONS_STATUS_PREPARING; });
    }
    function sessionsHasDeleting(sessions) {
      return (sessions || []).some(function(s) { return s && s.status === SESSIONS_STATUS_DELETING; });
    }
    // Why the last delete of a session failed ('' when it did not).
    function sessionsDeleteErrorText(s) {
      return s && s.delete_error ? 'The last delete failed: ' + String(s.delete_error) + '. Nothing was lost; you can retry.' : '';
    }
    // The line shown in a preparing or failed tab: the server's message
    // ("preparing workspace: cloning org/repo (first session on this hive)")
    // with a hint about how long it takes, or the stored start error.
    function sessionsStatusText(s) {
      if (!s) return '';
      if (s.status === SESSIONS_STATUS_PREPARING) {
        const msg = String(s.message || 'preparing the session').trim();
        return msg.charAt(0).toUpperCase() + msg.slice(1) + '… ' + SESSIONS_PREPARING_HINT;
      }
      if (s.status === SESSIONS_STATUS_FAILED) {
        return 'Could not start this session: ' + String(s.error || 'unknown error') + '.';
      }
      if (s.status === SESSIONS_STATUS_ENDED && s.error) return 'The last resume failed: ' + String(s.error) + '.';
      return '';
    }
    // Startup auto-answer (`startup` on a running session): the hive takes the
    // CLI through its startup screens to the input prompt, and says which
    // screen it stopped at when a person is needed (sign-in, a permission
    // prompt, someone already typing).
    const SESSIONS_STARTUP_PREPARING = 'preparing';
    const SESSIONS_STARTUP_STARTED = 'started';
    // "Started" is news only for a moment; after this long the badge goes.
    const SESSIONS_STARTUP_STARTED_SHOW_MS = 60000;
    const SESSIONS_STARTUP_NOTE = 'Hive answers only the CLI’s startup screens (first-run notice, trust for this session’s folder, onboarding). It never answers a permission prompt and never signs in.';
    const SESSIONS_STARTUP_SHORT = Object.freeze({ needs_signin: 'Needs sign-in', blocked: 'Waiting for you', manual: 'Left to you', unknown: 'Check the terminal' });
    function sessionsHasStartupPreparing(sessions) {
      return (sessions || []).some(function(s) { return s && s.status === SESSIONS_STATUS_RUNNING && s.startup && s.startup.state === SESSIONS_STARTUP_PREPARING; });
    }
    // The badge in a running session's pane header: {kind, text, title}, or
    // null when there is nothing to say. kind is busy, ok or attention.
    function sessionsStartupBadge(session, nowMs) {
      const st = session && session.status === SESSIONS_STATUS_RUNNING ? session.startup : null;
      if (!st || !st.state) return null;
      const message = String(st.message || '').trim();
      if (st.state === SESSIONS_STARTUP_PREPARING) return { kind: 'busy', text: message || 'Getting the CLI ready…', title: SESSIONS_STARTUP_NOTE };
      if (st.state === SESSIONS_STARTUP_STARTED) {
        const since = Date.parse(st.since || '');
        if (!since || nowMs - since > SESSIONS_STARTUP_STARTED_SHOW_MS) return null;
        const answered = Array.isArray(st.answered) ? st.answered : [];
        return { kind: 'ok', text: 'Started', title: answered.length ? 'Hive answered: ' + answered.join(', ') + '. ' + SESSIONS_STARTUP_NOTE : SESSIONS_STARTUP_NOTE };
      }
      const short = SESSIONS_STARTUP_SHORT[st.state] || SESSIONS_STARTUP_SHORT.unknown;
      return { kind: 'attention', text: short + (st.screen ? ': ' + st.screen : ''), title: message || SESSIONS_STARTUP_NOTE };
    }
    function sessionsStartupHtml(s) {
      const b = sessionsStartupBadge(s, Date.now());
      if (!b) return '';
      return '<span class="sessions-startup" data-kind="' + esc(b.kind) + '" role="status" title="' + esc(b.title) + '">'
        + (b.kind === 'busy' ? '<span class="sessions-spinner" aria-hidden="true"></span>' : '') + esc(b.text) + '</span>';
    }
    function sessionsByteLength(text) {
      const s = String(text == null ? '' : text);
      if (typeof TextEncoder === 'function') return new TextEncoder().encode(s).length;
      return unescape(encodeURIComponent(s)).length;
    }
    function sessionsFormatBytes(n) {
      const KIB = 1024;
      const MIB = KIB * KIB;
      if (n >= MIB) return (n / MIB).toFixed(1).replace(/\.0$/, '') + ' MiB';
      if (n >= KIB) return Math.round(n / KIB) + ' KiB';
      return n + ' bytes';
    }
    function sessionsCheckInput(text, limits) {
      const value = String(text == null ? '' : text);
      if (!value.trim()) return { ok: false, error: 'Type or paste something to send first.' };
      const max = Number(limits && limits.max_input_bytes) || 0;
      const size = sessionsByteLength(value);
      if (max > 0 && size > max) {
        return { ok: false, error: 'That is ' + sessionsFormatBytes(size) + '; a single send is limited to ' + sessionsFormatBytes(max) + '. Split it up or attach it as a file.' };
      }
      return { ok: true, bytes: size };
    }
    function sessionsCheckUpload(file, limits) {
      if (!file) return { ok: false, error: 'Choose a file to attach first.' };
      const max = Number(limits && limits.max_upload_bytes) || 0;
      const size = Number(file.size) || 0;
      if (!size) return { ok: false, error: (file.name || 'That file') + ' is empty.' };
      if (max > 0 && size > max) {
        return { ok: false, error: (file.name || 'That file') + ' is ' + sessionsFormatBytes(size) + '; uploads are limited to ' + sessionsFormatBytes(max) + '.' };
      }
      return { ok: true, bytes: size };
    }
    function sessionsCanCreate(role, data) {
      if (!sessionsRoleCanWrite(role)) return { ok: false, reason: 'Your role can watch sessions but cannot start them.' };
      const vendors = ((data && data.vendors) || []).filter(function(v) { return v && v.available; });
      if (!vendors.length) return { ok: false, reason: 'No CLI vendor is available on this hive.' };
      const max = Number(data && data.limits && data.limits.max_sessions) || 0;
      const running = ((data && data.sessions) || []).filter(sessionsIsLive).length;
      if (max > 0 && running >= max) return { ok: false, reason: 'This hive is at its limit of ' + max + ' running sessions. Close one first.' };
      return { ok: true, reason: '' };
    }
    // The Publish action: the hive has dashboard.sessions.publish on, the
    // caller has a write role and created the session (the server enforces
    // all of it again), and the session has a repository to publish to.
    function sessionsCanPublish(data, role, user, session) {
      if (!data || data.publish !== true || !sessionsRoleCanWrite(role) || !session || !session.workspace_repo) return false;
      if (session.status !== SESSIONS_STATUS_RUNNING && session.status !== SESSIONS_STATUS_ENDED) return false;
      return !user || session.creator === user;
    }
    function sessionsCheckPublishName(name) {
      const n = String(name || '').trim();
      if (!n) return 'Enter the name of the spec the session handed over.';
      if (n.length > SESSIONS_PUBLISH_NAME_MAX || !SESSIONS_PUBLISH_NAME_PATTERN.test(n)) return 'Use letters, digits, dot, dash or underscore (up to ' + SESSIONS_PUBLISH_NAME_MAX + ' characters), starting with a letter or digit.';
      return true;
    }
    // One line for the toast from the 201 {publish: {repo, push, rfc, children, labels, labels_missing}}.
    function sessionsPublishResultText(pub) {
      const p = pub || {};
      const children = Array.isArray(p.children) ? p.children.length : 0;
      const labels = Array.isArray(p.labels) ? p.labels : [];
      const missing = Array.isArray(p.labels_missing) ? p.labels_missing : [];
      const noun = sessionsPublishKind(p.kind) === 'feature' ? 'feature issue' : 'RFC';
      const filed = [];
      if (p.rfc && p.rfc.number) filed.push(noun + ' #' + p.rfc.number + (p.rfc.existed ? ' (already open)' : ''));
      if (children) filed.push(children + ' child issue' + (children === 1 ? '' : 's'));
      let text = 'Published to ' + (p.repo || 'the session\'s repository') + (filed.length ? ': ' + filed.join(' and ') : '');
      if (labels.length) text += '; labelled ' + labels.join(', ');
      if (missing.length) text += '; not in the repository, so left off: ' + missing.join(', ');
      if (p.push && p.push.branch) text += '; pushed ' + p.push.branch;
      return text + '.';
    }
    // Where a session's CLI runs: the hive's shared checkout (repo + path) or,
    // without one, the session's own empty directory.
    function sessionsWorkspaceLabel(ws) {
      const repo = ws && ws.repo ? String(ws.repo) : '';
      const path = ws && ws.path ? String(ws.path) : '';
      if (!repo) return 'No workspace repo is configured; sessions start in an empty directory.';
      return 'Workspace: ' + repo + (path ? ' (' + path + ')' : '') + ', one persistent clone per repository.';
    }
    // The repositories a new session may open in (GET /api/sessions ->
    // workspace.repos, #23446): the configured default plus the hive's
    // managed project repos. Empty when the hive offers none.
    function sessionsWorkspaceRepos(ws) {
      const repos = ws && Array.isArray(ws.repos) ? ws.repos : [];
      return repos.filter(function(r) { return r && typeof r === 'string'; });
    }
    // The New-session form's repository row: a picker over the offered
    // repos (defaulting to the configured workspace repo) when there are
    // any, else the plain workspace note.
    function sessionsRepoFieldHtml(ws) {
      const repos = sessionsWorkspaceRepos(ws);
      if (!repos.length) {
        return '<div class="sessions-form-row"><label>Workspace</label><span class="sessions-workspace">' + esc(sessionsWorkspaceLabel(ws)) + '</span></div>';
      }
      const def = ws && ws.repo ? String(ws.repo) : '';
      return '<div class="sessions-form-row"><label for="sessions-new-repo">Repository</label><select id="sessions-new-repo" data-ux-tier="beginner" class="campaigns-input">'
        + repos.map(function(r) { return '<option value="' + esc(r) + '"' + (r === def ? ' selected' : '') + '>' + esc(r) + '</option>'; }).join('')
        + '</select></div>';
    }
    function sessionsSessionWorkspace(s) {
      return s ? { repo: s.workspace_repo || '', path: s.workspace || '' } : {};
    }
    function sessionsTmuxName(id) { return SESSIONS_TMUX_PREFIX + id; }
    function sessionsTerminalPath(id, code) {
      return '/terminal/?arg=' + encodeURIComponent(sessionsTmuxName(id)) + (code ? '&code=' + encodeURIComponent(code) : '');
    }
    function sessionsIsEnabled() { return window._sessionsEnabled === true; }
    // Polling re-renders the toolbar and every pane header. A region is
    // rewritten only when its markup changed, so it does not flash or lose
    // hover, tooltips and scroll every tick; a region holding an open <details>
    // menu waits until the menu closes (a later render catches it up).
    // Returns whether it wrote.
    const _sessionsRegionHtml = new WeakMap();
    function sessionsPatchRegion(el, html) {
      if (!el || _sessionsRegionHtml.get(el) === html) return false;
      if (el.querySelector('details[open]')) return false;
      el.innerHTML = html;
      _sessionsRegionHtml.set(el, html);
      return true;
    }
    // Run write(), then put focus that was inside el and got dropped by the
    // rewrite back on the same control: by id, else by position.
    const SESSIONS_FOCUSABLE = 'button, summary, input, select, textarea, a[href]';
    function sessionsKeepFocus(el, doc, write) {
      const active = doc.activeElement;
      const inside = !!(el && active && active !== el && el.contains(active));
      const id = inside ? active.id || '' : '';
      const at = inside ? Array.prototype.indexOf.call(el.querySelectorAll(SESSIONS_FOCUSABLE), active) : -1;
      write();
      if (!inside || el.contains(active)) return;
      const next = (id && doc.getElementById(id)) || el.querySelectorAll(SESSIONS_FOCUSABLE)[at];
      if (next && next.focus) next.focus({ preventScroll: true });
    }
    // The New session form's field values by id, so a rewrite (a CLI became
    // available, a group appeared) keeps what the user already entered.
    function sessionsFormValues(form) {
      const values = {};
      Array.prototype.forEach.call(form.querySelectorAll('input, select, textarea'), function(f) {
        if (f.id) values[f.id] = f.type === 'checkbox' ? f.checked : f.value;
      });
      return values;
    }
    // A forgotten open ⋯ menu would hold its pane header stale indefinitely,
    // so a click anywhere outside it closes it and lets the header update.
    function sessionsCloseMenuOnOutsideClick(e) {
      document.querySelectorAll('.sessions-pane-header details.sessions-menu[open]').forEach(function(d) {
        if (!d.contains(e.target)) d.open = false;
      });
    }
    function sessionsRestoreFormValues(form, values) {
      Array.prototype.forEach.call(form.querySelectorAll('input, select, textarea'), function(f) {
        if (!f.id || !Object.prototype.hasOwnProperty.call(values, f.id)) return;
        const v = values[f.id];
        if (f.type === 'checkbox') f.checked = !!v;
        // A CLI that is no longer offered stays unselected rather than blank.
        else if (f.tagName !== 'SELECT' || Array.prototype.some.call(f.options, function(o) { return o.value === v; })) f.value = v;
      });
    }
    // ── Voice notes helpers (unit-tested with a fake SpeechRecognition) ──
    function sessionsVoiceCtor(win) {
      if (!win) return null;
      return win.SpeechRecognition || win.webkitSpeechRecognition || null;
    }
    // Same gate as Send (read-write, owner on a running session) plus browser support.
    function sessionsCanVoice(role, session, win) {
      return sessionsCanSend(role, session) && !!sessionsVoiceCtor(win);
    }
    function sessionsVoiceErrorText(code) {
      return SESSIONS_VOICE_ERRORS[code] || ('Voice note failed: ' + (code || 'unknown error') + '.');
    }
    // Append dictated text to what is already in the box, one space apart.
    function sessionsVoiceJoin(base, addition) {
      const add = String(addition || '').trim();
      const head = String(base || '');
      if (!add) return head;
      if (!head || /\s$/.test(head)) return head + add;
      return head + ' ' + add;
    }
    // Split a SpeechRecognitionEvent into newly final text and the live interim tail.
    function sessionsVoiceResults(ev) {
      const out = { final: '', interim: '' };
      const results = ev && ev.results;
      if (!results) return out;
      for (let i = Number(ev.resultIndex) || 0; i < results.length; i++) {
        const r = results[i];
        const alt = r && r[0];
        const text = alt && alt.transcript ? String(alt.transcript) : '';
        if (r && r.isFinal) out.final = sessionsVoiceJoin(out.final, text);
        else out.interim = sessionsVoiceJoin(out.interim, text);
      }
      return out;
    }
    // Build (not start) a recognizer. hooks: onFinal(text), onInterim(text),
    // onError(message), onEnd(). It never sends anything anywhere itself.
    function sessionsVoiceRecognizer(Ctor, lang, hooks) {
      const h = hooks || {};
      const rec = new Ctor();
      rec.lang = lang || '';
      rec.interimResults = true;
      rec.continuous = false;
      rec.maxAlternatives = 1;
      rec.onresult = function(ev) {
        const r = sessionsVoiceResults(ev);
        if (r.final && h.onFinal) h.onFinal(r.final);
        if (h.onInterim) h.onInterim(r.interim);
      };
      rec.onerror = function(ev) {
        if (h.onError) h.onError(sessionsVoiceErrorText(ev && ev.error));
      };
      rec.onend = function() {
        if (h.onInterim) h.onInterim('');
        if (h.onEnd) h.onEnd();
      };
      return rec;
    }
    // The mic button, its live interim line and the first-use notice. Hidden
    // (with the reason in its title) when the browser has no Web Speech API.
    function sessionsVoiceHtml(s, win, noticeSeen) {
      if (!s) return '';
      const id = esc(s.id);
      const supported = !!sessionsVoiceCtor(win);
      const btn = '<button type="button" class="hv-btn btn-secondary btn-sm sessions-voice-btn" id="sessions-voice-btn-' + id + '" data-action="sessionsVoiceToggle" data-arg0="' + id + '"'
        + ' aria-pressed="false" aria-controls="sessions-input-text-' + id + '" title="' + esc(supported ? SESSIONS_VOICE_TITLE : SESSIONS_VOICE_UNSUPPORTED) + '"' + (supported ? '' : ' hidden') + '>' + esc(SESSIONS_VOICE_LABEL) + '</button>';
      if (!supported) return btn;
      return btn
        + (noticeSeen ? '' : '<span class="sessions-voice-notice" id="sessions-voice-notice-' + id + '">' + esc(SESSIONS_VOICE_NOTICE) + '</span>')
        + '<span class="sessions-voice-interim" id="sessions-voice-interim-' + id + '" aria-live="polite"></span>';
    }

    // ── Storage conveniences (never required) ──
    function sessionsStoreGet(key) { try { return localStorage.getItem(key) || ''; } catch (e) { return ''; } }
    function sessionsStoreSet(key, value) { try { localStorage.setItem(key, value); } catch (e) { /* convenience only */ } }
    function sessionsReadCollapsed() {
      try { const v = JSON.parse(sessionsStoreGet(SESSIONS_COLLAPSED_KEY) || '{}'); return v && typeof v === 'object' ? v : {}; } catch (e) { return {}; }
    }

    // ── Networking ──
    function sessionsHeaders(json) {
      const h = _inceptionAuthHeaders();
      if (!json) delete h[SESSIONS_HEADER_CONTENT_TYPE];
      return h;
    }
    async function sessionsApi(path, method, body) {
      const opts = { method: method || 'GET', headers: sessionsHeaders(body !== undefined && !(body instanceof FormData)), credentials: 'same-origin', cache: 'no-store' };
      if (body instanceof FormData) opts.body = body;
      else if (body !== undefined) opts.body = JSON.stringify(body);
      const resp = await fetch(SESSIONS_API + path, opts);
      let data = {};
      try { data = await resp.json(); } catch (e) { /* empty body */ }
      if (!resp.ok || data.ok === false) {
        const err = new Error(data.error || ('HTTP ' + resp.status));
        err.status = resp.status;
        err.data = data;
        throw err;
      }
      return data;
    }
    async function sessionsLoadRole() {
      try {
        const resp = await fetch('/api/role');
        const data = await resp.json();
        _sessionsRole = data.role || '';
        _sessionsUser = data.user || '';
      } catch (e) { _sessionsRole = ''; _sessionsUser = ''; }
    }
    const _sessionsUndeliveredSeen = {};
    // Polls and action reloads overlap. Each load takes a request number and
    // a response is dropped only once a newer one has been applied, so an
    // older list never lands over a newer one; a slow response is still
    // applied when nothing newer has landed, so the list cannot starve.
    let _sessionsLoadSeq = 0;
    let _sessionsAppliedSeq = 0;
    async function loadSessions() {
      const seq = ++_sessionsLoadSeq;
      let prevSelected = null;
      try {
        const resp = await fetch(SESSIONS_API, { headers: sessionsHeaders(false), credentials: 'same-origin', cache: 'no-store' });
        if (seq < _sessionsAppliedSeq) return;
        if (!resp.ok) throw new Error('HTTP ' + resp.status);
        const data = await resp.json();
        if (seq < _sessionsAppliedSeq) return;
        _sessionsAppliedSeq = seq;
        prevSelected = sessionsSelectedSession();
        _sessionsData = {
          enabled: data.enabled === true,
          sessions: Array.isArray(data.sessions) ? data.sessions : [],
          vendors: Array.isArray(data.vendors) ? data.vendors : [],
          limits: data.limits || {},
          workspace: data.workspace || {},
          publish: data.publish === true,
        };
      } catch (e) {
        // Not an answer: whether sessions are on stays unknown, and the menu
        // asks again (hivecommons/hive#28959).
        if (seq >= _sessionsAppliedSeq && !_sessionsLoaded && typeof navMenuRequestFailed === 'function') navMenuRequestFailed('sessions', loadSessions);
        return;
      }
      const wasEnabled = sessionsIsEnabled();
      window._sessionsEnabled = _sessionsData.enabled;
      _sessionsLoaded = true;
      // The Inception nav entry shows "live" while a jam session runs; it is
      // painted from this same list so there is no second poll.
      sessionsApplyNavLive(_sessionsData.sessions);
      if (wasEnabled !== _sessionsData.enabled) sessionsApplyVisibility();
      if (typeof navMenuAnswered === 'function') navMenuAnswered('sessions');
      if (!_sessionsData.enabled) { dashboardClearInterval('sessions-poll'); return; }
      if (!_sessionsRole) {
        await sessionsLoadRole();
        if (seq < _sessionsAppliedSeq) return;
      }
      sessionsSettleDeletes(_sessionsData.sessions);
      _sessionsSelected = sessionsPickSelected(_sessionsData.sessions, sessionsClaimFocus(_sessionsData.sessions) || _sessionsSelected || sessionsStoreGet(SESSIONS_SELECTED_KEY));
      const goneText = sessionsSelectionGoneText(prevSelected, _sessionsData.sessions, _sessionsSelected);
      if (goneText) showToast(goneText, 'info');
      sessionsUndeliveredToasts(_sessionsData.sessions, _sessionsUndeliveredSeen).forEach(function(msg) { showToast(msg, 'error'); });
      renderSessions();
    }
    // Deep link: #section-sessions-section?session=<id> opens the section
    // (the generic section hash does that) and selects that session's tab.
    // Inbox share pills for spek shares link here.
    const SESSIONS_FOCUS_HASH = '#section-sessions-section?session=';
    function sessionsFocusIdFromHash(hash) {
      const h = String(hash || '');
      const at = h.indexOf(SESSIONS_FOCUS_HASH);
      if (at < 0) return '';
      try { return decodeURIComponent(h.slice(at + SESSIONS_FOCUS_HASH.length).split('&')[0]); } catch (e) { return ''; }
    }
    let _sessionsFocusId = sessionsFocusIdFromHash(location.hash);
    // sessionsClaimFocus returns the deep-linked session id once it exists in
    // sessions (and forgets it), or '' while there is nothing to select.
    function sessionsClaimFocus(sessions) {
      if (!_sessionsFocusId || !(sessions || []).some(function(s) { return s.id === _sessionsFocusId; })) return '';
      const id = _sessionsFocusId;
      _sessionsFocusId = '';
      return id;
    }
    window.addEventListener('hashchange', function(e) {
      const id = sessionsFocusIdFromHash((e && e.newURL) || location.hash);
      if (!id) return;
      _sessionsFocusId = id;
      const wanted = sessionsClaimFocus(_sessionsData.sessions);
      if (wanted) sessionsSelect(wanted);
    });
    function sessionsStartPolling() {
      dashboardSetInterval('sessions-poll', loadSessions, SESSIONS_POLL_MS);
    }

    // ── Visibility: Inception (spek) shows while sessions are enabled, and
    // whenever meeting drafts wait for approval, so an approval request is
    // reachable even with terminal sessions off (meeting-drafts.js). ──
    function sessionsApplyVisibility() {
      const on = sessionsIsEnabled() || (window._meetingDraftsPending || 0) > 0;
      const el = document.getElementById('sessions-section');
      if (el) el.hidden = !on;
      const nav = document.querySelector('.oc-nav-item[data-section="sessions-section"]');
      if (nav) nav.hidden = !on;
      if (typeof dashboardApplyLayout === 'function' && typeof dashboardLayoutNormalize === 'function') {
        dashboardApplyLayout(dashboardLayoutNormalize(dashboardLayoutRead()));
      }
      if (on) {
        if (typeof refreshSectionCardShell === 'function') refreshSectionCardShell('sessions-section');
        if (sessionsIsEnabled()) sessionsStartPolling();
      }
    }

    // ── Rendering ──
    function sessionsSelectedSession() {
      return (_sessionsData.sessions || []).find(function(s) { return s.id === _sessionsSelected; }) || null;
    }
    function sessionsTabHtml(s) {
      const selected = s.id === _sessionsSelected;
      const ended = s.status === SESSIONS_STATUS_ENDED;
      const preparing = s.status === SESSIONS_STATUS_PREPARING;
      const failed = s.status === SESSIONS_STATUS_FAILED;
      const deleting = s.status === SESSIONS_STATUS_DELETING;
      const attached = Number(s.attached) || 0;
      const badge = attached > 0 ? '<span class="sessions-attached" title="' + esc(SESSIONS_TYPING_NOTE) + '">' + attached + '</span>' : '';
      const title = deleting ? 'Deleting…' : preparing || failed ? sessionsStatusText(s)
        : (s.status === SESSIONS_STATUS_RUNNING ? sessionsPresenceText(s) + '\n' : '') + sessionsWorkspaceLabel(sessionsSessionWorkspace(s));
      const dot = deleting
        ? '<span class="sessions-spinner" role="img" aria-label="Deleting"></span>'
        : preparing
        ? '<span class="sessions-spinner" role="img" aria-label="Preparing"></span>'
        : '<span class="sessions-tab-dot" data-status="' + esc(s.status || '') + '"></span>';
      return '<button type="button" role="tab" class="sessions-tab' + (selected ? ' active' : '') + (ended ? ' ended' : '') + (preparing ? ' preparing' : '') + (failed ? ' failed' : '') + (deleting ? ' deleting ended' : '') + '" id="sessions-tab-' + esc(s.id) + '"'
        + ' title="' + esc(title) + '"'
        + ' aria-selected="' + selected + '" aria-controls="sessions-pane-' + esc(s.id) + '" tabindex="' + (selected ? '0' : '-1') + '"'
        + ' data-action="sessionsSelect" data-arg0="' + esc(s.id) + '" data-keydown-action="sessionsTabKey" data-arg-types="s,e" data-keys="*" data-arg1="">'
        + dot
        + '<span class="sessions-tab-name">' + esc(s.name || s.id) + '</span>'
        + '<span class="sessions-tab-vendor">' + esc(deleting ? 'deleting…' : (s.vendor || '')) + '</span>' + badge + '</button>';
    }
    // Archived sessions sit behind one toggle after the groups, built like a
    // group heading (not a <details>: an open one would stop the strip from
    // updating, see sessionsPatchRegion).
    function sessionsArchivedHtml(archived, open, selected) {
      if (!archived || !archived.length) return '';
      const tabs = archived.filter(function(s) { return open || s.id === selected; }).map(sessionsTabHtml).join('');
      return '<div class="sessions-group sessions-archived" role="presentation">'
        + '<button type="button" class="sessions-group-toggle" data-ux-tier="intermediate" aria-expanded="' + !!open + '" data-action="sessionsToggleArchived" title="' + (open ? 'Hide' : 'Show') + ' archived sessions">'
        + '<span class="sessions-group-chevron">' + (open ? '▼' : '▶') + '</span>' + esc(sessionsArchivedLabel(archived.length)) + '</button>'
        + '<div class="sessions-group-tabs" role="presentation">' + tabs + '</div></div>';
    }
    function sessionsTabsHtml() {
      const split = sessionsSplitArchived(_sessionsData.sessions);
      return sessionsGroupSessions(split.active).map(function(g) {
        const collapsed = !!_sessionsCollapsed[g.group];
        const tabs = g.sessions.filter(function(s) { return !collapsed || s.id === _sessionsSelected; }).map(sessionsTabHtml).join('');
        return '<div class="sessions-group" role="presentation">'
          + '<button type="button" class="sessions-group-toggle" aria-expanded="' + !collapsed + '" data-action="sessionsToggleGroup" data-arg0="' + esc(g.group) + '" title="' + (collapsed ? 'Expand' : 'Collapse') + ' the ' + esc(g.label) + ' group">'
          + '<span class="sessions-group-chevron">' + (collapsed ? '▶' : '▼') + '</span>' + esc(g.label) + ' <span class="sessions-group-count">' + g.sessions.length + '</span></button>'
          + '<div class="sessions-group-tabs" role="presentation">' + tabs + '</div></div>';
      }).join('') + sessionsArchivedHtml(split.archived, _sessionsArchivedOpen, _sessionsSelected);
    }
    function sessionsNewFormHtml() {
      const vendors = (_sessionsData.vendors || []).filter(function(v) { return v && v.available; });
      const groups = sessionsExistingGroups(_sessionsData.sessions);
      return '<div class="sessions-form-row"><label for="sessions-new-name">Name</label><input id="sessions-new-name" class="campaigns-input" maxlength="80" autocomplete="off" placeholder="e.g. fix flaky test"></div>'
        + '<div class="sessions-form-row"><label for="sessions-new-group">Group</label><input id="sessions-new-group" class="campaigns-input" maxlength="80" list="sessions-group-list" autocomplete="off" placeholder="optional">'
        + '<datalist id="sessions-group-list">' + groups.map(function(g) { return '<option value="' + esc(g) + '"></option>'; }).join('') + '</datalist></div>'
        + '<div class="sessions-form-row"><label for="sessions-new-vendor">CLI</label><select id="sessions-new-vendor" class="campaigns-input">'
        + vendors.map(function(v) { return '<option value="' + esc(v.id) + '">' + esc(v.label || v.id) + '</option>'; }).join('') + '</select></div>'
        + '<div class="sessions-form-row"><label for="sessions-new-output">Output</label><select id="sessions-new-output" class="campaigns-input">'
        + SESSIONS_PUBLISH_KINDS.map(function(k) { return '<option value="' + esc(k.value) + '">' + esc(k.label) + '</option>'; }).join('') + '</select></div>'
        + '<div class="sessions-form-row"><label for="sessions-new-shared">Share</label><input id="sessions-new-shared" type="checkbox"> <span>Let the team watch and type (read-write users)</span></div>'
        + sessionsRepoFieldHtml(_sessionsData.workspace)
        + '<div class="sessions-form-actions"><button type="button" class="hv-btn btn-primary btn-sm" data-action="sessionsCreate">Start session</button>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="sessionsToggleNew">Cancel</button></div>'
        + '<div class="sessions-note">Sessions run the vendor CLI with permission prompts on, as their own unprivileged user, inside the workspace above (a checkout of the repo with its spek skills installed; every session shares it, like several people on one checkout). A session is private to you and the hive owners unless you share it.</div>';
    }
    // The toolbar shell; the tab strip (#sessions-tabs) and the form
    // (#sessions-new) are filled as regions of their own by sessionsRenderChrome.
    function sessionsToolbarHtml(can, formOpen) {
      return '<div class="sessions-toolbar"><div id="sessions-tabs" class="sessions-tabs" role="tablist" aria-label="Inception (spek) sessions"></div>'
        + (typeof inboxRecordShortcutHtml === 'function' ? inboxRecordShortcutHtml() : '')
        + '<button type="button" class="hv-btn btn-primary btn-sm sessions-new-btn" data-action="sessionsOpenNew" aria-controls="sessions-new" aria-expanded="' + (formOpen ? 'true' : 'false') + '" data-ux-tier="intermediate"' + (can.ok ? '' : ' disabled title="' + esc(can.reason) + '"') + '>+ New session</button></div>'
        + '<div id="sessions-new" class="sessions-new" role="group" aria-label="New session"' + (formOpen ? '' : ' hidden') + '></div>';
    }
    function sessionsRenderChrome(chrome) {
      const can = sessionsCanCreate(_sessionsRole, _sessionsData);
      const formOpen = _sessionsNewOpen && can.ok;
      sessionsKeepFocus(chrome, document, function() {
        // Read the form before the shell patch: a shell rewrite replaces
        // #sessions-new with an empty element and would lose the values.
        const prev = document.getElementById('sessions-new');
        const values = prev ? sessionsFormValues(prev) : {};
        sessionsPatchRegion(chrome, sessionsToolbarHtml(can, formOpen));
        sessionsPatchRegion(document.getElementById('sessions-tabs'), sessionsTabsHtml());
        const form = document.getElementById('sessions-new');
        if (!form) return;
        if (sessionsPatchRegion(form, formOpen ? sessionsNewFormHtml() : '')) sessionsRestoreFormValues(form, values);
      });
    }
    // The keyboard button and the "watching" badge of a running session.
    function sessionsKeyboardHtml(s) {
      if (s.status !== SESSIONS_STATUS_RUNNING) return '';
      const action = sessionsKeyboardAction(_sessionsRole, s);
      if (action === SESSIONS_KEYBOARD_RELEASE) {
        return '<button type="button" class="hv-btn btn-secondary btn-sm sessions-keyboard-btn" data-action="sessionsKeyboard" data-arg0="' + esc(s.id) + '" data-arg1="' + SESSIONS_KEYBOARD_RELEASE + '" title="Let someone else type; you keep watching">Release keyboard</button>';
      }
      if (action === SESSIONS_KEYBOARD_TAKE) {
        const holder = s.keyboard_holder ? ' from ' + s.keyboard_holder : '';
        return '<button type="button" class="hv-btn btn-primary btn-sm sessions-keyboard-btn" data-action="sessionsKeyboard" data-arg0="' + esc(s.id) + '" data-arg1="' + SESSIONS_KEYBOARD_TAKE + '" title="Take the keyboard' + esc(holder) + '; their terminal becomes read-only">Take keyboard</button>';
      }
      return '<span class="sessions-watching" title="Your role can watch this session but not type into it">watching (read-only)</span>';
    }
    function sessionsHeaderHtml(s) {
      const canManage = sessionsRoleCanWrite(_sessionsRole);
      const attached = Number(s.attached) || 0;
      const presence = s.status === SESSIONS_STATUS_RUNNING
        ? '<span class="sessions-presence' + (s.keyboard_mine ? ' mine' : '') + '" title="' + esc(SESSIONS_TYPING_NOTE) + '">' + esc(sessionsPresenceText(s)) + '</span>'
        : '';
      // A preparing session cannot be closed yet (the start is in flight); a
      // failed one is deleted (or retried from its pane) rather than closed.
      let closeItem = '<button type="button" class="danger" data-action="sessionsClose" data-arg0="' + esc(s.id) + '">Close session</button>';
      if (s.status === SESSIONS_STATUS_PREPARING) closeItem = '';
      else if (s.status === SESSIONS_STATUS_FAILED || s.status === SESSIONS_STATUS_ENDED) closeItem = '<button type="button" class="danger" data-action="sessionsClose" data-arg0="' + esc(s.id) + '">Delete session</button>';
      const menu = canManage && s.status !== SESSIONS_STATUS_DELETING
        ? '<details class="sessions-menu"><summary class="hv-btn btn-secondary btn-sm" aria-label="Session actions">⋯</summary><div class="sessions-menu-items">'
          + '<button type="button" data-action="sessionsRename" data-arg0="' + esc(s.id) + '">Rename</button>'
          + '<button type="button" data-action="sessionsRegroup" data-arg0="' + esc(s.id) + '">Change group</button>'
          + sessionsArchiveItemHtml(s)
          + (sessionsCanPublish(_sessionsData, _sessionsRole, _sessionsUser, s) ? '<button type="button" data-action="sessionsPublish" data-arg0="' + esc(s.id) + '" title="File the RFC and child issues this session handed over in ' + esc(s.workspace_repo) + ', with the hive\'s credential">Publish spec…</button>' : '')
          + closeItem + '</div></details>'
        : '';
      return '<div class="sessions-pane-head"><span class="sessions-pane-title">' + esc(s.name || s.id) + '</span>'
        + '<span class="sessions-pane-meta" title="' + esc(sessionsWorkspaceLabel(sessionsSessionWorkspace(s))) + '">' + esc(s.vendor || '') + ' · started by ' + esc(s.creator || 'unknown') + (s.group ? ' · ' + esc(s.group) : '') + (s.workspace_repo ? ' · ' + esc(s.workspace_repo) : '') + ' · ' + esc(sessionsPublishKindLabel(s.output)) + '</span>'
        + presence + sessionsStartupHtml(s)
        + '<span class="sessions-attached sessions-pane-attached" title="' + esc(SESSIONS_TYPING_NOTE) + '">' + attached + ' attached</span>' + sessionsKeyboardHtml(s) + menu + '</div>';
    }
    // Archive or Unarchive in the ⋯ menu, offered only for a finished session.
    function sessionsArchiveItemHtml(s) {
      if (!sessionsCanArchive(s)) return '';
      return sessionsIsArchived(s)
        ? '<button type="button" data-ux-tier="intermediate" data-action="sessionsUnarchive" data-arg0="' + esc(s.id) + '" title="Put this session back in ' + esc(sessionsGroupLabel(s.group)) + '">Unarchive</button>'
        : '<button type="button" data-ux-tier="intermediate" data-action="sessionsArchive" data-arg0="' + esc(s.id) + '" title="Move this session to Archived; nothing is deleted">Archive</button>';
    }
    // The pending Send queue under the input bar; Cancel on your own items.
    function sessionsQueueHtml(s) {
      const q = (s && s.queue) || {};
      const items = Array.isArray(q.items) ? q.items : [];
      const undelivered = Array.isArray(q.undelivered) ? q.undelivered : [];
      if (!items.length && !undelivered.length) return '<div class="sessions-queue" id="sessions-queue-' + esc(s.id) + '" hidden></div>';
      return '<div class="sessions-queue" id="sessions-queue-' + esc(s.id) + '" aria-live="polite">'
        + undelivered.map(function(u) {
          return '<div class="sessions-queue-item sessions-queue-undelivered' + (u.mine ? ' mine' : '') + '" data-outcome="' + esc(u.outcome || '') + '"><span class="sessions-queue-user">' + esc(u.user || '') + '</span><span class="sessions-queue-state">' + esc(sessionsUndeliveredText(u)) + '</span></div>';
        }).join('')
        + (items.length ? '<div class="sessions-queue-title">' + items.length + ' queued' + (q.position ? ' · yours is #' + q.position : '') + '</div>' : '')
        + items.map(function(it, i) {
          const what = (it.submit ? 'send and run' : 'send') + ' · ' + sessionsFormatBytes(Number(it.bytes) || 0);
          const state = it.delivering ? '<span class="sessions-queue-state">delivering…</span>' : '';
          const cancel = it.mine && !it.delivering ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="sessionsCancelQueued" data-arg0="' + esc(s.id) + '" data-arg1="' + esc(it.id) + '">Cancel</button>' : '';
          return '<div class="sessions-queue-item' + (it.mine ? ' mine' : '') + '"><span class="sessions-queue-pos">#' + (i + 1) + '</span><span class="sessions-queue-user">' + esc(it.user || '') + '</span><span class="sessions-queue-what">' + esc(what) + '</span>' + state + cancel + '</div>';
        }).join('') + '</div>';
    }
    function sessionsInputBarHtml(s) {
      if (!sessionsCanSend(_sessionsRole, s)) return '';
      const max = Number(_sessionsData.limits && _sessionsData.limits.max_input_bytes) || 0;
      const more = SESSIONS_INPUT_ACTIONS.length
        ? '<details class="sessions-menu sessions-input-more"><summary class="hv-btn btn-secondary btn-sm">More</summary><div class="sessions-menu-items">'
          + SESSIONS_INPUT_ACTIONS.map(function(a) { return '<button type="button" data-action="sessionsInputAction" data-arg0="' + esc(a.id) + '" title="' + esc(a.title || '') + '">' + esc(a.label) + '</button>'; }).join('')
          + '</div></details>'
        : '';
      return '<div class="sessions-input" data-session="' + esc(s.id) + '">'
        + '<label class="sessions-input-label" for="sessions-input-text-' + esc(s.id) + '">Send text to this session</label>'
        + '<textarea id="sessions-input-text-' + esc(s.id) + '" class="sessions-input-text" rows="3" placeholder="Paste or type a prompt, then Send. Multiline is fine."'
        + ' data-input-action="sessionsInputChanged" data-arg-types="t"></textarea>'
        + '<div class="sessions-input-actions">'
        + '<button type="button" class="hv-btn btn-secondary btn-sm sessions-send-btn" data-action="sessionsSend" data-arg0="0" title="Queue the text; it is typed into the terminal, without Enter, once the prompt is idle">' + esc(sessionsQueueLabel('Send', s.queue)) + '</button>'
        + '<button type="button" class="hv-btn btn-primary btn-sm sessions-send-run-btn" data-action="sessionsSend" data-arg0="1" title="Queue the text; it is typed and run once the prompt is idle">' + esc(sessionsQueueLabel('Send and run', s.queue)) + '</button>'
        + sessionsVoiceHtml(s, window, !!sessionsStoreGet(SESSIONS_VOICE_NOTICE_KEY))
        + '<label class="hv-btn btn-secondary btn-sm sessions-attach" title="Upload a file into the session workspace and type its path">Attach file'
        + '<input type="file" class="sessions-file" id="sessions-file-' + esc(s.id) + '" data-change-action="sessionsFilePicked" data-arg-types="t"></label>' + more
        + '<span class="sessions-input-count" id="sessions-input-count-' + esc(s.id) + '" aria-live="polite">' + (max ? '0 / ' + sessionsFormatBytes(max) : '') + '</span></div>'
        + sessionsQueueHtml(s) + '</div>';
    }
    // Refresh the queue-dependent bits of a live pane without rebuilding it
    // (the iframe and a half-typed Send must survive polling).
    function sessionsRefreshQueueUI(s) {
      const pane = document.getElementById('sessions-pane-' + s.id);
      if (!pane) return;
      const queue = pane.querySelector('#sessions-queue-' + s.id);
      if (queue) queue.outerHTML = sessionsQueueHtml(s);
      const send = pane.querySelector('.sessions-send-btn');
      if (send) send.textContent = sessionsQueueLabel('Send', s.queue);
      const run = pane.querySelector('.sessions-send-run-btn');
      if (run) run.textContent = sessionsQueueLabel('Send and run', s.queue);
    }
    // Under every live terminal, for every role: how to copy out of it, and a
    // plain-text view of the scrollback for content longer than a screen.
    function sessionsCopyHintHtml(s) {
      return '<div class="sessions-copy-hint"><span class="sessions-note">' + esc(SESSIONS_COPY_HINT) + '</span>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm sessions-view-text-btn" data-ux-tier="beginner" data-action="sessionsViewText" data-arg0="' + esc(s.id) + '"'
        + ' title="Open the session\'s scrollback as plain text you can select, copy or save">View as text</button></div>';
    }
    function sessionsPaneBodyHtml(s, mode) {
      if (mode === 'terminal') return '<div class="sessions-terminal" data-terminal-host="' + esc(s.id) + '"></div>' + sessionsCopyHintHtml(s) + sessionsInputBarHtml(s);
      const can = sessionsRoleCanWrite(_sessionsRole);
      if (mode === 'preparing') {
        return '<div class="sessions-status sessions-status-preparing" role="status" aria-live="polite"><span class="sessions-spinner" aria-hidden="true"></span>'
          + '<span class="sessions-status-text">' + esc(sessionsStatusText(s)) + ' The terminal opens here by itself once the session is running.</span></div>';
      }
      if (mode === 'deleting') {
        return '<div class="sessions-status sessions-status-preparing sessions-status-deleting" role="status" aria-live="polite"><span class="sessions-spinner" aria-hidden="true"></span>'
          + '<span class="sessions-status-text">' + esc(SESSIONS_DELETING_TEXT) + '</span></div>';
      }
      // A delete that failed left the session as it was: say why, offer a retry.
      const deleteFailed = s.delete_error
        ? '<div class="sessions-status sessions-status-failed sessions-delete-failed" role="alert"><span class="sessions-status-text">' + esc(sessionsDeleteErrorText(s)) + '</span>'
          + (can ? '<div class="sessions-form-actions"><button type="button" class="hv-btn btn-primary btn-sm" data-action="sessionsDeleteRetry" data-arg0="' + esc(s.id) + '">Retry delete</button></div>' : '') + '</div>'
        : '';
      if (mode === 'failed') {
        return deleteFailed + '<div class="sessions-status sessions-status-failed" role="alert"><span class="sessions-status-text">' + esc(sessionsStatusText(s)) + '</span>'
          + (can ? '<div class="sessions-form-actions"><button type="button" class="hv-btn btn-primary btn-sm" data-action="sessionsRetry" data-arg0="' + esc(s.id) + '">Retry</button>'
            + '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="sessionsClose" data-arg0="' + esc(s.id) + '">Delete</button></div>' : '') + '</div>';
      }
      let note;
      if (mode === 'ended') {
        const failedResume = s.error ? ' ' + sessionsStatusText(s) : '';
        const idAttr = esc(s.id);
        const restartBtn = function(cls) { return ' <button type="button" class="hv-btn ' + cls + ' btn-sm" data-action="sessionsRestart" data-arg0="' + idAttr + '" title="' + esc(sessionsRestartText(s)) + '">Start again…</button>'; };
        let actions = '';
        let lead = 'This session has ended (the hive restarted or the process exited). Scrollback below is the last output.';
        if (s.resumable) {
          actions = can ? ' <button type="button" class="hv-btn btn-primary btn-sm" data-action="sessionsResume" data-arg0="' + idAttr + '">Resume</button>' + restartBtn('btn-secondary') : '';
        } else {
          // The CLI left no conversation to continue, so Resume would only 409.
          lead = 'This session has ended and cannot be resumed (the CLI left no conversation to continue). Start again opens a fresh ' + (s.vendor || 'CLI') + ' session with the same name, group and sharing (you confirm first); the scrollback below stays.';
          actions = can ? restartBtn('btn-secondary') : '';
        }
        note = deleteFailed + '<div class="sessions-note">' + esc(lead) + esc(failedResume) + actions + '</div>';
      } else {
        note = '<div class="sessions-note">The live terminal could not be opened, so you see a read-only scrollback that refreshes every few seconds.'
          + ' <button type="button" class="hv-btn btn-secondary btn-sm" data-action="sessionsRetryTerminal" data-arg0="' + esc(s.id) + '">Retry terminal</button></div>';
      }
      return note + '<pre class="sessions-log" id="sessions-log-' + esc(s.id) + '" tabindex="0" aria-label="Session scrollback">Loading scrollback…</pre>';
    }
    function sessionsEnsurePane(s) {
      const host = document.getElementById('sessions-panes');
      if (!host) return null;
      let pane = document.getElementById('sessions-pane-' + s.id);
      const mode = sessionsPaneMode(_sessionsRole, s, _sessionsFrameFailed[s.id]);
      if (pane && pane.getAttribute('data-mode') !== mode) {
        // Mode changed (ended, resumed, role change): rebuild this pane only.
        delete _sessionsFrames[s.id];
        pane.remove();
        pane = null;
      }
      if (!pane) {
        pane = document.createElement('div');
        pane.id = 'sessions-pane-' + s.id;
        pane.className = 'sessions-pane';
        pane.setAttribute('role', 'tabpanel');
        pane.setAttribute('aria-labelledby', 'sessions-tab-' + s.id);
        pane.setAttribute('data-mode', mode);
        pane.innerHTML = '<div class="sessions-pane-header"></div>' + sessionsPaneBodyHtml(s, mode);
        host.appendChild(pane);
      }
      const head = pane.querySelector('.sessions-pane-header');
      if (head) sessionsKeepFocus(head, document, function() { sessionsPatchRegion(head, sessionsHeaderHtml(s)); });
      if (mode === 'terminal') { sessionsRefreshQueueUI(s); sessionsSyncKeyboardFrame(s); }
      return pane;
    }
    // When the keyboard changes hands the attached iframe is stale: the old
    // holder's tmux client was detached by the server, the new holder's is
    // still read-only. Drop the frame and re-attach with a fresh handoff, in
    // whichever mode the server now grants this user.
    const _sessionsFrameKeyboard = {};
    function sessionsSyncKeyboardFrame(s) {
      const mine = !!s.keyboard_mine;
      const frame = _sessionsFrames[s.id];
      if (!frame || frame === 'pending') { _sessionsFrameKeyboard[s.id] = mine; return; }
      if (_sessionsFrameKeyboard[s.id] === mine) return;
      _sessionsFrameKeyboard[s.id] = mine;
      if (frame.remove) frame.remove();
      delete _sessionsFrames[s.id];
      if (s.id === _sessionsSelected) sessionsAttachTerminal(s);
    }
    function renderSessions() {
      const panel = document.getElementById('sessions-panel');
      if (!panel) return;
      if (typeof oneSectionDefer === 'function' && oneSectionDefer('sessions-section', 'sessions', renderSessions)) return;
      refreshSectionCardShell('sessions-section');
      _sessionsCollapsed = Object.keys(_sessionsCollapsed).length ? _sessionsCollapsed : sessionsReadCollapsed();
      const sessions = _sessionsData.sessions || [];
      setSectionSummary('sessions-section', sessionsSummary(sessions));
      let root = document.getElementById('sessions-root');
      if (!root) {
        panel.innerHTML = '<div id="sessions-root" class="sessions-root"><div id="sessions-chrome"></div><div id="sessions-empty" class="sessions-note" hidden></div><div id="sessions-panes" class="sessions-panes"></div></div>';
        root = document.getElementById('sessions-root');
        root.addEventListener('click', sessionsCloseMenuOnPick);
        document.addEventListener('click', sessionsCloseMenuOnOutsideClick);
      }
      // Re-render only the chrome so live iframes and a half-typed input survive polling.
      const typing = document.activeElement && document.activeElement.closest && document.activeElement.closest('#sessions-new');
      if (!typing) sessionsRenderChrome(document.getElementById('sessions-chrome'));
      const empty = document.getElementById('sessions-empty');
      empty.hidden = sessions.length > 0;
      empty.textContent = sessions.length ? '' : 'No sessions yet. Start one with “New session” to run a CLI agent here; everyone on this hive can watch or join it.';
      if (sessions.length && !sessionsSelectedSession()) { empty.hidden = false; empty.textContent = 'No session selected. Pick a tab above, or start one with “New session”.'; }
      const liveIds = {};
      sessions.forEach(function(s) { liveIds[s.id] = true; sessionsEnsurePane(s); });
      Array.prototype.forEach.call(document.querySelectorAll('#sessions-panes .sessions-pane'), function(pane) {
        const id = pane.id.replace('sessions-pane-', '');
        if (!liveIds[id]) { delete _sessionsFrames[id]; pane.remove(); }
      });
      sessionsShowSelected();
      sessionsSyncPreparingPoll(sessions);
    }
    // A pane header with an open ⋯ menu is not re-rendered, so picking an item
    // closes the menu: the header then shows the outcome (a rename, a close).
    function sessionsCloseMenuOnPick(e) {
      const item = e.target && e.target.closest ? e.target.closest('.sessions-pane-header .sessions-menu-items button') : null;
      const menu = item ? item.closest('details') : null;
      if (menu) menu.open = false;
    }
    // Poll faster while any session is preparing, so the tab turns into a
    // terminal (or shows its failure) within seconds of the start finishing,
    // and while the hive is getting a running session's CLI ready.
    function sessionsSyncPreparingPoll(sessions) {
      const want = sessionsHasPreparing(sessions) || sessionsHasStartupPreparing(sessions) || sessionsHasDeleting(sessions);
      if (want && !_sessionsPrepPollOn) { _sessionsPrepPollOn = true; dashboardSetInterval('sessions-preparing-poll', loadSessions, SESSIONS_PREPARING_POLL_MS); }
      if (!want && _sessionsPrepPollOn) { _sessionsPrepPollOn = false; dashboardClearInterval('sessions-preparing-poll'); }
    }
    function sessionsSummary(sessions) {
      const running = (sessions || []).filter(function(s) { return s.status === SESSIONS_STATUS_RUNNING; }).length;
      const preparing = (sessions || []).filter(function(s) { return s.status === SESSIONS_STATUS_PREPARING; }).length;
      const deleting = (sessions || []).filter(function(s) { return s.status === SESSIONS_STATUS_DELETING; }).length;
      return running + ' running · ' + (preparing ? preparing + ' preparing · ' : '') + (deleting ? deleting + ' deleting · ' : '') + (sessions || []).length + ' total';
    }
    function sessionsShowSelected() {
      Array.prototype.forEach.call(document.querySelectorAll('#sessions-panes .sessions-pane'), function(pane) {
        pane.hidden = pane.id !== 'sessions-pane-' + _sessionsSelected;
      });
      const s = sessionsSelectedSession();
      if (!s) { sessionsStopLogPoll(); return; }
      const mode = sessionsPaneMode(_sessionsRole, s, _sessionsFrameFailed[s.id]);
      if (mode === 'preparing' || mode === 'failed' || mode === 'deleting') { sessionsStopLogPoll(); return; }
      if (mode === 'terminal') { sessionsStopLogPoll(); sessionsAttachTerminal(s); } else sessionsStartLogPoll();
    }

    // ── Terminal iframe (lazy, kept alive when hidden) ──
    async function sessionsHandoff(id) {
      if (typeof renewTerminalAssertion === 'function') await renewTerminalAssertion();
      const resp = await fetch('/api/terminal/handoff', { method: 'POST', headers: sessionsHeaders(true), credentials: 'same-origin', cache: 'no-store', body: JSON.stringify({ session: id }) });
      const data = await resp.json().catch(function() { return {}; });
      if (!resp.ok || !data.code) {
        const err = new Error(data.error || ('HTTP ' + resp.status));
        err.status = resp.status;
        throw err;
      }
      return data.code;
    }
    async function sessionsAttachTerminal(s) {
      if (_sessionsFrames[s.id]) return;
      const host = document.querySelector('[data-terminal-host="' + s.id + '"]');
      if (!host) return;
      _sessionsFrames[s.id] = 'pending';
      _sessionsFrameKeyboard[s.id] = !!s.keyboard_mine;
      try {
        const code = await sessionsHandoff(s.id);
        const frame = document.createElement('iframe');
        frame.className = 'sessions-frame';
        frame.title = 'Terminal for session ' + (s.name || s.id);
        frame.setAttribute('allow', 'clipboard-read; clipboard-write');
        frame.src = sessionsTerminalPath(s.id, code);
        host.appendChild(frame);
        _sessionsFrames[s.id] = frame;
        sessionsStartAssertionRenew();
      } catch (e) {
        delete _sessionsFrames[s.id];
        _sessionsFrameFailed[s.id] = true;
        showToast('Could not open the terminal for ' + (s.name || s.id) + ': ' + e.message + '. Showing read-only scrollback instead.', 'error');
        const pane = document.getElementById('sessions-pane-' + s.id);
        if (pane) { pane.remove(); }
        renderSessions();
      }
    }
    function sessionsHasFrames() {
      return Object.keys(_sessionsFrames).some(function(k) { return _sessionsFrames[k] && _sessionsFrames[k] !== 'pending'; });
    }
    function sessionsStartAssertionRenew() {
      if (_sessionsAssertionTimerOn) return;
      _sessionsAssertionTimerOn = true;
      dashboardSetInterval('sessions-assertion', async function() {
        if (!sessionsHasFrames() || !sessionsIsEnabled()) { dashboardClearInterval('sessions-assertion'); _sessionsAssertionTimerOn = false; return; }
        if (typeof renewTerminalAssertion === 'function') await renewTerminalAssertion();
      }, SESSIONS_ASSERTION_RENEW_MS);
    }

    // ── Scrollback view (read role / ended sessions) ──
    async function sessionsRefreshLog() {
      const s = sessionsSelectedSession();
      if (!s || document.hidden) return;
      const el = document.getElementById('sessions-log-' + s.id);
      if (!el) return;
      try {
        const data = await sessionsApi('/' + encodeURIComponent(s.id) + '/log?lines=' + SESSIONS_LOG_LINES, 'GET');
        const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < el.clientHeight;
        el.textContent = (data.lines || []).join('\n') || '(no output yet)';
        if (atBottom) el.scrollTop = el.scrollHeight;
      } catch (e) { el.textContent = 'Could not load scrollback: ' + e.message; }
    }
    // A running session's scrollback as plain, selectable text (#23444): the
    // live terminal selects only what is on screen. A snapshot taken now; the
    // server redacts tokens, as on every pane surface.
    async function sessionsViewText(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x && x.id === id; });
      if (!s) return;
      const name = s.name || s.id;
      let data;
      try {
        data = await sessionsApi('/' + encodeURIComponent(s.id) + '/log?lines=' + SESSIONS_TEXT_VIEW_LINES, 'GET');
      } catch (e) {
        showToast('Could not load the text of session ' + name + ': ' + e.message, 'error');
        return;
      }
      const lines = data.lines || [];
      hiveExportViewer({
        title: 'Session ' + name + ' as text',
        filename: name + '.txt',
        text: lines.join('\n') || '(no output yet)',
        note: 'The last ' + lines.length + ' lines of this session as of now (tokens redacted); it does not follow new output. Select any part, or copy all of it.',
      });
    }
    function sessionsStartLogPoll() {
      sessionsRefreshLog();
      if (_sessionsLogTimerOn) return;
      _sessionsLogTimerOn = true;
      dashboardSetInterval('sessions-log', sessionsRefreshLog, SESSIONS_LOG_POLL_MS);
    }
    function sessionsStopLogPoll() {
      if (!_sessionsLogTimerOn) return;
      _sessionsLogTimerOn = false;
      dashboardClearInterval('sessions-log');
    }

    // ── Actions (data-action handlers) ──
    function sessionsSelect(id) {
      if (!id || id === _sessionsSelected) return;
      sessionsVoiceStop();
      _sessionsSelected = id;
      // Coming back to a tab whose handoff failed tries the terminal again.
      delete _sessionsFrameFailed[id];
      sessionsStoreSet(SESSIONS_SELECTED_KEY, id);
      renderSessions();
      const tab = document.getElementById('sessions-tab-' + id);
      if (tab && document.activeElement && document.activeElement.closest && document.activeElement.closest('#sessions-tabs')) tab.focus({ preventScroll: true });
    }
    // "Retry terminal" in the scrollback note: forget the failed handoff so the
    // pane is rebuilt as a terminal and attaches with a fresh handoff.
    function sessionsRetryTerminal(id) {
      if (!id) return;
      delete _sessionsFrameFailed[id];
      renderSessions();
    }
    function sessionsTabKey(id, ev) {
      if (!ev) return;
      const order = sessionsTabOrder(_sessionsData.sessions, _sessionsCollapsed, _sessionsSelected, _sessionsArchivedOpen);
      const next = sessionsNextTab(order, id, ev.key);
      if (!next) return;
      ev.preventDefault();
      sessionsSelect(next);
      const tab = document.getElementById('sessions-tab-' + next);
      if (tab) tab.focus({ preventScroll: true });
    }
    function sessionsToggleGroup(group) {
      _sessionsCollapsed[group] = !_sessionsCollapsed[group];
      sessionsStoreSet(SESSIONS_COLLAPSED_KEY, JSON.stringify(_sessionsCollapsed));
      renderSessions();
    }
    function sessionsToggleArchived() {
      _sessionsArchivedOpen = !_sessionsArchivedOpen;
      renderSessions();
    }
    // "+ New session" always opens the form (its Cancel closes it), so a
    // second click never looks like the flow did nothing.
    function sessionsOpenNew() {
      _sessionsNewOpen = true;
      renderSessions();
      const name = document.getElementById('sessions-new-name');
      if (name) name.focus({ preventScroll: true });
    }
    function sessionsToggleNew() {
      _sessionsNewOpen = !_sessionsNewOpen;
      renderSessions();
      const name = document.getElementById('sessions-new-name');
      if (name) name.focus({ preventScroll: true });
    }
    async function sessionsCreate() {
      const val = function(id) { const el = document.getElementById(id); return el ? el.value.trim() : ''; };
      const sharedBox = document.getElementById('sessions-new-shared');
      const body = { name: val('sessions-new-name'), group: val('sessions-new-group'), vendor: val('sessions-new-vendor'), output: sessionsPublishKind(val('sessions-new-output')), shared: !!(sharedBox && sharedBox.checked) };
      const repo = val('sessions-new-repo');
      if (repo) body.repo = repo;
      if (!body.name) { showToast('Give the session a name.', 'error'); return; }
      if (!body.vendor) { showToast('Pick a CLI vendor.', 'error'); return; }
      try {
        await sessionsSubmitCreate(body);
        _sessionsNewOpen = false;
        renderSessions();
      } catch (e) { showToast('Could not start the session: ' + e.message, 'error'); }
    }
    // POST the create; the server answers at once with the session in
    // `preparing` (the clone and start run in the background), so it is added
    // to the list right away and selected: its tab shows the progress line
    // until polling sees it running (terminal attaches) or failed.
    async function sessionsSubmitCreate(body) {
      const data = await sessionsApi('', 'POST', body);
      if (body.vendor) sessionsStoreSet(SESSIONS_LAST_VENDOR_KEY, body.vendor);
      if (data.session) {
        _sessionsData.sessions = (_sessionsData.sessions || []).filter(function(x) { return x.id !== data.session.id; });
        _sessionsData.sessions.push(data.session);
        _sessionsSelected = data.session.id;
        sessionsStoreSet(SESSIONS_SELECTED_KEY, data.session.id);
      }
      // renderSessions leaves the toolbar alone while focus is inside the New
      // session form (so typing survives polling); the click that got us here
      // left focus on its button, so drop it or the new tab would wait for
      // the next poll.
      if (document.activeElement && document.activeElement.closest && document.activeElement.closest('#sessions-new') && document.activeElement.blur) document.activeElement.blur();
      renderSessions();
      showToast('Starting session ' + body.name + '…', 'success');
      loadSessions();
      return data.session;
    }
    // sessionsFocus opens the Inception (spek) section on one session's tab:
    // the Inbox calls it after sending items into a session (new or running),
    // with the session view the API answered, so the tab (and its preparing
    // spinner) shows before the next poll.
    function sessionsFocus(session) {
      if (!session || !session.id) return;
      const list = _sessionsData.sessions || [];
      const prev = list.find(function(x) { return x.id === session.id; });
      if (prev) Object.assign(prev, session);
      else if (session.status) _sessionsData.sessions = list.concat([session]);
      _sessionsSelected = session.id;
      sessionsStoreSet(SESSIONS_SELECTED_KEY, session.id);
      if (session.vendor) sessionsStoreSet(SESSIONS_LAST_VENDOR_KEY, session.vendor);
      if (typeof ocNavigate === 'function') ocNavigate('sessions-section');
      renderSessions();
      loadSessions();
    }
    // Retry a failed session: its record is deleted and a new one is created
    // with the same name, group, vendor and sharing.
    async function sessionsRetry(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      const body = { name: s.name || id, group: s.group || '', vendor: s.vendor, output: sessionsPublishKind(s.output), shared: !!s.shared };
      try {
        await sessionsApi('/' + encodeURIComponent(id), 'DELETE');
        delete _sessionsFrames[id];
        _sessionsData.sessions = (_sessionsData.sessions || []).filter(function(x) { return x.id !== id; });
        await sessionsSubmitCreate(body);
      } catch (e) { showToast('Could not retry the session: ' + e.message, 'error'); loadSessions(); }
    }
    // Start again: an ended session with nothing to resume. A fresh session is
    // created with the same name, group, vendor and sharing, after a confirm
    // that names them; the old record (and its scrollback) is kept so the
    // user can still read it.
    async function sessionsRestart(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      if (!await hiveConfirm({ title: 'Start a new session from ' + (s.name || id) + '?', message: sessionsRestartText(s), confirmLabel: 'Start new session' })) return;
      const body = { name: s.name || id, group: s.group || '', vendor: s.vendor, output: sessionsPublishKind(s.output), shared: !!s.shared };
      try { await sessionsSubmitCreate(body); }
      catch (e) { showToast('Could not start the session again: ' + e.message, 'error'); }
    }
    async function sessionsPatch(id, patch, okMsg) {
      try {
        await sessionsApi('/' + encodeURIComponent(id), 'PATCH', patch);
        showToast(okMsg, 'success');
        await loadSessions();
      } catch (e) { showToast('Could not update the session: ' + e.message, 'error'); }
    }
    async function sessionsRename(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      const name = await hivePrompt({ title: 'Rename session', label: 'New name', defaultValue: s.name || '', confirmLabel: 'Rename', validate: function(v) { return v ? true : 'Name cannot be empty.'; } });
      if (name && name !== s.name) sessionsPatch(id, { name: name }, 'Renamed to ' + name + '.');
    }
    async function sessionsRegroup(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      const options = sessionsExistingGroups(_sessionsData.sessions).map(function(g) { return { value: g, label: '' }; });
      const group = await hivePrompt({ title: 'Change group', label: 'Group (leave empty for none)', defaultValue: s.group || '', confirmLabel: 'Move', options: options });
      if (group !== null && group !== undefined && group !== false && group !== (s.group || '')) sessionsPatch(id, { group: group }, group ? 'Moved to ' + group + '.' : 'Removed from its group.');
    }
    // ── Archive ──
    // Archive keeps everything and only moves the pill; the archived tab, if
    // it was the one shown, gives way to another so it really leaves the strip.
    async function sessionsSetArchived(id, archived) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      const name = s.name || id;
      try {
        await sessionsApi('/' + encodeURIComponent(id), 'PATCH', { archived: archived });
        if (archived && _sessionsSelected === id) {
          const rest = sessionsSplitArchived(_sessionsData.sessions).active.filter(function(x) { return x.id !== id; });
          _sessionsSelected = sessionsPickSelected(rest, '');
          sessionsStoreSet(SESSIONS_SELECTED_KEY, _sessionsSelected);
        }
        showToast(archived ? 'Archived ' + name + '; it is listed under Archived.' : 'Moved ' + name + ' back to ' + sessionsGroupLabel(s.group) + '.', 'success');
        await loadSessions();
      } catch (e) { showToast('Could not ' + (archived ? 'archive ' : 'unarchive ') + name + ': ' + e.message, 'error'); }
    }
    function sessionsArchive(id) { return sessionsSetArchived(id, true); }
    function sessionsUnarchive(id) { return sessionsSetArchived(id, false); }
    // ── Close and delete ──
    // DELETE on a running session closes it: the record stays, `ended`. On an
    // ended or failed one it starts the delete. The hive answers 202 at once
    // and removes the files in the background, so the tab shows "Deleting…"
    // (no controls) until a list no longer has the session; a failure brings
    // the tab back as it was with the reason and a retry. 200 with
    // removed=true means nothing was left to remove and the record is gone.
    function sessionsDropLocal(id) {
      delete _sessionsFrames[id];
      delete _sessionsDeleting[id];
      _sessionsData.sessions = (_sessionsData.sessions || []).filter(function(x) { return x.id !== id; });
      if (_sessionsSelected === id) _sessionsSelected = sessionsPickSelected(_sessionsData.sessions, '');
    }
    async function sessionsDelete(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s) return;
      const name = s.name || s.id;
      const closing = s.status === SESSIONS_STATUS_RUNNING;
      try {
        const data = await sessionsApi('/' + encodeURIComponent(id), 'DELETE');
        if (data && data.deleting) {
          _sessionsDeleting[id] = name;
          Object.assign(s, data.session || {}, { status: SESSIONS_STATUS_DELETING, delete_error: '' });
          renderSessions();
          loadSessions();
        } else if (data && data.removed) {
          sessionsDropLocal(id);
          renderSessions();
          showToast('Session ' + name + ' deleted.', 'success');
        } else {
          // Closed: the record stays (ended), so the list is the truth.
          showToast('Session closed.', 'success');
          await loadSessions();
        }
      } catch (e) {
        showToast('Could not ' + (closing ? 'close' : 'delete') + ' ' + name + ': ' + e.message, 'error');
        loadSessions();
      }
    }
    async function sessionsClose(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!s || s.status === SESSIONS_STATUS_DELETING) return;
      const gone = s.status === SESSIONS_STATUS_FAILED || s.status === SESSIONS_STATUS_ENDED;
      const ok = await hiveConfirm(gone
        ? { title: 'Delete this session?', message: 'Deleting "' + (s.name || s.id) + '" removes its record and files; an ended session can no longer be resumed. Work in its workspace is kept on its branch.', confirmLabel: 'Delete session', danger: true }
        : { title: 'Close this session?', message: 'Closing "' + (s.name || s.id) + '" ends the CLI process for everyone attached and discards its scrollback.', confirmLabel: 'Close session', danger: true });
      if (!ok) return;
      await sessionsDelete(id);
    }
    // Retry a delete that failed (the reason is on the pane): no second confirm.
    function sessionsDeleteRetry(id) { return sessionsDelete(id); }
    // Announce the outcome of the deletes this browser started, from a fresh
    // list: gone means deleted, back in another status means it failed.
    function sessionsSettleDeletes(sessions) {
      Object.keys(_sessionsDeleting).forEach(function(id) {
        const name = _sessionsDeleting[id];
        const s = (sessions || []).find(function(x) { return x && x.id === id; });
        if (s && s.status === SESSIONS_STATUS_DELETING) return;
        delete _sessionsDeleting[id];
        if (!s) {
          delete _sessionsFrames[id];
          showToast('Session ' + name + ' deleted.', 'success');
          return;
        }
        showToast('Could not delete ' + name + ': ' + (s.delete_error || 'the hive did not say why') + '.', 'error');
      });
    }
    // ── Resume ──
    async function sessionsResume(id) {
      try {
        const data = await sessionsApi('/' + encodeURIComponent(id) + '/resume', 'POST', {});
        if (data.session) {
          _sessionsData.sessions = (_sessionsData.sessions || []).map(function(x) { return x.id === data.session.id ? data.session : x; });
          renderSessions();
        }
        showToast('Resuming session…', 'success');
        await loadSessions();
      } catch (e) { showToast('Could not resume the session: ' + e.message, 'error'); }
    }

    // ── Publish ──
    // The names the publish dialog offers: the requests the session actually
    // handed over (GET .../publish-requests, #23442), validated like the
    // dialog's own name check so a stray server entry can never be posted.
    function sessionsPublishRequestNames(data) {
      const requests = data && Array.isArray(data.requests) ? data.requests : [];
      return requests.map(function(x) { return String(x || '').trim(); }).filter(function(n) { return sessionsCheckPublishName(n) === true; });
    }
    // The RFC title of each handed-over file, as the hive read it (#23881).
    function sessionsPublishRequestTitles(data) {
      const t = data && data.titles && typeof data.titles === 'object' ? data.titles : {};
      const out = {};
      Object.keys(t).forEach(function(k) { if (typeof t[k] === 'string' && t[k].trim()) out[k] = t[k].trim(); });
      return out;
    }
    // Dialog copy when no .hive/outbound/publish-<name>.json exists yet
    // (#23544): never points the person at creation-time guidance the session
    // may not have received, includes the exact schema and limits, and offers
    // Send hand-off instructions when the session is running.
    function sessionsPublishEmptyDialog(session) {
      const running = !!session && session.status === SESSIONS_STATUS_RUNNING;
      const specHint = '.hive/outbound/publish-<name>.json in its worktree with:\n'
        + SESSIONS_PUBLISH_HANDOVER_SCHEMA + '\n'
        + SESSIONS_PUBLISH_HANDOVER_KIND + '\n'
        + '(' + SESSIONS_PUBLISH_HANDOVER_LIMITS + ')';
      if (!running) {
        return {
          canSend: false,
          title: 'No spec handed over yet',
          message: 'This session has not handed over a spec yet: no .hive/outbound/publish-<name>.json was found.\n\n'
            + 'This session has ended, so hand-off instructions cannot be sent to it until you resume it. '
            + 'Resume the session and open Publish spec… again to send the hand-off instructions, or ask it to write ' + specHint + ' and tell you the <name>.'
        };
      }
      return {
        canSend: true,
        title: 'No spec handed over yet',
        message: 'This session has not handed over a spec yet: no .hive/outbound/publish-<name>.json was found.\n\n'
          + 'Sessions started before publishing was enabled do not have these instructions yet. '
          + 'Click Send hand-off instructions to queue them to the session now, or ask the session to write ' + specHint + ' and tell you the <name>, then open Publish spec… again.',
        confirmLabel: 'Send hand-off instructions',
        cancelLabel: 'Close'
      };
    }
    function sessionsPublishGuidanceQueuedText(name, queued) {
      const pos = Number(queued && queued.position) || 1;
      const where = pos <= 1 ? 'delivered when the prompt is idle' : 'queued at position ' + pos;
      return 'Hand-off instructions sent to ' + name + ' (' + where + '). Open Publish spec… again once it writes the file.';
    }
    async function sessionsPublish(id) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!sessionsCanPublish(_sessionsData, _sessionsRole, _sessionsUser, s)) return;
      let listed;
      try {
        listed = await sessionsApi('/' + encodeURIComponent(id) + '/publish-requests', 'GET');
      } catch (e) { showToast('Could not list this session\'s handed-over specs: ' + e.message, 'error'); return; }
      const requests = sessionsPublishRequestNames(listed);
      if (!requests.length) {
        const empty = sessionsPublishEmptyDialog(s);
        if (!empty.canSend) {
          await hiveAlert(empty.message, empty.title);
          return;
        }
        const send = await hiveConfirm({ title: empty.title, message: empty.message, confirmLabel: empty.confirmLabel, cancelLabel: empty.cancelLabel, danger: false, scrollBody: true });
        if (!send) return;
        try {
          const data = await sessionsApi('/' + encodeURIComponent(id) + '/publish-guidance', 'POST', {});
          if (data && data.queue && typeof sessionsRefreshQueueUI === 'function') {
            s.queue = data.queue;
            sessionsRefreshQueueUI(s);
          }
          showToast(sessionsPublishGuidanceQueuedText(s.name || s.id, data && data.queued), 'success');
        } catch (e) { showToast('Could not send hand-off instructions: ' + e.message, 'error'); }
        return;
      }
      const sessionKind = sessionsPublishKind(s.output);
      const titles = sessionsPublishRequestTitles(listed);
      const previews = listed.previews || {};
      const previewFor = (name) => Object.hasOwn(previews, name) ? previews[name] : null;
      const choices = requests.map(function(n) {
        let label = titles[n] ? titles[n] + ' (' + n + ')' : n;
        const preview = previewFor(n);
        if (preview) {
          const rfcCount = 1 + preview.children;
          const featureCount = preview.tasks > 1 ? 1 + preview.tasks : 1;
          label += ' — RFC: ' + rfcCount + (rfcCount === 1 ? ' issue' : ' issues') + ' now';
          label += preview.children ? '; Feature: not supported with children'
            : '; Feature: ' + featureCount + (featureCount === 1 ? ' issue' : ' issues') + ' now';
        }
        return { value: n, label: label };
      });
      const specLabel = choices.length > 1 ? 'Choose one of ' + choices.length + ' specs.' : 'Spec this session handed over.';
      const answer = await hivePrompt({
        title: 'Publish spec',
        wide: true,
        label: specLabel + ' Titles come from the hand-off files and are read-only. The hive pushes hive-session/' + s.id + ' and files the spec in ' + s.workspace_repo + '. To change the title, edit the issue after publishing, or ask the session to change it in the file and open Publish spec… again.',
        confirmLabel: 'Publish',
        choices: choices,
        select: { label: 'Publish as', value: sessionKind, options: SESSIONS_PUBLISH_KINDS },
        validate: sessionsCheckPublishName,
      });
      if (!answer) return;
      const name = typeof answer === 'string' ? answer : answer.value;
      const kind = (answer && typeof answer === 'object' && answer.select) ? sessionsPublishKind(answer.select) : sessionKind;
      const preview = previewFor(name);
      let immediate;
      if (preview) {
        if (kind === 'feature' && preview.children) {
          await hiveAlert('This handover carries children and can only be published as an RFC.', 'Cannot publish as a feature');
          return;
        }
        immediate = kind === 'rfc' ? 1 + preview.children : (preview.tasks > 1 ? 1 + preview.tasks : 1);
        if (kind === 'rfc' && preview.children && !await hiveConfirm({
          title: 'Publish RFC and child issues now?',
          message: 'This will file ' + immediate + ' issues (the RFC and its child issues) now, before a maintainer approves the RFC. To wait for approval, cancel and ask the session to use a plan instead.',
          confirmLabel: 'Publish now', cancelLabel: 'Cancel', danger: false
        })) return;
      } else if (listed.previews) {
        // The listing could not read this handover. Do not publish it if it
        // becomes readable between listing and the write.
        immediate = 0;
      }
      const body = { name: String(name).trim(), kind: kind };
      if (immediate !== undefined) body.immediate_issues = immediate;
      await sessionsPostPublish(s, body);
    }
    async function sessionsPostPublish(s, body) {
      const id = s.id;
      const kind = body.kind;
      const attempt = sessionsPublishAttemptId();
      try {
        const data = await sessionsApi('/' + encodeURIComponent(id) + '/publish-request', 'POST', { ...body, attempt });
        sessionsPublishShow({ state: 'published', publish: data.publish || {} }, kind, '');
      } catch (e) {
        let outcome;
        if (sessionsPublishDefinitive(e)) {
          const publish = e.data && e.data.publish;
          outcome = { state: sessionsPublishFailedState(publish), publish, error: e.message };
          if (e.status === 409) outcome.workflow_confirmation = e.data && e.data.workflow_confirmation;
        } else {
          outcome = await sessionsPublishResolve(id, attempt, s);
          // With no HTTP status the POST may never have reached the hive's
          // attempt record, so "unknown" proves nothing: say to check the repo.
          if (outcome.state === 'unknown' && !(Number(e && e.status) > 0)) outcome = { state: 'pending' };
        }
        const changes = outcome.workflow_confirmation;
        if (outcome.state === 'failed' && changes && Array.isArray(changes.files) && changes.files.length && changes.commit) {
          if (body.confirm_workflows) {
            showToast('The branch changed while you were reviewing it. Open Publish spec… again to review the changes.', 'error');
            return;
          }
          const approved = await hiveConfirm({
            title: 'Push workflow changes?',
            message: 'Publishing to ' + s.workspace_repo + ' can start a workflow run on hive-session/' + id
              + ' before review. Confirm the changes in commit ' + changes.commit + '.\n\n' + changes.files.join('\n'),
            confirmLabel: 'Push and publish', cancelLabel: 'Cancel', danger: true, scrollBody: true
          });
          // The refusal pushed and filed nothing. Only an explicit approval
          // starts another attempt, with the same spec, kind and issue count.
          if (approved) await sessionsPostPublish(s, { ...body, confirm_workflows: changes });
          return;
        }
        sessionsPublishShow(outcome, kind, e.message, s);
      }
    }
    // A publish keeps running on the hive after its response is lost (a
    // gateway timeout, a dropped connection), so a failed POST is not a
    // failed publish (#23691). Each click sends a fresh attempt id; on a lost
    // response the dashboard reads that attempt's outcome from
    // GET .../publish-attempts/{attempt}. Only a new, explicit confirmation
    // after a definite refusal can start a second attempt.
    const SESSIONS_PUBLISH_RESOLVE_INTERVAL_MS = 5000;
    // Long enough to outlast the hive's own push-and-file bound (10 minutes).
    const SESSIONS_PUBLISH_RESOLVE_TRIES = 132;
    function sessionsPublishAttemptId() {
      const bytes = new Uint8Array(16);
      crypto.getRandomValues(bytes);
      return Array.from(bytes, function(b) { return b.toString(16).padStart(2, '0'); }).join('');
    }
    // An answer the hive itself gave about this publish: a refusal (4xx with
    // its reason) or a failed publish carrying what it filed. Anything else
    // (no status, a gateway's 5xx, the hive's own 5xx refusals) is resolved
    // through the attempt, which tells a refusal ("unknown") from a lost
    // response.
    function sessionsPublishDefinitive(e) {
      const status = Number(e && e.status) || 0;
      if (e && e.data && e.data.publish) return true;
      return status >= 400 && status < 500;
    }
    function sessionsPublishFailedState(pub) {
      return pub && (pub.rfc || pub.push) ? 'partial' : 'failed';
    }
    function sessionsPublishSleep(ms) {
      return new Promise(function(resolve) { setTimeout(resolve, ms); });
    }
    // Polls the attempt until it is no longer running. Returns its record, or
    // {state: 'pending'} when the hive could not say within the wait.
    async function sessionsPublishResolve(id, attempt, s) {
      let told = false;
      for (let i = 0; i < SESSIONS_PUBLISH_RESOLVE_TRIES; i++) {
        try {
          const data = await sessionsApi('/' + encodeURIComponent(id) + '/publish-attempts/' + encodeURIComponent(attempt), 'GET');
          const a = data && data.attempt ? data.attempt : {};
          // The attempt is recorded only once the POST passes its checks, so
          // an "unknown" on the first poll may just mean it has not got there.
          if (a.state && a.state !== 'running' && (i > 0 || a.state !== 'unknown')) return a;
        } catch (e) { /* the hive is still unreachable: keep asking */ }
        if (!told) {
          told = true;
          showToast('The hive\'s answer to this publish was lost, so its outcome is not known yet. Checking the hive for this attempt; do not publish again.', 'info');
        }
        await sessionsPublishSleep(SESSIONS_PUBLISH_RESOLVE_INTERVAL_MS);
      }
      return { state: 'pending' };
    }
    // Shows a publish outcome: published (with the issue link), partial
    // (what was filed and why it stopped), failed or unknown to the hive (the
    // error the POST got), or still pending.
    function sessionsPublishShow(outcome, kind, postError, s) {
      const o = outcome || {};
      const pub = o.publish || {};
      const url = pub.rfc && pub.rfc.url ? String(pub.rfc.url) : '';
      const openLabel = sessionsPublishKind(pub.kind || kind) === 'feature' ? 'Open feature issue' : 'Open RFC';
      const link = url ? { actionLabel: openLabel, onAction: function() { window.open(url, '_blank', 'noopener'); } } : false;
      if (o.state === 'published') {
        showToast(sessionsPublishResultText(pub), 'success', link);
        return;
      }
      if (o.state === 'partial') {
        showToast('Published only part of the spec. ' + sessionsPublishResultText(pub) + ' Then it stopped: ' + (o.error || postError), 'error', link);
        return;
      }
      if (o.state === 'pending') {
        const repo = (s && s.workspace_repo) || 'the session\'s repository';
        showToast('The outcome of this publish is still not known: the hive did not answer. Check ' + repo + ' for the filed issues before publishing again.', 'error');
        return;
      }
      showToast('Could not publish: ' + (o.error || postError), 'error');
    }

    // ── Input bar ──
    const _sessionsInputRevisions = new WeakMap();
    function sessionsInputChanged(el) {
      const bar = el && el.closest ? el.closest('.sessions-input') : null;
      if (!bar) return;
      _sessionsInputRevisions.set(el, (_sessionsInputRevisions.get(el) || 0) + 1);
      const max = Number(_sessionsData.limits && _sessionsData.limits.max_input_bytes) || 0;
      const counter = bar.querySelector('.sessions-input-count');
      if (!counter || !max) return;
      const size = sessionsByteLength(el.value);
      counter.textContent = sessionsFormatBytes(size) + ' / ' + sessionsFormatBytes(max);
      counter.classList.toggle('over', size > max);
    }
    // POST /input answers 202 with {queued: {id, position}, queue}; the text
    // is typed by the server once the CLI prompt is idle.
    async function sessionsPostInput(id, text, submit) {
      const data = await sessionsApi('/' + encodeURIComponent(id) + '/input', 'POST', { text: text, submit: !!submit });
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (s && data.queue) { s.queue = data.queue; sessionsRefreshQueueUI(s); }
      return data;
    }
    async function sessionsSend(submit) {
      const s = sessionsSelectedSession();
      if (!s) return;
      const box = document.getElementById('sessions-input-text-' + s.id);
      if (!box) return;
      const text = box.value;
      const revision = _sessionsInputRevisions.get(box);
      const check = sessionsCheckInput(text, _sessionsData.limits);
      if (!check.ok) { showToast(check.error, 'error'); return; }
      try {
        const data = await sessionsPostInput(s.id, text, String(submit) === '1' || submit === true);
        if (box.value === text && _sessionsInputRevisions.get(box) === revision) {
          box.value = '';
          sessionsInputChanged(box);
        }
        showToast(sessionsQueuedToast(s.name || s.id, data && data.queued), 'success');
      } catch (e) { showToast('Could not send: ' + e.message, 'error'); }
    }
    async function sessionsCancelQueued(id, queueId) {
      try {
        const data = await sessionsApi('/' + encodeURIComponent(id) + '/input/' + encodeURIComponent(queueId), 'DELETE');
        const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
        if (s && data.queue) { s.queue = data.queue; sessionsRefreshQueueUI(s); }
        showToast('Cancelled the queued send.', 'success');
      } catch (e) { showToast('Could not cancel: ' + e.message, 'error'); loadSessions(); }
    }
    // Take or release the keyboard; the list reload re-attaches the iframe in
    // the new mode (sessionsSyncKeyboardFrame).
    async function sessionsKeyboard(id, action) {
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      try {
        await sessionsApi('/' + encodeURIComponent(id) + '/keyboard', 'POST', { action: action });
        showToast(action === SESSIONS_KEYBOARD_RELEASE ? 'Keyboard released.' : 'You have the keyboard' + (s && s.name ? ' for ' + s.name : '') + '.', 'success');
        await loadSessions();
      } catch (e) { showToast('Could not ' + action + ' the keyboard: ' + e.message, 'error'); }
    }
    async function sessionsFilePicked(el) {
      const s = sessionsSelectedSession();
      const file = el && el.files ? el.files[0] : null;
      if (!s || !file) return;
      const check = sessionsCheckUpload(file, _sessionsData.limits);
      if (!check.ok) { showToast(check.error, 'error'); el.value = ''; return; }
      try {
        const form = new FormData();
        form.append('file', file);
        const data = await sessionsApi('/' + encodeURIComponent(s.id) + '/upload', 'POST', form);
        if (!data.path) throw new Error('the server returned no file path');
        await sessionsPostInput(s.id, data.path, false);
        showToast('Uploaded ' + file.name + '; its path is queued to be typed into the session.', 'success');
      } catch (e) { showToast('Could not attach the file: ' + e.message, 'error'); }
      el.value = '';
    }
    // ── Voice notes (browser Web Speech API) ──
    // Click to start, click again (or pause) to stop. Final text lands in the
    // Send textarea for editing; nothing is posted until Send / Send and run.
    function sessionsVoiceSyncButton(id, on) {
      const btn = document.getElementById('sessions-voice-btn-' + id);
      if (!btn) return;
      btn.setAttribute('aria-pressed', on ? 'true' : 'false');
      btn.textContent = on ? SESSIONS_VOICE_STOP_LABEL : SESSIONS_VOICE_LABEL;
      btn.title = on ? SESSIONS_VOICE_STOP_TITLE : SESSIONS_VOICE_TITLE;
    }
    function sessionsVoiceStop() {
      const cur = _sessionsVoice;
      if (!cur) return;
      try { cur.rec.stop(); } catch (e) { /* already stopped */ }
    }
    function sessionsVoiceToggle(id) {
      if (_sessionsVoice) {
        const same = _sessionsVoice.id === id;
        sessionsVoiceStop();
        if (same) return;
      }
      const s = (_sessionsData.sessions || []).find(function(x) { return x.id === id; });
      if (!sessionsCanSend(_sessionsRole, s)) return;
      const Ctor = sessionsVoiceCtor(window);
      if (!Ctor) { showToast(SESSIONS_VOICE_UNSUPPORTED, 'error'); return; }
      const box = document.getElementById('sessions-input-text-' + id);
      if (!box) return;
      const interim = document.getElementById('sessions-voice-interim-' + id);
      const rec = sessionsVoiceRecognizer(Ctor, (typeof navigator !== 'undefined' && navigator.language) || '', {
        onFinal: function(text) {
          box.value = sessionsVoiceJoin(box.value, text);
          sessionsInputChanged(box);
        },
        onInterim: function(text) { if (interim) interim.textContent = text || ''; },
        onError: function(msg) { showToast(msg, 'error'); },
        onEnd: function() {
          if (_sessionsVoice && _sessionsVoice.rec === rec) _sessionsVoice = null;
          sessionsVoiceSyncButton(id, false);
          if (box.isConnected !== false && box.focus) box.focus({ preventScroll: true });
        }
      });
      _sessionsVoice = { id: id, rec: rec };
      try { rec.start(); }
      catch (e) {
        _sessionsVoice = null;
        showToast('Could not start the voice note: ' + e.message, 'error');
        return;
      }
      sessionsStoreSet(SESSIONS_VOICE_NOTICE_KEY, '1');
      sessionsVoiceSyncButton(id, true);
    }
    // Registry slot: features add entries to the input bar's "More" menu.
    function sessionsRegisterInputAction(action) {
      if (!action || !action.id || !action.label || typeof action.run !== 'function') return false;
      if (SESSIONS_INPUT_ACTIONS.some(function(a) { return a.id === action.id; })) return false;
      SESSIONS_INPUT_ACTIONS.push(action);
      if (_sessionsLoaded) renderSessions();
      return true;
    }
    function sessionsInputAction(id) {
      const action = SESSIONS_INPUT_ACTIONS.find(function(a) { return a.id === id; });
      const s = sessionsSelectedSession();
      if (!action || !s) return;
      const box = document.getElementById('sessions-input-text-' + s.id);
      action.run({ session: s, role: _sessionsRole, textarea: box, send: function(text, submit) { return sessionsPostInput(s.id, text, submit); } });
    }
    document.addEventListener('DOMContentLoaded', function() {
      loadSessions();
    });
