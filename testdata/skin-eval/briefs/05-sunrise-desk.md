# Brief: Sunrise Desk

**Mood:** Early morning light on a clean desk — warm, optimistic, fresh start
**Palette:** Cream, warm peach, soft gold, sage accent, charcoal text
**Form factors:** Phone (primary), tablet, desktop
**Surfaces:** spoke

## Description
Mobile-first skin for checking the dashboard with coffee. Large touch targets, bottom bar navigation, warm palette that feels like sunrise. Optimized for one-handed use.

## Must have
- Density: roomy
- Corners: round
- Shadows: soft
- Motion: full
- Type scale: 1.15
- Base theme: hive
- Custom tokens: --surface-0: #fef7ee, --surface-1: #fff3e0, --surface-2: #ffe8cc, --brand: #e87d1e, --accent: #6a9c89, --text: #3d2b1f, --text-muted: #8a735a, --line-subtle: #f5d9b8, --line-strong: #e8b87a
- Fonts: ui: 'Inter', system-ui; mono: 'SF Mono', monospace
- Custom CSS: bottom bar fixed, 48px min touch targets

## Layout
- Phone: order [overview-section, agents-section, runs-section, review-queue-section, inbox-section], bottom_bar [overview-section, agents-section, runs-section], collapse [audit-section, logs-section, debug-section], only: true
- Tablet: base layout with rail nav, halves in landscape
- Desktop: base layout with sidebar, overview full, agents half, runs half

## Charts
- Series: bars
- Share: donut
- Range: 7d default
- Gridlines: subtle
- Curve: linear
- Palette: --chart-1: #e87d1e, --chart-2: #6a9c89, --chart-3: #d4a574, --chart-4: #9cc4b8

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h
- throughput.trend: chart bars, range 7d
- agents.cards: compact row

## Assets
- logo.svg: sunrise over desk silhouette

## License
CC-BY-4.0