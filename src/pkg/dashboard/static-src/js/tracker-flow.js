    // Produced, Moving, Merged and Net in the monitor's title bar
    // (hivecommons/hive#28085, #28331), so a glance says whether work goes in, moves
    // and comes out, with the section open or collapsed. This file counts
    // nothing: Produced and the window are the payload's `flow`, Moving is the
    // health line's own number (`health.moving`), and Merged is the merged
    // ledger's (`flow.merged`, with the Merged chip's hourly line). Net is
    // the difference of the Produced and Merged gauges beside it.
    // The lines are drawn muted: the accent is red in some skins, and the only
    // thing here that may look like an alarm is the attention dot.
    const STAGE_TRACKER_FLOW_SPARK_W = 48;
    const STAGE_TRACKER_FLOW_SPARK_H = 14;
    // How many of the latest values the hover lists.
    const STAGE_TRACKER_FLOW_TIP_VALUES = 6;
    const STAGE_TRACKER_FLOW_HOUR_MINUTES = 60;
    // Net this close to zero, per hour, reads as flat: one item either way.
    const STAGE_TRACKER_FLOW_NET_FLAT_PER_HOUR = 1;

    // Pure: Net per hour from the Produced and Merged gauges, their counts
    // over the shared window and their hourly lines paired from the newest.
    function stageTrackerFlowNetGauge(produced, merged, minutes, last) {
      const known = produced.value != null && merged.value != null;
      const net = known ? Math.round((produced.value - merged.value) * STAGE_TRACKER_FLOW_HOUR_MINUTES / minutes) : 0;
      const [mark, state, sign] = Math.abs(net) <= STAGE_TRACKER_FLOW_NET_FLAT_PER_HOUR ? ['▬', 'flat', ''] : net > 0 ? ['▲', 'filling', '+'] : ['▼', 'draining', '-'];
      const hours = Math.min(produced.series.length, merged.series.length);
      const opened = produced.series.slice(produced.series.length - hours);
      const landed = merged.series.slice(merged.series.length - hours);
      return { word: 'Net', value: known ? (net > 0 ? '+' : '') + net + '/h' : null, mark: known ? mark : '', state: known ? state : '', sign: known ? sign : '',
        series: opened.map((v, i) => v - landed[i]),
        what: (known ? '(' + state + '), ' : '') + 'produced minus merged per hour; positive means the board is filling, negative means it is draining',
        from: known ? 'Produced ' + produced.value + ' and merged ' + merged.value + ' in ' + last : '', list: 'Per hour', off: '' };
    }

    // Pure: the four gauges of one payload. A count the payload does not
    // carry is null, never 0.
    function stageTrackerFlowGauges(d) {
      const flow = (d && d.flow) || null;
      const count = v => (Number.isSafeInteger(v) && v >= 0 ? v : null);
      const series = v => (Array.isArray(v) ? v.map(Number).filter(Number.isFinite) : []);
      const minutes = (flow && Number(flow.window_minutes)) || STAGE_TRACKER_FLOW_HOUR_MINUTES;
      const last = minutes === STAGE_TRACKER_FLOW_HOUR_MINUTES ? 'the last hour' : 'the last ' + minutes + ' minutes';
      const moving = count(d && d.health && d.health.moving);
      const off = (flow && flow.attention) || '';
      const hours = (flow && Number(flow.sustained_hours)) || 0;
      const gauges = [
        { word: 'Produced', value: count(flow && flow.produced), series: series(flow && flow.produced_series),
          what: 'issues opened in ' + last + ' in the watched repositories, open or closed since', list: 'Per hour',
          off: off === 'produced-ahead' ? 'Needs attention: for ' + hours + (hours === 1 ? ' hour' : ' hours in a row') + ' far more issues were opened than pull requests merged' : '' },
        { word: 'Moving', value: moving, series: series(flow && flow.moving_series).concat(moving == null ? [] : [moving]),
          what: 'rows moving right now, the same number as Moving in the health line', list: 'Samples', off: '' },
        { word: 'Merged', value: count(flow && flow.merged), series: series(flow && d.merged && d.merged.velocity_series),
          what: 'pull requests merged in ' + last + ' in the watched repositories, by anyone', list: 'Per hour',
          off: off === 'merges-stalled' ? 'Needs attention: many rows are moving and almost nothing merged in ' + last : '' },
      ];
      return gauges.concat(stageTrackerFlowNetGauge(gauges[0], gauges[2], minutes, last));
    }

    // Pure: one gauge's hover, which is also its text for a screen reader.
    function stageTrackerFlowTip(g) {
      const values = g.series.slice(-STAGE_TRACKER_FLOW_TIP_VALUES);
      return g.word + ': ' + (g.value == null ? 'not known yet' : g.value) + ' ' + g.what + '.'
        + (g.from ? '\n' + g.from + '.' : '')
        + (g.off ? '\n' + g.off + '.' : '')
        + (values.length ? '\n' + g.list + ', newest last: ' + values.join(', ') + '.' : '');
    }

    function stageTrackerFlowHtml(d) {
      return stageTrackerFlowGauges(d).map(g => {
        const tip = esc(stageTrackerFlowTip(g));
        const spark = g.series.length > 1 ? renderSparkline(null, g.series, {
          width: STAGE_TRACKER_FLOW_SPARK_W, height: STAGE_TRACKER_FLOW_SPARK_H, min: Math.min(0, ...g.series), max: Math.max(0, ...g.series),
          color: 'var(--muted)', strokeWidth: 1.2, dot: false, id: 'ham-flow:' + g.word,
        }) : '';
        return `<span role="img" aria-label="${tip}" title="${tip}">`
          + (g.off ? '<span class="ham-health__part--attention">●</span>' : '')
          + `<span class="ham-flow__word">${g.word}</span><span>${g.value == null ? '–' : g.value}${g.mark ? ' ' + g.mark : ''}</span>${spark}</span>`;
      }).join('');
    }

    // Pure: the Throughput menu row's badge, from the same four gauges:
    // produced/moving/merged and net's sign, none while flat. null when the
    // payload has no flow block.
    function stageTrackerFlowBadge(d) {
      if (!d || !d.flow) return null;
      const [produced, moving, merged, net] = stageTrackerFlowGauges(d);
      const counts = [produced, moving, merged].map(g => g.value);
      const shown = counts.map(v => (v == null ? '–' : v));
      return {
        text: shown.join('/') + (net.sign ? ' ' + net.sign : ''),
        zero: counts.every(v => !v),
        title: 'Produced / moving / merged: ' + (net.from ? net.from.toLowerCase() : 'not all known yet') + ', ' + shown[1] + ' moving now.\nNet '
          + (net.value == null ? 'not known yet' : net.value + ' (' + net.state + ')') + ': + means the board is filling, - means it is draining.',
      };
    }

    // Hidden until the first payload, as the menu's other x/y badges are.
    // Also called while the monitor is away (js/one-section.js).
    function stageTrackerRenderFlowBadge(d) {
      if (typeof flowPanelSync === 'function') flowPanelSync(d);
      const el = document.getElementById('throughput-sidebar-badge');
      const badge = stageTrackerFlowBadge(d);
      if (!el || !badge) return;
      el.hidden = false;
      if (el.textContent !== badge.text) el.textContent = badge.text;
      el.title = badge.title;
      el.toggleAttribute('data-zero', badge.zero);
    }

    // Called on every payload, beside the health line.
    function stageTrackerRenderFlow(d) {
      stageTrackerRenderFlowBadge(d);
      const el = document.getElementById('activity-monitor-flow');
      if (!el) return;
      const html = stageTrackerFlowHtml(d);
      if (el._hamFlowHtml === html) return;
      el._hamFlowHtml = html;
      el.innerHTML = html;
    }

