# Experience layers: the adaptive view stack

This page explains the four-layer stack that decides what every viewer sees (RFC #22969, ADR-0102). Layers change visibility and presentation only — **they never change permissions**.

## The layer stack

| Order | Layer | Decides | Chosen by | API |
|-------|-------|---------|-----------|-----|
| 1 | **Gate** | Whether the full dashboard shows at all | Server-side setup state; owner policy | `GET /api/onboarding/status` |
| 2 | **Experience** | Sections, widgets, controls, settings tabs, help cards | Hive ACMM level (L1–L6) × viewer tier (beginner, intermediate, advanced) | `GET /api/experience/layers` |
| 3 | **Look skin** | Colours, type, feel, chrome, arrangement, chart kinds | Viewer pick, else hive default | `GET /api/skins`, `GET /api/skin.css` |
| 4 | **Viewer tweaks** | Drag, hide, collapse (today's layout snapshot) | The viewer | `localStorage` → `dashboard.skins.by_user` |

**Always visible, whatever the layers say:** items waiting on this viewer (decision dialogs, needs-human rows, approvals assigned to them), security and auth banners, root notices, upgrade and restart prompts, sign-out, help, the layer switcher and safe mode (`?skin=off`). A test renders every built-in layer against a fixture with one item of each kind and fails if any is hidden (`src/pkg/dashboard/experience_test.go`).

## Layer 1: Gate (getting-started)

`GET /api/onboarding/status` returns the server-side setup state. The dashboard shows the gate (a full-screen dialog) until the required steps are complete.

### Required steps (configurable)

```yaml
dashboard:
  onboarding:
    gate: on
    required_steps: [github-app, logins]  # default: both
```

| Step | Check | Config key |
|------|-------|------------|
| `github-app` | GitHub App installed and configured | — |
| `logins` | At least one model provider signed in | — |
| `repos` | At least one repository monitored | — |
| `cadences` | At least one cadence enabled | — |
| `add-agent` | At least one agent profile active | — |
| `acmm` | ACMM level set (always true on v6) | — |

### Owner bypass

An owner can add `?onboarding=skip` to the URL once (audited as `onboarding_bypass`). The gate can also be turned off entirely with `dashboard.onboarding.gate: off`.

### Gate vs. API

The gate is a **presentation gate only**. Agents, the CLI, `hivectl` and the API keep working while it is up. The gate never blocks API calls.

## Layer 2: Experience (ACMM × tier)

`GET /api/experience/layers` returns the complete matrix: 6 ACMM levels × 3 viewer tiers = 18 resolved bundles. The browser fetches this once, picks the bundle for the hive's ACMM level and the viewer's tier, and applies it.

### Viewer tiers

| Tier | Rank | Description |
|------|------|-------------|
| `beginner` | 0 | First-time users, minimal chrome |
| `intermediate` | 1 | Regular contributors, more sections |
| `advanced` | 2 | Operators and maintainers, full control |

The tier is stored with the viewer's account on the hive, so every browser that account signs in with shows the same menu. Unknown tiers default to `beginner` so a bad persisted value can never unlock an advanced bundle.

The store is `GET`/`PUT /api/experience/tier` (`src/pkg/dashboard/viewlevel/handlers.go`, kept in `/data/dashboard-view-levels.json`). The browser's `localStorage` key `hive.experience.tier.<hive id>` is a cache of it: the account's choice wins, and a choice above `beginner` that a browser made before the hive kept them is taken over once. An account that never chose is on `beginner`, and the getting-started gate's first-run pass (js/onboarding-gate.js `hiveFirstRunAutoSwitch`) only sets that starting point; it never replaces a choice the account made. On a hive without sign-in the choice stays in the browser. The first line of the left menu names the view and how many sections it hides, with a button that shows them all (js/nav-menu.js); Settings, Appearance has the same choice as **Menu view**. Before the first status frame names the hive, the last visit's answer already stands: js/experience.js remembers the hive, level and tier the last status frame resolved to (`hive.dashboard.experienceLast`), js/experience-boot.js puts it on `<html>` (`xp-l<level>`, `xp-tier-<tier>`) while the page is still being parsed, and css/experience.css gates the tier-tagged controls at render time off those classes — so a control above the tier never shows first and hides when the frame arrives on a hive that is still starting.

### ACMM levels (L1–L6)

From ADR-0003 (`src/docs/adr/0003-acmm-autonomy-levels.md`):

| Level | Name | What it unlocks |
|-------|------|-----------------|
| L1 | **Orient** | Read-only dashboard, basic overview |
| L2 | **Assist** | Agent suggestions, review queue |
| L3 | **Act** | Agent PRs, auto-merge (L6 only) |
| L4 | **Govern** | Governor modes, thresholds, policies |
| L5 | **Optimize** | Fleet drift, cost panel, customers |
| L6 | **Autonomous** | Full console, all controls, fleet-wide |

### Section visibility matrix

The matrix in `src/pkg/dashboard/experience.go` (`experienceLevelSections`) defines which of the 28 dashboard sections are visible at each level × tier. Each level's beginner set contains the previous level's beginner set; intermediate and advanced add to that level's beginner set.

**Example (L3):**
- Beginner: overview, sessions, agents, FAQ, advisory, activity monitor, Hive News, PR throughput, review queue
- Intermediate: + knowledge, inbox, calendar, search, contributors, meetings, repos, runs
- Advanced: + token panel, ACMM eval, audit, debug, logs

**L6 Advanced** = every section (full console).

A skin can pin a section past this matrix: a section named in a layout's `pin` list (see [skins-format.md](skins-format.md#speclayouts)) stays on screen whatever the level and tier resolve to, so a skin that leads with a section — basic-view leads with customers — shows it to beginners too. The pin is presentation only; the section's role and feature gates still apply unchanged.

### Control visibility

Controls carry `data-experience-control` attributes. A control shows only if:
1. The hive's ACMM level ≥ the control's `MinLevel`
2. The viewer's tier rank ≥ the control's `Tier` (empty = no tier gate)

| Control ID | MinLevel | Tier | Description |
|------------|----------|------|-------------|
| `repo-auto-merge` | 6 | — | Auto-merge switch (visible to beginners at L6) |
| `governor-bulk` | 5 | advanced | Bulk governor actions |
| `debug-raw-ids` | 3 | advanced | Raw ID display in debug section |
| `acmm-eval-controls` | 2 | advanced | ACMM evaluation controls |
| `fleet-drift` | 6 | intermediate | Fleet drift signals |

### Presentation defaults per tier

| Tier | Density | Agent cards | Tracker density |
|------|---------|-------------|-----------------|
| Beginner | Cozy | Compact | Compact |
| Intermediate | Cozy | Cards | Comfy |
| Advanced | Compact | Cards | Comfy |

These are applied once when the layer resolves; the viewer can override them in the Look skin (feel) or Viewer tweaks.

### Full console

`FullConsole: true` only for **L6 + Advanced**. This is the explicit opt-in the RFC describes — every dashboard section and every control.

### API response

`GET /api/experience/layers` returns:
```json
{
  "apiVersion": "experience.hivecommons.dev/v1",
  "levels": [1,2,3,4,5,6],
  "tiers": ["beginner","intermediate","advanced"],
  "sections": [...],  // all 28 section IDs in template order
  "controls": [...],  // the 6 experience controls with minLevel and tier
  "layers": [
    { "level": 1, "tier": "beginner", "visibleSections": [...], "hiddenSections": [...], "collapsedSections": [...], "defaults": {...}, "allowedControls": [], "fullConsole": false },
    ...
  ]
}
```

Cache-Control: `public, max-age=300`. The gate and ACMM level decide whether a bundle applies; this response grants nothing.

## Layer 3: Look skin

The skin layer (documented in `skins-format.md` and `skins-first-skin.md`) provides:
- Colours and fonts (`spec.theme.tokens`, `spec.theme.fonts`)
- Feel tokens (`spec.feel` → density, corners, shadows, motion, type scale)
- Chrome (`spec.chrome` → nav, topbar, brand)
- Per-surface, per-form-factor layouts (`spec.layouts`)
- Widget and chart choices (`spec.layouts.*.widgets`, `spec.charts`)
- Assets (`spec.assets`)

### Selection resolution

The skin a viewer gets is the **first match** in this order:

1. `?skin=off` → safe mode (`hive/hive`)
2. `?skin=<id@version>` → try-on for this tab only
3. Kiosk/public pages (`?display=1`, `/activity/public`) → built-in or featured only
4. Viewer pick in `localStorage` `hive.skin.selected.<hive-id>` (when `dashboard.skins.viewer_choice: true`)
5. Hub-account pick (phase 7)
6. Hive default `dashboard.skins.selection` (owner-only)
7. Built-in default `hive/hive`

### Layout merge order

Template → skin `base` block → skin form-factor block → viewer tweaks (drag/hide/collapse from `localStorage`).

The compiled CSS is shared across all form factors (colours, fonts, feel); only layout JSON differs by device. The browser loads CSS via `<link id="hive-skin-css">` from `/api/skin.css` (same-origin, `style-src-elem 'self'`).

## Layer 4: Viewer tweaks

The viewer's personal layout adjustments (drag to reorder, hide, collapse) are stored in `localStorage` and applied last. They never override the always-visible set. When a skin is saved with `select: true`, the current viewer tweaks are snapshotted into the skin's layout for that device.

## ACMM level-up reveal

When the hive's ACMM level rises, the dashboard plays a **one-time reveal**:
- A toast naming the new level
- A brief brand outline on the sections the rise made visible
- Skipped for `prefers-reduced-motion`
- Never fired on a first visit, a repeat, or a drop

Implemented in `src/pkg/dashboard/static-src/js/experience.js`.

## Untagged-control ratchet

The dashboard counts shipped `data-action` / `data-change-action` controls carrying **no** experience tag. The count is pinned at a baseline (1986 at RFC acceptance) and fails CI if it rises. This ensures every new control is tagged so the experience layer can govern it. Implemented in `src/pkg/dashboard/experience_layers_node_test.go`.

## Config keys

```yaml
dashboard:
  skin: hive/hive@1.0.0          # empty → hive/<dashboard.theme> + theme_overrides as local/overrides
  skins:
    viewer_choice: true          # nil = on; false pins everyone to selection
    allowed_sources: [built-in, installed, marketplace]
    min_tier: community          # community | curated | featured | built-in
    lock_layout: false           # true prevents viewer tweaks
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

## Cross-references

- Format reference: `src/docs/skins-format.md`
- First-skin tutorial: `src/docs/skins-first-skin.md`
- Agents guide: `src/docs/skins-agents.md`
- Review policy: `src/docs/skins-review-policy.md`
- ADR-0102: `src/docs/adr/0102-dashboard-skins-layers-marketplace.md`
- ADR-0003: `src/docs/adr/0003-acmm-autonomy-levels.md`
- ADR-0018: `src/docs/adr/0018-dashboard-design-tokens.md`
- Experience engine: `src/pkg/dashboard/experience.go`
- Experience API: `GET /api/experience/layers` in `src/pkg/dashboard/experience.go`
- Gate API: `GET /api/onboarding/status` in `src/pkg/dashboard/api_onboarding.go`
- Level-up reveal: `src/pkg/dashboard/static-src/js/experience.js`
- Untagged-control ratchet: `src/pkg/dashboard/experience_layers_node_test.go`