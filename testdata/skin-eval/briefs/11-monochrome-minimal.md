# Brief: Monochrome Minimal

**Mood:** Black, white, grey — essential only, zero decoration
**Palette:** 8 greys from #000 to #fff, no hue
**Form factors:** Desktop, wide
**Surfaces:** spoke, contributor

## Description
Purely functional. No brand color. No rounded corners. No shadows. No motion. Information hierarchy through weight, scale, and space alone. For those who want the dashboard to disappear.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #ffffff, --surface-1: #fafafa, --surface-2: #f0f0f0, --surface-3: #e0e0e0, --brand: #1a1a1a, --accent: #404040, --text: #0a0a0a, --text-muted: #525252, --text-faint: #a3a3a3, --line-subtle: #e5e5e5, --line-strong: #d4d4d4, --status-ok: #1a1a1a, --status-warn: #404040, --status-attention: #525252, --status-error: #0a0a0a, --status-info: #262626, --chart-1: #1a1a1a, --chart-2: #404040, --chart-3: #525252, --chart-4: #737373, --chart-5: #a3a3a3
- Fonts: ui: 'IBM Plex Sans', system-ui; mono: 'IBM Plex Mono', monospace
- Custom CSS: zero border-radius, zero box-shadow, zero transitions

## Layout
- Desktop: order [overview-section, agents-section, runs-section, review-queue-section, repos-section], spans: overview full, agents half, runs half, review half, repos half
- Wide: aside for token-panel, cost-panel

## Charts
- Series: line
- Share: table
- Gauge: arc
- Distribution: table
- Gridlines: subtle
- Curve: linear
- Palette: 5 grey tones

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today
- throughput.trend: chart line, range 30d
- agents.cards: compact row

## Assets
None

## License
CC-BY-4.0