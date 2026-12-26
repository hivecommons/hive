# Skin review policy: what a skin may and may not do

This page documents the rules for skin content, the marketplace moderation expectations, and the security controls that are part of the format (not an add-on).

## What a skin MAY do

| Capability | How | Limits |
|------------|-----|--------|
| Set theme tokens | `spec.theme.tokens` | Only tokens from the dashboard token allowlist (`--brand`, `--surface-*`, `--text*`, `--border*`, `--shadow*`, `--r*`, `--sp-*`, `--fs-*`, `--chart-*`, `--acmm-level-*`, `--density-scale`, `--nav-w-rail`, `--bottom-bar-h`, `--tv-safe-inset`) |
| Set light-mode overrides | `spec.theme.light_tokens` | Same allowlist |
| Set fonts | `spec.theme.fonts.ui`, `spec.theme.fonts.mono` | Font stacks only |
| Set background | `spec.theme.background` | `image` (https:, data:, or asset:), `opacity` 0–1, `scope` (page/cards/both), `attachment` (fixed/scroll/local) |
| Custom CSS | `spec.theme.custom_css` | ≤ 32 KiB, selector depth ≤ 4, only https:/data: URLs |
| Feel tokens | `spec.feel` | density, corners, shadows, motion, sound, type_scale (0.85–1.4) |
| Chrome | `spec.chrome` | nav (rail/drawer/none), topbar (full/minimal/none), brand (title, logo asset:) |
| Layouts per surface | `spec.layouts.spoke`, `spec.layouts.hub`, `spec.layouts.widget` | Form factors: base, phone, tablet, desktop, wide, tv |
| Layout fields | order, hide, collapse, only, pin, spans, regions, widgets, bottom_bar | hide cannot touch denylist; spans only on desktop/wide/tv; pin cannot repeat a section (`SKIN-LAYOUT-008`) or name one the same block hides (`SKIN-LAYOUT-009`), and is presentation only — role and feature gates unchanged |
| Widgets | `spec.layouts.*.widgets` | ≤ 16 widgets/layout, ≤ 12 tiles/widget; chart kinds: sparkline, bars, line, donut, table, heat-strip, arc; ranges: 24h, 7d, 14d, 30d |
| Charts | `spec.charts` | defaults (series/share/gauge/distribution), palette (≤ 8 --chart-N), gridlines (none/subtle/strong), curve (linear/monotone/step) |
| Assets | `spec.assets` | ≤ 16 files, ≤ 256 KiB each, data:image/ or data:font/ URIs only |
| Remix attribution | `metadata.remix_of` | `<owner>/<slug>@<semver>` of original |
| Versioning | `metadata.version` | Semver; same id+version with different bytes = refused |
| Surfaces | `metadata.surfaces` | spoke, hub, contributor, widget |

## What a skin MUST NOT do

| Prohibited | Enforcement |
|------------|-------------|
| Change permissions | Layers never change permissions (ADR-0102 §1); permissions stay in ADR-0003 and role checks |
| Add data, actions or APIs | Out of scope (ADR-0102 Consequences) |
| Include JavaScript | No `<script>`, no `javascript:` URLs, no `expression()` in CSS; skins carry no JS |
| Add markup | Skins are CSS + layout JSON only |
| Hide the always-visible set | `overview-section`, notices, security/auth banners, upgrade/restart prompts, sign-out, help, layer switcher, safe mode (`?skin=off`); validated by `hideDenylist` and `alwaysVisible` in `src/pkg/dashboard/skin/skin.go` |
| Use remote `@import` or `@font-face` | Sanitiser strips them (`theme.SanitizeCSS`) |
| Use `image-set()` | Sanitiser strips it |
| Set `display`, `visibility`, `opacity`, `clip`, `transform`, `position`, `z-index`, `content`, `pointer-events` on protected selectors | Protected-selector list extends the layout guard (ADR-0102 §6) |
| Reduce body text contrast below 4.5:1 (3:1 large) | Publishing refused if contrast fails (ADR-0102 §6) |
| Use third-party logos, characters, screenshots, fonts, music, sounds, names | Curation rejects submissions that do (ADR-0102 §7) |
| Upload fonts or sounds | Fonts from curated binary set only; sounds from curated pack only (ADR-0102 Decisions 8, 9) |
| Target CLI, TUI, smartwatch, car surfaces | Out of scope (ADR-0102 Consequences) |
| Be a paid skin | Out of scope (ADR-0102 Consequences) |

## Security controls (part of the format)

### 1. Server-side compilation only

The browser **never** turns a stored string into a style rule. The spoke compiles CSS from the validated document server-side (`skin.CompileCSS` in `src/pkg/dashboard/skin/compile.go`) and serves it as a same-origin stylesheet via `<link id="hive-skin-css">` from `GET /api/skin.css`. This is allowed by `style-src-elem 'self'` (ADR-0015). `script-src` is unchanged (ADR-0016).

### 2. Digest verification

Every skin document carries `digest: sha256:<hex>` over canonical JSON (sorted keys, no whitespace, no HTML escaping, nulls dropped, digest field omitted). The spoke and hub **always** recompute the digest on load and on every save. A mismatched digest is refused (`SKIN-DIGEST-001`) before any CSS is rendered.

### 3. CSS sanitisation

`theme.SanitizeCSS` (reused by the skin package) enforces:
- Only `https:` and `data:` URLs in `url()` and `@font-face`
- No `@import`
- No `expression()`
- Selector depth ≤ 4
- Size ≤ 32 KiB

### 4. Protected selectors (layout guard extension)

Rules on the always-visible set, dialogs, banners, auth and approval controls that set `display`, `visibility`, `opacity`, `clip`, `transform`, `position`, `z-index`, `content` or `pointer-events` are **dropped** during compilation. Destructive buttons keep `--status-error` and their labels.

