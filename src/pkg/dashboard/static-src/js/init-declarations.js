    // Declarations that must be initialized before any other main-script file
    // executes.
    //
    // The served shell replaces the inline main script with
    // /assets/dashboard-main.<sha>.js loaded with `defer`
    // (webstatic.ExternalizeDashboardScript). A deferred classic script runs
    // while document.readyState is already 'interactive', so js/skins.js takes
    // its `else init();` branch in the middle of this bundle instead of waiting
    // for DOMContentLoaded. Whatever that init path can reach has to be
    // declared before js/skins.js is emitted:
    //   - a `const`/`let` read before its declaration sits in its temporal dead
    //     zone and throws ReferenceError, even behind `typeof` (the reported
    //     HIVE_MODAL_SCROLL_EPS and _acmmEvalData failures);
    //   - a `var` read before its assignment executes is still undefined (the
    //     reported NAV_GROUP_DEFAULT_ORDER.slice failure).
    // Keep this file emitted first in the main script, right after js/core.js,
    // and keep these declarations here rather than in the later area files.
    // js/bundle_declaration_order.test.js enforces the ordering.
    const HIVE_MODAL_SCROLL_EPS = 2;
    const NAV_GROUP_DEFAULT_ORDER = [
      'dashboard-section-nav-group',
      'collaborate-nav-group',
      'oc-agent-nav-group',
      'resources-nav-group',
      'intelligence-nav-group',
      'pull-requests-nav-group',
      'usage-nav-group',
      'troubleshooting-nav-group',
      'help-nav-group',
      'community-nav-group',
      'hf-nav-group'
    ];
    let _acmmEvalData = null;
    let _acmmSelectedRepo = null; // null = aggregate view
