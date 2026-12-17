    // ── Buzzsaw CI panel (Throughput section, #24523) ────────────────────────
    // Reads /api/buzzsaw/panel, which proxies Buzzsaw's read-only serve API and
    // caches it server-side. Opt-in: the server answers state "disabled" until
    // HIVE_BUZZSAW_URL is set. No toasts: every state renders inline.
    const BZ_DEFAULT_REFRESH_MS = 10 * 60 * 1000;
    const BZ_LOADING_RETRY_MS = 30 * 1000;
    const BZ_MIN_REFRESH_MS = 60 * 1000;
    const BZ_SINK_BAR_MAX_PCT = 100;
    const BZ_SPARK_W = 120;
    const BZ_SPARK_H = 28;
    const BZ_SPARK_PAD = 3;
    const BZ_SPARK_MIN_POINTS = 2;
    // A series is flat when last vs first moves less than this fraction.
    const BZ_FLAT_THRESHOLD = 0.05;
    let bzLast = null;
    let bzInflight = false;
    let bzNextAt = 0;

    function bzEsc(s) {
      return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    }
    function bzNum(v, digits) {
      if (v == null) return 'n/a';
      const n = Number(v);
      if (!Number.isFinite(n)) return 'n/a';
      return n.toFixed(digits == null ? 1 : digits).replace(/\.0+$/, '');
    }
    function bzSafeURL(u) {
      return /^https?:\/\//i.test(String(u || '')) ? String(u) : '';
    }

    function bzTile(label, value, sub, tip, spark) {
      return `<div class="prt-metric bz-tile"${tip ? ` title="${bzEsc(tip)}"` : ''}><div class="mval">${bzEsc(value)}</div><div class="mlbl">${bzEsc(label)}</div>${sub ? `<div class="overview-kpi-subline">${bzEsc(sub)}</div>` : ''}${spark || ''}</div>`;
    }

    // bzPoints returns the finite values of a history series by index; a null
    // bucket stays null so it renders as a gap and never as zero.
    function bzPoints(series) {
      const vals = series && Array.isArray(series.values) ? series.values : [];
      return vals.map(v => (v == null || !Number.isFinite(Number(v)) ? null : Number(v)));
    }

    // bzTrend compares the last non-null value against the first non-null one.
    // The change is flat when it is under BZ_FLAT_THRESHOLD of the first value
    // (any move off an exact zero counts). A move in the `better` direction is
    // good, the opposite is bad, and flat is neutral.
    function bzTrend(pts, better) {
      const real = pts.filter(v => v != null);
      if (real.length < BZ_SPARK_MIN_POINTS) return null;
      const first = real[0];
      const last = real[real.length - 1];
      const delta = last - first;
      const flat = first === 0 ? delta === 0 : Math.abs(delta / first) < BZ_FLAT_THRESHOLD;
      if (flat) return { dir: 'flat', arrow: '\u2192', tone: 'neutral', first, last };
      const dir = delta > 0 ? 'up' : 'down';
      const good = better === 'up' ? dir === 'up' : better === 'down' ? dir === 'down' : null;
      return { dir, arrow: dir === 'up' ? '\u2191' : '\u2193', tone: good == null ? 'neutral' : good ? 'good' : 'bad', first, last };
    }

    function bzSpark(history, key) {
      const series = history && history.stats ? history.stats[key] : null;
      const pts = bzPoints(series);
      const trend = bzTrend(pts, series && series.better);
      if (!trend) return '<div class="bz-spark bz-spark-empty" data-bz-spark="empty">no history yet</div>';
      const real = pts.filter(v => v != null);
      const lo = Math.min.apply(null, real);
      const hi = Math.max.apply(null, real);
      const unit = series.unit ? ' ' + series.unit : '';
      const tip = `min ${bzNum(lo, 2)}${unit}, max ${bzNum(hi, 2)}${unit}; first ${bzNum(trend.first, 2)}, last ${bzNum(trend.last, 2)} (${trend.dir}, ${trend.tone === 'good' ? 'improving' : trend.tone === 'bad' ? 'regressing' : 'steady'})`;
      // hiveChart (js/charts.js) draws the line; gaps keeps a null bucket a
      // break in the line instead of a zero.
      const chart = typeof window.hiveChart === 'function'
        ? window.hiveChart('sparkline', { values: pts }, { gaps: true, grid: false, width: BZ_SPARK_W, height: BZ_SPARK_H, pad: BZ_SPARK_PAD, dotRadius: 1.5, ariaLabel: 'Trend ' + tip, className: 'bz-spark-chart' })
        : '';
      return `<div class="bz-spark" data-bz-spark="${trend.dir}" data-bz-tone="${trend.tone}" title="${bzEsc(tip)}">${chart}<span class="bz-spark-arrow" aria-hidden="true">${trend.arrow}</span></div>`;
    }

    function bzPace(p) {
      const pace = p.pace || {};
      const peak = Number(pace.peak_per_hr) || 1;
      const rate = Number(p.merges_per_hr) || 0;
      const fill = Math.min(BZ_SINK_BAR_MAX_PCT, (rate / peak) * 100);
      const avgAt = Math.min(BZ_SINK_BAR_MAX_PCT, ((Number(pace.avg_per_hr) || 0) / peak) * 100);
      const label = `Merges per hour ${bzNum(rate, 2)}; ${pace.profile || '250k'} pace line ${bzNum(pace.avg_per_hr)} average, ${bzNum(pace.peak_per_hr)} peak`;
      return `<div class="bz-pace"><div role="img" aria-label="${bzEsc(label)}"><div class="bz-pace-bar"><span class="bz-pace-fill" data-bz-w="${fill.toFixed(1)}"></span><span class="bz-pace-avg" data-bz-l="${avgAt.toFixed(1)}"></span></div><div class="bz-pace-legend"><span>${bzNum(rate, 2)} merges/hr</span><span>average line ${bzNum(pace.avg_per_hr)}</span><span>peak line ${bzNum(pace.peak_per_hr)}</span></div></div>${bzSpark(p.history, 'merges_per_hr')}</div>`;
    }

    function bzSinks(p) {
      const sinks = p.sinks || [];
      if (!sinks.length) return '<div class="overview-empty">No minute sinks in this window.</div>';
      const top = Math.max.apply(null, sinks.map(s => Number(s.minutes_per_head) || 0)) || 1;
      return `<ul class="bz-sinks" aria-label="Top minute sinks per head">${sinks.map(s => {
        const v = Number(s.minutes_per_head) || 0;
        return `<li><span class="bz-sink-name" title="${bzEsc(s.kind)}">${bzEsc(s.name)}</span><span class="bz-sink-bar"><span data-bz-w="${((v / top) * 100).toFixed(1)}"></span></span><span class="bz-sink-val">${bzNum(v)} min/head</span></li>`;
      }).join('')}</ul>`;
    }

    function bzCards(p) {
      const recs = p.recommendations || [];
      if (!recs.length) return '<div class="overview-empty">No recommendations for this window.</div>';
      return `<div class="bz-cards">${recs.map(r => {
        const saving = r.est_minutes_saved_per_head || {};
        const url = bzSafeURL(r.issue_url);
        return `<article class="bz-card" data-bz-id="${bzEsc(r.id)}"><h4>${bzEsc(r.title)}</h4><div class="bz-card-meta"><code>${bzEsc(r.id)}</code><span>size ${bzEsc(r.size)}</span><span>saves ${bzNum(saving.value, 2)} min/head (${bzEsc(saving.label || 'estimate')})</span><span>replay ${bzEsc(r.replay_status || 'n/a')}</span></div><p>${bzEsc(r.evidence_summary)}</p>${url ? `<a href="${bzEsc(url)}" target="_blank" rel="noopener noreferrer">Open the issue</a>` : '<span class="bz-no-issue">No issue filed yet</span>'}</article>`;
      }).join('')}</div>`;
    }

    function renderBuzzsawPanel(dto) {
      const el = document.getElementById('buzzsaw-card');
      if (!el) return;
      const head = '<div class="bz-head"><strong>Buzzsaw CI</strong><span class="dash-card-subtitle">read-only, from buzzsaw serve</span></div>';
      if (!dto || !dto.enabled || !dto.panel) {
        const state = dto && dto.state ? dto.state : 'disabled';
        const msg = (dto && dto.message) || 'Buzzsaw is not configured.';
        el.innerHTML = `${head}<div class="bz-empty" data-bz-state="${bzEsc(state)}" role="status">${bzEsc(msg)}</div>`;
        return;
      }
      const p = dto.panel;
      const note = dto.message ? `<div class="bz-empty bz-stale" data-bz-state="stale" role="status">${bzEsc(dto.message)}</div>` : '';
      const when = dto.fetched_at ? `<span class="dash-card-subtitle">${bzEsc(p.repo)}${p.branch ? ' @ ' + bzEsc(p.branch) : ''} · ${bzNum(p.window_hours)}h window · read ${bzEsc(dto.fetched_at)}</span>` : '';
      const q = p.queue_seconds || {};
      const mpp = p.minutes_per_merged_pr || {};
      const h = p.history;
      const rt = p.review_time;
      const label = p.label ? ` (${p.label})` : '';
      const qNA = q.p50 == null;
      const rtTile = (title, key, o, tip) => (o ? bzTile(title, `${bzNum(o.p50, 0)} min`, `p50 · p90 ${bzNum(o.p90, 0)} min · n ${bzNum(o.n, 0)}${label}`, tip, bzSpark(h, key)) : '');
      el.innerHTML = `<div class="bz-head"><strong>Buzzsaw CI</strong>${when}</div>${note}
        ${bzPace(p)}
        <div class="bz-tiles">
          ${bzTile('Minutes per merged PR', bzNum(mpp.p50, 0), `p50 · p90 ${bzNum(mpp.p90, 0)} · mean ${bzNum(p.minutes_per_merged_pr_mean, 0)}`, 'Runner minutes spent per PR that merged, all heads included', bzSpark(h, 'minutes_per_merged_pr'))}
          ${bzTile('Heads per merged PR', bzNum(p.heads_per_merged_pr, 2), `${bzNum(p.merged_prs, 0)} merged, ${bzNum(p.heads, 0)} heads`, 'Pushes tested per merged PR; above 1 means stale reruns', bzSpark(h, 'heads_per_merged_pr'))}
          ${bzTile('Queue time', qNA ? 'n/a' : `${bzNum(q.p50, 0)} s`, qNA ? `no samples${p.queue_seconds_n != null ? ' · n ' + bzNum(p.queue_seconds_n, 0) : ''}` : `p50 · p90 ${bzNum(q.p90, 0)} s`, 'Seconds a job waits for a runner', bzSpark(h, 'queue_seconds_p50'))}
          ${rt ? rtTile('Review wait', 'review_wait_minutes_p50', rt.wait_minutes, 'Minutes a PR waits for its first review') : ''}
          ${rt ? rtTile('In review', 'in_review_minutes_p50', rt.in_review_minutes, 'Minutes a PR spends in review') : ''}
          ${p.throttled_share != null ? bzTile('Throttled share', `${bzNum(Number(p.throttled_share) * 100, 1)}%`, `of heads throttled${label}`, 'Share of work held back by throttling', bzSpark(h, 'throttled_share')) : ''}
        </div>
        <h4 class="bz-sub">Top minute sinks per head</h4>${bzSinks(p)}
        <h4 class="bz-sub">Recommendations</h4>${bzCards(p)}`;
      el.querySelectorAll('[data-bz-w]').forEach((n) => { n.style.width = n.getAttribute('data-bz-w') + '%'; });
      el.querySelectorAll('[data-bz-l]').forEach((n) => { n.style.left = n.getAttribute('data-bz-l') + '%'; });
    }

    function bzNextDelay(dto) {
      if (dto && dto.state === 'loading') return BZ_LOADING_RETRY_MS;
      const s = Number(dto && dto.refresh_seconds) * 1000;
      return Number.isFinite(s) && s >= BZ_MIN_REFRESH_MS ? s : BZ_DEFAULT_REFRESH_MS;
    }

    // fetchBuzzsawPanel is called on every Throughput poll but only hits the
    // server once per refresh interval, never concurrently.
    async function fetchBuzzsawPanel() {
      if (bzInflight || Date.now() < bzNextAt) return;
      bzInflight = true;
      try {
        const r = await fetch('/api/buzzsaw/panel');
        if (!r.ok) throw new Error('status ' + r.status);
        bzLast = await r.json();
        bzNextAt = Date.now() + bzNextDelay(bzLast);
        renderBuzzsawPanel(bzLast);
      } catch (e) {
        bzNextAt = Date.now() + BZ_DEFAULT_REFRESH_MS;
        if (!bzLast) renderBuzzsawPanel({ enabled: false, state: 'unreachable', message: 'The dashboard could not read the Buzzsaw panel. It will try again later.' });
      } finally {
        bzInflight = false;
      }
    }
    window.fetchBuzzsawPanel = fetchBuzzsawPanel;
