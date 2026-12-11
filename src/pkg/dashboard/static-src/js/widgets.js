    // ── Widget registry (RFC #22969 S-13) ────────────────────────────────
    // The one list of dashboard widgets a skin may configure. js/widgets.js
    // is the browser copy; src/pkg/dashboard/skin/widgets.go mirrors it for
    // validation and the layout compile, and a drift test
    // (skin/widgets_test.go) fails when the two disagree. Registering a
    // widget here does not change how it renders: the legacy renderers stay
    // the widgets' defaults, and a skin's chart override reaches them
    // through hiveChartSkin below.
    //
    // A widget definition carries:
    //   id           "section.widget", the id a skin addresses
    //   section      the dashboard section the widget renders in
    //   data         the shape it feeds hiveChart: series, tiles, gauge, none
    //   charts       the chart kinds a skin may switch it to
    //   defaultChart the widget's own chart kind (its hand-tuned render)
    //   sizes        the footprint sizes a skin may pick
    //   render       optional; the function that draws the widget when the
    //                registry drives rendering (Studio live previews)
    (function () {
      var registry = {};

      function defChartList(def) {
        return (def && Array.isArray(def.charts)) ? def.charts : [];
      }

      window.hiveRegisterWidget = function (def) {
        if (!def || typeof def.id !== 'string' || !def.id) return false;
        if (typeof def.section !== 'string' || !def.section) return false;
        if (def.defaultChart && defChartList(def).indexOf(def.defaultChart) < 0) return false;
        registry[def.id] = {
          id: def.id,
          section: def.section,
          data: def.data || 'none',
          charts: defChartList(def).slice(),
          defaultChart: def.defaultChart || '',
          sizes: (Array.isArray(def.sizes) ? def.sizes : []).slice(),
          render: typeof def.render === 'function' ? def.render : null
        };
        return true;
      };
      window.hiveWidget = function (id) {
        return Object.prototype.hasOwnProperty.call(registry, id) ? registry[id] : null;
      };
      window.hiveWidgets = function () {
        return Object.keys(registry).sort();
      };

      // The skin's widget preferences for this page (chart kind overrides),
      // set by the layout apply in skin-engine.js. Tests can seed it.
      var widgetPrefs = null;
      window.hiveSkinWidgetPrefs = function (prefs) {
        if (arguments.length > 0) widgetPrefs = prefs || null;
        return widgetPrefs || {};
      };

      // hiveWidgetChartPick resolves the chart kind a widget should render:
      // the skin's override when it names a kind this widget allows and it
      // differs from the widget's own default (the default keeps the
      // hand-tuned render), otherwise '' so the caller renders as before.
      // A disallowed or equal-to-default kind is ignored — the widget
      // default wins, the same fallback the RFC defines.
      window.hiveWidgetChartPick = function (widgetId) {
        var def = window.hiveWidget(widgetId);
        if (!def) return '';
        var pref = window.hiveSkinWidgetPrefs()[widgetId];
        var kind = pref && typeof pref === 'object' ? String(pref.chart || '') : '';
        if (!kind) return '';
        if (def.charts.indexOf(kind) < 0) return '';
        if (kind === def.defaultChart) return '';
        return kind;
      };

      // hiveChartSkin renders the widget through hiveChart when the skin
      // overrides its chart kind, and returns '' when it does not — the
      // caller then renders its own (today, byte-identical) chart.
      window.hiveChartSkin = function (widgetId, data, opts) {
        var kind = window.hiveWidgetChartPick(widgetId);
        if (!kind || typeof window.hiveChart !== 'function') return '';
        try {
          var chartOpts = Object.assign({}, opts || {}, { widget: widgetId });
          return window.hiveChart(kind, data, chartOpts);
        } catch (e) {
          // A failed override render must never leave the widget blank:
          // fall back to the caller's own render.
          return '';
        }
      };

      // ── The first widgets (RFC #22969 section 4) ──
      // Keep this list in the same order as widgetDefs in
      // src/pkg/dashboard/skin/widgets.go; the drift test compares them
      // entry by entry.
      window.hiveRegisterWidget({
        id: 'overview.kpis', section: 'overview-section', data: 'tiles',
        charts: ['number'], defaultChart: 'number', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'throughput.trend', section: 'pr-throughput-section', data: 'series',
        charts: ['area', 'line', 'bars', 'step', 'sparkline', 'stacked-bar'], defaultChart: 'area', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'throughput.metric-sparks', section: 'pr-throughput-section', data: 'series',
        charts: ['sparkline', 'line', 'area', 'bars', 'step'], defaultChart: 'sparkline', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'cost.trend', section: 'cost-panel', data: 'series',
        charts: ['area', 'line', 'bars', 'step', 'sparkline'], defaultChart: 'area', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'cost.mini', section: 'cost-panel', data: 'series',
        charts: ['sparkline', 'line', 'area', 'bars'], defaultChart: 'sparkline', sizes: ['s']
      });
      window.hiveRegisterWidget({
        id: 'budget.history', section: 'cost-panel', data: 'series',
        charts: ['bars', 'line', 'area', 'step', 'sparkline'], defaultChart: 'bars', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'budget.window', section: 'cost-panel', data: 'gauge',
        charts: ['bar', 'arc', 'number'], defaultChart: 'bar', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'subscription.gauge', section: 'overview-section', data: 'gauge',
        charts: ['arc', 'number', 'bar'], defaultChart: 'arc', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'history.sparklines', section: 'governor', data: 'series',
        charts: ['sparkline', 'line', 'area', 'bars', 'step'], defaultChart: 'sparkline', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'tokens.by-backend', section: 'token-panel', data: 'series',
        charts: ['bar', 'donut', 'treemap', 'stacked-bar', 'heat-strip'], defaultChart: 'bar', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'compliance.trend', section: 'audit-section', data: 'series',
        charts: ['heat-strip', 'bars', 'sparkline', 'line'], defaultChart: 'heat-strip', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'evidence.sentinel', section: 'evidence-section', data: 'series',
        charts: ['sparkline', 'line', 'area', 'bars', 'step'], defaultChart: 'sparkline', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'watchdog.activity', section: 'agents-section', data: 'series',
        charts: ['sparkline', 'line', 'area', 'bars', 'step'], defaultChart: 'sparkline', sizes: ['s', 'm']
      });
      window.hiveRegisterWidget({
        id: 'agents.cards', section: 'agents-section', data: 'none',
        charts: [], defaultChart: '', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'tracker.rows', section: 'activity-monitor-section', data: 'none',
        charts: [], defaultChart: '', sizes: ['s', 'm', 'l']
      });
      window.hiveRegisterWidget({
        id: 'people.graph', section: 'contributors-section', data: 'none',
        charts: [], defaultChart: '', sizes: ['s', 'm', 'l']
      });
    })();
