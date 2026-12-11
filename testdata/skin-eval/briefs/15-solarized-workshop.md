# Brief: Solarized Workshop

**Mood:** Ethan Schoonover's Solarized — scientifically balanced, reduced eye strain
**Palette:** Solarized base03-base3, yellow, orange, red, magenta, violet, blue, cyan, green
**Form factors:** Desktop, wide
**Surfaces:** spoke, contributor, widget

## Description
The Solarized palette applied to the dashboard. Precise color relationships. Light and dark modes share hue relationships. Optimized for long coding sessions under varying ambient light.

## Must have
- Density: cozy
- Corners: soft
- Shadows: soft
- Motion: subtle
- Type scale: 1.0
- Base theme: hive
- Custom tokens (light): --surface-0: #fdf6e3, --surface-1: #eee8d5, --surface-2: #eee8d5, --surface-3: #93a1a1, --brand: #268bd2, --accent: #b58900, --text: #657b83, --text-muted: #93a1a1, --text-faint: #839496, --line-subtle: #eee8d5, --line-strong: #93a1a1, --status-ok: #859900, --status-warn: #b58900, --status-attention: #cb4b16, --status-error: #dc322f, --status-info: #268bd2, --chart-1: #268bd2, --chart-2: #859900, --chart-3: #cb4b16, --chart-4: #dc322f, --chart-5: #d33682, --chart-6: #6c71c4, --chart-7: #2aa198, --chart-8: #b58900
- Custom tokens (dark): --surface-0: #002b36, --surface-1: #073642, --surface-2: #586e75, --surface-3: #657b83, --brand: #268bd2, --accent: #b58900, --text: #839496, --text-muted: #586e75, --chart-1: #268bd2, --chart-2: #859900, --chart-3: #cb4b16, --chart-4: #dc322f, --chart-5: #d33682, --chart-6: #6c71c4, --chart-7: #2aa198, --chart-8: #b58900
- Fonts: ui: 'Source Sans Pro', system-ui; mono: 'Source Code Pro', monospace

## Layout
- Desktop: overview full, agents half, runs half, review third, repos third, inbox third, audit third
- Wide: aside for token-panel, cost-panel, model-panel

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Distribution: heat-strip
- Gridlines: subtle
- Curve: monotone
- Palette: 8 Solarized accent colors

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used, queue-depth]
- throughput.trend: chart line, range 14d
- cost.trend: chart line, range 30d
- agents.cards: card style
- tracker.rows: density comfy

## Assets
None

## License
CC-BY-4.0