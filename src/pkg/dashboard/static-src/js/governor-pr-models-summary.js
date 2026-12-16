    // PRs by model verdict summary (#22628): the card's default view. Each
    // model (one row per canonical model, #24297) is Good, Mixed, Poor or Not enough data against this
    // hive's baseline, with a one-line reason and at most five numbers. The
    // server computes it (GET /api/governor/pr-models?view=summary, which
    // depends on the window only), so this view, Operations → Most effective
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
      merged_prs: 'Merged PRs',
      merge_rate: 'Merge rate',
      first_pass_rate: 'First pass',
      time_to_merge: 'Time to merge',
      cost_per_merged_pr: 'Cost / merged PR',
    };

    async function loadGovernorPRModelsSummary(force, windowName = govPRModelsWindow) {
      const requestedWindow = normalizeGovernorPRModelsWindowName(windowName);
      if (govPRModelsSummaryLoading) return;
      if (!force && govPRModelsSummaryData && govPRModelsSummaryData.window === requestedWindow) return;
      govPRModelsSummaryLoading = true;
      try {
        const res = await fetch(`/api/governor/pr-models?window=${encodeURIComponent(requestedWindow)}&view=summary`);
        if (res.ok) {
          const data = await res.json();
          govPRModelsSummaryData = { ...data, window: data?.window || requestedWindow };
        }
      } catch (_) {
        govPRModelsSummaryData = { window: requestedWindow, rows: [], columns: [], counts: {} };
      } finally {
        govPRModelsSummaryLoading = false;
        renderGovernorFromLastStatus();
      }
      if (govPRModelsWindow !== requestedWindow) loadGovernorPRModelsSummary(true, govPRModelsWindow);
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

    function governorPRModelSummaryValue(row, col) {
      const pct = v => `${Math.round((Number(v) || 0) * 100)}%`;
      switch (col) {
        case 'merged_prs': return String(row.merged_prs || 0);
        case 'merge_rate': return row.merge_rate == null ? '—' : pct(row.merge_rate);
        case 'first_pass_rate': return row.first_pass_rate == null ? '—' : pct(row.first_pass_rate);
        case 'time_to_merge': return row.median_time_to_merge_minutes == null ? '—' : formatFixTime(row.median_time_to_merge_minutes);
        case 'cost_per_merged_pr': return row.cost_per_merged_pr_usd == null ? '—' : `$${Number(row.cost_per_merged_pr_usd).toFixed(2)}`;
      }
      return '—';
    }

    function governorPRModelsSummaryCurrent() {
      const d = govPRModelsSummaryData;
      return d && d.window === govPRModelsWindow ? d : null;
    }

    function governorPRModelsSummaryHtml() {
      const d = governorPRModelsSummaryCurrent();
      if (!d) return '<div class="gov-pr-models-empty">Loading verdicts…</div>';
      const rows = Array.isArray(d.rows) ? d.rows : [];
      if (!rows.length) return '<div class="gov-pr-models-empty">No agent-authored PRs in window.</div>';
      // Only the columns some row has data for (the server lists them).
      const cols = (Array.isArray(d.columns) && d.columns.length ? d.columns : ['merged_prs']).filter(c => GOV_PR_MODEL_SUMMARY_COLUMNS[c]);
      const head = `<div class="gov-pr-verdict-row gov-pr-verdict-colhead" aria-hidden="true"><div>Model</div><div class="gov-pr-verdict-nums">${cols.map(c => `<div>${escapeHtml(GOV_PR_MODEL_SUMMARY_COLUMNS[c])}</div>`).join('')}</div></div>`;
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
          const tip = `${heading} · ${r.setup || 'unknown'}\n${r.configuration || ''}${seen}\n${label}: ${r.reason || ''}${interval}\n\nClick for the detailed analysis of this model.`;
          return `<button type="button" class="gov-pr-verdict-row verdict-${verdict}" data-action="openGovernorPRModelDetail" data-arg0="${escapeHtml(model)}" title="${escapeHtml(tip)}">
            <div><div class="gov-pr-model-name"><b>${escapeHtml(heading)}</b><span class="gov-pr-model-effort">${escapeHtml(r.setup || 'unknown')}</span></div><div class="gov-pr-model-sub gov-pr-verdict-config">${escapeHtml(r.configuration || 'configuration unknown')}</div><div class="gov-pr-model-sub gov-pr-verdict-reason">${escapeHtml(r.reason || '')}</div></div>
            <div class="gov-pr-verdict-nums">${cols.map(c => `<div data-label="${escapeHtml(GOV_PR_MODEL_SUMMARY_COLUMNS[c])}">${escapeHtml(governorPRModelSummaryValue(r, c))}</div>`).join('')}</div>
          </button>${governorPRModelSummaryBreakdownHtml(r)}`;
        }).join('');
        return `<div class="gov-pr-verdict-group verdict-${verdict}"><div class="gov-pr-verdict-head" title="${escapeHtml(help)}">${escapeHtml(label)} · ${inGroup.length}</div>${items}</div>`;
      }).join('');
      const perRepo = d.baseline_scope === 'repo' ? ' First pass and merge rate are compared per repo: each model against the repos it worked in.' : '';
      const baseline = `Baseline: this hive's pooled effectiveness ${(Number(d.baseline) || 0).toFixed(3)} (first pass alone ${Math.round((Number(d.baseline_first_pass) || 0) * 100)}%).${perRepo} Each model is one row, whatever harness, effort or setup ran it; a model is judged once it has ${d.min_merged_prs || 5} merged PRs${d.min_runs ? ` and ${d.min_runs} runs` : ''}; one that rests on a single contributor is never listed as Good.`;
      return `<div class="gov-pr-verdicts">${head}${groups}${governorPRModelsContributorComparisonHtml(d)}
        <div class="gov-pr-model-sub gov-pr-model-sub-spaced" title="${escapeHtml(d.rule || '')}">${escapeHtml(baseline)} Click a row for its detailed analysis. <a href="https://github.com/hivecommons/hive/blob/v6/docs/model-rankings.md#verdicts-good-mixed-poor-not-enough-data" target="_blank" rel="noopener">How verdicts work</a></div>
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
      return `<details class="gov-pr-verdict-breakdown"><summary title="Each harness, effort and setup behind this model, unranked: they share the model's verdict.">Setups · ${parts.length}</summary>${lines}</details>`;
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
      return `<details class="gov-pr-model-sub-spaced"><summary title="Each contributor who used more than one model, with their models side by side. This holds the person fixed, which the verdicts above cannot.">Same contributor, different models · ${cmp.length}</summary>${lines}</details>`;
    }

    // The collapsed-header line in summary mode: how many models got each
    // verdict, best first.
    function governorPRModelsSummaryCounts() {
      const d = governorPRModelsSummaryCurrent();
      if (!d || !d.counts) return '';
      return GOV_PR_MODEL_VERDICTS.filter(([v]) => Number(d.counts[v] || 0) > 0).map(([v, label]) => `${Number(d.counts[v])} ${label.toLowerCase()}`).join(' · ');
    }
