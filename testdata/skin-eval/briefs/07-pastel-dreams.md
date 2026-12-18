# Brief: Pastel Dreams

**Mood:** Soft cotton candy clouds — gentle, playful, approachable
**Palette:** Lavender, mint, peach, baby blue, butter yellow, white
**Form factors:** Phone, tablet, desktop
**Surfaces:** spoke, hub

## Description
A skin that feels like a warm hug. Rounded everything, soft shadows, bouncy motion. Low information density, big friendly numbers. Perfect for beginners and non-technical stakeholders.

## Must have
- Density: roomy
- Corners: round
- Shadows: soft
- Motion: full
- Type scale: 1.2
- Base theme: hive
- Custom tokens: --surface-0: #faf8ff, --surface-1: #f5f0ff, --surface-2: #ebe4ff, --surface-3: #ddd6fe, --brand: #a78bfa, --accent: #60a5fa, --text: #4c1d95, --text-muted: #7c3aed, --text-faint: #a78bfa, --line-subtle: #e9d5ff, --line-strong: #c4b5fd, --status-ok: #4ade80, --status-warn: #fde047, --status-attention: #fb923c, --status-error: #f87171, --status-info: #60a5fa, --chart-1: #a78bfa, --chart-2: #60a5fa, --chart-3: #f472b6, --chart-4: #fde047, --chart-5: #86efac, --chart-6: #fca5a5
- Fonts: ui: 'Nunito', 'Quicksand', system-ui; mono: 'DM Mono', monospace

## Layout
- Phone: order [overview-section, agents-section, runs-section, review-queue-section, faq-section], bottom_bar [overview-section, agents-section, runs-section], collapse [audit-section, logs-section, debug-section], only: true
- Tablet: base with rail, halves in landscape, widgets size m
- Desktop: overview full, agents half, runs half, review half, faq half

## Charts
- Series: bars
- Share: donut
- Gauge: arc
- Gridlines: none
- Curve: monotone
- Palette: 6 pastel tokens

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h
- throughput.trend: chart bars, range 7d
- agents.cards: card style

## Assets
- logo.svg: cloud with smiling face

## License
CC-BY-4.0