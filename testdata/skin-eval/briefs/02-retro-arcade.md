# Brief: Retro Arcade

**Mood:** 1980s arcade cabinet — neon glow, scanlines, pixel energy
**Palette:** Deep black, electric cyan, hot pink, amber glow
**Form factors:** Desktop (primary), TV, wide
**Surfaces:** spoke, hub

## Description
Channel the arcade hall. Dark backgrounds with glowing neon borders, pixel-style UI font for numbers, subtle scanline texture. High contrast for visibility in dim rooms. Animated neon pulse on brand elements.

## Must have
- Density: compact
- Corners: sharp
- Shadows: deep
- Motion: full
- Type scale: 0.95
- Base theme: cyberpunk
- Custom tokens: --surface-0: #0a0a0f, --surface-1: #12121a, --surface-2: #1a1a24, --brand: #00ffff, --accent: #ff1493, --chart-1: #00ffff, --chart-2: #ff1493, --chart-3: #ffbf00, --chart-4: #39ff14
- Custom CSS: scanline overlay, pixel font for --font-mono

## Layout
- Desktop: activity monitor full, throughput and agents half, cost and budget third, overview KPIs as LCD tiles
- TV: display mode, playlist cycles [activity-monitor, throughput, agents], 10-foot type scale 1.4
- Wide: aside with token panel, main grid 12-col

## Charts
- Series: bars
- Share: arc
- Gauge: arc
- Gridlines: subtle
- Curve: step
- Palette: 8 neon tokens

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used, queue-depth]
- throughput.trend: chart bars, range 30d
- cost.trend: chart area, range 7d
- agents.cards: compact row

## Assets
- logo.svg: pixel-art "HIVE" in neon cyan
- scanline.png: subtle repeating pattern (data URI)

## License
CC-BY-4.0