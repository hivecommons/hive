    // ── Shared ACMM evaluation state ─────────────────────────────────────
    // These mutable bindings are read by js/sections.js (collapsed advisory
    // summaries) as well as by js/acmm.js and js/plan-agent-controls.js. They
    // live here, in a module that loads before every reader, rather than at
    // the tail of js/plan-agent-controls.js: all sources are concatenated
    // into one classic script, so a `let`/`const` declared after an earlier
    // file that reads it is in its temporal dead zone while that file runs.
    let _acmmEvalData = null;
    let _acmmSelectedRepo = null; // null = aggregate view
    const _acmmOpenedIssues = {}; // key: "repo:criterionId" → {number, url, identifier, tracker}
    // Where "Open Issue" files: null = the server's configured default
    // (governor.acmm.issue_tracker), else 'github' | 'linear' chosen in the
    // level dialog's selector. Only offered when the work source is Linear.
    let _acmmTracker = null;
