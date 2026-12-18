# Brief: Desert Dusk

**Mood:** Sand and sky at golden hour — warm neutrals, vast space, quiet
**Palette:** Sand, terracotta, sage, cream, charcoal, burnt umber
**Form factors:** Desktop, tablet, phone
**Surfaces:** spoke, contributor

## Description
Spacious and grounded. Wide layouts with generous margins. Earth tones that reduce eye strain. Subtle grain texture. Motion like heat shimmer — barely there.

## Must have
- Density: roomy
- Corners: soft
- Shadows: flat
- Motion: subtle
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #faf7f2, --surface-1: #f3efe8, --surface-2: #ebe3d8, --surface-3: #e0d4c4, --brand: #b87333, --accent: #8a9a7a, --text: #3d342a, --text-muted: #7a6d5a, --text-faint: #a89a8a, --line-subtle: #e8dfd4, --line-strong: #d4c4a8, --status-ok: #5a8a4a, --status-warn: #b88a3a, --status-attention: #c87a3a, --status-error: #a84a3a, --status-info: #5a7a9a, --chart-1: #b87333, --chart-2: #8a9a7a, --chart-3: #a88a5a, --chart-4: #c89a5a
- Fonts: ui: 'Literata', Georgia, serif; mono: 'Source Code Pro', monospace
- Custom CSS: subtle sand grain texture, generous whitespace

## Layout
- Desktop: overview full, agents half, runs half, review third, repos third, inbox third
- Tablet: base with rail, halves
- Phone: order [overview-section, agents-section, runs-section, review-queue-section, inbox-section], bottom_bar [overview-section, agents-section, runs-section]

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Gridlines: none
- Curve: monotone
- Palette: 4 desert tones

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today
- throughput.trend: chart line, range 30d
- agents.cards: compact row

## Assets
- background.svg: subtle dune pattern (data URI, 3% opacity)

## License
CC-BY-4.0