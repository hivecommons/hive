# Brief: Vintage Typewriter

**Mood:** Mechanical typewriter — tactile, rhythmic, analog soul in digital form
**Palette:** Paper cream, ink black, ribbon red, correction white, steel grey
**Form factors:** Desktop, tablet
**Surfaces:** spoke, contributor

## Description
Every keystroke felt. Monospace typewriter font. Paper texture. Red accent for corrections/alerts. Subtle typewriter sound on actions (opt-in). Rhythm in motion — carriage return feel.

## Must have
- Density: cozy
- Corners: sharp
- Shadows: flat
- Motion: subtle
- Type scale: 1.05
- Base theme: hive
- Custom tokens: --surface-0: #faf5eb, --surface-1: #f5efe3, --surface-2: #ebe6d6, --surface-3: #e0d8c8, --brand: #1a1a1a, --accent: #c00, --text: #1a1a1a, --text-muted: #555, --text-faint: #888, --line-subtle: #ddd, --line-strong: #999, --status-ok: #1a1a1a, --status-warn: #b8860b, --status-attention: #c00, --status-error: #8b0000, --status-info: #1a1a1a, --chart-1: #1a1a1a, --chart-2: #c00, --chart-3: #555, --chart-4: #888
- Fonts: ui: 'Courier Prime', 'Special Elite', monospace; mono: same
- Custom CSS: paper texture background, typewriter key style on buttons, carriage return animation on section load

## Layout
- Desktop: order [overview-section, agents-section, runs-section, review-queue-section, repos-section, inbox-section], spans all full, no hide
- Tablet: same, single column

## Charts
- Series: line
- Share: donut
- Gauge: arc
- Distribution: table
- Gridlines: strong
- Curve: step
- Palette: 4 typewriter tones

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today
- throughput.trend: chart step, range 30d
- agents.cards: compact row (text only)

## Assets
- background.svg: paper grain (data URI, 8% opacity)
- logo.svg: "HIVE" struck on paper

## License
CC-BY-4.0