    // agent scale helpers begin
    // ── How an agent's scale moved over the last 24 hours ──────────────────
    // A small step chart on each ClankeR row of "All agents", between the
    // contributor id and the "×N" count: the line is how many workers the
    // agent had, the shade under it how many were busy.
    //
    // The row's markup carries only an empty box of fixed width, the same
    // string on every render, so a new history never makes the menu rebuild
    // a row. agentScalePaint fills the boxes that are on the page, and
    // touches one only when its own chart changed.
    //
    // The history is GET /api/clankers/scale-history (pkg/dashboard/
    // collect/agent_scale.go): five-minute buckets, -1 where the hive recorded nothing.
    // The last bucket always shows the roster's live count, so the line ends
    // at the number printed beside it.
    const AGENT_SCALE_URL = '/api/clankers/scale-history';
    const AGENT_SCALE_POLL_MS = 60000;
    const AGENT_SCALE_WIDTH = 72;
    const AGENT_SCALE_HEIGHT = 14;
    const AGENT_SCALE_HTTP_NOT_FOUND = 404;
    // When the menu is narrow the parts of the line give way in this order:
    // the chart shrinks to AGENT_SCALE_MIN_WIDTH, the contributor id is cut
    // with an ellipsis (the person's heading above and the row's hover still
    // say it), the chart goes, and only then does the agent's name wrap.
    const AGENT_SCALE_MIN_WIDTH = 40;
    const AGENT_SCALE_GAPS = 8;
    // A letter of a name is narrower than the digit CSS counts ch in.
    const AGENT_SCALE_NAME_CH = 0.8;
    const AGENT_SCALE_STYLE_ID = 'oc-scale-style';
    // --oc-scale-name is the length of the agent's name. The box insists on
    // its least width only where the line has room for that and the name: the
    // factor turns "room or not" into the whole width or nothing. A chart
    // that is left with less than its own least width wraps out of the
    // clipped box (the one-pixel ::before is the line it wraps from).
    // The rules travel with the script because the served page is at its size
    // cap (#23619).
    const AGENT_SCALE_CSS = [
      '.oc-nav-headline { display: flex; align-items: center; gap: var(--sp-1); flex: 1; min-width: 0; }',
      '.oc-nav-headline > .oc-nav-text { display: flex; align-items: baseline; flex: 1 1 auto; }',
      '.oc-nav-headline .oc-clanker-owner { flex: 0 99999 auto; min-width: 0; margin-left: var(--sp-1); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }',
      '.oc-scale-spark { --chart-1: var(--status-ok); --chart-fill-opacity: 0.45; --chart-stroke-w: 1;' +
        ' display: flex; flex-wrap: wrap; flex: 0 99999 ' + AGENT_SCALE_WIDTH + 'px;' +
        ' min-width: min(' + AGENT_SCALE_MIN_WIDTH + 'px, max(0px, calc((100% - ' + (AGENT_SCALE_MIN_WIDTH + AGENT_SCALE_GAPS) + 'px - var(--oc-scale-name, 0ch)) * 99)));' +
        ' height: ' + AGENT_SCALE_HEIGHT + 'px; overflow: hidden; }',
      ".oc-scale-spark::before { content: ''; flex: 0 0 1px; height: 100%; }",
      '.oc-scale-spark > * { flex: 1 0 28px; }',
      '.oc-scale-spark .hc-line { stroke: currentColor; stroke-linecap: butt; }',
    ].join('\n');
    const AGENT_SCALE_IDLE_WORDS = ['idle', 'connecting'];
    // byKey is null until the first answer; live is what the menu last drew.
    const _agentScale = { byKey: null, start: 0, stepSec: 0, live: {}, inFlight: false, unsupported: false };

    // One key per agent and person. A task-driven session has no role; the
    // row's word for it is not one.
    function agentScaleKey(a) {
      return (a && a.taskDriven ? '' : String((a && a.role) || '')) + ':' + String((a && a.login) || '').toLowerCase();
    }

    function agentScaleHostHTML(a) {
      return '<span class="oc-scale-spark" data-agent-scale="' + esc(agentScaleKey(a)) + '"></span>';
    }

    // The live rows as { key: { name, n, busy } }.
    function agentScaleLive(rows) {
      const live = {};
      (Array.isArray(rows) ? rows : []).forEach(function(a) {
        const key = agentScaleKey(a);
        const at = live[key] || (live[key] = { name: String((a && a.role) || ''), n: 0, busy: 0 });
        at.n++;
        if (AGENT_SCALE_IDLE_WORDS.indexOf(_clankerRowStateWord(a)) === -1) at.busy++;
      });
      return live;
    }

    // The recorded series with the live count as its last bucket, or null
    // when nothing was ever recorded for the agent.
    function agentScaleSeries(entry, live) {
      const reading = function(v) { return typeof v === 'number' && v >= 0 ? v : null; };
      const n = (entry && Array.isArray(entry.n) ? entry.n : []).map(reading);
      if (!n.some(function(v) { return v !== null; })) return null;
      const busy = (Array.isArray(entry.busy) ? entry.busy : []).map(reading);
      const last = n.length - 1;
      let change = entry.change || null;
      if (live) {
        // The menu knows of a change up to a minute before the history does.
        // After a gap (a restart) the live count proves no change.
        if (n[last] !== null && n[last] !== live.n) change = { at: 0, from: n[last], to: live.n };
        n[last] = live.n;
        if (busy.length) busy[last] = live.busy;
      }
      return { n: n, busy: busy, change: change };
    }

    // A clock time, with its date when that is not today.
    function agentScaleTime(sec, nowMs) {
      const at = new Date(sec * 1000);
      const day = function(d) { return formatDashboardDateTime(d, { month: 'numeric', day: 'numeric' }); };
      const time = formatDashboardDateTime(at, { hour: '2-digit', minute: '2-digit', hour12: false });
      return day(at) === day(new Date(nowMs)) ? time : day(at) + ' ' + time;
    }

    // "scanner, last 24 hours: 30 workers now (16 busy), lowest 20, highest
    // 30. Last change at 10:48, from 26 to 30." A history younger than a day
    // says since when.
    function agentScaleText(name, series, live, state, nowMs) {
      const lead = name + ', last 24 hours: ';
      const count = function(n) { return n + (n === 1 ? ' worker' : ' workers') + ' now'; };
      const now = live ? count(live.n) + ' (' + live.busy + ' busy)' : '';
      if (!series) return lead + (now ? now + '. ' : '') + (state.byKey ? 'No history yet.' : 'The history has not loaded yet.');
      const known = series.n.filter(function(v) { return v !== null; });
      const first = series.n.findIndex(function(v) { return v !== null; });
      const c = series.change;
      return lead + (now || count(known[known.length - 1])) +
        ', lowest ' + Math.min.apply(null, known) + ', highest ' + Math.max.apply(null, known) + '. ' +
        (c ? 'Last change ' + (c.at ? 'at ' + agentScaleTime(c.at, nowMs) : 'just now') + ', from ' + c.from + ' to ' + c.to + '.' : 'No change.') +
        (first > 0 ? ' The history starts at ' + agentScaleTime(state.start + first * state.stepSec, nowMs) + '.' : '');
    }

    // Fills every box under tree. An agent without a history keeps its empty
    // box, so the count and the badge stay where they are.
    function agentScalePaint(tree, state, nowMs) {
      if (!tree || typeof tree.querySelectorAll !== 'function') return;
      tree.querySelectorAll('[data-agent-scale]').forEach(function(box) {
        const key = box.getAttribute('data-agent-scale');
        const live = state.live[key];
        const series = agentScaleSeries(state.byKey && state.byKey[key], live);
        const name = (live && live.name) || key.split(':')[0];
        const text = agentScaleText(name, series, live, state, nowMs);
        const html = series && typeof window.hiveChart === 'function'
          ? window.hiveChart('step', { values: series.n, busy: series.busy }, { buckets: true, width: AGENT_SCALE_WIDTH, height: AGENT_SCALE_HEIGHT, ariaLabel: text })
          : '';
        if (box._ocScaleHTML !== html) { box.innerHTML = html; box._ocScaleHTML = html; }
        if (box.getAttribute('title') !== text) {
          box.style.setProperty('--oc-scale-name', (name.length * AGENT_SCALE_NAME_CH).toFixed(1) + 'ch');
          box.setAttribute('title', text);
          box.setAttribute('role', 'img');
          box.setAttribute('aria-label', text);
        }
      });
    }

    function agentScaleStyle() {
      if (!document.head || document.getElementById(AGENT_SCALE_STYLE_ID)) return;
      const el = document.createElement('style');
      el.id = AGENT_SCALE_STYLE_ID;
      el.textContent = AGENT_SCALE_CSS;
      document.head.appendChild(el);
    }

    // Called by the menu after each render, with every live row.
    function agentScaleRender(tree, rows) {
      agentScaleStyle();
      _agentScale.live = agentScaleLive(rows);
      agentScalePaint(tree, _agentScale, Date.now());
    }

    // Reads the history and repaints the charts alone. A failed read keeps
    // the charts that are drawn; a hub without the route is not asked again.
    async function agentScalePoll() {
      const state = _agentScale;
      if (state.unsupported || state.inFlight) return;
      state.inFlight = true;
      try {
        const resp = await fetch(AGENT_SCALE_URL, { cache: 'no-store' });
        if (resp.status === AGENT_SCALE_HTTP_NOT_FOUND) state.unsupported = true;
        if (!resp.ok) return;
        const body = await resp.json();
        const byKey = {};
        (Array.isArray(body && body.agents) ? body.agents : []).forEach(function(a) { byKey[agentScaleKey(a)] = a; });
        state.byKey = byKey;
        state.start = Number(body && body.start) || 0;
        state.stepSec = Number(body && body.step_s) || 0;
        agentScalePaint(document.getElementById('oc-agent-tree'), state, Date.now());
      } catch (_) {
        // The next poll asks again.
      } finally {
        state.inFlight = false;
      }
    }

    function agentScaleStart() {
      const visible = function() { return document.visibilityState !== 'hidden'; };
      agentScalePoll();
      dashboardSetInterval('agent-scale-poll', function() { if (visible()) agentScalePoll(); }, AGENT_SCALE_POLL_MS);
    }
    // agent scale helpers end

