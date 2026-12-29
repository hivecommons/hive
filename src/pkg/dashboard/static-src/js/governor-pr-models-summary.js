    // PRs by model verdict summary (#22628): the card's default view. Each
    // model (one row per canonical model, #24297) is Good, Mixed, Poor or Not enough data against this
    // hive's baseline, with a one-line reason and at most five numbers. The
    // server computes it (GET /api/governor/pr-models?view=summary, which
    // depends on the window and the source below only), so this view, Operations → Most effective
    // models and MCP pr_models_read show the same verdicts. The detailed
    // table and its controls stay behind "Detailed analysis", unchanged; the
    // choice lives in the page URL (?gov_pr_view=detailed).
    let govPRModelsDetailed = (() => { try { return new URLSearchParams(window.location.search).get('gov_pr_view') === 'detailed'; } catch (_) { return false; } })();
    let govPRModelsSummaryData = null;
    let govPRModelsSummaryLoading = false;
    const GOV_PR_MODEL_VERDICTS = [
      ['good', 'Good', 'Clearly better than this hive’s baseline'],
      ['mixed', 'Mixed', 'Not clearly different from the baseline'],
      ['poor', 'Poor', 'Clearly worse than the baseline'],
      ['not_enough_data', 'Not enough data', 'Below the minimum sample: never judged Good or Poor'],
    ];
    const GOV_PR_MODEL_SUMMARY_COLUMNS = {
      merged_prs: {
        label: 'Merged PRs',
        help: 'Of this model’s PRs in the selected window, how many merged. This is the sample size. Below the minimum in Settings → Dashboard → Model effectiveness rank, the row is unranked. Give small samples less weight.',
      },
      merge_rate: {
        label: 'Merge rate',
        help: 'Merged PRs divided by all decided PRs (merged or closed without merging). This shows how often the model’s work is accepted. Higher is better. Give small gaps less weight, especially with few decided PRs.',
      },
      first_pass_rate: {
        label: 'First pass',
        help: 'Share of merged PRs that needed no fix attempts, review rework or follow-up commits. This shows how much follow-up the model’s accepted work needs. Higher is better.',
      },
      time_to_merge: {
        label: 'Time to merge',
        help: 'Median time from opening a PR to merging it. This reflects both rework and review waits. Lower is better. Compare within the same repos to account for differences in review practices.',
      },
      cost_per_merged_pr: {
        label: 'Cost / merged PR',
        help: 'Estimated cost from reported token usage divided by merged PRs. This measures the cost of getting work merged. A dash means no estimate is available. Lower is better at similar first-pass and merge rates.',
      },
    };

    // Whose work the card counts: all work, the hive's own agents (one agent
    // or all of them) or contributor relays. It applies to the summary and the
    // detailed table, and stays in the page URL (?models_filter=, ?models_agent=).
    const GOV_PR_MODEL_SOURCES = [
      ['all', 'All work', 'Every pull request with a recorded model'],
      ['hive', 'Hive agents', 'Only pull requests this hive’s own agents opened, so the ratings compare models on the hive’s own work'],
      ['contributor', 'Contributor relays', 'Only pull requests that came from a contributor relay’s run'],
    ];
    let govPRModelsSource = (() => {
      try {
        const q = new URLSearchParams(window.location.search);
        const filter = q.get('models_filter');
        if (filter === 'hive') return { filter, agent: q.get('models_agent') || '' };
        if (filter === 'contributor') return { filter, agent: '' };
      } catch (_) { /* no URL: all work */ }
      return { filter: 'all', agent: '' };
    })();

    function governorPRModelsSourceQuery() {
      const { filter, agent } = govPRModelsSource;
      return filter === 'all' ? '' : `&filter=${filter}${agent ? `&agent=${encodeURIComponent(agent)}` : ''}`;
    }

    function applyGovernorPRModelsSource(filter, agent) {
      govPRModelsSource = { filter: filter === 'hive' || filter === 'contributor' ? filter : 'all', agent: filter === 'hive' ? String(agent || '') : '' };
      try {
        const u = new URL(window.location.href);
        const { filter: f, agent: a } = govPRModelsSource;
        if (f !== 'all') u.searchParams.set('models_filter', f); else u.searchParams.delete('models_filter');
        if (a) u.searchParams.set('models_agent', a); else u.searchParams.delete('models_agent');
        window.history.replaceState(window.history.state, '', u.toString());
      } catch (_) { /* the view still switches */ }
      govPRModelsData = null; // never show the previous source's table under the new button
      renderGovernorFromLastStatus();
      loadGovernorPRModelsSummary(true, govPRModelsWindow);
      return loadGovernorPRModels(true, govPRModelsWindow);
    }
    function setGovernorPRModelsSource(filter) { return applyGovernorPRModelsSource(filter, ''); }
    window.setGovernorPRModelsSource = setGovernorPRModelsSource;
    function setGovernorPRModelsAgent(agent) { return applyGovernorPRModelsSource('hive', agent); }
    window.setGovernorPRModelsAgent = setGovernorPRModelsAgent;

    function governorPRModelsSourceHtml() {
      const { filter, agent } = govPRModelsSource;
      const buttons = GOV_PR_MODEL_SOURCES.map(([v, label, help]) => `<button type="button" class="${filter === v ? 'active' : ''}" aria-pressed="${filter === v}" data-ux-tier="beginner" data-action="setGovernorPRModelsSource" data-arg0="${v}" title="${escapeHtml(help)}">${label}</button>`).join('');
      let agents = '';
      if (filter === 'hive') {
        const list = Array.isArray(govPRModelsSummaryData?.agents) ? govPRModelsSummaryData.agents : [];
        const known = !agent || list.some(a => a.agent === agent) ? list : [{ agent, prs: 0 }, ...list];
        agents = `<label>agent <select class="hv-btn btn-secondary btn-sm" data-ux-tier="beginner" data-change-action="setGovernorPRModelsAgent" data-arg-types="v" aria-label="Hive agent"><option value="">All agents</option>${known.map(a => `<option value="${escapeHtml(a.agent)}"${a.agent === agent ? ' selected' : ''}>${escapeHtml(a.agent)} (${Number(a.prs) || 0} PRs)</option>`).join('')}</select></label>`;
      }
      return `<div class="gov-pr-models-sample gov-pr-models-toggle" role="group" aria-label="Whose work">${buttons}${agents}</div>`;
    }

    async function loadGovernorPRModelsSummary(force, windowName = govPRModelsWindow) {
      const requestedWindow = normalizeGovernorPRModelsWindowName(windowName);
      if (govPRModelsSummaryLoading) return;
      const source = governorPRModelsSourceQuery();
      if (!force && govPRModelsSummaryData && govPRModelsSummaryData.window === requestedWindow && govPRModelsSummaryData._source === source) return;
      govPRModelsSummaryLoading = true;
      try {
        const res = await fetch(`/api/governor/pr-models?window=${encodeURIComponent(requestedWindow)}${source}&view=summary`);
        if (res.ok) {
          const data = await res.json();
          govPRModelsSummaryData = { ...data, window: data?.window || requestedWindow, _source: source };
        }
      } catch (_) {
        govPRModelsSummaryData = { window: requestedWindow, rows: [], columns: [], counts: {}, _source: source };
      } finally {
        govPRModelsSummaryLoading = false;
        renderGovernorFromLastStatus();
      }
      if (govPRModelsWindow !== requestedWindow || governorPRModelsSourceQuery() !== source) loadGovernorPRModelsSummary(true, govPRModelsWindow);
    }

    function setGovernorPRModelsDetailed(on) {
      govPRModelsDetailed = !!on && on !== '0';
      try {
        const u = new URL(window.location.href);
        if (govPRModelsDetailed) u.searchParams.set('gov_pr_view', 'detailed'); else u.searchParams.delete('gov_pr_view');
        window.history.replaceState(window.history.state, '', u.toString());
      } catch (_) { /* the view still switches */ }
      expandGovernorPRModelsSection();
      renderGovernorFromLastStatus();
    }
    window.setGovernorPRModelsDetailed = setGovernorPRModelsDetailed;

    // Selecting a summary row opens the detailed table on that model's PR
    // list, beside its configurations, effort split and full metrics.
    function openGovernorPRModelDetail(model) {
      setGovernorPRModelsDetailed(true);
      if (govPRModelPRsOpen !== model) toggleGovernorPRModelPRs(model);
    }
    window.openGovernorPRModelDetail = openGovernorPRModelDetail;

    function governorPRModelSummaryPercent(rate) {
      return Math.round((Number(rate) || 0) * 100);
    }

    function governorPRModelSummaryValue(row, col) {
      switch (col) {
        case 'merged_prs': return String(row.merged_prs || 0);
        case 'merge_rate': return row.merge_rate == null ? '—' : `${governorPRModelSummaryPercent(row.merge_rate)}%`;
        case 'first_pass_rate': return row.first_pass_rate == null ? '—' : `${governorPRModelSummaryPercent(row.first_pass_rate)}%`;
        case 'time_to_merge': return row.median_time_to_merge_minutes == null ? '—' : formatFixTime(row.median_time_to_merge_minutes);
        case 'cost_per_merged_pr': return row.cost_per_merged_pr_usd == null ? '—' : `$${Number(row.cost_per_merged_pr_usd).toFixed(2)}`;
      }
      return '—';
    }

    function governorPRModelFirstPassDirection(row) {
      const bounds = row.baseline_first_pass_interval;
      if (row.first_pass_rate == null || !Array.isArray(bounds) || bounds.length !== 2) return '';
      if (row.first_pass_rate > bounds[1]) return 'above';
      if (row.first_pass_rate < bounds[0]) return 'below';
      return 'within';
    }

    function governorPRModelSummaryCell(row, col, sampleNote) {
      const { label, help } = GOV_PR_MODEL_SUMMARY_COLUMNS[col];
      const secondary = col === 'merge_rate' || col === 'time_to_merge';
      const firstPass = col === 'first_pass_rate';
      const lowSample = sampleNote && (firstPass || secondary);
      const classes = [secondary ? 'gov-pr-verdict-secondary' : '', lowSample ? 'gov-pr-verdict-low-sample' : ''].filter(Boolean);
      const direction = firstPass ? governorPRModelFirstPassDirection(row) : '';
      const value = governorPRModelSummaryValue(row, col);
      const comparison = direction
        ? `This row’s repos: ${row.baseline_first_pass_interval.map(governorPRModelSummaryPercent).join('–')}%, so ${direction} the first-pass baseline.`
        : '';
      const title = [lowSample ? sampleNote : '', comparison ? `${value} first pass. ${comparison}` : '', help].filter(Boolean).join(' ');
      const arrow = direction === 'above' ? '↑' : direction === 'below' ? '↓' : '';
      const marker = arrow ? ` <span class="gov-pr-verdict-marker" aria-hidden="true">${arrow}</span>` : '';
      const accessibleComparison = comparison ? `<span class="gov-pr-verdict-sr-only"> ${escapeHtml(comparison)}</span>` : '';
      return `<div data-label="${escapeHtml(label)}"${classes.length ? ` class="${classes.join(' ')}"` : ''} title="${escapeHtml(title)}">${escapeHtml(value)}${marker}${accessibleComparison}</div>`;
    }

    // The server's verdict_why (#24950): its plain sentence, then the
    // numbers behind it on a second line.
    function governorPRModelVerdictWhyText(r) {
      const w = r && r.verdict_why;
      if (!w || !w.text) return '';
      return w.data ? `${w.text}\n${w.data}` : w.text;
    }

    function governorPRModelsSummaryCurrent() {
      const d = govPRModelsSummaryData;
      return d && d.window === govPRModelsWindow && (d._source || '') === governorPRModelsSourceQuery() ? d : null;
    }

    function governorPRModelsSummaryBaselineHtml(d) {
      const perRepo = d.baseline_scope === 'repo' ? ' (comparisons per repo)' : '';
      const baseline = d.baseline_unavailable || !(d.baseline_interval?.[0] > 0)
        ? 'unavailable'
        : `first pass ${governorPRModelSummaryPercent(d.baseline_first_pass)}% · effectiveness ${Number(d.baseline).toFixed(3)}${perRepo}`;
      // The full verdict rule (d.rule) is several hundred words, which a
      // browser tooltip cuts off: keep this short, the "?" opens the rest.
      const help = escapeHtml('How this hive’s models do on average. First pass: the share of merged PRs that needed no fixes. Effectiveness: first pass, lowered by runs that failed or shipped nothing. It goes from 0 to 1, and higher is better.');
      const mark = settingHelpMark('model-rankings', 'the-baseline-line', 'Baseline', `${help} <span class="section-help-tip-action">${DASHBOARD_HELP_CLICK_LINE}</span>`);
      return `<span class="gov-pr-models-subtitle"><span title="${help}">Baseline: ${baseline}</span>${mark}</span>`;
    }

    function governorPRModelsSummaryHtml() {
      return governorPRModelsSourceHtml() + governorPRModelsVerdictsHtml();
    }

    function governorPRModelsVerdictsHtml() {
      const d = governorPRModelsSummaryCurrent();
      if (!d) return '<div class="gov-pr-models-empty">Loading verdicts…</div>';
      const rows = Array.isArray(d.rows) ? d.rows : [];
      if (!rows.length) return '<div class="gov-pr-models-empty">No agent-authored PRs in window.</div>';
      // Only the columns some row has data for (the server lists them).
      const columns = Array.isArray(d.columns) && d.columns.length ? d.columns : ['merged_prs'];
      const cols = columns.filter(key => Object.hasOwn(GOV_PR_MODEL_SUMMARY_COLUMNS, key) && key !== 'first_pass_rate');
      if (columns.includes('first_pass_rate')) cols.unshift('first_pass_rate');
      const minMerged = Number(d.min_merged_prs) || 5;
      const helpHeaders = cols.map(key => {
        const { label, help } = GOV_PR_MODEL_SUMMARY_COLUMNS[key];
        const name = escapeHtml(label);
        return `<div role="group" aria-label="${name}" tabindex="0" title="${escapeHtml(help)}">${name}</div>`;
      }).join('');
      const head = `<div class="gov-pr-verdict-row gov-pr-verdict-colhead"><div>Model</div><div class="gov-pr-verdict-nums">${helpHeaders}</div></div>`;
      const groups = GOV_PR_MODEL_VERDICTS.map(([verdict, label, help]) => {
        const inGroup = rows.filter(r => r.verdict === verdict);
        if (!inGroup.length) return '';
        const items = inGroup.map(r => {
          const model = r.model || 'unknown';
          // #23154/#23109: the server folds spelling variants and puts the
          // effort label and CLI in the heading, so two rows of one model never
          // read alike; the merged spellings stay available in the tooltip.
          const heading = r.heading || `${model} (${r.effort_label || r.effort || 'unknown'})`;
          const seen = Array.isArray(r.model_spellings) && r.model_spellings.length > 1 ? `\nseen as: ${r.model_spellings.join(', ')}` : '';
          const interval = Array.isArray(r.score_interval) && r.score_interval.length === 2 ? ` · score interval ${(Number(r.score_interval[0]) || 0).toFixed(3)}–${(Number(r.score_interval[1]) || 0).toFixed(3)}` : '';
          // #24950: why the row got its verdict, a plain sentence then the
          // numbers that decided it, before the summary of its numbers.
          const why = governorPRModelVerdictWhyText(r);
          const tip = `${heading} · ${r.setup || 'unknown'}\n${r.configuration || ''}${seen}\n${why ? `${why}\n` : ''}${label}: ${r.reason || ''}${interval}\n\nClick for the detailed analysis of this model.`;
          // The short reason is always visible; the numbers that decided it
          // stay in the tooltip and the screen-reader text.
          const short = (r.verdict_why && r.verdict_why.short) || '';
          const whyHtml = short
            ? `<div class="gov-pr-model-sub gov-pr-verdict-why"><b>${escapeHtml(label)}:</b> ${escapeHtml(short)}<span class="gov-pr-verdict-sr-only"> ${escapeHtml(r.verdict_why.data || '')}</span></div>`
            : '';
          // The score the verdict compares, and what it must beat.
          const scoreText = (r.verdict_why && r.verdict_why.score_text) || '';
          const goodNeeds = (r.verdict_why && r.verdict_why.good_needs) || '';
          const scoreHtml = scoreText
            ? `<div class="gov-pr-model-sub gov-pr-verdict-score"><b>${escapeHtml(scoreText)}</b>${goodNeeds ? ` · ${escapeHtml(goodNeeds)}` : ''}</div>`
            : '';
          const reasonHtml = short
            ? (r.numbers ? `<div class="gov-pr-model-sub gov-pr-verdict-reason">${escapeHtml(r.numbers)}</div>` : '')
            : `<div class="gov-pr-model-sub gov-pr-verdict-reason">${why ? `<span class="gov-pr-verdict-sr-only">${escapeHtml(why.replace('\n', ' '))} </span>` : ''}${escapeHtml(r.reason || '')}</div>`;
          const merged = Number(r.merged_prs) || 0;
          const sampleNote = merged < minMerged ? `Only ${merged} merged ${merged === 1 ? 'PR' : 'PRs'}. These numbers move a lot until ${minMerged}.` : '';
          return `<button type="button" class="gov-pr-verdict-row verdict-${verdict}" data-action="openGovernorPRModelDetail" data-arg0="${escapeHtml(model)}" title="${escapeHtml(tip)}">
            <div><div class="gov-pr-model-name"><b>${escapeHtml(heading)}</b><span class="gov-pr-model-effort">${escapeHtml(r.setup || 'unknown')}</span></div>${whyHtml}${scoreHtml}<div class="gov-pr-model-sub gov-pr-verdict-config">${escapeHtml(r.configuration || 'configuration unknown')}</div>${reasonHtml}</div>
            <div class="gov-pr-verdict-nums">${cols.map(c => governorPRModelSummaryCell(r, c, sampleNote)).join('')}</div>
            ${sampleNote ? `<span class="gov-pr-verdict-sr-only">${escapeHtml(sampleNote)}</span>` : ''}
          </button>${governorPRModelSummaryBreakdownHtml(r)}`;
        }).join('');
        return `<div class="gov-pr-verdict-group verdict-${verdict}"><div class="gov-pr-verdict-head" title="${escapeHtml(help)}">${escapeHtml(label)} · ${inGroup.length}</div>${items}</div>`;
      }).join('');
      const sampleRule = `Each model is one row, whatever harness, effort or setup ran it; a model is judged once it has ${minMerged} merged PRs${d.min_runs ? ` and ${d.min_runs} runs` : ''}${d.filter === 'hive' ? '' : '; one that rests on a single contributor is never listed as Good'}.`;
      const baselineNote = 'Each model is compared with how the other models did in the same repos over the same period (the baseline). Failed and rework runs are compared across the whole hive, not per repo. Some repos are stricter than others, so a rate like “70% on the first try” means little by itself. The comparison shows whether a model does better or worse than you would normally get here.';
      return `<div class="gov-pr-verdicts"><div class="gov-pr-model-sub gov-pr-model-sub-spaced">${escapeHtml(baselineNote)}</div>${head}${groups}${governorPRModelsContributorComparisonHtml(d)}
        <div class="gov-pr-model-sub gov-pr-model-sub-spaced">${escapeHtml(sampleRule)} Click a row for its detailed analysis. <a href="https://github.com/hivecommons/hive/blob/v6/docs/model-rankings.md#verdicts-good-mixed-poor-not-enough-data" target="_blank" rel="noopener">How verdicts work</a></div>
      </div>`;
    }

    // One row per model (#24297): the harnesses, efforts and setups behind
    // it are listed, unranked and without a verdict, under the row, so a
    // broken setup stays visible without splitting the ranking.
    function governorPRModelSummaryBreakdownHtml(r) {
      const parts = Array.isArray(r.breakdown) ? r.breakdown : [];
      if (parts.length < 2) return '';
      const pct = v => v == null ? '—' : `${Math.round((Number(v) || 0) * 100)}%`;
      const lines = parts.map(b => `<div class="gov-pr-model-sub" title="${escapeHtml(b.configuration || '')}">${escapeHtml(b.heading || 'unknown')} · ${escapeHtml(b.setup || 'unknown')} — ${Number(b.prs) || 0} PRs, merged ${Number(b.merged_prs) || 0} of ${Number(b.decided_prs) || 0} (${pct(b.merge_rate)})</div>`).join('');
      return `<details class="gov-pr-verdict-breakdown" data-keep="${escapeHtml('pr-models:setups:' + (r.heading || r.model || ''))}"><summary title="Each harness, effort and setup behind this model, unranked: they share the model's verdict.">Setups · ${parts.length}</summary>${lines}</details>`;
    }

    // Same contributor, different models (#24043): the only comparison that
    // holds the person fixed. Contributors are numbered by the server, never
    // named; each line lists that contributor's models best first.
    function governorPRModelsContributorComparisonHtml(d) {
      const cmp = Array.isArray(d.contributor_comparison) ? d.contributor_comparison : [];
      if (!cmp.length) return '';
      const pct = v => v == null ? '—' : `${Math.round((Number(v) || 0) * 100)}%`;
      const lines = cmp.map(c => {
        const models = (Array.isArray(c.models) ? c.models : []).map(m => `${escapeHtml(m.model || 'unknown')}: ${pct(m.first_pass_rate)} first pass, merged ${Number(m.merged_prs) || 0} of ${Number(m.decided_prs) || 0}`).join(' · ');
        return `<div class="gov-pr-model-sub"><b>${escapeHtml(c.contributor || 'contributor')}</b> (${Number(c.prs) || 0} PRs) — ${models}</div>`;
      }).join('');
      return `<details class="gov-pr-model-sub-spaced" data-keep="pr-models:contributors"><summary title="Each contributor who used more than one model, with their models side by side. This holds the person fixed, which the verdicts above cannot.">Same contributor, different models · ${cmp.length}</summary>${lines}</details>`;
    }

    // The collapsed-header line in summary mode: how many models got each
    // verdict, best first.
    function governorPRModelsSummaryCounts() {
      const d = governorPRModelsSummaryCurrent();
      if (!d || !d.counts) return '';
      return GOV_PR_MODEL_VERDICTS.filter(([v]) => Number(d.counts[v] || 0) > 0).map(([v, label]) => `${Number(d.counts[v])} ${label.toLowerCase()}`).join(' · ');
    }
