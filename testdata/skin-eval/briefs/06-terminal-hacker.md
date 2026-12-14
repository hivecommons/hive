# Brief: Terminal Hacker

**Mood:** Green-on-black CRT — raw, technical, no nonsense
**Palette:** Phosphor green (#00ff41), black, dim green, bright green
**Form factors:** Desktop, wide
**Surfaces:** spoke, contributor, widget

## Description
For the engineer who lives in vim. Monospace everything. No rounded corners. No shadows. Instant response. Matrix rain optional. Accessibility: high contrast mode by default.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 0.9
- Base theme: hive
- Custom tokens: --surface-0: #000000, --surface-1: #001100, --surface-2: #002200, --surface-3: #003300, --brand: #00ff41, --accent: #00cc33, --text: #00ff41, --text-muted: #008811, --text-faint: #004408, --line-subtle: #003300, --line-strong: #00ff41, --status-ok: #00ff41, --status-warn: #ffff00, --status-attention: #ff8800, --status-error: #ff0000, --status-info: #00ffff, --chart-1: #00ff41, --chart-2: #00cc33, --chart-3: #009922, --chart-4: #006611
- Fonts: ui: 'JetBrains Mono', 'Fira Code', monospace; mono: same
- Custom CSS: everything monospace, no border-radius, block cursor blink

## Layout
- Desktop: order [overview-section, agents-section, runs-section, review-queue-section, repos-section, inbox-section, audit-section, logs-section, debug-section], spans all full, no hide, no collapse
- Wide: aside for token-panel, cost-panel

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Distribution: table
- Gridlines: strong
- Curve: step
- Palette: 4 phosphor intensities

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used, queue-depth, build-status, test-pass-rate]
- throughput.trend: chart line, range 30d
- cost.trend: chart line, range 30d
- agents.cards: compact row (text only)
- tracker.rows: density compact

## Assets
None

## License
CC-BY-4.0