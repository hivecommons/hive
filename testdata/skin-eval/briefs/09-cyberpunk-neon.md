# Brief: Neon District

**Mood:** Rain-slick streets, holographic ads, high-tech low-life
**Palette:** Void black, electric magenta, cyan, warning orange, toxic green
**Form factors:** Desktop, TV, wide
**Surfaces:** spoke, hub

## Description
Full cyberpunk aesthetic. Glitch effects on hover, animated gradients, holographic card borders. High contrast for dark environments. TV mode for wall displays in gaming setups.

## Must have
- Density: compact
- Corners: sharp
- Shadows: deep
- Motion: full
- Type scale: 0.95
- Base theme: cyberpunk
- Custom tokens: --surface-0: #0a0014, --surface-1: #140028, --surface-2: #1e003c, --surface-3: #280050, --brand: #ff00aa, --accent: #00ffff, --text: #ffccff, --text-muted: #aa88cc, --text-faint: #664488, --line-subtle: #330044, --line-strong: #ff00aa, --status-ok: #00ff88, --status-warn: #ffaa00, --status-attention: #ff4400, --status-error: #ff0044, --status-info: #00aaff, --chart-1: #ff00aa, --chart-2: #00ffff, --chart-3: #ffaa00, --chart-4: #00ff88, --chart-5: #ff4400, --chart-6: #aa00ff, --chart-7: #00ffcc, --chart-8: #ff0066
- Fonts: ui: 'Orbitron', 'Rajdhani', system-ui; mono: 'Share Tech Mono', monospace
- Custom CSS: animated gradient borders, glitch text effect on brand, holographic card shine

## Layout
- Desktop: overview full, activity half, throughput half, agents third, runs third, review third
- TV: display mode, density tv, playlist [overview, activity, throughput, agents], interval 45s, type_scale 1.5
- Wide: aside for token-panel, cost-panel, main 12-col

## Charts
- Series: line
- Share: arc
- Gauge: arc
- Distribution: heat-strip
- Gridlines: subtle
- Curve: monotone
- Palette: 8 neon tokens

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today, budget-used, queue-depth]
- throughput.trend: chart area, range 14d
- cost.trend: chart area, range 7d
- agents.cards: card with holographic border

## Assets
- logo.svg: "HIVE" in Orbitron with glitch animation
- bg-pattern.svg: circuit board pattern (data URI, 3% opacity)

## License
CC-BY-4.0