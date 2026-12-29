    // PRs by model: minimum sample and grouping (#22320). The same controls,
    // with the same semantics, sit on Operations → Most effective models
    // (contribute_landing.go). The selection lives in the page URL
    // (?min_sample=, ?sample_basis=runs|merged_prs, ?group_by=) under the
    // names /api/governor/pr-models takes (#22317, #22318), so a reload or a
    // shared link keeps it. Nothing set means the server's saved default.
    const GOV_PR_MODELS_SAMPLE_PRESETS = [5, 25, 50, 100, 200];
    const GOV_PR_MODELS_SAMPLE_MAX = 1000;
    // Composite formula (#22335) and recency half-life (#22346) ride the same
    // selection: ?rank_by= and ?half_life= under the API's own names, so a
    // shared link opens the same view. An empty half-life follows the hive's
    // saved default; 'off' asks for no weighting explicitly.
    const GOV_PR_MODELS_HALF_LIVES = ['7d', '14d', '30d'];
    let govPRModelsSample = readGovernorPRModelsSampleFromURL();
    // The custom-value input stays open after "custom…" is picked, even while
    // the value still matches a preset.
    let govPRModelsSampleCustomOpen = govPRModelsSample.min > 0 && !GOV_PR_MODELS_SAMPLE_PRESETS.includes(govPRModelsSample.min);

    function readGovernorPRModelsSampleFromURL() {
      let q;
      try { q = new URLSearchParams(window.location.search); } catch (_) { q = new URLSearchParams(''); }
      const n = parseInt(q.get('min_sample') || '', 10);
      const basis = q.get('sample_basis');
      const halfLife = q.get('half_life');
      return {
        min: n >= 1 && n <= GOV_PR_MODELS_SAMPLE_MAX ? n : 0,
        basis: basis === 'runs' || basis === 'merged_prs' ? basis : '',
        group: q.get('group_by') === 'model_effort_config' ? 'model_effort_config' : 'model',
        rankBy: q.get('rank_by') === 'quality' || q.get('rank_by') === 'cost' ? q.get('rank_by') : 'success',
        halfLife: GOV_PR_MODELS_HALF_LIVES.includes(halfLife) ? halfLife : (halfLife === '0' || halfLife === '0d' || halfLife === 'off' ? 'off' : ''),
      };
    }

    function writeGovernorPRModelsSampleToURL() {
      try {
        const u = new URL(window.location.href);
        const s = govPRModelsSample;
        if (s.min) u.searchParams.set('min_sample', String(s.min)); else u.searchParams.delete('min_sample');
        if (s.basis) u.searchParams.set('sample_basis', s.basis); else u.searchParams.delete('sample_basis');
        if (s.group !== 'model') u.searchParams.set('group_by', s.group); else u.searchParams.delete('group_by');
        if (s.rankBy !== 'success') u.searchParams.set('rank_by', s.rankBy); else u.searchParams.delete('rank_by');
        if (s.halfLife === 'off') u.searchParams.set('half_life', '0');
        else if (s.halfLife) u.searchParams.set('half_life', s.halfLife);
        else u.searchParams.delete('half_life');
        window.history.replaceState(window.history.state, '', u.toString());
      } catch (_) { /* no history API: keep the choice for this page only */ }
    }

    // Query-string suffix for /api/governor/pr-models; empty when nothing is set.
    function governorPRModelsSampleQuery() {
      const s = govPRModelsSample;
      return governorPRModelsSourceQuery() + (s.min ? `&min_sample=${s.min}` : '') + (s.basis ? `&sample_basis=${s.basis}` : '') + (s.group !== 'model' ? `&group_by=${s.group}` : '')
        + (s.rankBy !== 'success' ? `&rank_by=${s.rankBy}` : '')
        + (s.halfLife === 'off' ? '&half_life=0' : (s.halfLife ? `&half_life=${s.halfLife}` : ''));
    }

    function governorPRModelsSampleBasisLabel(basis) {
      return basis === 'runs' ? 'runs' : 'merged PRs';
    }

    function applyGovernorPRModelsSample(next) {
      govPRModelsSample = { ...govPRModelsSample, ...next };
      writeGovernorPRModelsSampleToURL();
      renderGovernorFromLastStatus();
      return loadGovernorPRModels(true, govPRModelsWindow);
    }

    function setGovernorPRModelsMinSample(value) {
      if (value === 'custom') {
        govPRModelsSampleCustomOpen = true;
        renderGovernorFromLastStatus();
        document.querySelector('.gov-pr-models-sample-custom')?.focus({ preventScroll: true });
        return Promise.resolve();
      }
      const n = parseInt(value, 10);
      govPRModelsSampleCustomOpen = false;
      return applyGovernorPRModelsSample({ min: n >= 1 && n <= GOV_PR_MODELS_SAMPLE_MAX ? n : 0 });
    }
    window.setGovernorPRModelsMinSample = setGovernorPRModelsMinSample;

    function setGovernorPRModelsMinSampleCustom(value) {
      const n = Math.round(Number(value));
      if (!(n >= 1 && n <= GOV_PR_MODELS_SAMPLE_MAX)) { renderGovernorFromLastStatus(); return Promise.resolve(); }
      govPRModelsSampleCustomOpen = true;
      return applyGovernorPRModelsSample({ min: n });
    }
    window.setGovernorPRModelsMinSampleCustom = setGovernorPRModelsMinSampleCustom;

    function setGovernorPRModelsSampleBasis(basis) {
      return applyGovernorPRModelsSample({ basis: basis === 'runs' ? 'runs' : 'merged_prs' });
    }
    window.setGovernorPRModelsSampleBasis = setGovernorPRModelsSampleBasis;

    function setGovernorPRModelsGroupBy(group) {
      return applyGovernorPRModelsSample({ group: group === 'model_effort_config' ? 'model_effort_config' : 'model' });
    }
    window.setGovernorPRModelsGroupBy = setGovernorPRModelsGroupBy;

    // Composite formula (#22335): rank_by=success|quality|cost.
    function setGovernorPRModelsRankBy(rankBy) {
      return applyGovernorPRModelsSample({ rankBy: rankBy === 'quality' || rankBy === 'cost' ? rankBy : 'success' });
    }
    window.setGovernorPRModelsRankBy = setGovernorPRModelsRankBy;

    // Recency half-life (#22346): '' follows the saved default, 'off' asks
    // for no weighting, else a day count.
    function setGovernorPRModelsHalfLife(halfLife) {
      return applyGovernorPRModelsSample({ halfLife: GOV_PR_MODELS_HALF_LIVES.includes(halfLife) || halfLife === 'off' ? halfLife : '' });
    }
    window.setGovernorPRModelsHalfLife = setGovernorPRModelsHalfLife;

    // The threshold and basis the server applied; older servers only report
    // min_merged_prs.
    function governorPRModelsAppliedSample(data) {
      const basis = data?.sample_basis === 'runs' ? 'runs' : 'merged_prs';
      const min = Number(data?.min_sample || 0) || (basis === 'runs' ? govPRModelsSample.min : Number(data?.min_merged_prs || 0)) || 5;
      return { min, basis };
    }

    function governorPRModelsSampleControlsHtml(data) {
      const s = govPRModelsSample;
      const shown = s.min || governorPRModelsAppliedSample(data).min;
      const custom = govPRModelsSampleCustomOpen || !GOV_PR_MODELS_SAMPLE_PRESETS.includes(shown);
      const opts = GOV_PR_MODELS_SAMPLE_PRESETS.map(n => `<option value="${n}"${!custom && n === shown ? ' selected' : ''}>${n}</option>`).join('')
        + `<option value="custom"${custom ? ' selected' : ''}>custom…</option>`;
      const customInput = custom
        ? `<input type="number" class="hv-btn btn-secondary btn-sm gov-pr-models-sample-custom" min="1" max="${GOV_PR_MODELS_SAMPLE_MAX}" step="1" value="${shown}" data-change-action="setGovernorPRModelsMinSampleCustom" data-arg-types="v" aria-label="Custom minimum sample">`
        : '';
      const basis = s.basis || (data?.sample_fallback ? 'runs' : (data?.sample_basis === 'runs' ? 'runs' : 'merged_prs'));
      const basisButtons = [['merged_prs', 'merged PRs'], ['runs', 'runs']].map(([v, label]) => `<button type="button" class="${basis === v ? 'active' : ''}" aria-pressed="${basis === v}" data-action="setGovernorPRModelsSampleBasis" data-arg0="${v}" title="Count the minimum sample in ${label}">${label}</button>`).join('');
      const groupButtons = [['model', 'collapse', 'One row per model: every effort and run configuration rolled up'], ['model_effort_config', 'split', 'One row per model, reasoning effort and run configuration']].map(([v, label, help]) => `<button type="button" class="${s.group === v ? 'active' : ''}" aria-pressed="${s.group === v}" data-action="setGovernorPRModelsGroupBy" data-arg0="${v}" title="${help}">${label}</button>`).join('');
      const rankButtons = [['success', 'success', 'Rank by the composite success score'], ['quality', 'quality', 'Success times one minus the Wilson upper bounds of the maintainer-edit and 14-day revert rates'], ['cost', 'cost', 'Success divided by tokens per merged PR; rows with unknown usage stay unranked']].map(([v, label, help]) => `<button type="button" class="${s.rankBy === v ? 'active' : ''}" aria-pressed="${s.rankBy === v}" data-action="setGovernorPRModelsRankBy" data-arg0="${v}" title="${help}">${label}</button>`).join('');
      const halfLifeButtons = [['', 'default', 'Follow the hive\'s saved recency half-life default'], ['off', 'off', 'No recency weighting: every PR and run counts equally'], ...GOV_PR_MODELS_HALF_LIVES.map(v => [v, v, `Each PR and run contributes 0.5^(age/${v}) to the counts behind the score`])].map(([v, label, help]) => `<button type="button" class="${s.halfLife === v ? 'active' : ''}" aria-pressed="${s.halfLife === v}" data-action="setGovernorPRModelsHalfLife" data-arg0="${v}" title="${help}">${label === 'default' ? 'half-life default' : (label === 'off' ? 'half-life off' : `half-life ${label}`)}</button>`).join('');
      return `${governorPRModelsSourceHtml()}<div class="gov-pr-models-sample gov-pr-models-toggle" role="group" aria-label="Minimum sample and grouping">
        <label>min sample <select class="hv-btn btn-secondary btn-sm" data-change-action="setGovernorPRModelsMinSample" data-arg-types="v" aria-label="Minimum sample">${opts}</select></label>${customInput}
        <span class="gov-pr-models-sample-group" role="group" aria-label="Sample basis">${basisButtons}</span>
        <span class="gov-pr-models-sample-group" role="group" aria-label="Rows">${groupButtons}</span>
        <span class="gov-pr-models-sample-group" role="group" aria-label="Rank by">${rankButtons}</span>
        <span class="gov-pr-models-sample-group" role="group" aria-label="Recency half-life">${halfLifeButtons}</span>
      </div>`;
    }

    // Says when the runs basis fell back to merged PRs, so zero runs never
    // reads as zero effectiveness, and how many rows the threshold kept out of
    // the rank (they stay listed, unranked).
    function governorPRModelsSampleNoteHtml(data) {
      if (!data) return '';
      const parts = [];
      if (data.sample_fallback) parts.push('No runs are recorded for these rows (hive agents never record contributor runs), so the minimum counts merged PRs instead. No runs means unmeasured, not ineffective.');
      const hidden = Number(data.hidden_rows || 0);
      if (hidden > 0) {
        const applied = governorPRModelsAppliedSample(data);
        parts.push(`${hidden} combination${hidden === 1 ? '' : 's'} hidden below ${applied.min} ${governorPRModelsSampleBasisLabel(applied.basis)}: listed unranked below.`);
      }
      return parts.length ? `<div class="gov-pr-model-sub gov-pr-model-sub-spaced gov-pr-models-sample-note" role="status">${parts.map(escapeHtml).join(' ')}</div>` : '';
    }
