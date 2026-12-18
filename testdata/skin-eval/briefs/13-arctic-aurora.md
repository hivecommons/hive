# Brief: Arctic Aurora

**Mood:** Northern lights over ice — ethereal, cool, dynamic
**Palette:** Ice white, glacial blue, aurora green, violet, soft pink
**Form factors:** Desktop, TV, wide
**Surfaces:** spoke, hub

## Description
Light theme that feels like an arctic night. Subtle animated aurora gradient on brand elements. Cool palette with unexpected warmth in accents. TV mode for ambient display.

## Must have
- Density: cozy
- Corners: round
- Shadows: soft
- Motion: full
- Type scale: 1.1
- Base theme: nord
- Custom tokens: --surface-0: #f8fafc, --surface-1: #f0f4f8, --surface-2: #e2e8f0, --surface-3: #cbd5e1, --brand: #0ea5e9, --accent: #a855f7, --text: #0f172a, --text-muted: #475569, --text-faint: #94a3b8, --line-subtle: #e2e8f0, --line-strong: #94a3b8, --status-ok: #22c55e, --status-warn: #f59e0b, --status-attention: #ec4899, --status-error: #ef4444, --status-info: #0ea5e9, --chart-1: #0ea5e9, --chart-2: #a855f7, --chart-3: #22c55e, --chart-4: #ec4899, --chart-5: #f59e0b, --chart-6: #06b6d4
- Fonts: ui: 'DM Sans', system-ui; mono: 'DM Mono', monospace
- Custom CSS: animated aurora gradient on .brand-element, subtle shimmer on cards

## Layout
- Desktop: overview full, cluster-health half, reach half, scale-controls third, usage third, notifications third
- TV: display mode, density tv, playlist [overview, cluster-health, reach, scale-controls], interval 90s, type_scale 1.4
- Wide: aside for token-panel, reach-panel

## Charts
- Series: line
- Share: arc
- Gauge: arc
- Distribution: heat-strip
- Gridlines: subtle
- Curve: monotone
- Palette: 6 aurora tokens

## Widgets
- overview.kpis: tiles [agents-active, clusters-healthy, reach-score, spend-today
- throughput.trend: chart line, range 24h
- cost.trend: chart area, range 7d

## Assets
- logo.svg: stylized aurora curve

## License
CC-BY-4.0