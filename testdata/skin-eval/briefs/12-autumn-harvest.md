# Brief: Autumn Harvest

**Mood:** Golden hour in an orchard — warm, rich, abundant
**Palette:** Burnt orange, deep gold, burgundy, forest green, cream
**Form factors:** Desktop, tablet, phone
**Surfaces:** spoke, hub

## Description
Seasonal warmth. Rich saturated tones that feel like autumn light. Subtle leaf texture on cards. Gentle motion like falling leaves. Works in both light and dark (dark = evening fireside).

## Must have
- Density: cozy
- Corners: round
- Shadows: soft
- Motion: subtle
- Type scale: 1.05
- Base theme: hive
- Custom tokens (light): --surface-0: #fdf8f0, --surface-1: #faf0e0, --surface-2: #f5e6cc, --surface-3: #ebe0d5, --brand: #c45508, --accent: #8a6d3b, --text: #432818, --text-muted: #7a5c3a, --text-faint: #a88a6a, --line-subtle: #e8dcc8, --line-strong: #d4c4a8, --status-ok: #4a7c2e, --status-warn: #b8860b, --status-attention: #c45508, --status-error: #b82e2e, --status-info: #2e7cb8, --chart-1: #c45508, --chart-2: #8a6d3b, --chart-3: #4a7c2e, --chart-4: #b8860b, --chart-5: #d4a84a
- Custom tokens (dark): --surface-0: #2d1810, --surface-1: #3d2414, --surface-2: #4d3018, --brand: #e8a858, --accent: #c89040, --text: #f5ebe0, --text-muted: #d4c4a8, --chart-1: #e8a858, --chart-2: #a8d868, --chart-3: #f8c858, --chart-4: #c88848
- Fonts: ui: 'Crimson Pro', Georgia, serif; mono: 'Fira Code', monospace
- Custom CSS: subtle paper texture on cards, leaf-motif radius

## Layout
- Desktop: overview full, activity half, agents half, runs third, review third, repos third
- Tablet: base with rail, halves
- Phone: order [overview-section, activity-monitor-section, agents-section, runs-section, review-queue-section], bottom_bar [overview-section, activity-monitor-section, agents-section]

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Gridlines: none
- Curve: monotone
- Palette: 5 autumn tones

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used]
- throughput.trend: chart area, range 14d
- cost.trend: chart area, range 30d
- agents.cards: card style

## Assets
- background.svg: subtle leaf pattern (data URI, 4% opacity)

## License
CC-BY-4.0