# Brief: Space Mission Control

**Mood:** NASA mission control — functional, data-dense, real-time, high stakes
**Palette:** Console grey, warning amber, go green, abort red, telemetry blue, white
**Form factors:** Desktop, wide, TV
**Surfaces:** spoke, hub, contributor, widget

## Description
Mission-critical dashboard. Every pixel earns its place. Real-time telemetry feel. High information density. Color = state (green=go, amber=watch, red=abort). TV mode for wall of screens. Widget surface for console panels.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 0.9
- Base theme: hive
- Custom tokens: --surface-0: #1a1a1a, --surface-1: #222222, --surface-2: #2a2a2a, --surface-3: #333333, --brand: #00ff00, --accent: #ffaa00, --text: #ffffff, --text-muted: #aaaaaa, --text-faint: #666666, --line-subtle: #333333, --line-strong: #00ff00, --status-ok: #00ff00, --status-warn: #ffaa00, --status-attention: #ff8800, --status-error: #ff0000, --status-info: #00aaff, --chart-1: #00ff00, --chart-2: #ffaa00, --chart-3: #00aaff, --chart-4: #ff0000, --chart-5: #ffffff, --chart-6: #aaaaaa, --chart-7: #88ff88, --chart-8: #ffcc88
- Fonts: ui: 'Orbitron', 'Rajdhani', monospace; mono: 'Share Tech Mono', monospace
- Custom CSS: console panel borders, telemetry blinking on status-ok, monospace everything

## Layout
- Desktop: order [overview-section, activity-monitor-section, agents-section, runs-section, review-queue-section, repos-section, inbox-section, audit-section], spans: overview full, activity full, agents half, runs half, review half, repos half, inbox half, audit half
- Wide: aside for token-panel, cost-panel, model-panel, cluster-panel
- TV: display mode, density tv, playlist [overview, activity, agents, runs, review], interval 30s, spatial nav
- Widget (Übersicht): size m, panels [agents, governor, throughput], charts: { throughput: bars }

## Charts
- Series: bars
- Share: arc
- Gauge: arc
- Distribution: heat-strip
- Gridlines: strong
- Curve: step
- Palette: 8 mission colors

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used, queue-depth, build-status, test-pass-rate, cluster-health, model-latency]
- throughput.trend: chart bars, range 24h
- cost.trend: chart bars, range 7d
- agents.cards: compact row (telemetry style)
- tracker.rows: density compact (telemetry list)
- governor.panel: custom widget for merge lane state

## Assets
- logo.svg: NASA-style "HIVE" meatball

## License
CC-BY-4.0