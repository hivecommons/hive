    // ── Buzzsaw CI panel (Throughput section, #24523) ────────────────────────
    // Reads /api/buzzsaw/panel, which proxies Buzzsaw's read-only serve API and
    // caches it server-side. Opt-in: the server answers state "disabled" until
    // HIVE_BUZZSAW_URL is set. No toasts: every state renders inline.
    const BZ_DEFAULT_REFRESH_MS = 10 * 60 * 1000;
    const BZ_LOADING_RETRY_MS = 30 * 1000;
    const BZ_MIN_REFRESH_MS = 60 * 1000;
    const BZ_SINK_BAR_MAX_PCT = 100;
    let bzLast = null;
    let bzInflight = false;
    let bzNextAt = 0;

    function bzEsc(s) {
      return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    }
    function bzNum(v, digits) {
      const n = Number(v);
      if (!Number.isFinite(n)) return 'n/a';
      return n.toFixed(digits == null ? 1 : digits).replace(/\.0+$/, '');
    }
    function bzSafeURL(u) {
      return /^https?:\/\//i.test(String(u || '')) ? String(u) : '';
    }

    function bzTile(label, value, sub, tip) {
      return `<div class="prt-metric bz-tile"${tip ? ` title="${bzEsc(tip)}"` : ''}><div class="mval">${bzEsc(value)}</div><div class="mlbl">${bzEsc(label)}</div>${sub ? `<div class="overview-kpi-subline">${bzEsc(sub)}</div>` : ''}</div>`;
    }

    function bzPace(p) {
      const pace = p.pace || {};
      const peak = Number(pace.peak_per_hr) || 1;
      const rate = Number(p.merges_per_hr) || 0;
      const fill = Math.min(BZ_SINK_BAR_MAX_PCT, (rate / peak) * 100);
      const avgAt = Math.min(BZ_SINK_BAR_MAX_PCT, ((Number(pace.avg_per_hr) || 0) / peak) * 100);
      const label = `Merges per hour ${bzNum(rate, 2)}; ${pace.profile || '250k'} pace line ${bzNum(pace.avg_per_hr)} average, ${bzNum(pace.peak_per_hr)} peak`;
      return `<div class="bz-pace" role="img" aria-label="${bzEsc(label)}"><div class="bz-pace-bar"><span class="bz-pace-fill" data-bz-w="${fill.toFixed(1)}"></span><span class="bz-pace-avg" data-bz-l="${avgAt.toFixed(1)}"></span></div><div class="bz-pace-legend"><span>${bzNum(rate, 2)} merges/hr</span><span>average line ${bzNum(pace.avg_per_hr)}</span><span>peak line ${bzNum(pace.peak_per_hr)}</span></div></div>`;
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
      el.innerHTML = `<div class="bz-head"><strong>Buzzsaw CI</strong>${when}</div>${note}
        ${bzPace(p)}
        <div class="bz-tiles">
          ${bzTile('Minutes per merged PR', bzNum(mpp.p50, 0), `p50 · p90 ${bzNum(mpp.p90, 0)} · mean ${bzNum(p.minutes_per_merged_pr_mean, 0)}`, 'Runner minutes spent per PR that merged, all heads included')}
          ${bzTile('Heads per merged PR', bzNum(p.heads_per_merged_pr, 2), `${bzNum(p.merged_prs, 0)} merged, ${bzNum(p.heads, 0)} heads`, 'Pushes tested per merged PR; above 1 means stale reruns')}
          ${bzTile('Queue time', `${bzNum(q.p50, 0)} s`, `p50 · p90 ${bzNum(q.p90, 0)} s`, 'Seconds a job waits for a runner')}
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
