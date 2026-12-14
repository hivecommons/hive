    // PRs by model, split by effort (#21605): one row per (model, effort)
    // pair, each ranked on its own by the server under the same minimum
    // sample. Effort values are shown exactly as recorded; "unknown" means
    // no effort was recorded. The choice is remembered per viewer.
    let govPRModelsSplitEffort = loadGovernorPRModelsSplitEffort();

    function loadGovernorPRModelsSplitEffort() {
      try { return localStorage.getItem('hive-gov-pr-models-split-effort') === '1'; } catch (_) { return false; }
    }

    function setGovernorPRModelsSplitEffort() {
      govPRModelsSplitEffort = !govPRModelsSplitEffort;
      try {
        localStorage.setItem('hive-gov-pr-models-split-effort', govPRModelsSplitEffort ? '1' : '0');
      } catch (_) { /* storage unavailable: keep the choice for this page only */ }
      renderGovernorFromLastStatus();
    }
    window.setGovernorPRModelsSplitEffort = setGovernorPRModelsSplitEffort;

    function governorPRModelsSplitEffortButton() {
      return `<button type="button" class="${govPRModelsSplitEffort ? 'active' : ''}" aria-pressed="${govPRModelsSplitEffort}" data-action="setGovernorPRModelsSplitEffort" title="One row per model and reasoning effort, each ranked on its own">split by effort</button>`;
    }

    // Bucket-shaped rows, one per effort slice. A bucket without efforts
    // (older server) stays one row.
    function governorPRModelEffortRows(buckets) {
      return (buckets || []).flatMap(b => {
        if (!Array.isArray(b.efforts) || !b.efforts.length) return [b];
        return b.efforts.map(e => ({
          model: b.model,
          backend: b.backend,
          backends: b.backends,
          effort: e.effort || 'unknown',
          effort_label: e.effort_label,
          // #22390: the combined view's marker counts, so an effort row
          // that folds in inferred or unknown-provenance runs says so.
          inferred_runs: e.inferred_runs || 0,
          unknown_runs: e.unknown_runs || 0,
          prs: e.prs || 0,
          merged: e.merged || 0,
          open: e.open || 0,
          closed_unmerged: e.closed_unmerged || 0,
          rework: e.rework || {
            sample_prs: e.sample_prs || 0,
            first_pass_merged: e.first_pass_merged || 0,
            first_pass_merge_rate: e.first_pass_merge_rate || 0,
            avg_review_rounds: e.avg_review_rounds || 0,
            avg_fix_attempts: e.avg_fix_attempts || 0,
          },
          effectiveness: e.effectiveness || {},
        }));
      });
    }
