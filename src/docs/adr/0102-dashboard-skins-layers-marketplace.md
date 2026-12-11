# ADR-0102: Dashboard skins, experience layers and the skin marketplace

Status: Accepted — direction approved on
[hivecommons/hive#22969](https://github.com/hivecommons/hive/issues/22969);
design only, no phase has shipped yet.

The RFC calls this record "ADR-0030". It is numbered 0102 because it exists only
on `v6`, and v6-only ADRs use the reserved `0100`+ block so forward-merges from
`v5` never collide with them (see the [ADR process](README.md#process)). The
full design is in
[docs/rfc-22969-adaptive-experience-skins.md](../../../docs/rfc-22969-adaptive-experience-skins.md).

A **skin** is a versioned document that sets the look of a Hive surface: theme
tokens, fonts, density, chrome, section arrangement, widget options and chart
kinds, per device class. A **layer** decides which sections and controls show
at all. This is part 1 of the Adaptive Experience System (AES); later parts
(adaptive notifications, adaptive help) reuse the layer stack, the signal
collector and the capabilities document defined here.

## Context

About half of a skin system already exists on `v6`, but the pieces do not
connect:

- **Themes** (`src/pkg/dashboard/theme`): a `Theme` struct with tokens, light
  tokens, fonts, a background and sanitised custom CSS of at most 32 KiB,
  plus the embedded presets in `theme/themes/*.yaml`. The choice is hive-wide
  and owner-only (`dashboard.theme`), so viewers cannot pick their own look.
- **Tokens** ([ADR-0018](0018-dashboard-design-tokens.md)): a token layer in
  `static/tokens.css`, an allowlist, and a layout guard so themes "skin
  tokens, not structural chrome".
- **Layout** (`static-src/js/layout.js`): per-viewer section order, hidden and
  collapsed sections and named presets, all in `localStorage` with no link to a
  look.
- **Charts**: hand-written SVG string builders spread across several
  `static-src/js/*` files; no chart can change type.
- **Form factors**: about 25 distinct `max-width` breakpoints; a TV view exists
  only for the Activity Monitor.
- **Hub**: `src/pkg/hub/assets/dashboard.html` links `/tokens.css` but ignores
  themes and uses its own `--hub-dashboard-*` names.
- **Marketplace precedent**: the workflow marketplace (`src/pkg/hub/marketplace*.go`)
  already stores immutable `name@version` bundles on the hub and lets spokes
  publish over the heartbeat bearer.
- **Onboarding**: the welcome checklist runs its checks in the browser
  (`static-src/js/welcome.js`), and a first-time user at ACMM L1 sees the same
  dashboard as an L6 operator.

Making a look today means editing YAML or CSS, there is nowhere to share one,
and nothing adapts what a new user sees to where their hive is.

## Decision

### 1. Presentation is a stack of four layers, and no layer changes permissions

| Order | Layer | Decides | Chosen by |
| --- | --- | --- | --- |
| 1 | Gate | Whether the full dashboard shows at all | Server-side setup state; owner policy |
| 2 | Experience | Sections, widgets, controls, settings tabs, help cards | Hive ACMM level (L1–L6) × viewer tier (beginner, intermediate, advanced) |
| 3 | Look skin | Colours, type, feel, chrome, arrangement, chart kinds | Viewer pick, else hive default |
| 4 | Viewer tweaks | Drag, hide, collapse | The viewer |

Layers change visibility and presentation only. Permissions stay where they
are ([ADR-0003](0003-acmm-autonomy-levels.md) and the role checks on each API).
An **always-visible set** cannot be hidden by any layer or skin: items waiting
on this viewer (decision dialogs, needs-human rows, approvals), security and
auth banners, root notices, upgrade and restart prompts, sign-out, help, the
layer switcher and safe mode (`?skin=off`). A test renders every built-in layer
against a fixture with one item of each kind and fails if any is hidden.

The getting-started gate is a **presentation gate**: agents, the CLI,
`hivectl` and the API keep working while it is up. Owners can bypass it once
(`?onboarding=skip`, audited) or turn it off.

### 2. A skin is a superset of today's `Theme`

A skin is one YAML (authoring) or canonical JSON (wire) document with
`apiVersion: skins.hivecommons.dev/v1` and `kind: Skin` or `kind: SkinLayer`.
`spec.theme` is exactly today's `Theme`, so every existing preset is already a
valid skin and compiles to byte-identical CSS. The rest of `spec` adds `feel`
(density, corners, shadows, motion, type scale, all mapped to tokens),
`chrome`, per-surface and per-form-factor `layouts`, `charts` and inline
`assets`.

- Ids are `<github-login>/<slug>`; `hive/`, `me/` and `local/` are reserved.
  A published id and version are immutable: the same pair with different bytes
  is refused.
- Go structs in a new `src/pkg/dashboard/skin` package are the source of truth.
  `go generate` writes `skin.schema.json` and CI fails on drift. Browsers and
  hivecommons/docs may validate with the schema, but spoke and hub always
  re-validate in Go.
- Every validation result carries a code, one plain sentence and a suggested
  fix, so people who do not write code can act on it.
- Limits: `custom_css` 32 KiB and assets of at most 256 KiB, reusing today's
  `MaxCustomCSSBytes` and `MaxBackgroundBytes`; new caps of 16 assets per
  skin, a 1 MiB bundle and a selector depth of 4.

### 3. One engine, same-origin CSS, no skin JavaScript

`skin.Compile(skin, surface, formFactor, mode)` produces CSS plus layout JSON
and calls the existing theme code for `spec.theme`. The browser loads the
result as a same-origin stylesheet (`/api/skin.css`) through
`<link id="hive-skin-css">`, which `style-src-elem 'self'` already allows
([ADR-0015](0015-csp-style-src-scope.md)). Skins carry no JavaScript and no
markup, so `script-src` is unchanged ([ADR-0016](0016-csp-script-src-scope.md)).
The hub (`HIVE_MODE=hub`, [ADR-0014](0014-hub-spoke.md)) uses the same engine
through a shared `src/pkg/webassets/skin` package.

`/api/theme.css`, `/api/config/dashboard/theme`, `dashboard.theme` and
`?style=` stay as aliases and the escape hatch; nothing is removed.

### 4. Skins extend the token contract and the ratchets

New tokens (`--chart-1`…`--chart-8`, `--chart-grid`, `--chart-axis`,
`--density-scale`, `--nav-w-rail`, `--bottom-bar-h`, `--tv-safe-inset` and the
others listed in the design) join `tokens.css` and the allowlist under
ADR-0018's rules. Charts move behind one `hiveChart(kind, data, opts)` helper
one family at a time, under a ratchet that only lets the count of hand-written
SVG builders fall. Raw `max-width` breakpoints and controls without a
`data-ux-tier` tag get the same kind of ratchet. Form factors are five named
classes (`phone`, `tablet`, `desktop`, `wide`, `tv`) set as `<html data-ff>`.

### 5. The hub is the system of record; hivecommons/docs is the storefront

Published bundles, ratings, votes, installs and channels live on the hub,
extending the workflow marketplace store. The storefront is built in
hivecommons/docs at `docs.hivecommons.dev/skins`; the hub links and redirects
there. The hub signs bundles and its index with Ed25519 and spokes verify
before installing, following the heartbeat signing pattern. Skin updates reach
firewalled spokes through a `skin_updates` heartbeat callback, so no inbound
connection is needed. Channels (`edge`, `candidate`, `stable`) mirror
[release channels](../release-channels.md).

### 6. Security controls are part of the format, not an add-on

- Marketplace and imported skins may use `url()` only with `data:` or
  `asset:`; `@import`, remote `@font-face` and `image-set()` are removed by the
  sanitiser.
- A protected-selector list extends the layout guard: rules on the
  always-visible set, dialogs, banners, auth and approval controls that set
  `display`, `visibility`, `opacity`, `clip`, `transform`, `position`,
  `z-index`, `content` or `pointer-events` are dropped. Destructive buttons
  keep `--status-error` and their labels.
- Body text must reach 4.5:1 and large text 3:1 in both modes or publishing is
  refused.
- Kiosk, public display links and `/activity/public` accept only built-in or
  featured skins.
- Skin Coach usage signals are counts only, stay on the spoke and are never
  sent to the hub.

### 7. Original art only

Built-in and featured skins use no third-party logos, characters, screenshots,
fonts, music, sound effects or names, as `theme/themes/README.md` already
requires for themes. Curation rejects submissions that do.

### Decisions on the RFC's open questions

The owner adopted the recommended answer to each:

1. Storefront at `docs.hivecommons.dev/skins`.
2. Bundles live in the hub store.
3. Viewer picks in `localStorage` first; hub-account roaming in phase 7.
4. Default licence CC-BY-4.0.
5. The gate is presentation-only with an audited owner bypass.
6. Skin Coach signals are on by default and local to the spoke.
7. Existing franchise-named built-ins stay built-in and are kept out of
   marketplace listings.
8. Fonts come from a curated set shipped in the binary.
9. Sounds: a curated, licensed pack may follow later; no uploaded sounds.
10. 280-character text reviews ship at launch, with reports.

## Consequences

- **Easier:** viewers choose their own look without owner rights; a look can
  carry an arrangement, chart kinds and per-device layouts; people share and
  remix looks; new users see only setup, then a view sized to their hive's
  ACMM level.
- **Compatible:** every current theme keeps working unchanged, and the first
  implementation phase must show zero visual diff (gate G1) across all
  built-ins, reference sizes and both modes before anything visible ships.
- **Harder:** the dashboard gains a compile step, a schema with a drift check,
  a widget registry mirrored in Go, and three new ratchets that every
  dashboard change must respect.
- **Riskier, and gated:** third-party CSS is a new input. Public publishing
  does not open until a security review of the sanitiser, protected selectors,
  signing and abuse limits passes (gate G2). Launch skins need accessibility
  and screenshot sign-off (gate G3).
- **Out of scope:** skins that add data, actions or permissions; any skin
  JavaScript; server-side enforcement of the gate; uploaded fonts or sounds;
  paid skins; CLI, TUI, smartwatch and car surfaces.
