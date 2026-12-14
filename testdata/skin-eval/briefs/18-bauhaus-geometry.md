# Brief: Bauhaus Geometry

**Mood:** Primary colors, geometric forms, form follows function
**Palette:** Pure red, yellow, blue, black, white — no intermediates
**Form factors:** Desktop, wide, TV
**Surfaces:** spoke, hub, contributor

## Description
Bauhaus principles applied to the dashboard. Primary colors only. Geometric layouts — circle, square, triangle motifs. Asymmetric balance. Grid-based. No decoration.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #ffffff, --surface-1: #f5f5f5, --surface-2: #e0e0e0, --brand: #ff0000, --accent: #0000ff, --text: #000000, --text-muted: #666666, --line-subtle: #cccccc, --line-strong: #000000, --status-ok: #00aa00, --status-warn: #ffcc00, --status-attention: #ff0000, --status-error: #cc0000, --status-info: #0000ff, --chart-1: #ff0000, --chart-2: #ffff00, --chart-3: #0000ff, --chart-4: #000000
- Fonts: ui: 'Bebas Neue', 'Oswald', sans-serif; mono: 'Space Mono', monospace
- Custom CSS: geometric card shapes (circle/square/triangle clips), primary color blocks, asymmetric grid

## Layout
- Desktop: order [overview-section, agents-section, runs-section, review-queue-section], regions: main [overview-section, agents-section], aside [runs-section, review-queue-section], spans: overview full, agents half
- Wide: 12-col main + aside, geometric regions
- TV: display mode, density tv, geometric full-screen sections

## Charts
- Series: bars
- Share: donut
- Gauge: arc
- Distribution: heat-strip
- Gridlines: strong
- Curve: linear
- Palette: 3 primary + black

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h
- throughput.trend: chart bars, range 14d
- agents.cards: compact row

## Assets
- logo.svg: "HIVE" in Bauhaus geometric letterforms

## License
CC-BY-4.0