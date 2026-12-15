# RFC #22969: Adaptive Experience System part 1 — Hive Skins, experience layers and the skin marketplace

Status: accepted as scoped. The owner approved the direction for the `v6` line
on [#22969](https://github.com/hivecommons/hive/issues/22969) and adopted the
recommended answer to every open question. Per the
[RFC process](../src/docs/rfc-process.md) the decision lives on the issue; this
page is the design record behind it, and
[ADR-0102](../src/docs/adr/0102-dashboard-skins-layers-marketplace.md) records
the architecture decisions.
Target: Hive `v6` (plan written against `820ebe4`, tag v6.141.0; this page
added at `bf37aaba2`).
Gates: **G1** zero visual diff before anything visible ships, **G2** security
review before public publishing opens, **G3** accessibility and screenshot
sign-off before launch. Launch skins use original art only.

Corrections against the RFC text:

- The RFC calls the decision record "ADR-0030". On `v6`, ADRs that exist only on
  `v6` take the reserved `0100`+ block ([ADR process](../src/docs/adr/README.md#process)),
  so it is **ADR-0102**.
- `src/pkg/dashboard/theme/themes/` holds **18** presets at `bf37aaba2`, not 19.
  "Every preset" is the rule; the count is whatever the directory holds when
  S-03 lands.

## Summary

Hive Skins for the **v6** line: swappable, shareable skins that change the colours, fonts, density, section layout, widgets, chart types and per-device layouts of the spoke dashboard, the hub's My Hives page (hive.hivecommons.dev) and the Übersicht desktop widget. People can swap skins in one click from the dashboard and make them in a Skin Studio in spoke Settings, with no code, through their own AI agent (Bob, Claude, Copilot, Antigravity). They can share them in a marketplace built in **hivecommons/docs** at `docs.hivecommons.dev/skins` and linked from hive.hivecommons.dev. The marketplace has ratings, votes, downloads, installs, remixes, release channels and updates.

This is **part 1 of Hive's Adaptive Experience System (AES)**. Skins are the look layer of a system that adapts Hive to each person:

- a **getting-started gate** shows only setup until the forge app is configured and a model provider is signed in;
- **experience layers** match the view to the hive's ACMM level (L1–L6) at beginner, intermediate or advanced, so first-time users are not overwhelmed;
- a **Skin Coach** builds a personal skin from a short interview and from how each person uses their hive.

Later AES parts (adaptive notifications, adaptive help) reuse the layer stack, the signal collector and the capabilities document introduced here.

Target line: `v6` (plan written against `820ebe4`, tag v6.141.0). The work splits into 10 phases and a suggested decomposition of 58 PR-sized items, listed at the end and detailed in the "Suggested child issues" artifact. Phase 1 ships with zero visual change. Artifacts on this issue: the full plan, the suggested child issues, a skin-flow diagram and a roadmap.

## What we hit

About half of a skin system already exists on `v6`, in pieces that do not connect:

| Area | Today | Where |
| --- | --- | --- |
| Themes | `Theme` struct (tokens, light tokens, fonts, background, custom CSS ≤ 32 KiB, sanitised); 18 embedded presets | `src/pkg/dashboard/theme/theme.go`, `catalog.go`, `themes/*.yaml` |
| Tokens | ADR-0018 token layer and allowlist; `layoutGuardCSS` ("themes may skin tokens, not structural chrome") | `src/pkg/dashboard/static/tokens.css`, `theme.go` |
| Theme APIs | `GET /api/themes`, `GET /api/theme.css` (public, ETag), `GET/PUT /api/config/dashboard/theme` (owner-only, audited) | `src/pkg/dashboard/api_theme.go` |
| Appearance UI | Gallery with hover preview, apply, overrides form | `static-src/js/config-tabs.js` (`renderGovAppearance`) |
| Layout | Per-viewer section order, hidden, collapsed, 5 named presets, JSON export/import | `static-src/js/layout.js` |
| GitHub CSS | `?style=owner/repo/path.css@ref`, sanitised | `src/docs/custom-stylesheets.md` |
| TV | Display mode (`?display=1`, `density=tv`, `shift=1`, playlists), kiosk | `src/docs/streaming-the-activity-monitor.md` |
| Charts | Hand-written SVG strings: `renderSparkline`, `prtTrendSvg`, `costTrendHtml`, `miniSparkSvg`, `budgetHistoryChart`, sparklines in `compliance.js`, `evidence.js`, `config-watchdog-security.js` | `static-src/js/*` |
| Hub UI | `src/pkg/hub/assets/dashboard.html` (17,113 lines) links `/tokens.css` only, own `--hub-dashboard-*` names | `src/pkg/hub/assets/` |
| Marketplace precedent | Workflow marketplace: hub catalogue of immutable `name@version` bundles, tiers, spoke publish with heartbeat bearer, spoke proxy and import; ratings and adoption columns reserved as "—" | `src/pkg/hub/marketplace*.go`, `src/pkg/dashboard/api_workflows_marketplace.go`, `js/config-workflows-marketplace.js` |
| Onboarding | Welcome checklist (`github-app`, `logins`, `models`, `repos`, `cadences`, `add-agent`, `acmm` …), browser-side checks, `localStorage` ticks | `static-src/js/welcome.js` |
| Übersicht | `hive-status.widget.jsx`, hard-coded URL and palette; Export → Widget downloads `GET /api/widget` | `dashboard/ubersicht/`, `src/docs/dashboard.md` |
| Agent access | Admin MCP over `POST /api/admin/mcp` with two-step confirmed writes | `src/docs/admin-mcp.md` |

Gaps:

1. Theme choice is hive-wide and owner-only (`dashboard.theme` in `hive.yaml`); viewers cannot pick their own look.
2. Layout presets live in `localStorage` with no link to a look, so a look cannot carry an arrangement.
3. No chart can change type.
4. No form-factor model: about 25 distinct `max-width` breakpoints; TV support exists only for the Activity Monitor.
5. The hub ignores themes.
6. No public catalogue: no publishing, rating, voting or downloading.
7. A new user sees the whole dashboard before the forge app and a provider login exist, and a beginner at L1 sees the same controls as an L6 operator.
8. Making a theme today means editing YAML or CSS; non-developers, who often design the best interfaces, are shut out.
9. hivecommons/docs syncs `src/docs/` from `v5` by default (`scripts/sync-hive-docs.ts`), so v6-only pages need a ref override.

## Proposal

### 1. The layer stack (AES core)

What a person sees is decided by a stack of layers. Layers change visibility and presentation only; **they never change permissions**.

| Order | Layer | Decides | Chosen by |
| --- | --- | --- | --- |
| 1 | Gate | Whether the full dashboard shows at all | Server-side setup state; owner policy |
| 2 | Experience | Sections, widgets, controls, settings tabs, help cards | Hive ACMM level (L1–L6) × viewer tier (beginner, intermediate, advanced) |
| 3 | Look skin | Colours, type, feel, chrome, arrangement, chart kinds | Viewer pick, else hive default |
| 4 | Viewer tweaks | Drag, hide, collapse (today's layout snapshot) | The viewer |

**Always visible, whatever the layers say:** items waiting on this viewer (decision dialogs, needs-human rows, approvals assigned to them), security and auth banners, root notices, upgrade and restart prompts, sign-out, help, the layer switcher and safe mode (`?skin=off`). A test renders every built-in layer against a fixture with one item of each kind and fails if any is hidden.

### 2. Skin format

One YAML or JSON document. `spec.theme` is exactly today's `Theme`, so every existing preset is already a valid skin.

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

Rules:

- `metadata.id` matches `^[a-z0-9-]{1,39}/[a-z0-9-]{2,48}$`; the prefix must equal the publisher's GitHub login. Same id and version with different bytes is refused (409).
- Layout keys per surface: `base`, `phone`, `tablet`, `desktop`, `wide`, `tv`. `order` lists sections first; others keep template order unless `only: true`. `hide` cannot touch `overview-section` (today's `DASHBOARD_HIDE_DENYLIST`) or anything in the always-visible list. `spans` (`full`, `half`, `third`) apply on desktop, wide and tv.
- `feel` maps to tokens: `density` compact/cozy/roomy scales `--sp-*` ×0.8/×1/×1.25 plus control and table metrics; `corners` sets `--r-sm/--r/--r-lg` to 0/2/4, 4/6/12 or 8/12/20 px; `shadows` sets `--shadow-*`; `motion` sets `--duration-*` and `--ham-move-ms` (`prefers-reduced-motion` always wins); `type_scale` 0.85–1.4 multiplies `--fs-*`.
- New tokens added to `tokens.css` and the allowlist: `--chart-1`…`--chart-8`, `--chart-grid`, `--chart-axis`, `--chart-stroke-w`, `--chart-fill-opacity`, `--density-scale`, `--nav-w-rail`, `--bottom-bar-h`, `--tv-safe-inset`.
- Limits: bundle 1 MiB; `custom_css` 32 KiB (today's `MaxCustomCSSBytes`); 16 assets of at most 256 KiB each (today's `MaxBackgroundBytes`); selector depth 4.
- A `.hiveskin` bundle is canonical JSON with assets inline and `digest: sha256:<hex>`. YAML is for authoring, JSON for the wire.
- Go structs in a new `src/pkg/dashboard/skin` package are the source of truth; `go generate` writes `skin.schema.json`; CI fails on drift. hivecommons/docs copies the schema at a pinned hive tag for browser-side validation; spoke and hub always re-validate in Go.
- Every validation result has a code, one plain sentence and a suggested fix, for example `SKIN-CONTRAST-002 Text on cards is too faint to read (3.1:1, needs 4.5:1). Fix: make --text-muted lighter, for example #b7c0cc.`

### 3. Skin engine

**Go.** `src/pkg/dashboard/skin`: types, `Validate`, `Compile(skin, surface, ff, mode)` → CSS + layout JSON, `Digest`, `SchemaJSON`. It calls `theme.Effective`/`theme.CSS` for `spec.theme` so theme output stays byte-identical. Built-ins: each of the `theme/themes/*.yaml` presets becomes `hive/<id>`; new built-ins go in `src/pkg/dashboard/skin/skins/*.yaml`. Installed skins live at `<state dir>/skins/<owner>/<slug>/<version>.hiveskin.json` (immutable) with an `index.json`. A shared `src/pkg/webassets/skin` serves the hub, as `webassets/trackerrow` does for tracker rows.

**Spoke API.**

| Route | Auth | Purpose |
| --- | --- | --- |
| `GET /api/skins?surface=` | public | Built-in and installed skins with swatches, surfaces, form factors, thumbnail |
| `GET /api/skins/{owner}/{slug}/{version}` | public | Manifest |
| `GET /api/skin.css?skin=&surface=&ff=` | public | Compiled CSS; `immutable` when the version is pinned, else ETag + 60 s like `/api/theme.css` |
| `GET /api/skin/layout?skin=&surface=&ff=` | public | Compiled layout JSON |
| `GET /api/skins/capabilities` | public | Sections, widgets and options, chart kinds, form factors, tokens |
| `POST /api/skins/preview` | signed-in viewer | Compile an unsaved draft for Studio; 1 MiB; 30/min/session; never stored |
| `POST /api/skins/import`, `DELETE /api/skins/{owner}/{slug}/{version}` | owner | Library management, audited |
| `GET/PUT /api/config/dashboard/skin` | owner | Default skin and policy; audited `config_dashboard_skin` |
| `GET /api/marketplace/skins`, `POST …/{owner}/{slug}/{version}/install`, `POST /api/marketplace/skins/publish` | viewer / owner / owner | Hub proxy, verified install, publish with heartbeat bearer + `X-Hive-ID` |
| `GET /api/onboarding/status` | signed-in | Server-side setup state (gate) |
| `GET /api/widget/skin?skin=&target=ubersicht` | widget token | Compact resolved palette and panels for desktop widgets |
| `POST /api/me/skin-signals` | signed-in | Skin Coach counts (local only) |

`/api/theme.css` and `/api/config/dashboard/theme` stay as aliases over the default skin's `spec.theme`.

**Config.**

```yaml
dashboard:
  skin: hive/hive@1.0.0          # empty → hive/<dashboard.theme> + theme_overrides as local/overrides
  skins:
    viewer_choice: true
    allowed_sources: [built-in, installed, marketplace]
    min_tier: community          # community | curated | featured | built-in
    lock_layout: false
    channel: stable              # stable | candidate | edge
    auto_update: patch           # none | patch | minor
    report_usage: true
    coach: on
    marketplace_url: ""          # default hub.url
  onboarding:
    gate: on
    required_steps: [github-app, logins]
  pwa_display: browser           # browser | standalone
```

**Which skin a viewer sees** (first match): `?skin=off` safe mode (`hive/hive`) → `?skin=<id@version>` try-on for the tab → kiosk/public pages (built-in or featured only) → viewer pick in `localStorage` `hive.skin.selected.<hive id>` (when `viewer_choice`) → hub-account pick (phase 7) → `dashboard.skin` → `hive/hive`. Layout merge order: template → skin `base` → skin form-factor block → viewer tweaks.

**Browser.** `js/boot.js` writes `<link id="hive-skin-css">` from the cached pick and form factor before first paint; the server-rendered head carries the default. New parts: `js/skin-engine.js`, `js/skin-switcher.js`, `js/skin-studio-*.js`, `js/widgets.js`, `js/charts.js`, `js/spatial-nav.js`, `js/skin-coach-signals.js`, `css/skin-chrome.css`, all listed in `static-src/manifest.txt` and regenerated with `make dashboard-gen`. Apply = fetch CSS and layout in parallel, swap the link, hand the layout to `dashboardApplySnapshotState`, re-render charts once, inside `document.startViewTransition` where supported (instant with reduced motion). Scroll, filters, dialogs and the event stream are untouched. Target: under 150 ms on a warm cache.

**Fallbacks.** Fetch fails → keep current skin + toast with Retry. Invalid → refuse with field-path errors. Unknown section or widget → ignored with a Studio warning. Disallowed chart kind → widget default. `requires.hive` not met → not offered. Default broken after an upgrade → `hive/hive` + owner banner.

**Hub.** Same binary with `HIVE_MODE=hub` (ADR-0014). Add `<link id="hive-skin-css">` to `assets/dashboard.html`, map `--hub-dashboard-*` to ADR-0018 tokens, register hub panels (`public-hives-section`, `cluster-health-section`, `scale-controls-section`, `reach-section`, `usage-panel`, `notifications-section` …) as sections.

**CSP.** The skin stylesheet is a same-origin external file allowed by `style-src-elem 'self'` (ADR-0015); no new hashes or nonces; `script-src` unchanged (ADR-0016).

### 4. Layout, widgets and chart kinds

Sections are today's 27 in `DASHBOARD_LAYOUT_TEMPLATE.main`. `#hive-dashboard-root` becomes a CSS grid; sections get `container-type: inline-size`.

| Form factor | Columns | Regions | Spans |
| --- | --- | --- | --- |
| phone | 1 | main | full |
| tablet | 2 landscape, 1 portrait | main | full, half |
| desktop | 12 | main | full, half, third |
| wide | 12 + aside (360–480 px) | main, aside | full, half, third |
| tv | 12 + ticker | main, ticker | full, half, third |

Feature-gated sections (`nous-section`, `sessions-section`, `customers-section`) stay hidden when their feature is off whatever the skin says; `dashboardAliasSectionId` applies to skins.

**Widget registry** (`js/widgets.js`, mirrored in `src/pkg/dashboard/skin/widgets.go` with a drift test like `TestTrackerViewSharedAssetCompat`):

```js
hiveRegisterWidget({
  id: 'throughput.trend', section: 'pr-throughput-section', data: 'series',
  charts: ['line', 'area', 'bars', 'step', 'sparkline'], defaultChart: 'line', sizes: ['s', 'm', 'l'],
  options: { range: { type: 'enum', values: ['24h', '7d', '14d', '30d'], default: '7d' } },
  render(el, data, prefs) { el.innerHTML = hiveChart(prefs.chart, data, prefs); }
});
```

First widgets: `overview.kpis` (number tiles), `throughput.trend` (`prtTrendSvg`), `throughput.metric-sparks` (`prtMetricSpark`), `cost.trend` (`costTrendHtml`), `cost.mini` (`miniSparkSvg`), `budget.history` (`budgetHistoryChart`), `budget.window` (`renderBudgetBar`), `subscription.gauge`, `history.sparklines` (`renderSparkline`), `tokens.by-backend`, `compliance.trend`, `evidence.sentinel`, `watchdog.activity`, `agents.cards` (card / compact row / tile grid), `tracker.rows` (density comfy / compact / tv; chevron strip unchanged), `people.graph` (style only).

**Chart kinds** in `js/charts.js` → `hiveChart(kind, data, opts)` returns SVG styled by classes and `--chart-*` tokens: `sparkline`, `line`, `area`, `bars`, `step`, `stacked-bar`, `bar`, `donut` (≤ 6 slices + Other), `treemap`, `arc`, `number`, `heat-strip`. Each has `role="img"`, an `aria-label` summary and a "Show data" table. Existing chart functions move behind `hiveChart` one family at a time under a ratchet that counts hand-written `<svg` builders outside `charts.js` and only lets the number fall (ADR-0018 ratchet rule).

Viewer drags and hides keep working; the deck shows "(modified)" with Reset to skin / Save as my skin. `lock_layout: true` hides the grips.

### 5. Form factors

`boot.js` writes `<html data-ff>` using `matchMedia` listeners (re-resolves on rotate or window move). Viewers can pin a class in the deck (`hive.skin.ff.<hive id>`); `?ff=` overrides per tab.

| Class | Detected when | Default nav | Targets |
| --- | --- | --- | --- |
| phone | width < 640, or coarse pointer and < 820 portrait | bottom bar (4 + More) | body ≥ 15 px, targets ≥ 44 px; test 390×844, 360×780 |
| tablet | coarse pointer and 640–1366, incl. iPadOS desktop UA (`maxTouchPoints > 1`) | rail / sidebar in landscape | hover-free; test 820×1180, 1180×820, 1024×1366 |
| desktop | fine pointer, 1024–1919 | sidebar | test 1440×900, 1280×800 |
| wide | fine pointer, ≥ 1920 | sidebar + aside | test 1920×1080, 2560×1440, 3440×1440 |
| tv | `?ff=tv`, display mode, or `pointer: none` and ≥ 1280 | none, D-pad focus | body ≥ 24 px at 1080p, 5% safe inset; test 1920×1080, 3840×2160, 1280×720 |

Derivation when a skin omits a class: phone from base (one column, bottom bar, collapse past the 6th section, widgets size `s`, compact tracker); tablet from base (halves in landscape, rail, no hover previews); wide from desktop (adds aside with `token-panel`, `cost-panel`); tv from desktop (display mode, sections with a TV view only, type ×1.6, no row actions).

- **Phone:** `env(safe-area-inset-*)`, `100dvh`, `<meta name="theme-color">` follows the skin, optional `pwa_display: standalone`; the iOS widget (`static/ios-widget`) reads the default skin's colours.
- **iPad:** touch-first even with a trackpad; long-press menus; Split View and Slide Over widths resolve to phone or tablet by width; keyboard shortcuts work.
- **TV / 16:9:** 10-foot type, 4 px `--brand` focus ring, arrow-key spatial navigation (`js/spatial-nav.js`, no library), overscan inset, bottom ticker fed by the event stream, playlists from existing `am.view`/`interval`, burn-in `shift=1`; "Copy display link" gains `&skin=`.
- **Other:** ultrawide 21:9 gets a second aside; portrait signage 9:16 = tv portrait; foldables via Viewport Segments; Twitch kiosk at fixed 1080p with built-in/featured skins only; `prefers-contrast: more` and `forced-colors: active` respected; print uses light tokens. Smartwatch, car and CLI are out of scope.
- **Übersicht (surface `widget`):** `GET /api/widget/skin?target=ubersicht` returns resolved dark and light colours, fonts, radius, density, panels, chart kinds and a digest. With no `?skin=` it resolves the caller's effective selection in the dashboard's own order — person (`dashboard.skins.by_user`, which is where the theme menu's quick picker writes), then device (`by_device.desktop`), then hive (`dashboard.skins.selection`), then the hive default (`dashboard.skin`/`dashboard.theme`) — using the minting owner as the viewer for the read-only widget token and Linux key, so a widget following the hive shows the same look the owner sees right after a quick skin pick. `dashboard/ubersicht/hive-status.widget.jsx` builds its palette from it instead of the hard-coded `C`/`S`, keeps an offline palette and follows macOS appearance. Every widget read response carries the followed look's digest in `X-Hive-Skin-Digest`; a following widget compares it with the digest its cached palette was built from and re-reads on the next poll when it changed, with `SKIN_REFRESH_S` (60 s) as the staleness bound for a pinned skin or a hive that sends no header. Export → ⬇ Widget downloads a ready `hive-status.widget/` with `HIVE_URL`, the skin (pinned or "follow my dashboard skin") and a revocable read-only widget token; optionally one widget per panel. Studio gets a Desktop widget tab. Node test in `dashboard/test/` renders the widget under every built-in skin.
- **Breakpoint ratchet:** count raw `@media (max-width: …)` rules in `static-src/css/` in `webstatic/style_ratchet_test.go`; only lets the count fall. The Dashboard Mobile Shots workflow captures every built-in skin × reference sizes × light/dark.

### 6. Experience layers and the getting-started gate

**18 experience layers** (`hive/xp-l1-beginner` … `hive/xp-l6-advanced`) generated from one matrix, `src/pkg/dashboard/skin/layers/experience.yaml`. The level follows `window._lastStatus`.

| Level | Beginner sees | Intermediate adds | Advanced adds |
| --- | --- | --- | --- |
| L1 Inception | Overview KPIs, setup checklist, Agents (compact), Sessions/Inception, FAQ | Knowledge, Inbox, Calendar | Logs, Debug, raw ids, all settings tabs |
| L2 Advisory | L1 + Advisory digest, Activity Monitor read-only | Search, Contributors, Meetings | ACMM eval, Audit |
| L3 Quality-Gated | L2 + PR throughput, Review queue, CI health on repo cards | Repos detail, Runs | Token panel, model rankings |
| L4 Security-Aware | L3 + security findings, Approvals | Code scanning detail, Governor (read) | Vault audit, Watchdog settings |
| L5 Semi-Autonomous | L4 + Governor, holds, merge lane, Cost summary | Cost detail, Budget, Customers | Governor matrix, bulk controls |
| L6 Autonomous | L5 + auto-merge state and controls, fleet drift | Agent activity history | Everything (today's dashboard) |

- Controls carry `data-ux-tier="intermediate|advanced"` and, where relevant, `data-acmm-min="N"`; untagged = intermediate; a ratchet counts untagged controls and only lets the count fall. Settings tabs register a tier in `config-tabs.js` (beginners: General, Agents, GitHub, Skins, Help).
- Beginners get one-line "What is this?" help cards per section (dashboard copy style), dismissible.
- New hives start at beginner; after the welcome checklist is done and 7 days have passed the deck suggests intermediate. Owners set a default tier per role. Raising the ACMM level plays a "New at L4" reveal with a 3-step tour.

**Getting-started gate** (`hive/getting-started`, a `SkinLayer` with `layer: gate`). Until the required steps are done (default: `github-app` — forge app installed and reachable — and `logins` — at least one model provider signed in), the dashboard shows only: hive name and progress, one card per step with its controls inline (today's `welcomeInstallGitHubApp`, `welcomeRecheckGitHubApp`, `welcomeShowLogin`, the agent terminal, and for added steps the model or repo picker), plain help with doc links, and docs / sign out / ask for help. Non-owners see "This hive is still being set up" with progress and no controls. The skin switcher is hidden, but the gate is styled by the chosen look skin.

- `GET /api/onboarding/status` moves the checks in `welcomeStepDone`/`refreshWelcomeAutoChecks` (`js/welcome.js`) into Go and rides the status stream, so the gate lifts the moment a step finishes.
- It is a **presentation gate**: agents, CLI, `hivectl` and the API keep working. Owners can bypass once with `?onboarding=skip` (audited) or set `gate: off`.
- When it lifts: a short celebration, then the experience layer for the hive's level at beginner with sections revealed one by one.
- Hub: `hive/hub-getting-started` shows only Create a hosted hive / Register your own hive (`selfservice-section`) until the user has a hive.

### 7. Quick switcher and Skin Studio

**Skin deck.** A palette button in `#oc-topbar` beside `.layout-toggle` (phone: overflow sheet; TV: Menu key). Rows: Recent (5), Favourites, Installed, "Browse the gallery". Hover or focus 300 ms previews live (as `themePreview` does today); Apply swaps instantly with a 10 s Undo toast. Shift+S / Shift+Alt+S cycle favourites; settings search finds "skin", "theme", "appearance". "Copy skin link" → `?skin=<id@version>&ff=<class>`; receivers get a try-on bar (Keep · Revert · Install for owners). Owner-only "Make hive default" and "Lock for everyone". Also shows the experience tier switch ("View: Beginner · Intermediate · Advanced"), the version and channel of the current skin, and Coach suggestions.

**Settings → Skins** (renamed from Appearance): Gallery · Studio · Layouts (today's presets, "Turn into a skin") · Policy (owner) · Advanced (YAML, import/export, today's token/background/CSS fields).

**Skin Studio** opens as a docked panel over the live dashboard (400 px drawer on desktop/wide, bottom sheet on tablet, full screen with a Preview toggle on phone). Each change calls `POST /api/skins/preview` (250 ms debounce). Panels: Start (current, built-in, installed, remix, describe) · Colours (base + accent, ramp derived with `mixHex`/`deriveModeTokens`, per-token tuning, live WCAG check; body text < 4.5:1 blocks publish) · Type (curated stacks and fonts the binary ships, scale) · Shape and feel · Chrome (nav, topbar, title, logo ≤ 256 KiB re-encoded) · Layout per device (Phone, Tablet, Desktop, Wide, TV tabs with today's drag/keyboard reorder, hide, collapse, span; "Same as base") · Widgets and charts (live thumbnails drawn by `hiveChart` from current data) · Desktop widget · Device preview frames at the reference sizes via `?ff=` and a draft token · Save (version bump suggested: colours → patch, layout → minor), export, publish.

### 8. Making skins without code

Nobody should need YAML, git or a terminal. Three paths produce the same validated skin:

1. **Point and click** in Studio.
2. **Describe it or show it:** "Describe the dashboard you want" (sent with the capabilities document and schema to the hive's configured model through the chat-assist path, `js/config-chat-assist.js` / `src/pkg/dashchat`; result validated and shown as a diff; nothing applies without a click; one automatic retry on invalid output); drop a screenshot, mood board or brand sheet (in-browser median-cut palette, 6–10 colours mapped by lightness and contrast; a vision model, when configured, also suggests density, corners and charts); import W3C Design Tokens (DTCG) JSON from Figma variables or Tokens Studio.
3. **Your own AI agent** (Bob, Claude, Copilot, Antigravity, others):
   - **MCP tools** added to the v6 admin MCP (`POST /api/admin/mcp`), with read and preview tools also public on the hub at `hive.hivecommons.dev/api/skins/mcp`: `skins_capabilities`, `skins_schema`, `skins_get`, `skins_validate` (plain-language errors + fixes), `skins_preview` (returns screenshots for phone, iPad, desktop, TV, widget so the agent sees its work), `skins_try_on` (per-viewer, confirmed), `skins_save` (owner, two-step), `skins_publish` (two-step).
   - **`hivecommons/skin-starter` template repo**: commented `skin.yaml`, `brief.md` for the designer's words, `assets/`, and agent instructions generated from one source (`AGENTS.md`, `CLAUDE.md`, `.github/copilot-instructions.md`, and the matching rules files for Bob and Antigravity): read the brief, call `skins_capabilities`, edit only `skin.yaml` and `assets/`, validate after every change, preview at every form factor, ask before publishing.
   - **A skin-designer skill** (`SKILL.md` + design rules: contrast, token map, density, form factors, the original-art rule, 20 recipes such as "make it retro", "make it calm", "make it a wall screen").
   - **`hivectl skins dev ./my-skin`**: local live preview on fixture data at `http://localhost:4873`, reload on save, form-factor buttons; no hive needed.
   - **Open-source tools to build on:** [Penpot](https://penpot.app/penpot-mcp-server) (MPL-2.0; native W3C DTCG tokens and an official MCP server; a small "Export to Hive skin" Penpot plugin writes a `.hiveskin` from a file's tokens) for designers working outside Hive; [Gridstack.js](https://github.com/gridstack/gridstack.js) (MIT, dependency-free dashboard grid with touch) vendored into the spoke Studio layout tabs; [Leonardo](https://github.com/adobe/leonardo) (Apache-2.0, palettes from target contrast ratios) in the colour panel; [Puck](https://github.com/puckeditor/puck) (MIT, React drag-and-drop editor that saves JSON) for the layout canvas in the hivecommons/docs web Studio; [GrapesJS](https://github.com/GrapesJS/grapesjs) (BSD-3-Clause) later for free-form pieces like help cards; [Onlook](https://github.com/onlook-dev/onlook) (Apache-2.0, visual AI editor for Next.js + Tailwind) for non-developers restyling the storefront site. Vendored code keeps its licence headers, is listed in `NOTICE`, and lands in the generated `index.html`, so CSP hashing is unchanged.
   - **Success measure:** a nightly eval of 20 plain-language briefs through the skill and MCP tools; target 90% valid on the first try, 100% within 3. Before launch, 5 non-developer designers each build a skin with the agent of their choice; anything they get stuck on becomes an issue.

### 9. Personal skins: interview and Skin Coach

**Interview** (after the gate lifts, and any time via "Make me a skin"), 6 skippable questions: what you mostly do (watch agents · review/merge · cost and models · run the fleet); where you look (phone · iPad · laptop · big monitor · TV); how much on screen (essentials · balanced · everything); pick a vibe (6 live swatches); numbers or pictures; anything else (free text). Answers go through describe-a-skin; without a model, a deterministic rule table maps answers 1–5 to a skin.

**Usage learning** (`js/skin-coach-signals.js`, local to the spoke): per viewer and form factor, counts of section opens, time in view (IntersectionObserver, 5 s buckets), collapses, hides, scroll depth, widget hovers/expands, filters and actions used, "Show data" toggles. No content (titles, repo names, issue text, keystrokes). Daily aggregates in `localStorage`, synced every 10 min to `POST /api/me/skin-signals`, stored at `<state dir>/skin-coach/<viewer hash>.json`, 90-day window, 64 KiB cap. Never sent to the hub.

Weekly (or on "Tune my skin"), `src/pkg/dashboard/skin/coach.go` scores sections over 14 days: `score = 0.5 × opens + 0.3 × minutes_in_view + 0.2 × actions` (each normalised per viewer). Suggestions: move top-3 sections above the fold; collapse sections untouched for 30 days (never hide on first suggestion); switch a chart to table/number when "Show data" is opened often; tune the phone layout first for phone-heavy viewers; offer the TV layout for long passive sessions on a wide screen; offer intermediate tier when a beginner uses advanced controls. Each suggestion is a card with what changes, why ("You opened PR throughput on 11 of the last 14 days"), a live preview, and Apply / Not now / Never. Accepted suggestions save a patch version of `me/<login>-personal`. Opt-in auto-tune applies only order and collapse changes, at most weekly, with Undo. Off switches per viewer and per hive (`dashboard.skins.coach: off`); "See what's collected" and "Delete"; no collection on kiosk, display or public pages; a test fails if the collector records a field not on the documented list.

### 10. Marketplace: storefront in hivecommons/docs, catalogue on the hub

The storefront is built in **hivecommons/docs** and served at `docs.hivecommons.dev/skins`; `hive.hivecommons.dev/skins` redirects there and the hub nav links to it. The hub remains the system of record for bundles and social data, extending the workflow marketplace. One GitHub sign-in (the hub's) covers everything.

**Hub API.**

| Route | Auth | Notes |
| --- | --- | --- |
| `GET /api/marketplace/skins?sort=&surface=&ff=&tag=&q=&channel=&page=` | public | `top`, `trending`, `downloads`, `installs`, `new`, `featured`; 24/page; ETag |
| `GET /api/marketplace/skins/{owner}/{slug}` | public | Versions, channels, stats, remix parent/children, tier |
| `GET …/{owner}/{slug}/{version}/bundle` | public | Signed `.hiveskin`; one download per IP hash per day |
| `GET …/{owner}/{slug}/reviews` | public | Ratings + optional 280-char reviews |
| `POST /api/marketplace/skins` | hub session or spoke bearer + `X-Hive-ID` | Publish; id prefix = GitHub login |
| `PUT …/rating`, `PUT`/`DELETE …/vote`, `POST …/report` | hub session | One rating and one vote per user; no self-votes |
| `POST /api/marketplace/skins/installs` | spoke bearer | Batched install/active counts |
| `POST …/{version}/promote`, `POST …/{version}/yank` | admin / author or admin | Channels, tiers, withdrawals |
| `GET /api/marketplace/skins/session` | hub session | Identity, CSRF token, my votes and ratings |
| `GET /skins/preview/{owner}/{slug}/{version}?surface=&ff=&mode=` | public | Read-only fixture dashboard with the skin, for iframes |

CORS: exactly `https://docs.hivecommons.dev` with credentials for session and mutation routes; any origin without credentials for public GETs. Both hosts are same-site under `hivecommons.dev`, so the hub's `SameSite=Lax` session cookie travels; mutations need the CSRF token from `/session`.

**Storage** under the hub marketplace dir: `skins/<owner>/<slug>/<version>.hiveskin.json` (immutable, signed), `meta.json` (tier, channels, flags, yanked), `stats.json`, `ratings/<login>.json`, `votes.json`, `reports/<id>.json`, `screens/<version>/<ff>-<mode>.webp`, plus `skins-index.json` (ETag). Writes use the store mutex and `marketplaceWriteAtomic`; `hubbackup` includes the tree.

**Ranking.** Rating = Bayesian mean (10 × m + Σ stars) / (10 + n). Trending = Σ over 14 days of (vote + 0.5 × new install + 0.1 × download) × e^(−age days / 3). Downloads deduped per IP hash per day. Installs = distinct hive ids. Active = distinct hive ids using it in the last 30 days, from heartbeats (`{id@version: count}`, ≤ 32 entries, sanitised per ADR-0014; `report_usage: false` opts out). Remixes = skins with `remix_of` pointing here.

**Tiers.** built-in (in the binary) · featured (staff pick) · curated (maintainer-reviewed) · community (validated and auto-screened, live at once with a badge) · local (one spoke). Spokes filter with `allowed_sources` and `min_tier`.

**hivecommons/docs routes** under `src/app/[locale]/skins/`: `/skins` (Featured, Top rated, Trending, Most downloaded, New; filters for surface, form factor, dark/light, tags, hive version; search) · `/skins/[owner]/[slug]` (live preview iframe with Phone/iPad/Desktop/TV and Spoke/Hub/Widget switchers, screenshots, rating and reviews, vote, counts, versions with changelog and channels, licence, remix tree, Install on my hive, Download, Remix in Studio, Share) · `/skins/[owner]/[slug]/v/[version]` · `/skins/studio` (web Studio against the hub preview iframe; import/export; publish) · `/skins/submit` (upload or from Studio → browser validation → hub sign-in → checklist → publish → status) · `/skins/u/[login]` (creator profile, badges) · `/skins/leaderboard` (top creators by active installs, Skin of the Week, contest winners) · `/docs/hive/skins/*` (format reference, first-skin tutorial, "Design a skin with your AI agent", layers guide, review policy).

**Files:** `src/app/[locale]/skins/**/page.tsx` (ISR, revalidate 60 s), `opengraph-image.tsx` social cards, `src/components/skins/*`, `src/lib/skins/{api,schema.json,validate,session}.ts`, `scripts/sync-skin-schema.ts` (pins `HIVE_SKIN_REF`, default newest v6 tag; strict in CI via `run-sync-step.ts`), `messages/*/skins.json`, `src/__tests__/skins/*`. Add Skins to `DocsNavbar.tsx`, `DocsFooter.tsx`, `src/app/docs/page-map.ts` and `scripts/sync-hive-docs.files.json`; add a per-page ref so `skins*.md` sync from `v6`; `netlify.toml` `frame-src https://hive.hivecommons.dev` for `/skins/*`. If the hub is down, ISR serves the last good pages with "Live stats unavailable"; Studio and validation work offline.

**Install on my hive** asks once for the hive URL (or lists the user's hives from `/api/saas/my-hives`) and opens `https://<hive>/settings/skins/install?skin=<id@version>`, where the owner sees the manifest, tier and a diff, then confirms.

**Links from the hub and spokes:** hub nav and landing → Skins; hub `GET /skins*` → 302 to docs; My Hives cards show each hive's default skin with Change; spoke deck and Settings → Skins → Gallery link out; `/activity/public` credits the skin in use.

### 11. Launch collection (original art only)

Requested briefs ship as original skins under their own names. They use **no logos, characters, screenshots, fonts, music, sound effects or names** from the referenced properties (the rule in `theme/themes/README.md`). Curation rejects submissions that do.

| Brief | Name and id | Look | Layout and charts |
| --- | --- | --- | --- |
| Winamp | Mixtape 2000 · `hive/mixtape-2000` | 2000s desktop media player: gunmetal surfaces, lime LCD readouts, bevelled borders, OFL pixel font for numbers | Compact; LCD KPI tiles; throughput as an equaliser `bars`; agents as a playlist-style compact list; "now playing" ticker on wide |
| Duke Nukem | Boomstick '96 · `hive/boomstick-96` | Mid-90s shooter HUD: rust and steel, hazard orange and yellow, chunky numerals, faint scanlines | Bottom HUD strip with health-style gauges for budget and subscription; alerts as a corner feed |
| GTA 6 | Neon Coast · `hive/neon-coast` | Sunset open-world city: indigo night, hot pink, teal, gold, gradient sky | Round "map" rail; alert severity as 1–5 generic stars; sunset `area` charts; phone dock |
| Dragon's Lair | Laserdisc Quest · `hive/laserdisc-quest` | 80s animated-fantasy arcade: castle stone, parchment, dragon red, gold leaf, storybook serif | Sections as rooms; the getting-started gate as a quest map; TV playlist cycles rooms |

Eight more: Insert Coin (arcade CRT, TV/streams), Cartridge (8-bit), Mission Control (1960s console, ultrawide), Blueprint, Broadsheet (print/e-ink), Honeybee Junior (beginners, classrooms), Calm Hive (focus, motion off), Wallboard (default TV skin). Plus the gate and 18 experience layers. Launch with a two-week Skin Jam (Best retro, Best phone layout, Best TV wall, Best beginner skin), Skin of the Week on the hub (like Hive of the Week), and creator badges.

### 12. Security, moderation, versions and update cycles

| Threat | Control |
| --- | --- |
| Script execution | No JS in skins; no markup fields; CSP unchanged |
| CSS exfiltration | Marketplace/imported skins: `url()` only `data:` or `asset:`; `@import`, remote `@font-face`, `image-set()` removed by `SanitizeCSS` |
| Hiding warnings / approvals | Protected-selector list extends `layoutGuardCSS` (root notices, banners, dialogs, auth, decision and approval controls, the always-visible list); rules on them setting `display`, `visibility`, `opacity`, `clip`, `transform`, `position`, `z-index`, `content`, `pointer-events` are dropped |
| UI redress | Destructive buttons keep `--status-error` and their labels; `content:` on buttons and links dropped |
| Unreadable skins | Body text ≥ 4.5:1, large text ≥ 3:1 on every surface in both modes or publish is refused (logic from `webstatic/contrast_test.go`, in Go) |
| Resource abuse | Size caps; 200 ms compile limit; selector depth cap; images re-encoded |
| Tampering | SHA-256 digests; hub signs bundles and index with Ed25519; spokes verify before install (pattern: `heartbeat_signing.go`) |
| Spoofing | Id prefix = GitHub login; `hive/`, `me/`, `local/` reserved |
| Vote stuffing | One vote and one rating per account; accounts < 30 days at half weight; per-account and per-IP limits; no self-votes; anomaly flag at 5× the 7-day hourly average |
| Public pages | Kiosk, public display links and `/activity/public` accept only built-in or featured skins |
| Privacy | Usage counts aggregate per hive; Coach signals never leave the spoke |

**Moderation:** automatic screening on publish (schema, sanitiser, contrast, size, perceptual-hash asset deny list, trademark keyword list in hub config); 3 reports from distinct accounts hide a skin pending review (installs keep working with a warning); review queue in the hub admin area (preview at every form factor, diff vs previous version, Approve, Feature, Request changes, Unlist, Take down).

**Versions:** semver (patch: colours, copy, assets; minor: layout, widgets, charts, form factors; major: removed or renamed sections, new `skin_api`, or a different look). Immutable; yank hides a version from new installs and warns existing ones. Built-ins version with the hive release. `requires.hive` checked on spoke and hub. `skin_api` bumps only on breaking change; the spoke migrates `skin_api: N-1`.

**Channels and update cycles** (mirroring `src/docs/release-channels.md`): `edge` (every version that passes screening), `candidate` (author marks ready, or automatic by opt-in), `stable` (candidate after a 72-hour soak with no new reports, a clean screenshot run at every form factor and no error spike in spoke apply reports; hourly promotion job on the hub with an admin pause like the image `stable` row). Each installed skin records its channel (default `stable`; hive-wide `dashboard.skins.channel`). `auto_update: none | patch | minor` (majors always ask). The hub heartbeat response gains a `skin_updates` callback (ADR-0014), so firewalled spokes update without inbound connections. The spoke keeps the last 3 versions; Roll back re-applies and pins (`hivectl skins rollback <id>`). Spokes send `{id@version, reason code}` apply failures on the next heartbeat; the hub uses them to block promotion and notify authors. The deck shows the skin's version and channel like the version pill. Every hive release runs a CI job that applies all featured and curated skins at 3 form factors and files an issue for any that break.

### 13. Phases, gates and child issues

| Phase | Target window | Outcome | Gate |
| --- | --- | --- | --- |
| 0. RFC and schema | Dec 11–13 | RFC accepted; ADR-0102; `skin` package and schema | — |
| 1. Engine, no visual change | Dec 14–24 | Built-ins from every theme preset, skin APIs, boot link, library, config alias, plain-language errors | **G1** zero visual diff: all built-ins × reference sizes × both modes |
| 2. Switcher and viewer choice | Dec 21–31 | Deck, try-on links, Settings → Skins | — |
| 3. Layout, widgets, charts | Dec 28 – Jan 21 | Grid regions, widget registry, `hiveChart`, migrations | — |
| 4. Form factors | Jan 4–28 | `data-ff`, phone, tablet, TV, Übersicht, breakpoint ratchet | — |
| 5. Experience layers and gate | Jan 4–28 | Layer stack, getting-started gate, 18 ACMM layers | — |
| 6. Studio and agent toolkit | Jan 18 – Feb 11 | Studio, describe-a-skin, interview, MCP tools, starter, skill, live preview, palette/DTCG import | — |
| 7. Hub surface and marketplace backend | Jan 11 – Feb 11 | Hub skinning, catalogue, signing, social, channels, preview renderer, review queue | **G2** security review of sanitiser, protected selectors, signing, abuse limits |
| 8. Storefront in hivecommons/docs | Jan 25 – Feb 25 | Gallery, detail, web Studio, submit, profiles, leaderboard | — |
| 9. Coach, collection, launch | Feb 15 – Mar 11 | Skin Coach usage learning, 12 launch skins, docs, eval, Skin Jam | **G3** accessibility and screenshot sign-off for every launch skin |

**Decomposition.** Hive decomposes this RFC into sub-issues. The breakdown below is the suggested decomposition: 58 PR-sized items with dependencies. The **"Suggested child issues"** artifact on this issue gives each one its scope, the paths it touches and its acceptance criteria. Docs-repo items (repo `docs`) belong in hivecommons/docs with this RFC as parent. Children should carry `triage/accepted`, `approved-direction` and `enhancement`, and record `blocked by` links for the Depends column. PRs follow `AGENTS.md`: signed commits, emoji titles, a `changelog.d/` fragment for user-visible `src/` changes, `make dashboard-gen` after `static-src/` edits, and CI as the only verdict. Per the RFC process, S-01 also adds the full design as `docs/rfc-<this issue number>-adaptive-experience-skins.md`.

Unblocked at the start: S-01, S-24 and S-44 (S-02 and S-55 follow S-01).

| Id | Title | Repo | Phase | Depends on | Size |
| --- | --- | --- | --- | --- | --- |
| S-01 | 📖 ADR-0102: dashboard skins, layers and marketplace (AES part 1) | hive | 0 | — | S |
| S-02 | ✨ skins: `src/pkg/dashboard/skin` types, Validate, Digest and generated `skin.schema.json` | hive | 0 | S-01 | M |
| S-03 | ✨ skins: wrap the theme presets as built-in skins with byte-identical CSS | hive | 1 | S-02 | M |
| S-04 | ✨ skins: `/api/skins`, `/api/skin.css`, `/api/skin/layout` and `/api/skins/capabilities` | hive | 1 | S-03 | M |
| S-05 | ✨ skins: `dashboard.skin`, `dashboard.skins` and `dashboard.onboarding` config with theme alias | hive | 1 | S-02 | S |
| S-06 | ✨ skins: `js/skin-engine.js` boot link, resolve order, instant apply and `?skin=off` | hive | 1 | S-04 | M |
| S-07 | ✨ skins: local skin library with import, delete and owner audit | hive | 1 | S-02 | M |
| S-08 | 🌱 skins: built-in skin screenshot matrix in Dashboard Mobile Shots (gate G1) | hive | 1 | S-06 | M |
| S-09 | ✨ skins: topbar skin deck with hover preview, favourites, Shift+S and undo | hive | 2 | S-06 | M |
| S-10 | ✨ skins: `?skin=` try-on bar and Copy skin link | hive | 2 | S-06 | S |
| S-11 | ✨ skins: Settings → Skins tab (Gallery, Layouts, Policy, Advanced) | hive | 2 | S-07, S-09 | M |
| S-12 | ✨ skins: `js/charts.js` with 12 chart kinds, accessible fallback and SVG ratchet | hive | 3 | S-06 | L |
| S-13 | ✨ skins: widget registry `js/widgets.js`, Go mirror and drift test | hive | 3 | S-12 | M |
| S-14 | ✨ skins: move throughput, cost and budget charts behind `hiveChart` | hive | 3 | S-13 | M |
| S-15 | ✨ skins: move history, compliance, evidence and watchdog sparklines behind `hiveChart` | hive | 3 | S-13 | M |
| S-16 | ✨ skins: grid regions and spans in `#hive-dashboard-root` with container queries | hive | 3 | S-06 | M |
| S-17 | ✨ skins: compile skin layouts to the layout snapshot; modified state; `lock_layout` | hive | 3 | S-16 | S |
| S-18 | ✨ skins: `data-ff` form-factor detection and `?ff=` override | hive | 4 | S-06 | S |
| S-19 | ✨ skins: phone bottom bar, safe areas, `dvh`, theme-color and PWA standalone option | hive | 4 | S-18 | M |
| S-20 | ✨ skins: tablet and iPad touch-first rules, Split View widths | hive | 4 | S-18 | S |
| S-21 | ✨ skins: `tv` form factor with 10-foot type, spatial navigation, safe inset and ticker | hive | 4 | S-18, S-16 | M |
| S-22 | 🌱 skins: raw breakpoint ratchet in `style_ratchet_test.go` | hive | 4 | S-18 | S |
| S-23 | ✨ skins: `SkinLayer` kind, layer stack and always-visible guard test | hive | 5 | S-06 | M |
| S-24 | ✨ skins: `GET /api/onboarding/status` server-side setup checks on the status stream | hive | 5 | — | M |
| S-25 | ✨ skins: getting-started gate skin for spoke and hub | hive | 5 | S-23, S-24 | M |
| S-26 | ✨ skins: experience matrix (ACMM L1–L6 × 3 tiers), control tags, tier switcher, level-up reveal | hive | 5 | S-23 | L |
| S-27 | 🌱 skins: untagged-control ratchet | hive | 5 | S-26 | S |
| S-28 | ✨ skins: Skin Studio colours with contrast check, type, feel and chrome; `/api/skins/preview` | hive | 6 | S-11 | L |
| S-29 | ✨ skins: Studio layout per device, widget and chart pickers, device preview frames | hive | 6 | S-28, S-13, S-18 | L |
| S-30 | ✨ skins: describe-a-skin through chat assist, plus the first-run interview | hive | 6 | S-28 | M |
| S-31 | ✨ skins: `hivectl skins validate \| pack \| schema \| rollback` | hive | 6 | S-02 | S |
| S-32 | ✨ skins: hub dashboard uses the skin engine (link, token mapping, hub sections) | hive | 7 | S-06 | L |
| S-33 | ✨ skins: hub catalogue store, publish, Ed25519 bundle signing and index | hive | 7 | S-02 | L |
| S-34 | ✨ skins: hub ratings, votes, reports, downloads, installs and ranking | hive | 7 | S-33 | M |
| S-35 | ✨ skins: channels, soak promotion job, heartbeat `skin_updates` callback and apply reports | hive | 7 | S-33 | M |
| S-36 | ✨ skins: hub preview renderer `/skins/preview` and screenshot job | hive | 7 | S-33, S-32 | M |
| S-37 | ✨ skins: hub review queue, tiers and moderation tools | hive | 7 | S-34 | M |
| S-38 | ✨ skins: spoke marketplace proxy, verified install, auto-update and rollback | hive | 7 | S-33, S-35 | M |
| S-39 | ✨ skins: schema sync script, browser validation and hub API client | docs | 8 | S-02, S-33 | S |
| S-40 | ✨ skins: `/skins` gallery with filters and sorts | docs | 8 | S-39 | M |
| S-41 | ✨ skins: skin detail page with device preview, ratings, votes, versions, remix tree and install | docs | 8 | S-40, S-36 | L |
| S-42 | ✨ skins: web Skin Studio and submit flow with hub sign-in | docs | 8 | S-39, S-34 | L |
| S-43 | ✨ skins: creator profiles, leaderboard, badges and social cards | docs | 8 | S-41 | M |
| S-44 | ✨ skins: navbar and footer links, page map, v6 docs sync ref and Netlify headers | docs | 8 | — | S |
| S-45 | ✨ skins: hub `/skins` redirect, landing nav link and My Hives skin card | hive | 8 | S-40 | S |
| S-46 | ✨ skins: Skin Coach usage signals, suggestions and auto-tune | hive | 9 | S-29 | L |
| S-47 | ✨ skins: Mixtape 2000, Boomstick '96, Neon Coast and Laserdisc Quest with original art | hive | 9 | S-29 | M |
| S-48 | ✨ skins: eight range skins and the Wallboard TV default | hive | 9 | S-21, S-29 | M |
| S-49 | 📖 skins: format reference, first-skin tutorial, agents guide, layers guide and review policy | hive | 9 | S-29 | M |
| S-50 | ✨ skins: Skin Jam banner and Skin of the Week on the hub | hive | 9 | S-41 | S |
| S-51 | ✨ skins: Übersicht widget surface: `/api/widget/skin`, skin-aware widget, export with token, per-panel widgets | hive | 4 | S-04, S-13 | M |
| S-52 | ✨ skins: skin tools in the admin MCP and a public hub skins MCP | hive | 6 | S-04, S-36 | M |
| S-53 | ✨ skins: `hivecommons/skin-starter` template with brief.md, agent instruction files and the skin-designer skill | hive | 6 | S-52 | M |
| S-54 | ✨ skins: `hivectl skins dev` live preview on fixture data with reload on save | hive | 6 | S-31, S-36 | M |
| S-55 | ✨ skins: plain-language validation messages with codes and suggested fixes | hive | 1 | S-02 | S |
| S-56 | ✨ skins: palette from screenshot or mood board, and W3C Design Tokens (DTCG) import | hive | 6 | S-28 | M |
| S-57 | 🌱 skins: nightly eval of 20 plain-language briefs through the skill and MCP tools | hive | 9 | S-52, S-53 | S |
| S-58 | ✨ skins: Penpot plugin "Export to Hive skin" and Penpot MCP recipe in the skin-designer skill | hive | 6 | S-53, S-56 | M |
## Decisions on the open questions

The owner adopted the recommended answer to each question on
[#22969](https://github.com/hivecommons/hive/issues/22969). A later comment on
the issue can change any of them; the issue wins over this page.

1. **Storefront address:** `docs.hivecommons.dev/skins`.
2. **Where bundles live:** the hub store, matching the workflow marketplace.
3. **Viewer picks across devices:** `localStorage` first, hub-account roaming in phase 7.
4. **Default licence:** CC-BY-4.0.
5. **Gate strictness:** presentation-only, with an audited owner bypass.
6. **Coach signals:** on by default and local to the spoke.
7. **Franchise-named built-ins** (`star-wars`, `star-trek`, `dungeons-and-dragons`): kept as built-ins and out of marketplace listings.
8. **Fonts:** a curated set shipped in the binary for v1.
9. **Sounds:** a curated, licensed pack may come later; no uploaded sounds.
10. **Reviews:** 280-character text reviews at launch, with reports.

## Not in scope

- Skins that add data, actions or permissions; any skin JavaScript.
- Changing what any role may do: layers and the gate change presentation only.
- Uploaded sounds or fonts outside the curated set; paid skins.
- Skins for the CLI, TUI, smartwatch or car.
- Server-side enforcement of the onboarding gate (see open question 5).
- Removing `/api/theme.css`, `dashboard.theme` or `?style=`; they stay as aliases and the escape hatch.

## Related

- ADR-0003 ACMM levels, ADR-0014 hub and spoke, ADR-0015/0016 CSP, ADR-0018 design tokens
- #8536 user themes and backgrounds (the token-override contract this builds on)
- RFC #17620 phase 7 workflow marketplace (the hub catalogue pattern reused here)
- #15925 display mode, #16064 hub Fleet activity URL views, #16236 kiosk CTA
- `src/docs/admin-mcp.md`, `src/docs/custom-stylesheets.md`, `src/docs/dashboard-source-layout.md`, `src/docs/release-channels.md`, `src/docs/streaming-the-activity-monitor.md`, `src/docs/dashboard.md` (Übersicht widget)
- hivecommons/docs: `scripts/sync-hive-docs.ts`, `netlify/nps-relay/relay.ts` (Netlify Blobs precedent), `src/components/docs/DocsNavbar.tsx`
