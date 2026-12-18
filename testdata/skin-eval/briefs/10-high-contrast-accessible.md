# Brief: High Contrast Accessible

**Mood:** Maximum readability — WCAG AAA, no compromises
**Palette:** Pure white / pure black, single accent blue, semantic colors at 7:1 minimum
**Form factors:** Phone, tablet, desktop, TV, wide
**Surfaces:** spoke, hub, contributor, widget

## Description
Accessibility-first skin. Every text element meets 7:1 contrast. Focus indicators are 3px solid. No color-only information. Respects prefers-reduced-motion, prefers-contrast, forced-colors. Works with screen readers.

## Must have
- Density: roomy
- Corners: soft
- Shadows: flat
- Motion: none
- Type scale: 1.2 (respects user zoom)
- Base theme: hive
- Custom tokens (light): --surface-0: #ffffff, --surface-1: #f5f5f5, --surface-2: #eaeaea, --brand: #0044cc, --accent: #0066aa, --text: #000000, --text-muted: #333333, --line-subtle: #cccccc, --line-strong: #999999, --status-ok: #006600, --status-warn: #996600, --status-attention: #cc0000, --status-error: #990000, --status-info: #0044cc, --chart-1: #0044cc, --chart-2: #006600, --chart-3: #cc0000, --chart-4: #996600
- Custom tokens (dark): --surface-0: #000000, --surface-1: #1a1a1a, --surface-2: #333333, --brand: #66aaff, --accent: #88ccff, --text: #ffffff, --text-muted: #cccccc, --line-subtle: #444444, --line-strong: #666666, --chart-1: #66aaff, --chart-2: #66ff66, --chart-3: #ff6666, --chart-4: #ffff66
- Fonts: ui: system-ui (respects user font), mono: ui-monospace
- Custom CSS: :focus-visible { outline: 3px solid currentColor; outline-offset: 2px; }, @media (prefers-reduced-motion) { * { animation: none !important; transition: none !important; } }, @media (forced-colors: active) { border-color: currentColor; }

## Layout
- All form factors: order [overview-section, agents-section, runs-section, review-queue-section, repos-section, inbox-section, faq-section], no hide, no collapse
- Phone: bottom bar, 48px targets
- TV: 10-foot type, 5% safe inset, spatial nav

## Charts
- Series: line
- Share: table
- Gauge: arc
- Distribution: table
- Gridlines: strong
- Curve: linear
- Palette: 4 high-contrast tokens with patterns

## Widgets
- overview.kpis: tiles [agents-active, prs-open, merged-24h, spend-today
- throughput.trend: chart line, range 30d
- agents.cards: compact row with text labels

## Assets
None (no decorative images)

## License
CC-BY-4.0