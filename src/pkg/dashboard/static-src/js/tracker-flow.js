    // Produced, Moving, Merged in the monitor's title bar
    // (hivecommons/hive#28085), so a glance says whether work goes in, moves
    // and comes out, with the section open or collapsed. This file counts
    // nothing: Produced and the window are the payload's `flow`, Moving is the
    // health line's own number (`health.moving`), and Merged is the merged
    // ledger's (`flow.merged`, with the Merged chip's hourly line).
    // The lines are drawn muted: the accent is red in some skins, and the only
    // thing here that may look like an alarm is the attention dot.
    const STAGE_TRACKER_FLOW_SPARK_W = 48;
    const STAGE_TRACKER_FLOW_SPARK_H = 14;
    // How many of the latest values the hover lists.
    const STAGE_TRACKER_FLOW_TIP_VALUES = 6;
    const STAGE_TRACKER_FLOW_HOUR_MINUTES = 60;

    // Pure: the three gauges of one payload. A count the payload does not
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
      return [
        { word: 'Produced', value: count(flow && flow.produced), series: series(flow && flow.produced_series),
          what: 'issues opened in ' + last + ' in the watched repositories, open or closed since', list: 'Per hour',
          off: off === 'produced-ahead' ? 'Needs attention: for ' + hours + (hours === 1 ? ' hour' : ' hours in a row') + ' far more issues were opened than pull requests merged' : '' },
        { word: 'Moving', value: moving, series: series(flow && flow.moving_series).concat(moving == null ? [] : [moving]),
          what: 'rows moving right now, the same number as Moving in the health line', list: 'Samples', off: '' },
        { word: 'Merged', value: count(flow && flow.merged), series: series(flow && d.merged && d.merged.velocity_series),
          what: 'pull requests merged in ' + last + ' in the watched repositories, by anyone', list: 'Per hour',
          off: off === 'merges-stalled' ? 'Needs attention: many rows are moving and almost nothing merged in ' + last : '' },
      ];
    }

    // Pure: one gauge's hover, which is also its text for a screen reader.
    function stageTrackerFlowTip(g) {
      const values = g.series.slice(-STAGE_TRACKER_FLOW_TIP_VALUES);
      return g.word + ': ' + (g.value == null ? 'not known yet' : g.value) + ' ' + g.what + '.'
        + (g.off ? '\n' + g.off + '.' : '')
        + (values.length ? '\n' + g.list + ', newest last: ' + values.join(', ') + '.' : '');
    }

    function stageTrackerFlowHtml(d) {
      return stageTrackerFlowGauges(d).map(g => {
        const tip = esc(stageTrackerFlowTip(g));
        const spark = g.series.length > 1 ? renderSparkline(null, g.series, {
          width: STAGE_TRACKER_FLOW_SPARK_W, height: STAGE_TRACKER_FLOW_SPARK_H, min: 0,
          color: 'var(--muted)', strokeWidth: 1.2, dot: false, id: 'ham-flow:' + g.word,
        }) : '';
        return `<span role="img" aria-label="${tip}" title="${tip}">`
          + (g.off ? '<span class="ham-health__part--attention">●</span>' : '')
          + `<span class="ham-flow__word">${g.word}</span><span>${g.value == null ? '–' : g.value}</span>${spark}</span>`;
      }).join('');
    }

    // Called on every payload, beside the health line.
    function stageTrackerRenderFlow(d) {
      const el = document.getElementById('activity-monitor-flow');
      if (!el) return;
      const html = stageTrackerFlowHtml(d);
      if (el._hamFlowHtml === html) return;
      el._hamFlowHtml = html;
      el.innerHTML = html;
    }

