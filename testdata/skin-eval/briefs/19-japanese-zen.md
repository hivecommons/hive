# Brief: Japanese Zen Garden

**Mood:** Raked sand, carefully placed stones, ma (negative space), wabi-sabi
**Palette:** Sand beige, stone grey, moss green, charcoal, ink black, paper white
**Form factors:** Desktop, tablet, phone
**Surfaces:** spoke

## Description
Intentional emptiness. Asymmetric balance. Every element has breathing room. Subtle texture like raked sand. Motion like water ripple — barely perceptible. Dark mode = night garden.

## Must have
- Density: roomy
- Corners: soft
- Shadows: soft
- Motion: subtle
- Type scale: 1.0
- Base theme: hive
- Custom tokens (light): --surface-0: #f5f0e8, --surface-1: #ebe4d8, --surface-2: #e0d8c8, --surface-3: #d4c8b8, --brand: #5a7a5a, --accent: #8a7a5a, --text: #2a2520, --text-muted: #5a5045, --text-faint: #8a8075, --line-subtle: #d4c8b8, --line-strong: #a89888, --status-ok: #5a7a5a, --status-warn: #b89a4a, --status-attention: #a86a4a, --status-error: #8a4a4a, --status-info: #5a6a8a, --chart-1: #5a7a5a, --chart-2: #8a7a5a, --chart-3: #a89a6a, --chart-4: #7a6a5a
- Custom tokens (dark): --surface-0: #1a1815, --surface-1: #25221e, --surface-2: #302c26, --brand: #8ab88a, --accent: #b8a88a, --text: #e8e0d8, --text-muted: #b8b0a8, --chart-1: #8ab88a, --chart-2: #b8a88a, --chart-3: #a8b88a, --chart-4: #9ab8aa
- Fonts: ui: 'Noto Serif JP', 'Hiragino Mincho Pro', serif; mono: 'Noto Sans Mono JP', monospace
- Custom CSS: subtle sand texture, generous asymmetric margins, organic card shapes

## Layout
- Desktop: order [overview-section, agents-section, runs-section], spans: overview full, agents half, runs half, regions: main [overview-section], aside [agents-section, runs-section], only: true for these three
- Tablet: base, single column, generous margins
- Phone: order [overview-section, agents-section, runs-section], bottom_bar [overview-section, agents-section], collapse all else, only: true

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Distribution: heat-strip
- Gridlines: none
- Curve: monotone
- Palette: 4 zen tones

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, centered
- throughput.trend: chart line, range 30d
- agents.cards: card with organic radius

## Assets
- background.svg: subtle sand rake pattern (data URI, 5% opacity)

## License
CC-BY-4.0