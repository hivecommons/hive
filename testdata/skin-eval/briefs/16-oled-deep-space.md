# Brief: OLED Deep Space

**Mood:** True black OLED — infinite contrast, stars only, power saving
**Palette:** Pure #000000, starlight white, nebula accents (single hue per skin variant)
**Form factors:** Phone, TV, desktop
**Surfaces:** spoke, hub, widget

## Description
True black for OLED screens. Only self-illuminating pixels. Single accent color variant (configurable: cyan, magenta, green, amber). Maximum battery life on mobile. TV mode for dark room ambient.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #000000, --surface-1: #000000, --surface-2: #0a0a0a, --surface-3: #141414, --brand: #00ffff, --accent: #00cccc, --text: #ffffff, --text-muted: #aaaaaa, --text-faint: #555555, --line-subtle: #1a1a1a, --line-strong: #333333, --status-ok: #00ff88, --status-warn: #ffaa00, --status-attention: #ff4400, --status-error: #ff0044, --status-info: #00aaff, --chart-1: #00ffff, --chart-2: #00cccc, --chart-3: #009999, --chart-4: #006666
- Fonts: ui: 'IBM Plex Sans', system-ui; mono: 'IBM Plex Mono', monospace
- Custom CSS: absolute black backgrounds, no gradients, no shadows

## Layout
- Phone: order [overview-section, agents-section, runs-section, review-queue-section], bottom_bar [overview-section, agents-section, runs-section], only: true
- TV: display mode, density tv, playlist [overview, agents, runs], interval 120s
- Desktop: overview full, agents half, runs half, review third, repos third

## Charts
- Series: line
- Share: arc
- Gauge: arc
- Gridlines: none
- Curve: linear
- Palette: 4 accent intensities

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, minimal
- throughput.trend: chart line, range 24h
- agents.cards: compact row

## Assets
None (no images on true black)

## License
CC-BY-4.0