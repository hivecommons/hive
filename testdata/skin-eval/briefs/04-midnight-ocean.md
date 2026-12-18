# Brief: Midnight Ocean

**Mood:** Deep water at night — bioluminescence, pressure, mystery
**Palette:** Near-black, deep teal, electric blue, pearl, abyssal purple
**Form factors:** Desktop, TV, wide
**Surfaces:** spoke, hub, contributor

## Description
Dark theme for night owls and server rooms. Bioluminescent accents pulse gently. High contrast for readability in darkness. TV mode optimized for 10-foot viewing on dark walls.

## Must have
- Density: compact
- Corners: soft
- Shadows: deep
- Motion: subtle
- Type scale: 1.1
- Base theme: hive
- Custom tokens: --surface-0: #030712, --surface-1: #071022, --surface-2: #0c1a3a, --brand: #00d4ff, --accent: #7c3aed, --text: #e0f2fe, --text-muted: #93c5fd, --line-subtle: #1e3a5f, --line-strong: #0ea5e9, --chart-1: #00d4ff, --chart-2: #a855f7, --chart-3: #22d3ee, --chart-4: #c084fc, --chart-5: #06b6d4, --chart-6: #d946ef
- Fonts: ui: 'Space Grotesk', system-ui; mono: 'JetBrains Mono', monospace

## Layout
- Desktop: overview full, cluster health half, reach half, scale controls third, usage third, notifications third
- TV: display mode, density tv, playlist [overview, cluster-health, reach], interval 60s, safe inset 5%
- Wide: aside for token panel and cost panel, main 12-col grid

## Charts
- Series: line
- Share: arc
- Gauge: arc
- Distribution: heat-strip
- Gridlines: none
- Curve: monotone
- Palette: 6 bioluminescent tokens

## Widgets
- overview.kpis: tiles [agents-active, clusters-healthy, reach-score, spend-today
- throughput.trend: chart line, range 24h
- cost.trend: chart area, range 7d

## Assets
- logo.svg: bioluminescent wave form

## License
CC-BY-4.0