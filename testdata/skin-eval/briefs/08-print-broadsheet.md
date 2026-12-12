# Brief: Broadsheet Print

**Mood:** Morning newspaper — typographic hierarchy, high contrast, information density
**Palette:** Newsprint off-white, jet black, spot red for headlines, subtle grey rules
**Form factors:** Desktop, wide, tablet
**Surfaces:** spoke, hub, contributor

## Description
Editorial layout for the dashboard. Multi-column grids, clear typographic scale, red accent for breaking items (alerts, failing builds). Print-inspired rhythm. Works in light mode only.

## Must have
- Density: compact
- Corners: sharp
- Shadows: flat
- Motion: none
- Type scale: 1.0
- Base theme: hive
- Custom tokens: --surface-0: #f5f0e8, --surface-1: #efe8dd, --surface-2: #e8e0d0, --brand: #c00, --accent: #333, --text: #1a1a1a, --text-muted: #555, --text-faint: #888, --line-subtle: #ddd, --line-strong: #999, --status-ok: #1a7a1a, --status-warn: #b8860b, --status-attention: #c00, --status-error: #8b0000, --status-info: #0056a0, --chart-1: #1a1a1a, --chart-2: #c00, --chart-3: #555, --chart-4: #888
- Fonts: ui: 'Charter', 'Georgia', serif; mono: 'Courier Prime', monospace
- Custom CSS: multi-column layout for sections, drop caps on section headers, justified text

## Layout
- Desktop: order [overview-section, agents-section, runs-section, review-queue-section, repos-section, inbox-section], regions: main [overview-section, agents-section, runs-section], aside [review-queue-section, repos-section, inbox-section], spans: overview full, agents half, runs half
- Wide: 12-col main + 360px aside, multi-column sections
- Tablet: single column, editorial flow

## Charts
- Series: line
- Share: table
- Gauge: arc
- Distribution: table
- Gridlines: subtle
- Curve: linear
- Palette: 4 print tones (black, red, dark grey, mid grey)

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today
- throughput.trend: chart line, range 30d
- cost.trend: chart line, range 30d
- agents.cards: compact row (text-heavy)
- tracker.rows: density comfy

## Assets
- logo.svg: masthead "HIVE" in Charter bold

## License
CC-BY-4.0