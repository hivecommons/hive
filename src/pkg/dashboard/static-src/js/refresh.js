    // ── System resource gauge history for sparklines ──
    // NOTE: these mini-sparklines still read this in-memory array, which resets
    // on reload. The disk/mem/cpu percentages ARE now persisted server-side in
    // the trend history (/api/trend/history, entry.system) alongside the
    // governor/repo/beads trends, so the data survives restarts; wiring these
    // gauge sparklines to that persisted series is a follow-up (kept client-only
    // here to avoid reworking renderSystemGauges in this change).
    const SYS_GAUGE_HISTORY_MAX = 60;
    const _sysGaugeHistory = { disk: [], mem: [], cpu: [] };

    const SYS_GAUGE_NORMAL_MAX = 70;   // below this: muted gray
    const SYS_GAUGE_AMBER_MAX = 85;    // 70-85%: amber warning
    const SYS_GAUGE_ORANGE_MAX = 95;   // 85-95%: orange alert

    const SYS_GAUGE_SPARK_W = 30;      // sparkline width in px
    const SYS_GAUGE_SPARK_H = 8;       // sparkline height in px

    function sysGaugeColor(pct) {
      if (pct < SYS_GAUGE_NORMAL_MAX) return 'var(--muted)'; // muted gray — healthy
      if (pct < SYS_GAUGE_AMBER_MAX) return 'var(--yellow)'; // warning — elevated
      if (pct < SYS_GAUGE_ORANGE_MAX) return 'var(--orange)'; // orange — high
      return 'var(--red)';                                     // red — critical
    }

    function sysGaugeMiniSpark(values, color, name) {
      if (!values || values.length < 2) return '';
      const max = Math.max(...values, 1);
      return renderSparkline(null, values, {
        width: SYS_GAUGE_SPARK_W, height: SYS_GAUGE_SPARK_H, color, min: 0, max,
        strokeWidth: 1, dot: false, wrapper: false, lineAttrs: ' opacity="0.3"',
        title: `${name || 'system'} gauge sparkline · latest ${fmtSparkVal(values[values.length - 1])}%`,
        ariaLabel: `${name || 'system'} gauge sparkline latest ${fmtSparkVal(values[values.length - 1])}%`,
        label: `${name || 'system'} gauge sparkline`, id: `sys-${name || 'gauge'}`,
      });
    }

    function renderSystemGauges(sysRes) {
      if (!sysRes) return;

      // Push to history
      _sysGaugeHistory.disk.push(sysRes.diskPct || 0);
      _sysGaugeHistory.mem.push(sysRes.memPct || 0);
      _sysGaugeHistory.cpu.push(sysRes.cpuPct || 0);
      if (_sysGaugeHistory.disk.length > SYS_GAUGE_HISTORY_MAX) _sysGaugeHistory.disk.shift();
      if (_sysGaugeHistory.mem.length > SYS_GAUGE_HISTORY_MAX) _sysGaugeHistory.mem.shift();
      if (_sysGaugeHistory.cpu.length > SYS_GAUGE_HISTORY_MAX) _sysGaugeHistory.cpu.shift();

      // Disk
      const diskPct = sysRes.diskPct || 0;
      const diskColor = sysGaugeColor(diskPct);
      const diskBar = document.getElementById('sys-bar-disk');
      if (diskBar) {
        diskBar.style.width = diskPct + '%';
        diskBar.style.background = diskColor;
      }
      const diskVal = document.getElementById('sys-val-disk');
      if (diskVal) {
        diskVal.textContent = sysRes.diskTotalGB > 0
          ? `${sysRes.diskUsedGB}/${sysRes.diskTotalGB}`
          : `${diskPct.toFixed(0)}%`;
        diskVal.style.color = diskPct >= SYS_GAUGE_NORMAL_MAX ? diskColor : '';
      }
      const diskRow = document.getElementById('sys-gauge-disk');
      if (diskRow) {
        diskRow.title = sysRes.diskTotalGB > 0
          ? `Disk: ${sysRes.diskUsedGB} GB used of ${sysRes.diskTotalGB} GB (${diskPct.toFixed(0)}%) — /data volume`
          : `Disk: ${diskPct.toFixed(0)}% used`;
      }
      const diskSpark = document.getElementById('sys-spark-disk');
      if (diskSpark) diskSpark.innerHTML = sysGaugeMiniSpark(_sysGaugeHistory.disk, diskColor, 'disk');

      // Memory
      const memPct = sysRes.memPct || 0;
      const memColor = sysGaugeColor(memPct);
      const memBar = document.getElementById('sys-bar-mem');
      if (memBar) {
        memBar.style.width = memPct + '%';
        memBar.style.background = memColor;
      }
      const memVal = document.getElementById('sys-val-mem');
      const MEM_MB_PER_GB = 1024;
      if (memVal) {
        if (sysRes.memTotalMB > MEM_MB_PER_GB) {
          memVal.textContent = `${(sysRes.memUsedMB / MEM_MB_PER_GB).toFixed(1)}/${(sysRes.memTotalMB / MEM_MB_PER_GB).toFixed(1)}`;
        } else if (sysRes.memTotalMB > 0) {
          memVal.textContent = `${Math.round(sysRes.memUsedMB)}/${Math.round(sysRes.memTotalMB)}`;
        } else {
          memVal.textContent = `${memPct.toFixed(0)}%`;
        }
        memVal.style.color = memPct >= SYS_GAUGE_NORMAL_MAX ? memColor : '';
      }
      const memRow = document.getElementById('sys-gauge-mem');
      if (memRow) {
        memRow.title = sysRes.memTotalMB > 0
          ? `Memory: ${Math.round(sysRes.memUsedMB)} MB used of ${Math.round(sysRes.memTotalMB)} MB (${memPct.toFixed(0)}%)`
          : `Memory: ${memPct.toFixed(0)}% used`;
      }
      const memSpark = document.getElementById('sys-spark-mem');
      if (memSpark) memSpark.innerHTML = sysGaugeMiniSpark(_sysGaugeHistory.mem, memColor, 'memory');

      // CPU
      const cpuPct = sysRes.cpuPct || 0;
      const cpuColor = sysGaugeColor(cpuPct);
      const cpuBar = document.getElementById('sys-bar-cpu');
      if (cpuBar) {
        cpuBar.style.width = Math.min(cpuPct, 100) + '%';
        cpuBar.style.background = cpuColor;
      }
      const cpuVal = document.getElementById('sys-val-cpu');
      if (cpuVal) {
        cpuVal.textContent = `${cpuPct.toFixed(0)}%`;
        cpuVal.style.color = cpuPct >= SYS_GAUGE_NORMAL_MAX ? cpuColor : '';
      }
      const cpuRow = document.getElementById('sys-gauge-cpu');
      if (cpuRow) {
        const cpuCores = sysRes.cpuCores || 0;
        cpuRow.title = cpuCores > 0
          ? `CPU: ${cpuPct.toFixed(0)}% average (${cpuCores} cores)`
          : `CPU: ${cpuPct.toFixed(0)}% average`;
      }
      const cpuSpark = document.getElementById('sys-spark-cpu');
      if (cpuSpark) cpuSpark.innerHTML = sysGaugeMiniSpark(_sysGaugeHistory.cpu, cpuColor, 'cpu');
      const debugSection = document.getElementById('debug-section');
      if (debugSection) replaySparklinesIn(debugSection);
    }

    let _hashScrollPending = false;

    // ── Stale-snapshot guard state (#4348) ─────────────────────────────
    // _lastStatusSeq: highest statusSeq applied to the DOM. _statusSeqFloor:
    // snapshots below this were built before a mutation this client has
    // already confirmed (e.g. restart-count / budget-window reset) and must
    // never be rendered. See the guard at the top of render().
    let _lastStatusSeq = 0;
    let _statusSeqFloor = 0;
    let _statusInstance = '';
    // noteStatusMutation raises the floor from a mutation response's
    // minStatusSeq so in-flight pre-mutation polls/SSE frames are discarded.
    function noteStatusMutation(minSeq) {
      const n = Number(minSeq);
      if (Number.isFinite(n) && n > _statusSeqFloor) _statusSeqFloor = n;
    }
    // A snapshot accepted before a mutation can become stale while queued.
    function dashboardStatusCanRender(data) {
      return data.statusSeq == null ||
        (data.statusSeq >= _statusSeqFloor && data.statusSeq >= _lastStatusSeq &&
          (!data.statusInstance || !_statusInstance || data.statusInstance === _statusInstance));
    }

    // ── Warm-up content hold (#27643) ─────────────────────────────────
    // While the hive restarts or warms up, /api/status polls and SSE status
    // frames move past "initializing" (the first eval published) but still
    // carry empty section data: the token collector has not counted a
    // session, the advisory digest has not been read, the run registry is
    // empty until agents run again. Painting those frames collapses every
    // such section at once — the page becomes shorter than the scroll
    // position and the reader is thrown to the top (measured on #27640:
    // 6,875 px to 0 in one frame). The frame itself says when the hive is
    // still starting, so while it does each section keeps its last good
    // render; a genuinely empty list from a ready hive still renders as
    // empty. Each entry's emptiness test mirrors its renderer's own
    // empty-input branch, so the hold fires exactly when the renderer
    // would have collapsed the section.
    const DASHBOARD_STATUS_SECTION_EMPTY = {
      'agents': d => !(d.agents || []).length,
      'repos': d => !(d.repos || []).length,
      'runs': d => !(d.runs || []).length && !((d.runHistory || {}).recent || []).length,
      'tokens': d => !d.tokens || !d.tokens.totals || !d.tokens.totals.sessions,
      'advisory': d => !d.advisoryDigest || !d.advisoryDigest.total_count,
      'hive-advice': d => !d.hiveAdvice || !(d.hiveAdvice.recommendations || []).length,
      'fleet-report': d => !d.fleetReport || (!(d.fleetReport.reports || []).length && !(d.fleetReport.recoveries || []).length),
    };
    const _warmupSectionHadContent = {};
    // A frame is from a hive that is still starting: the pre-first-eval
    // {"status":"initializing"} body, or the post-restart window where the
    // served snapshot is the one this process restored from disk and no
    // fresh enumeration has replaced it yet (restartRefresh,
    // status_builder.go restartRefreshInfo). It clears with the stale badge
    // as soon as the first fresh enumeration publishes, so the hold cannot
    // outlive the warm-up.
    function dashboardFrameStillStarting(data) {
      if (!data) return false;
      if (data.status === 'initializing') return true;
      return data.restartRefresh != null;
    }
    // True when the section must keep its last good render: this frame comes
    // from a starting hive, carries nothing for the section, and an earlier
    // frame did carry something. A non-empty frame records the content and
    // renders as usual; an empty frame from a ready hive renders empty.
    function dashboardWarmupHoldSection(key, data) {
      const isEmpty = (DASHBOARD_STATUS_SECTION_EMPTY[key] || (() => false))(data || {});
      if (!isEmpty) { _warmupSectionHadContent[key] = true; return false; }
      if (!dashboardFrameStillStarting(data)) { _warmupSectionHadContent[key] = false; return false; }
      return _warmupSectionHadContent[key] === true;
    }
    // The same for the sections that read their own endpoint instead of the
    // status frame (Throughput, Cost, the review queue): a hive that has just
    // restarted answers their polls with nothing, then with the part it has
    // read so far. Drawing that emptied the section's box, which threw away
    // the reader's place inside it, and filled it again a poll later
    // (hivecommons/hive#27640, up to 1,430px inside a box). While the hive
    // says it is still starting, an answer that carries nothing, or less
    // than this share of what the section shows, is not drawn.
    const DASHBOARD_WARMUP_POLL_KEEP_RATIO = 0.5;
    const _warmupPollHad = {};
    // Pure: true when an answer of `size` must not replace what `had` drew.
    // size and had count what the answer carries (rows, cards, events); 0 is
    // an empty answer. With nothing on screen there is nothing to keep, and
    // outside the starting window a short or empty answer is the truth.
    function dashboardWarmupKeepPoll(had, size, warming) {
      const have = Math.max(0, Number(had) || 0), next = Math.max(0, Number(size) || 0);
      if (!warming || !have) return false;
      return next < have * DASHBOARD_WARMUP_POLL_KEEP_RATIO;
    }
    // True when the poller named `key` must leave its section as it is.
    // key names what is being shown, the reader's own selection included (a
    // window of hours, a page of the queue): another selection is another
    // list and is always drawn. An answer that is drawn is remembered as
    // what the section shows.
    function dashboardWarmupHoldPoll(key, size) {
      const warming = typeof hiveWarmingUp === 'function' && hiveWarmingUp();
      if (dashboardWarmupKeepPoll(_warmupPollHad[key], size, warming)) return true;
      _warmupPollHad[key] = Math.max(0, Number(size) || 0);
      return false;
    }
    var SCROLL_SETTLE_DELAY_MS = 500;
    var _deferredLoadPromise = null;
    function _afterPaint(callback) {
      _hashScrollPending = true;
      requestAnimationFrame(function() {
        requestAnimationFrame(function() {
          setTimeout(callback, SCROLL_SETTLE_DELAY_MS);
          setTimeout(function() { _hashScrollPending = false; }, SCROLL_SETTLE_DELAY_MS);
        });
      });
    }

    const NAVBAR_CLOCK_TICK_MS = 1000;
    const STATUS_EXPECTED_REFRESH_MS = 30000;
    const STATUS_STALE_AFTER_POLLS = 3;
    const STATUS_STALE_AFTER_MS = STATUS_EXPECTED_REFRESH_MS * STATUS_STALE_AFTER_POLLS;
    // ── SSE idle watchdog ──────────────────────────────────────────────
    // /api/events only carries status frames when the eval cycle publishes
    // (~every STATUS_EXPECTED_REFRESH_MS). A connection that a NAT/proxy idle
    // timeout or a laptop sleep silently dropped never fires EventSource
    // onerror, so without a watchdog the tab paints its last snapshot
    // forever while the "live" dot stays green — one tab shows counts from
    // hours ago while a fresh tab beside it is right. The server now sends a
    // `keepalive` event every SSE_KEEPALIVE_EXPECTED_MS; any frame (status,
    // agent-status, stage-tracker, keepalive) resets the idle clock, and
    // SSE_IDLE_RECONNECT_MS of silence (3 missed status publishes, the same
    // window the "status Xm old" badge uses) reconnects and refetches
    // /api/status so the page converges on the server's truth.
    const SSE_KEEPALIVE_EXPECTED_MS = 20000;
    const SSE_WATCHDOG_TICK_MS = 15000;
    const SSE_IDLE_RECONNECT_MS = STATUS_STALE_AFTER_MS;
    // sse watchdog helpers begin
    // sseStreamIdle: true when the stream has been silent for longer than
    // idleMs. lastFrameAtMs is the newest frame of any kind; openedAtMs is
    // when the current EventSource was created, so a connection that never
    // produced a frame (half-open from the start, or the server never got the
    // request) is also recycled instead of waiting on a frame that will not
    // come. Zero/absent timestamps mean "not connected yet" → not idle.
    function sseStreamIdle(nowMs, lastFrameAtMs, openedAtMs, idleMs) {
      const since = Math.max(Number(lastFrameAtMs) || 0, Number(openedAtMs) || 0);
      if (!since) return false;
      return (nowMs - since) > idleMs;
    }
    // sse watchdog helpers end
    const DASHBOARD_TIMEZONE_STORAGE_KEY = 'hive-dashboard-display-timezone';
    const DASHBOARD_TIMEZONE_BROWSER = 'browser';
    const DASHBOARD_TIMEZONE_SERVER = 'server';
    // Clock format for every dashboard time: '' follows the browser locale
    // (12-hour in en-US), '12' or '24' forces it.
    const DASHBOARD_CLOCK_STORAGE_KEY = 'hive-dashboard-clock-format';
    let _navbarClockTimeZone = '';
    let _dashboardServerTimeZone = '';
    let _lastStatusPayloadAtMs = 0;

    function validDashboardTimeZone(tz) {
      if (!tz || typeof tz !== 'string') return '';
      const cache = validDashboardTimeZone.cache || (validDashboardTimeZone.cache = new Map());
      if (cache.has(tz)) return cache.get(tz);
      try {
        new Intl.DateTimeFormat([], { timeZone: tz }).format(new Date());
        if (cache.size >= 64) cache.clear();
        cache.set(tz, tz);
        return tz;
      } catch (e) {
        return '';
      }
    }

    function browserDashboardTimeZone() {
      // Recheck occasionally so OS timezone changes still reach a long-lived tab.
      const now = Date.now();
      if (browserDashboardTimeZone.expires > now) return browserDashboardTimeZone.value;
      try {
        const tz = (Intl && Intl.DateTimeFormat && Intl.DateTimeFormat().resolvedOptions().timeZone) || '';
        browserDashboardTimeZone.value = tz;
        browserDashboardTimeZone.expires = now + 60000;
        return tz;
      } catch (e) {
        return '';
      }
    }

    function dashboardTimeZonePreference() {
      try { return localStorage.getItem(DASHBOARD_TIMEZONE_STORAGE_KEY) || DASHBOARD_TIMEZONE_BROWSER; } catch (e) { return DASHBOARD_TIMEZONE_BROWSER; }
    }

    function dashboardClockPreference() {
      let v = '';
      try { v = localStorage.getItem(DASHBOARD_CLOCK_STORAGE_KEY) || ''; } catch (e) {}
      return v === '12' || v === '24' ? v : '';
    }

    function selectedDashboardTimeZone() {
      const pref = dashboardTimeZonePreference();
      if (pref === DASHBOARD_TIMEZONE_SERVER) return validDashboardTimeZone(_dashboardServerTimeZone) || browserDashboardTimeZone() || 'UTC';
      if (pref === 'UTC') return 'UTC';
      if (pref && pref !== DASHBOARD_TIMEZONE_BROWSER) return validDashboardTimeZone(pref) || browserDashboardTimeZone() || 'UTC';
      return browserDashboardTimeZone() || 'UTC';
    }

    function dashboardTimeZoneLabel(tz) {
      if (!tz) return 'Browser local';
      if (tz === 'UTC') return 'UTC';
      return tz;
    }

    function supportedDashboardTimeZones() {
      try {
        if (Intl && typeof Intl.supportedValuesOf === 'function') {
          const zones = Intl.supportedValuesOf('timeZone');
          if (Array.isArray(zones) && zones.length) return zones;
        }
      } catch (e) {}
      return ['UTC','America/New_York','America/Chicago','America/Denver','America/Los_Angeles','America/Phoenix','America/Anchorage','Pacific/Honolulu','Europe/London','Europe/Berlin','Asia/Kolkata','Asia/Tokyo','Australia/Sydney'];
    }

    const _dashboardDateFormatters = new Map();
    function dashboardDateFormatter(options) {
      const opts = Object.assign({}, options || {});
      const tz = selectedDashboardTimeZone();
      if (tz) opts.timeZone = tz;
      // A chosen clock format overrides the caller's; h23 rather than
      // hour12:false so midnight reads 00:00, never 24:00.
      const clock = opts.hour ? dashboardClockPreference() : '';
      if (clock) { delete opts.hour12; delete opts.hourCycle; if (clock === '24') opts.hourCycle = 'h23'; else opts.hour12 = true; }
      const key =JSON.stringify(Object.keys(opts).sort().map(k => [k, opts[k]]));
      if (_dashboardDateFormatters.has(key)) return _dashboardDateFormatters.get(key);
      const formatter = new Intl.DateTimeFormat([], opts);
      // Bound memory even when callers supply arbitrary option combinations.
      if (_dashboardDateFormatters.size >= 64) _dashboardDateFormatters.delete(_dashboardDateFormatters.keys().next().value);
      _dashboardDateFormatters.set(key, formatter);
      return formatter;
    }

    function formatDashboardDateTime(value, options, fallback) {
      const d = value instanceof Date ? value : new Date(value);
      if (isNaN(d.getTime())) return fallback !== undefined ? fallback : String(value || '');
      const opts = options || { month:'numeric', day:'numeric', hour:'numeric', minute:'2-digit', hour12:true, timeZoneName:'short' };
      try {
        const fmt = dashboardDateFormatter(opts);
        if (typeof fmt.formatToParts === 'function' && opts.month === 'numeric' && opts.day === 'numeric') {
          const parts = {};
          for (const p of fmt.formatToParts(d)) parts[p.type] = p.value;
          const datePart = parts.month && parts.day ? `${parts.month}/${parts.day}` : '';
          if (opts.hour || opts.minute) {
            const dayPeriod = parts.dayPeriod ? ' ' + parts.dayPeriod : '';
            const zone = parts.timeZoneName ? ' ' + parts.timeZoneName : '';
            return `${datePart} ${parts.hour || ''}:${parts.minute || ''}${dayPeriod}${zone}`.trim();
          }
          if (datePart) return datePart;
        }
        return fmt.format(d);
      } catch (e) { return d.toISOString(); }
    }

    function formatDashboardDate(value, options, fallback) {
      return formatDashboardDateTime(value, options || { month:'numeric', day:'numeric' }, fallback);
    }

    function formatDashboardTime(value, options, fallback) {
      return formatDashboardDateTime(value, options || { hour:'numeric', minute:'2-digit', hour12:true, timeZoneName:'short' }, fallback);
    }

    function formatNumber(value, locale, options) {
      try { return new Intl.NumberFormat(locale || undefined, options || {}).format(value); } catch (e) { return String(value); }
    }

    function updateNavbarClockTimeZone(data) {
      _dashboardServerTimeZone = validDashboardTimeZone(data && (data.timeZone || data.timezone || data.tz)) || '';
      _navbarClockTimeZone = (typeof selectedDashboardTimeZone === 'function')
        ? selectedDashboardTimeZone()
        : (_dashboardServerTimeZone || browserDashboardTimeZone());
    }

    function noteStatusPayloadTimestamp(data) {
      const payloadAt = new Date(data && data.timestamp).getTime();
      _lastStatusPayloadAtMs = Number.isFinite(payloadAt) ? payloadAt : Date.now();
    }

    function formatNavbarClock(now, timeZone) {
      const opts = { month:'numeric', day:'numeric', hour:'numeric', minute:'2-digit', hour12:true, timeZoneName:'short' };
      const fmt = dashboardDateFormatter(Object.assign({}, opts, timeZone ? { timeZone } : {}));
      if (typeof fmt.formatToParts === 'function') {
        const parts = {};
        for (const p of fmt.formatToParts(now)) parts[p.type] = p.value;
        const dayPeriod = parts.dayPeriod ? ' ' + parts.dayPeriod : '';
        return `${parts.month}/${parts.day} ${parts.hour}:${parts.minute}${dayPeriod} ${parts.timeZoneName || ''}`.trim();
      }
      return fmt.format(now);
    }

    function formatStatusPayloadAge(ms) {
      const minutes = Math.max(1, Math.floor(ms / 60000));
      if (minutes < 60) return `${minutes}m`;
      const hours = Math.floor(minutes / 60);
      const rem = minutes % 60;
      return rem ? `${hours}h ${rem}m` : `${hours}h`;
    }

    function formatGovernorNextRun(gov, nowMs = Date.now()) {
      if (!gov || !gov.nextKick) return '—';
      const nextMs = new Date(gov.nextKickAt || '').getTime();
      if (Number.isFinite(nextMs) && nextMs <= nowMs) {
        const overdueMs = nowMs - nextMs;
        if (overdueMs < 60000) return 'due now';
        return `${gov.active ? 'delayed' : 'overdue'} ${formatStatusPayloadAge(overdueMs)}`;
      }
      return formatDashboardDateTime(gov.nextKickAt || gov.nextKick, { month:'numeric', day:'numeric', hour:'numeric', minute:'2-digit', hour12:true, timeZoneName:'short' }, gov.nextKick);
    }

    function setNavbarClockText(text) {
      const ts = document.getElementById('ts');
      if (ts) ts.textContent = text;
      const ocTs = document.getElementById('oc-ts');
      if (ocTs) ocTs.textContent = text;
    }

    function updateStatusStaleness(nowMs) {
      const staleEls = [document.getElementById('status-stale'), document.getElementById('oc-status-stale')].filter(Boolean);
      if (!staleEls.length) return;
      const ageMs = _lastStatusPayloadAtMs ? Math.max(0, nowMs - _lastStatusPayloadAtMs) : 0;
      const stale = ageMs > STATUS_STALE_AFTER_MS;
      const label = stale ? `status ${formatStatusPayloadAge(ageMs)} old` : '';
      for (const el of staleEls) {
        el.hidden = !stale;
        el.textContent = label;
        el.title = stale ? 'The last /api/status payload is stale; live status-dependent values may be behind.' : '';
      }
    }

    function tickNavbarClock(now = new Date()) {
      if (!_navbarClockTimeZone) _navbarClockTimeZone = browserDashboardTimeZone();
      setNavbarClockText(formatNavbarClock(now, _navbarClockTimeZone));
      updateStatusStaleness(now.getTime());
      if (typeof refreshVersionProgressSurfaces === 'function') refreshVersionProgressSurfaces();
    }

    // ── Background-refresh stability (#11032) ──
    // Status pushes repaint every section; these helpers keep the reader on
    // the same content and keep refreshes away from fields being edited.
    function isEditableElement(el) {
      if (!el || el === document.body) return false;
      if (el.isContentEditable) return true;
      return el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT';
    }

    // True when focus sits in a form field inside el, or a field inside el
    // (other than those matching ignoreSelector) differs from its rendered default.
    function sectionHoldsUserInput(el, ignoreSelector) {
      if (!el) return false;
      const active = document.activeElement;
      if (isEditableElement(active) && el.contains(active)) return true;
      const fields = el.querySelectorAll('input, textarea, select');
      for (let i = 0; i < fields.length; i++) {
        const f = fields[i];
        if (ignoreSelector && f.matches(ignoreSelector)) continue;
        if (f.tagName === 'SELECT') {
          for (let j = 0; j < f.options.length; j++) {
            if (f.options[j].selected !== f.options[j].defaultSelected) return true;
          }
        } else if (f.type === 'checkbox' || f.type === 'radio') {
          if (f.checked !== f.defaultChecked) return true;
        } else if (f.type !== 'hidden' && f.value !== f.defaultValue) {
          return true;
        }
      }
      return false;
    }

    // ── Block anchor for sections with no keyed rows ───────────────────
    // A section's top edge cannot see content changing height ABOVE the
    // reader but inside the same section, and native scroll anchoring gives
    // up when its anchor node is replaced by an innerHTML re-render. Measured
    // on a live hive: the evidence card re-rendering with one more line moved
    // the tables under it by 9px for a reader further down the same section.
    // So the anchor also remembers the block under the top of the viewport by
    // where it is in the section (selector + index) and what it says (its
    // text with the digits blanked), and the restore looks it up again.
    // Pure: a block's fingerprint. Numbers change on every refresh, the words
    // around them do not.
    function dashboardBlockPrint(tag, text) {
      return String(tag || '').toLowerCase() + '|' + String(text || '').replace(/\s+/g, ' ').trim().replace(/\d+/g, '#').slice(0, 48);
    }
    // Pure: which of `prints` (the fingerprints of the section's current
    // matches for the selector) is the remembered block: the one at the same
    // index when it still says the same, else the only one that says the
    // same. -1 when it cannot be told apart, which falls back to the section.
    function dashboardBlockResolve(prints, idx, print) {
      const list = Array.isArray(prints) ? prints : [];
      if (list[idx] === print) return idx;
      let found = -1;
      for (let i = 0; i < list.length; i++) {
        if (list[i] !== print) continue;
        if (found >= 0) return -1;
        found = i;
      }
      return found;
    }
    const DASHBOARD_BLOCK_MIN_PX = 24;
    const DASHBOARD_BLOCK_MAX_PX = 900;
    // How far below the navbar to look for the block, nearest first.
    const DASHBOARD_BLOCK_PROBE_PX = [28, 120, 240];
    const DASHBOARD_BLOCK_PROBE_X_PX = 400;
    // fromY (optional) is the viewport y to look down from; the default is
    // the bottom of the navbar. A fixed-size section passes the top of its
    // own box (js/section-size.js).
    function dashboardBlockAnchor(section, fromY) {
      if (!section || typeof document.elementFromPoint !== 'function') return null;
      const bar = document.getElementById('oc-topbar');
      const navBottom = bar ? Math.max(0, bar.getBoundingClientRect().bottom) : 0;
      const from = Number.isFinite(fromY) ? Math.max(fromY, navBottom) : navBottom;
      const sr = section.getBoundingClientRect();
      const x = sr.left + Math.min(sr.width / 2, DASHBOARD_BLOCK_PROBE_X_PX);
      for (let p = 0; p < DASHBOARD_BLOCK_PROBE_PX.length; p++) {
        let el = document.elementFromPoint(x, from + DASHBOARD_BLOCK_PROBE_PX[p]);
        if (!el || !section.contains(el)) continue;
        for (; el && el !== section; el = el.parentElement) {
          const cls = typeof el.className === 'string' ? el.className.trim().split(/\s+/)[0] : '';
          if (!el.id && !cls) continue;
          const r = el.getBoundingClientRect();
          if (r.height < DASHBOARD_BLOCK_MIN_PX || r.height > DASHBOARD_BLOCK_MAX_PX) continue;
          const esc = v => (window.CSS && CSS.escape) ? CSS.escape(v) : String(v).replace(/[^\w-]/g, '\\$&');
          const sel = el.id ? '#' + esc(el.id) : el.tagName.toLowerCase() + '.' + esc(cls);
          const idx = Array.prototype.indexOf.call(section.querySelectorAll(sel), el);
          if (idx < 0) continue;
          return { sel, idx, print: dashboardBlockPrint(el.tagName, el.textContent), top: r.top };
        }
      }
      return null;
    }
    // The remembered block's element now, or null.
    function dashboardBlockFind(section, block) {
      if (!section || !block) return null;
      let list;
      try { list = section.querySelectorAll(block.sel); } catch (e) { return null; }
      const prints = [];
      for (let i = 0; i < list.length; i++) prints.push(dashboardBlockPrint(list[i].tagName, list[i].textContent));
      const at = dashboardBlockResolve(prints, block.idx, block.print);
      return at >= 0 && list[at].getClientRects().length ? list[at] : null;
    }

    // Remember the topmost visible section and the reader's offset within it,
    // so a repaint that resizes content above doesn't move them elsewhere.
    function captureScrollAnchor() {
      const anchor = { el: null, top: 0, scrollY: window.scrollY, cardKey: '', cardTop: 0, rowKey: '', rowTop: 0, block: null, pin: typeof hamViewPinCurrent === 'function' ? hamViewPinCurrent() : null };
      // A sidebar navigation is settling: pin the section the reader asked
      // for, not whichever section above it still peeks out under the
      // sticky navbar — otherwise a repaint that resizes that neighbour
      // drags the target away from the top of the viewport.
      const navEl = typeof _ocNavAnchorEl !== 'undefined' ? _ocNavAnchorEl : null;
      if (navEl && navEl.isConnected && navEl.getClientRects().length) {
        anchor.el = navEl; anchor.top = navEl.getBoundingClientRect().top;
        return anchor;
      }
      if (window.scrollY <= 0) return anchor;
      const sections = document.querySelectorAll('[data-dashboard-section]');
      for (let i = 0; i < sections.length; i++) {
        const el = sections[i];
        if (!el.getClientRects().length) continue;
        const rect = el.getBoundingClientRect();
        if (rect.bottom > 0) { anchor.el = el; anchor.top = rect.top; break; }
      }
      // A section's top is too coarse once the reader has scrolled INTO it:
      // the agents grid is several rows of cards whose terminal tails grow
      // with every refresh, so rows above the viewport change height while
      // the section's top edge stays put. Anchor on the first card still in
      // view instead, by key — the node may be rebuilt by the render.
      if (anchor.el && anchor.top < 0) {
        const cards = anchor.el.querySelectorAll('.agent-card[data-agent]');
        for (let i = 0; i < cards.length; i++) {
          const rect = cards[i].getBoundingClientRect();
          if (rect.bottom > 0 && rect.height > 0) { anchor.cardKey = cards[i].getAttribute('data-agent'); anchor.cardTop = rect.top; break; }
        }
      }
      // The Activity Monitor is a single tall section whose own top edge is
      // far above the viewport while the reader is inside the list, so a
      // section-level anchor cannot see rows inserted or removed above them:
      // native scroll anchoring corrects the shift and this anchor then
      // reverses it, moving the reader on every refresh. Anchor on the first
      // visible keyed row instead; the row is kept across the keyed reconcile
      // (stageTrackerReconcile) whenever it is still in the payload.
      if (anchor.el && anchor.top < 0 && !anchor.cardKey) {
        const rows = anchor.el.querySelectorAll('.ham-row[data-ham-key]');
        for (let i = 0; i < rows.length; i++) {
          const rect = rows[i].getBoundingClientRect();
          if (rect.bottom > 0 && rect.height > 0) { anchor.rowKey = rows[i].getAttribute('data-ham-key'); anchor.rowTop = rect.top; break; }
        }
      }
      // Any other section the reader is inside: the block under the top of
      // the viewport (dashboardBlockAnchor above).
      if (anchor.el && anchor.top < 0 && !anchor.cardKey && !anchor.rowKey && typeof dashboardBlockAnchor === 'function') anchor.block = dashboardBlockAnchor(anchor.el);
      return anchor;
    }

    function restoreScrollAnchor(anchor) {
      // A reload place is being put back (tracker-reload-place.js): it holds
      // the window where the reader was until the page is populated or they
      // scroll, so an anchor captured before it moved the window only fights
      // it.
      if (typeof hamReloadPlacePending === 'function' && hamReloadPlacePending()) return;
      // A sidebar or agent navigation is settling: ocSettleScroll owns the
      // scroll until its window ends, recomputing the target's document Y on
      // every frame. An anchor captured before the click measures the
      // in-flight scroll as drift, so applying it yanks the reader backwards;
      // on Safari, which has no native scroll anchoring to mask the move, that
      // is the visible "dashboard jumps upward" on an agent click. Chrome hides
      // it behind native anchoring, which is why it reads as Safari-only.
      // Row anchoring (#24050) is unaffected: an in-section refresh never holds
      // a navigation, so it still restores against the keyed row below.
      if (typeof ocScrollSettleActive === 'function' && ocScrollSettleActive()) return;
      // A reload is still on its way back to the stored place (js/page-place.js).
      if (typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding()) return;
      // Fixed-size sections (js/section-size.js): what moves inside a section
      // is put back by scrolling that section (the view pin for the tracker,
      // the section's own block anchor for the rest), and the window is only
      // scrolled when the section's box itself moved, which is all that can
      // still move it: a notice appearing above the sections.
      if (typeof sectionSizeOn === 'function' && sectionSizeOn()) {
        if (typeof hamViewPinActive === 'function' && hamViewPinActive()) hamViewPinApply();
        if (anchor.el && anchor.el.isConnected && anchor.el.getClientRects().length) {
          if (typeof sectionAnchorApply === 'function') sectionAnchorApply(anchor.el);
          const delta = anchor.el.getBoundingClientRect().top - anchor.top;
          if (Math.abs(delta) >= 1) window.scrollBy(0, delta);
          // The section's box did not move, but the window did: a full
          // re-render can reset the position by itself (WebKit does; Chromium
          // keeps it), and with the anchor's own box in place there was no
          // drift to correct — a render-time restore that only corrects
          // drift leaves the reader at the top (hivecommons/hive#27798).
          // A scroll the render asked for on the reader's behalf (a deep
          // link's focus, js/section-size.js sectionScrollIntended) is not
          // the browser dropping the position: it stands.
          else if (Math.abs(window.scrollY - anchor.scrollY) >= 1 &&
            !(typeof sectionScrollIntendedActive === 'function' && sectionScrollIntendedActive())) window.scrollTo(0, anchor.scrollY);
        } else if (Math.abs(window.scrollY - anchor.scrollY) >= 1) {
          window.scrollTo(0, anchor.scrollY);
        }
        return;
      }
      // A tracker row is on screen: the view pin (tracker-view-pin.js) is the
      // one owner of the scroll position. It holds the row against its own
      // remembered target, so applying this anchor too would count the same
      // shift twice. It is told where the window was when this anchor was
      // captured: the re-render in between can leave the window somewhere
      // else (WebKit resets it to 0), and that is not the viewer scrolling.
      if (typeof hamViewPinSince === 'function') hamViewPinSince(anchor);
      if (typeof hamViewPinActive === 'function' && hamViewPinActive()) { hamViewPinApply(); return; }
      if (anchor.rowKey && anchor.el && anchor.el.isConnected) {
        const safeKey = (window.CSS && CSS.escape) ? CSS.escape(anchor.rowKey) : String(anchor.rowKey).replace(/["\\]/g, '\\$&');
        const row = anchor.el.querySelector(`.ham-row[data-ham-key="${safeKey}"]`);
        if (row && row.getClientRects().length) {
          const delta = row.getBoundingClientRect().top - anchor.rowTop;
          if (delta) window.scrollBy(0, delta);
          return;
        }
      }
      if (anchor.cardKey && anchor.el && anchor.el.isConnected) {
        const safeKey = (window.CSS && CSS.escape) ? CSS.escape(anchor.cardKey) : String(anchor.cardKey).replace(/["\\]/g, '\\$&');
        const card = anchor.el.querySelector(`.agent-card[data-agent="${safeKey}"]`);
        if (card && card.getClientRects().length) {
          const delta = card.getBoundingClientRect().top - anchor.cardTop;
          if (delta) window.scrollBy(0, delta);
          return;
        }
      }
      if (anchor.block && anchor.el && anchor.el.isConnected && typeof dashboardBlockFind === 'function') {
        const block = dashboardBlockFind(anchor.el, anchor.block);
        if (block) {
          const delta = block.getBoundingClientRect().top - anchor.block.top;
          if (delta) window.scrollBy(0, delta);
          return;
        }
      }
      if (anchor.el && anchor.el.isConnected && anchor.el.getClientRects().length) {
        const delta = anchor.el.getBoundingClientRect().top - anchor.top;
        if (delta) window.scrollBy(0, delta);
        return;
      }
      window.scrollTo(0, anchor.scrollY);
    }

    // Keep the current pack's declared requirements visible, including after a
    // reload or a settings change made by another operator.
    let acmmChecklistLevel = 0;
    let acmmChecklistSequence = 0;
    let acmmChecklistDenied = false;
    async function refreshACMMChecklist(level) {
      const el = document.getElementById('acmm-preflight-checklist');
      const overview = document.getElementById('overview-section');
      if (!el || !overview || !overview.getClientRects().length || document.hidden ||
          window._hiveRole !== 'owner' || acmmChecklistDenied ||
          !Number.isInteger(level) || level < 1 || level > 6) return;
      const sequence = ++acmmChecklistSequence;
      try {
        const response = await fetch(`/api/packs/${level}/preflight`);
        if (sequence !== acmmChecklistSequence || level !== acmmChecklistLevel) return;
        if (response.status === 403) {
          acmmChecklistDenied = true;
          dashboardClearInterval('acmm-checklist');
          el.hidden = true;
          el.innerHTML = '';
          return;
        }
        if (!response.ok) return;
        const data = await response.json();
        if (sequence !== acmmChecklistSequence || level !== acmmChecklistLevel) return;
        const items = Array.isArray(data.unmet) ? data.unmet : [];
        if (data.ready !== true && items.length) {
          el.innerHTML = `<div class="overview-card acmm-setup-checklist"><strong>ACMM L${level} setup checklist</strong><ul>${items.map(item => {
            const anchor = typeof item.anchor === 'string' && (item.anchor.startsWith('#config/governor/') || item.anchor.startsWith('#settings/')) ? item.anchor : '';
            const link = anchor ? `<a href="${esc(anchor)}">${esc(item.settings || 'Open Settings')}</a>` : esc(item.settings || '');
            return `<li>${esc(item.reason || '')} ${link}</li>`;
          }).join('')}</ul></div>`;
          el.hidden = false;
        } else if (data.ready === true) {
          el.hidden = true;
          el.innerHTML = '';
        }
      } catch (_) {
        // Retain the last known checklist on a transient network failure.
      }
    }

    function updateACMMChecklist(level) {
      const changed = level !== acmmChecklistLevel;
      if (changed || window._hiveRole !== 'owner') {
        acmmChecklistLevel = level;
        ++acmmChecklistSequence;
        const el = document.getElementById('acmm-preflight-checklist');
        if (el) { el.hidden = true; el.innerHTML = ''; }
      }
      if (window._hiveRole !== 'owner' || acmmChecklistDenied ||
          !Number.isInteger(level) || level < 1 || level > 6) {
        dashboardClearInterval('acmm-checklist');
        return;
      }
      if (changed || !DASHBOARD_INTERVALS['acmm-checklist']) refreshACMMChecklist(level);
      if (!DASHBOARD_INTERVALS['acmm-checklist']) {
        dashboardSetInterval('acmm-checklist', () => refreshACMMChecklist(acmmChecklistLevel), 5000);
      }
    }
    (window._hiveRoleListeners = window._hiveRoleListeners || []).push(() => {
      acmmChecklistDenied = false;
      updateACMMChecklist(acmmChecklistLevel);
    });

    // ── Hive restarting or still starting ─────────────────────────────
    // The frame says when the hive is still starting
    // (dashboardFrameStillStarting above, #27643): /api/status answers
    // {"status":"initializing"} until its first evaluation, and then carries
    // restartRefresh for as long as it serves the snapshot it restored from
    // disk. That is remembered here between frames, with a dropped event
    // stream, for what is not drawn from a status frame: the tracker's own
    // poll (tracker-filter-fetch.js), the reload place (page-place.js) and
    // the connection chip (hivecommons/hive#27640).
    let _hiveInitializing = false;
    let _hiveStreamDown = false;
    // Pure: true while the hive is restarting or has not caught up yet.
    function hiveWarmingState(initializing, streamDown, status) {
      return !!initializing || !!streamDown || dashboardFrameStillStarting(status);
    }
    // Pure: a status frame carries its timestamp and sequence; anything
    // without either, and without the lists every frame has, is not one.
    function dashboardLooksLikeStatus(data) {
      return !!data && typeof data === 'object' && (data.timestamp != null || data.statusSeq != null || Array.isArray(data.agents) || Array.isArray(data.repos));
    }
    function hiveWarmingUp() { return hiveWarmingState(_hiveInitializing, _hiveStreamDown, window._lastStatus); }
    function hiveNoteStream(down) {
      if (_hiveStreamDown === !!down) return;
      _hiveStreamDown = !!down;
      // A stream that dropped may be a hive going down: what state it comes
      // back in is not known until it sends a status frame (render clears it).
      if (down) _hiveInitializing = true;
      hiveWarmingPaint();
    }
    // The connection chip says what the reader is looking at.
    function hiveWarmingPaint() {
      const conn = document.getElementById('conn');
      if (!conn || _hiveStreamDown) return;
      const starting = hiveWarmingUp();
      const want = starting ? 'hive is starting' : 'live';
      if (conn.getAttribute('data-conn-state') === want) return;
      conn.setAttribute('data-conn-state', want);
      conn.className = 'connection live';
      conn.innerHTML = '<span class="dot-live">●</span> ' + want;
      conn.title = starting ? 'The hive restarted and is still loading its data. The dashboard keeps showing what it had until the hive has caught up.' : '';
    }

    function render(data) {
      if (data && data.status === 'initializing') { _hiveInitializing = true; hiveWarmingPaint(); }
      if (!data || data.error || data.status === 'initializing') return;
      // Not a status frame at all (an empty body from a gateway or a hive
      // that is half up): drawing it would empty every section.
      if (!dashboardLooksLikeStatus(data)) return;
      _hiveInitializing = false;
      // ── Stale-snapshot guard (#4348) ──────────────────────────────────
      // Status payloads arrive from several racing sources (SSE pushes,
      // periodic refetches, post-action refreshStatus calls). Two drops:
      //  1. out-of-order: a response older than the newest one already
      //     rendered must not repaint the page backwards;
      //  2. pre-mutation: after a reset button confirms success, snapshots
      //     built before that mutation (statusSeq below the server-supplied
      //     minStatusSeq floor) would revert the optimistic 0 — discard them
      //     until a post-mutation snapshot arrives.
      // Payloads without statusSeq (older spoke server) apply as before.
      if (data.statusSeq != null) {
        if (data.statusInstance && data.statusInstance !== _statusInstance) {
          // New server process: seqs restarted at 1 — reset the guard so a
          // spoke restart doesn't freeze the page on pre-restart state.
          _statusInstance = data.statusInstance;
          _lastStatusSeq = 0;
          _statusSeqFloor = 0;
        }
        if (data.statusSeq < _statusSeqFloor || data.statusSeq < _lastStatusSeq) return;
        _lastStatusSeq = data.statusSeq;
      }
      if (typeof data.matrixEnabled === 'boolean') {
        const codeActivityTab = document.getElementById('oc-matrix-tab');
        if (codeActivityTab) codeActivityTab.hidden = !data.matrixEnabled;
      }
      if (document.body.style.opacity === '0') document.body.style.opacity = '1';
      const scrollAnchor = captureScrollAnchor();
      updateNavbarClockTimeZone(data);
      noteStatusPayloadTimestamp(data);
      noteAgentNowUpdate(data && data.timestamp);
      tickNavbarClock();
      currentAgentMetrics = data.agentMetrics || {};
      window._healthData = data.health || {};
      window._tokensByAgent = (data.tokens || {}).byAgent || {};
      window._lastAgents = data.agents || [];
      // A full-status render (page load, /api/status poll, the initial SSE
      // frame, or a full status publish) carries the server-stamped Clanker
      // runs, so the sidebar self-heals here even while the fast agent-status
      // stream is quiet. Both lists default to empty: an older spoke that
      // does not send them must clear stale rows, not keep them.
      window._lastDoctors = data.doctors || [];
      window._lastClankerAgents = data.clankerAgents || [];
      window._lastClankerTaskAgents = data.clankerTaskAgents || [];
      window._lastUnregisteredClankerRoles = data.unregisteredClankerRoles || [];
      window._lastClankerRoleCadences = data.clankerRoleCadences || [];
      window._configuredAgents = data.configuredAgents || [];
      window._lastRuns = dashboardRunsFromStatus(data);
      const prevWorkers = window._lastStatus && typeof stageTrackerWorkers === 'function' ? JSON.stringify(stageTrackerWorkers(window._lastStatus)) : '';
      window._lastStatus = data;
      applyDashboardFeatureVisibility();
      hiveWarmingPaint();
      // Getting-started gate and experience layer ride every status frame, so
      // a step finishing opens the dashboard without a reload and an ACMM
      // change re-resolves sections on the same tick.
      if (typeof hiveApplyOnboardingGate === 'function') hiveApplyOnboardingGate(data.onboarding);
      if (typeof hiveApplyExperienceLayer === 'function') hiveApplyExperienceLayer(data);
      // The tracker's hop cue reads which agent is on which item from this
      // payload; redraw the rows when that set changes (no extra fetch).
      if (typeof stageTrackerWorkers === 'function' && JSON.stringify(stageTrackerWorkers(data)) !== prevWorkers && typeof renderStageTracker === 'function') {
        dashboardRenderSection('tracker-workers', ['activity-monitor-section'], () => renderStageTracker());
      }
      if (typeof refreshThroughputSLA === 'function') refreshThroughputSLA();
      if (window._acmmOverride) {
        if (data.acmmLevel === window._acmmOverride.level) {
          window._acmmOverride = null;
        } else {
          window._lastStatus.acmmLevel = window._acmmOverride.level;
          window._lastStatus.acmmLevelConfigured = true;
          window._lastStatus.acmmPackAgents = window._acmmOverride.packAgents;
        }
      }
      updateACMMChecklist(Number(window._lastStatus.acmmLevel) || 0);
      window._lastBudget = data.budget || {};
      // Keep the fleet-breaker toggle in sync with server truth on every status
      // refresh (another operator may have engaged it, or a restart restored it).
      if (typeof refreshFleetBreakerState === 'function') refreshFleetBreakerState();
      updateInferenceModelsFromSSE(data.inferenceBackends);
      if (data.agents) injectAgentStyles(data.agents);
      // Display the Hive ID in header badges
      const hiveId = data.hiveId || '';
      const hiveIdBadge = document.getElementById('hive-id-badge');
      if (hiveIdBadge) hiveIdBadge.textContent = hiveId;
      const ocHiveId = document.getElementById('oc-hive-id');
      if (ocHiveId) ocHiveId.textContent = hiveId;
      if (typeof stageTrackerPopoutSyncTitle === 'function') stageTrackerPopoutSyncTitle(hiveId);
      // Update Light health badge with hover detail
      renderNavbarHealthBadge(document.getElementById('oc-health'), data);
      renderProviderStrip(document.getElementById('oc-providers'), data.providers);
      renderSettingsSkillsWarning(document.getElementById('oc-settings-skills-warn'), (data.platform || {}).skills);
      if (typeof subscriptionGaugeRefresh === 'function') subscriptionGaugeRefresh();
      if (typeof accountIdentityRefresh === 'function') accountIdentityRefresh();
      renderGhRateLimits(data.ghRateLimits || {});
      renderGitHubAppBanner(data);
      renderRepoTargetBanner(data);
      renderPRGateBanner(data);
      renderClankerRequestedBanner(data);
      renderGitHubReachabilityBanner(data);
      renderOnboardingGuideChip(data);
      renderIssuesDisabledBanner(data);
      renderCodeScanningBanner(data);
      refreshWelcomeAutoChecks(data);
      renderHubBanner(data.hubBanner);
      maybePlanningIntro(data);
      renderSystemAlerts(data.systemAlerts || []);
      if (!_dropdownOpen && !_configModalOpen) {
        applyPinOverrides(data.agents || []);
        if (!dashboardWarmupHoldSection('agents', data)) dashboardRenderSection('agents', ['agents-section', 'agent-activity-section'], () => {
          if (!_dropdownOpen && !_configModalOpen) renderAgents(data.agents || []);
        }, data);
        dashboardRenderSection('governor', ['governor'], () => {
          if (!_dropdownOpen && !_configModalOpen) renderGovernor(data.governor || {}, data.cadenceMatrix || [], data);
        }, data);
        // Keep the focused agent detail in sync with fresh payloads — its
        // fast path only rebuilds when the config fingerprint changes.
        if (_ocSelectedAgent) ocRenderAgentDetail();
      }
      if (!dashboardWarmupHoldSection('tokens', data)) dashboardRenderSection('tokens', ['token-panel'], () => renderTokens(data.tokens || {}), data);
      if (!dashboardWarmupHoldSection('advisory', data)) dashboardRenderSection('advisory', ['advisory-section'], () => renderAdvisoryDigest(data.advisoryDigest || null), data);
      if (!dashboardWarmupHoldSection('repos', data)) dashboardRenderSection('repos', ['repos-section', 'overview-section'], () => renderRepos(data.repos || []), data);
      if (!dashboardWarmupHoldSection('runs', data)) dashboardRenderSection('runs', ['runs-section'], () => renderRuns(dashboardRunsFromStatus(data)), data);
      dashboardRenderSection('swarm', ['repos-section'], () => renderSwarm(data.swarm || {}), data);
      var reposBadge = document.getElementById('repos-sidebar-badge');
      if (reposBadge) setSidebarCountBadge(reposBadge, (data.repos || []).length, (data.repos || []).length + ' repositories');
      renderPlatform(data.platform || null);
      if (!dashboardWarmupHoldSection('hive-advice', data)) dashboardRenderSection('hive-advice', ['advisory-section'], () => renderHiveAdvice(data.hiveAdvice || null), data);
      if (!dashboardWarmupHoldSection('fleet-report', data)) dashboardRenderSection('fleet-report', ['advisory-section'], () => renderFleetReport(data.fleetReport || null), data);
      dashboardRenderSection('system-gauges', ['debug-section'], () => renderSystemGauges(data.systemResources || null), data);
      ocUpdateSidebarAgents();
      dashboardRenderSection('debug', ['debug-section'], () => renderDebugSection(), data);
      dashboardRenderSection('faq', ['faq-section'], () => renderFAQ(), data);
      dashboardRenderSection('inbox', ['inbox-section'], () => renderInbox(), data);
      initializeDashboardSectionCards();
      // Restore persisted collapsed state for all collapsible sections
      const COLLAPSIBLE_SECTION_IDS = [
        'advisory-section', 'hive-advice-section', 'acmm-reco-section', 'lifecycle-section', 'pr-throughput-section',
        'runs-section', 'overview-section', 'governor', 'token-panel', 'cost-panel', 'repos-section', 'acmm-eval-section',
        'advisory-section', 'advisory-digest-section', 'hive-advice-section', 'acmm-reco-section', 'lifecycle-section', 'pr-throughput-section',
        'overview-section', 'governor', 'token-panel', 'cost-panel', 'repos-section', 'acmm-eval-section',
        'fleet-report-section', 'audit-section', 'review-queue-section', 'nous-section', 'sessions-section',
        'knowledge-section', 'search-section', 'inbox-section', 'contributors-section', 'debug-section', 'logs-section',
        'activity-monitor-section', 'agents-section', 'agent-activity-section', 'faq-section'
      ];
      dashboardRememberAcmmLevel(data.acmmLevel || 0);
      COLLAPSIBLE_SECTION_IDS.forEach(applySectionCollapse);
      refreshDashboardSectionSummaries(data);
      // Update compact-all button text
      const compactBtn = document.getElementById('agents-compact-all-btn');
      if (compactBtn) compactBtn.textContent = localStorage.getItem(ALL_AGENTS_COMPACT_KEY) === '1' ? '⊞ Expand All' : '⊟ Compact All';
      updateACMMBadge(data.acmmLevel || 0, data.acmmPackAgents || null);
      if (!_ocViewRestored) {
        _ocViewRestored = true;
        if (_ocSelectedAgent) {
          const restoreName = _ocSelectedAgent;
          ocRenderAgentDetail(); ocUpdateFocusedState(); ocStartPanePoll();
          _afterPaint(function() {
            const detail = document.getElementById('oc-agent-detail');
            if (detail) {
              detail.classList.add('active');
              // Instant behavior (no animation on load), but still routed
              // through the settle loop: first-load layout shifts the most
              // (deferred sections, images, async fetches all land late).
              // With fixed-size sections page-place.js keeps the place.
              if (typeof dashboardPlaceOwns === 'function' && dashboardPlaceOwns()) return;
              if (typeof hamReloadPlaceOwns !== 'function' || !hamReloadPlaceOwns()) ocScrollToAgentDetail('instant');
            }
          });
        } else {
          // A reload that returns to the reader's place keeps that place
          // (page-place.js with fixed-size sections, tracker-reload-place.js
          // without): the section they were in is only made
          // active, and it wins over the section in the address, which is
          // the last section clicked in the sidebar, not where they were.
          const savedSection = (typeof hamReloadPlaceSection === 'function' && hamReloadPlaceSection()) || _ocSectionFromHash();
          if (typeof dashboardPlaceOwns === 'function' && dashboardPlaceOwns()) {
            // Fixed-size sections: page-place.js holds the place, and the
            // section it is anchored on is the one to make active.
            const placedSection = dashboardPlaceSection() || savedSection;
            if (placedSection) _afterPaint(function() { ocNavigate(placedSection, true); });
          } else if (savedSection) {
            _afterPaint(function() { ocNavigate(savedSection, typeof hamReloadPlaceOwns === 'function' && hamReloadPlaceOwns()); });
          }
        }
      } else if (_ocSelectedAgent) {
        ocRenderAgentDetail(); ocUpdateFocusedState(); ocStartPanePoll();
        if (!_hashScrollPending) restoreScrollAnchor(scrollAnchor);
      } else {
        if (!_hashScrollPending) restoreScrollAnchor(scrollAnchor);
      }
    }