### 5. Asset restrictions

- Only `data:image/` and `data:font/` URIs
- Max 16 assets, 256 KiB each
- Asset names: `^[a-z0-9][a-z0-9._-]{0,63}$`
- `asset:` references in `background.image` or `chrome.brand.logo` must name a file in `spec.assets`

### 6. Bundle size limit

Entire skin document (canonical JSON) ≤ 1 MiB (`SKIN-BUNDLE-001`).

### 7. Kiosk and public pages

Kiosk mode (`?display=1`), public display links and `/activity/public` accept **only built-in or featured skins**. A viewer's custom skin is ignored on these surfaces.

### 8. Skin Coach signals

Usage signals (what the coach observes) are **counts only**, stay on the spoke, and are **never sent to the hub** (ADR-0102 §6, Decision 6).

## Marketplace moderation expectations

The marketplace lives on the hub (`docs.hivecommons.dev/skins`), extending the workflow marketplace store. The hub is the system of record; hivecommons/docs is the storefront (ADR-0102 §5).

### Publishing flow

1. Owner clicks **Publish** in Skin Studio (or calls `POST /api/marketplace/skins/publish`)
2. Hub signs the bundle and its index with Ed25519
3. Spokes verify the signature before installing (heartbeat signing pattern)
4. Skin updates reach firewalled spokes through a `skin_updates` heartbeat callback (no inbound connection needed)

### Channels

| Channel | Purpose | Mirrors |
|---------|---------|---------|
| `edge` | Nightly/automated | Release `edge` |
| `candidate` | Pre-release testing | Release `candidate` |
| `stable` | General availability | Release `stable` |

### Moderation gates (before public publishing opens)

Per ADR-0102 Consequences, public publishing does not open until:

1. **G1: Zero visual diff** — every built-in, reference size, both modes match before anything visible ships
2. **G2: Security review** — sanitiser, protected selectors, signing, abuse limits
3. **G3: Accessibility and screenshot sign-off** — launch skins need a11y review and visual sign-off

### Curation rules

- Built-in and featured skins use **original art only** (no third-party logos, characters, screenshots, fonts, music, sounds, names)
- Default licence: `CC-BY-4.0` (ADR-0102 Decision 4)
- Franchise-named built-ins stay built-in and are kept out of marketplace listings (Decision 7)
- 280-character text reviews at launch, with reports (Decision 10)

### Ratings and signals

- Ratings, votes, downloads, installs, remixes tracked on the hub
- Skin Coach signals are local counts only (never sent to hub)
- Abuse limits: rate limits on publish, install, rate endpoints

## Review checklist for maintainers

When reviewing a skin PR or marketplace submission:

- [ ] `metadata.id` follows `<github-login>/<slug>`; prefix matches publisher
- [ ] `metadata.version` is semver; not already published with different bytes
- [ ] `metadata.license` is one of the five allowed
- [ ] `spec.theme.tokens` only uses allowlisted keys; values non-empty, no `<`, `>`, braces, semicolons
- [ ] `spec.theme.custom_css` ≤ 32 KiB, selector depth ≤ 4, only https:/data: URLs
- [ ] `spec.feel` values in allowed enums; `type_scale` 0.85–1.4
- [ ] `spec.layouts` only for spoke/hub/widget; form factors in base/phone/tablet/desktop/wide/tv
- [ ] `hide` does not include `overview-section` or always-visible items
- [ ] `pin` names no section twice (`SKIN-LAYOUT-008`) and none the same block hides (`SKIN-LAYOUT-009`); a pin overrides only the experience layer's visibility, never a role or feature gate
- [ ] `spans` only on desktop/wide/tv; values full/half/third
- [ ] `widgets` ≤ 16/layout, ≤ 12 tiles/widget; chart kinds and ranges in allowed lists
- [ ] `spec.charts.palette` ≤ 8 entries, all `--chart-N`
- [ ] `spec.assets` ≤ 16 files, ≤ 256 KiB each, data:image/font URIs only
- [ ] `asset:` references resolve to files in `spec.assets`
- [ ] Bundle canonical JSON ≤ 1 MiB
- [ ] Digest matches canonical JSON
- [ ] No third-party IP in assets, names, or description
- [ ] Contrast ≥ 4.5:1 body / 3:1 large text in both modes
- [ ] Original art only (assets, name, description)

## Cross-references

- Format reference: `src/docs/skins-format.md`
- First-skin tutorial: `src/docs/skins-first-skin.md`
- Agents guide: `src/docs/skins-agents.md`
- Layers guide: `src/docs/skins-layers.md`
- ADR-0102: `src/docs/adr/0102-dashboard-skins-layers-marketplace.md`
- ADR-0018: `src/docs/adr/0018-dashboard-design-tokens.md`
- ADR-0015: `src/docs/adr/0015-csp-style-src-scope.md`
- ADR-0016: `src/docs/adr/0016-csp-script-src-scope.md`
- Token allowlist: `src/pkg/dashboard/theme/theme.go` (`TokenAllowList`)
- Sanitiser: `src/pkg/dashboard/theme/theme.go` (`SanitizeCSS`)
- Layout guard: `src/pkg/dashboard/static/tokens.css` (DASHBOARD_HIDE_DENYLIST)
- Skin engine: `src/pkg/dashboard/skin/compile.go`
- Validation: `src/pkg/dashboard/skin/validate.go`, `src/pkg/dashboard/skin/codes.go`
- Marketplace routes: `src/pkg/hub/marketplace*.go`, `src/pkg/dashboard/api_workflows_marketplace.go`
- Hub signing: `src/pkg/hub/heartbeat*.go` (pattern)