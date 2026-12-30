# Skin format reference

This page is the authoritative reference for the Hive skin document format (RFC #22969, ADR-0102). A skin is one YAML (authoring) or canonical JSON (wire) document with `apiVersion: skins.hivecommons.dev/v1` and `kind: Skin` or `kind: SkinLayer`. The Go structs in `src/pkg/dashboard/skin` are the source of truth; `go generate` writes `skin.schema.json` and CI fails on drift.

## Document skeleton

```yaml
apiVersion: skins.hivecommons.dev/v1
kind: Skin                          # or SkinLayer (layer: gate | experience)
metadata:
  id: clubanderson/honey-amp        # <github-login>/<slug>; hive/, me/, local/ reserved
  name: Honey Amp
  version: 1.2.0                    # semver; immutable once published
  description: Compact retro skin with an EQ bar for throughput.
  author: clubanderson
  license: CC-BY-4.0                # CC-BY-4.0 (default), CC-BY-SA-4.0, CC0-1.0, MIT, Apache-2.0
  tags: [retro, compact, dark]
  surfaces: [spoke, hub]            # spoke | hub | contributor | widget
  requires: { hive: ">=6.150.0", skin_api: 1 }
  remix_of: hive/cyberpunk@1.0.0
spec:
  theme:                            # identical to the v6 Theme fields
    base: cyberpunk
    dark: true
    tokens: { --surface-0: "#0b0a07", --brand: "#f4c75f", --chart-1: "#f4c75f" }
    light_tokens: {}
    fonts: { ui: "'IBM Plex Sans', system-ui", mono: "'IBM Plex Mono', monospace" }
    background: { image: asset:honeycomb.svg, opacity: 0.12, scope: page }
    custom_css: ""
  feel: { density: compact, corners: sharp, shadows: flat, motion: subtle, sound: default, type_scale: 1.0 }
  chrome: { nav: rail, topbar: minimal, brand: { title: Honey Amp, logo: asset:logo.svg } }
  layouts:
    spoke:
      base:
        order: [overview-section, activity-monitor-section, pr-throughput-section, agents-section]
        hide: [cost-panel, debug-section]
        collapse: [faq-section]
        spans: { activity-monitor-section: full, pr-throughput-section: half }
        regions: { aside: [token-panel] }
        widgets:
          overview.kpis: { tiles: [agents-active, prs-open, merged-24h, spend-today] }
          throughput.trend: { chart: bars, range: 14d }
      phone: { order: [overview-section, activity-monitor-section, agents-section], only: true, bottom_bar: [overview-section, activity-monitor-section, agents-section] }
      tv: { mode: display, density: tv, playlist: ["am.needsHuman=1", "am.kind=pr"], interval: 90s }
    hub:
      base: { order: [public-hives-section, cluster-health-section, reach-section] }
    widget:
      ubersicht: { size: m, panels: [agents, governor, throughput], charts: { throughput: bars } }
  charts:
    defaults: { series: line, share: bar, gauge: arc, distribution: heat-strip }
    palette: [--chart-1, --chart-2, --chart-3, --chart-4]
    gridlines: subtle
    curve: monotone
  assets:
    logo.svg: data:image/svg+xml;base64,PHN2Zy...
```

## Metadata rules

| Field | Rule | Code |
|-------|------|------|
| `apiVersion` | Must be exactly `skins.hivecommons.dev/v1` | `SKIN-API-001` |
| `kind` | `Skin` or `SkinLayer` | `SKIN-KIND-001` |
| `metadata.id` | `^[a-z0-9-]{1,39}/[a-z0-9-]{2,48}$`; prefix must equal publisher's GitHub login; `hive/`, `me/`, `local/` reserved | `SKIN-ID-001`, `SKIN-ID-002` |
| `metadata.name` | Required, non-empty | `SKIN-META-001` |
| `metadata.version` | Semantic version (e.g., `1.2.0`) | `SKIN-META-002` |
| `metadata.license` | One of: `CC-BY-4.0`, `CC-BY-SA-4.0`, `CC0-1.0`, `MIT`, `Apache-2.0` | `SKIN-META-003` |
| `metadata.surfaces` | Each value in: `spoke`, `hub`, `contributor`, `widget` | `SKIN-META-004` |
| `metadata.layer` | Only for `SkinLayer`; `gate` or `experience` | `SKIN-KIND-002`, `SKIN-KIND-003` |
| `metadata.remix_of` | `<owner>/<slug>@<semver>` of the original skin | `SKIN-META-005` |

## spec.theme (identical to v6 Theme)

| Field | Description | Validation |
|-------|-------------|------------|
| `base` | Built-in theme ID (`hive`, `nord`, `cyberpunk`, etc.) | `SKIN-THEME-004` |
| `dark` | `true` for dark mode, `false` for light | — |
| `tokens` | Map of allowed CSS custom properties (see token list) | `SKIN-THEME-001`, `SKIN-THEME-002` |
| `light_tokens` | Light-mode overrides | `SKIN-THEME-001`, `SKIN-THEME-002` |
| `fonts.ui` | UI font stack | — |
| `fonts.mono` | Monospace font stack | — |
| `background` | `{ image, opacity, scope, attachment }` | `SKIN-THEME-003` |
| `custom_css` | At most 32 KiB, selectors ≤ 4 levels deep, only `https:`/`data:` URLs | `SKIN-CSS-001`, `SKIN-CSS-002`, `SKIN-CSS-003` |

**Allowed token keys** (from `theme.TokenAllowList`): `--brand`, `--surface-0`…`--surface-4`, `--text`, `--text-muted`, `--border`, `--border-strong`, `--shadow-card`, `--shadow-raised`, `--shadow-modal`, `--r-sm`, `--r`, `--r-lg`, `--r-pill`, `--sp-0`…`--sp-9`, `--fs-2xs`…`--fs-3xl`, `--chart-1`…`--chart-8`, `--chart-grid`, `--chart-axis`, `--chart-stroke-w`, `--chart-fill-opacity`, `--density-scale`, `--nav-w-rail`, `--bottom-bar-h`, `--tv-safe-inset`, and the ACMM level tokens `--acmm-level-1`…`--acmm-level-6`. Token values must be non-empty and cannot contain `<`, `>`, braces or semicolons (`SKIN-THEME-002`).

## spec.feel (maps to tokens)

| Key | Values | Tokens written |
|-----|--------|----------------|
| `density` | `compact` / `cozy` / `roomy` | `--sp-*` ×0.8 / ×1.0 / ×1.25 |
| `corners` | `sharp` / `soft` / `round` | `--r-sm`, `--r`, `--r-lg` = 0/2/4, 4/6/12, 8/12/20 px |
| `shadows` | `flat` / `soft` / `deep` | `--shadow-card`, `--shadow-raised`, `--shadow-modal` |
| `motion` | `none` / `subtle` / `full` | `--duration-*`, `--ham-move-ms` (`prefers-reduced-motion` always wins) |
| `sound` | `off` / `default` | — |
| `type_scale` | 0.85–1.4 | multiplies `--fs-*` |

## spec.chrome

| Key | Values | Notes |
|-----|--------|-------|
| `nav` | `rail` / `drawer` / `none` | Navigation chrome |
| `topbar` | `full` / `minimal` / `none` | Top bar density |
| `brand` | `{ title, logo? }` | Branding in chrome; logo uses `asset:` reference |

## spec.layouts

Per-surface (`spoke`, `hub`, `widget`) map of form-factor blocks. Form factors: `base`, `phone`, `tablet`, `desktop`, `wide`, `tv`. The `base` block applies everywhere; a form-factor block refines it.

### Layout block fields

| Field | Type | Description |
|-------|------|-------------|
| `order` | `[]string` | Section IDs first; rest keep template order unless `only: true` |
| `hide` | `[]string` | Section IDs to hide; cannot include `overview-section` (`SKIN-LAYOUT-003`) or always-visible items (`SKIN-LAYOUT-004`) |
| `collapse` | `[]string` | Section IDs to start collapsed |
| `only` | `bool` | If true, `order` is the complete list for this device |
| `pin` | `[]string` | Section IDs the skin keeps on screen past the experience layer's level and tier matrix (role and feature gates unchanged); cannot repeat a section (`SKIN-LAYOUT-008`) or name one the same block hides (`SKIN-LAYOUT-009`) |
| `spans` | `map[string]string` | Section → `full` / `half` / `third` (desktop, wide, tv only) |
| `regions` | `map[string][]string` | Region (`main`, `aside`, `ticker`) → section IDs |
| `widgets` | `map[string]Widget` | Widget key (e.g., `overview.kpis`) → widget choice |
| `bottom_bar` | `[]string` | Phone-only: section IDs in the fixed bottom bar (activity monitor geometry: 26px action row, 44px targets, 11px text floor) |

### Widget choice (`Widget`)

| Field | Values |
|-------|--------|
| `tiles` | `[]string` — tile keys (e.g., `agents-active`, `prs-open`) |
| `chart` | `sparkline` / `bars` / `line` / `donut` / `table` / `heat-strip` / `arc` |
| `range` | `24h` / `7d` / `14d` / `30d` |

Limits: at most 16 widgets per layout (`MaxWidgetsPerLayout`), at most 12 tiles per widget (`MaxTilesPerWidget`). Validation codes: `SKIN-WIDGET-001`, `SKIN-WIDGET-002`.

## spec.charts

| Field | Values |
|-------|--------|
| `defaults` | Map of slot → chart kind: `series`, `share`, `gauge`, `distribution` |
| `palette` | Array of `--chart-N` tokens (max 8) |
| `gridlines` | `none` / `subtle` / `strong` |
| `curve` | `linear` / `monotone` / `step` |

Validation codes: `SKIN-CHART-001`, `SKIN-CHART-002`.

## spec.assets

Map of filename → inline data URI. Filenames: `^[a-z0-9][a-z0-9._-]{0,63}$`. Only `data:image/` or `data:font/` URIs. Each asset ≤ 256 KiB. At most 16 assets. An `asset:` reference in `background.image` or `chrome.brand.logo` must name a file in `spec.assets`.

## Limits summary

| Limit | Value | Code |
|-------|-------|------|
| Bundle size | 1 MiB | `SKIN-BUNDLE-001` |
| Custom CSS | 32 KiB | `SKIN-CSS-001` |
| Selector depth | 4 | `SKIN-CSS-002` |
| Assets per skin | 16 | `SKIN-ASSET-001` |
| Asset size | 256 KiB | `SKIN-ASSET-002` |
| Widgets per layout | 16 | `SKIN-WIDGET-001` |
| Tiles per widget | 12 | `SKIN-WIDGET-001` |
| Chart palette size | 8 | `SKIN-CHART-002` |
| Type scale | 0.85–1.4 | `SKIN-FEEL-002` |

## Digest

A skin document may carry `digest: sha256:<hex>`, computed over the canonical JSON (sorted keys, no whitespace, no HTML escaping, nulls dropped, digest field omitted). `Validate` refuses a mismatched digest (`SKIN-DIGEST-001`). The spoke and hub always recompute the digest on load and on every save.

## Schema and validation

- JSON Schema: `skin.schema.json` (generated from `src/pkg/dashboard/skin/schema.go` via `go generate`)
- Go validation: `skin.Validate()` returns coded problems (`Problem{Code, Field, Message, Fix}`)
- Every problem carries a stable code, one plain sentence, and a suggested fix
- The schema is a convenience; spoke and hub always re-validate in Go
- Offline: `hivectl skins schema` prints the schema, `hivectl skins validate <file>` runs the same Go validation on your machine, and `hivectl skins pack <file>` prints the canonical JSON and its digest; see [hivectl skins](hivectl.md#skins--validate-pack-inspect-and-preview-skin-documents)

## Built-in skins

Each embedded theme preset in `src/pkg/dashboard/theme/themes/` becomes a built-in skin with ID `hive/<theme-id>` (e.g., `hive/nord`, `hive/cyberpunk`). They are selectable but never editable in place; a person duplicates one to change it. The catalogue at `GET /api/skins` lists built-ins and installed documents together.

Beside the presets, the authored launch collection (RFC #22969 S-47/S-48) ships in the binary: one YAML document per skin under `src/pkg/dashboard/skin/launch/` — Mixtape 2000, Boomstick '96, Neon Coast, Laserdisc Quest, Insert Coin, Cartridge, Mission Control, Blueprint, Broadsheet, Honeybee Junior, Calm Hive, the Wallboard TV default, and the radical default skins Broadcast, Phosphor, Editorial, Command and Basic View — each carrying its own palette, typography, feel, per-device layouts and chart choices. They resolve through the same `hive/<slug>` refs (`hive/wallboard`, `hive/mixtape-2000@1.0.0`, ...) and are never editable in place either.

## Cross-references

- ADR-0102: `src/docs/adr/0102-dashboard-skins-layers-marketplace.md`
- RFC #22969: `docs/rfc-22969-adaptive-experience-skins.md`
- Token allowlist: `src/pkg/dashboard/theme/theme.go`
- Layout guard: ADR-0018 `src/docs/adr/0018-dashboard-design-tokens.md`
- Skin engine: `src/pkg/dashboard/skin/compile.go`
- API routes: `src/pkg/dashboard/api_skin.go`, `src/pkg/dashboard/api_skins.go`