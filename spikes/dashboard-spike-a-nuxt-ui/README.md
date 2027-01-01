# Dashboard Spike A — Vue 3, Vite, and Nuxt UI v4 (`@nuxt/ui/vite`)

Prototype and scorecard for [hivecommons/hive#29187](https://github.com/hivecommons/hive/issues/29187) (part of [#21298](https://github.com/hivecommons/hive/issues/21298)).

> **Spike-only prototype:** Self-contained under `spikes/dashboard-spike-a-nuxt-ui/`. Do not merge into release branches.

## Fixture & Commands

- **Shared fixture:** `src/fixtures/tracker-activity-density.json` copied from `src/pkg/dashboard/webstatic/testdata/tracker-activity-density.json`
  - **Base commit:** `9f135061f5` (`upstream/v6`)
  - **Fixture SHA-256:** `820a2b2e43dec1b16bee204dce1222ef07a93986bbe5a7d526e352b955d0e513`
  - **Fixture clock:** `2026-11-03T17:01:36Z`
- **Mocked state:** Offline fixture only (`src/fixtures/activity-and-agent.js`). Includes PR `#16442` awaiting a maintainer decision (`"Should this admission-workflow change land?"`) with mocked decision actions, and one agent card (`scanner`) with mocked Pause / Resume state transitions. No live API calls are sent.

```bash
cd spikes/dashboard-spike-a-nuxt-ui
npm install
npm run build      # production build into dist/
npm run measure    # build-twice byte-stability, raw/gzip bytes, CSP & custom CSS audit
npm run dev        # local dev server
```

## Scorecard

### 1. Phone use (390×844, light & dark)

- **Shell & one-thumb reachability:** Fixed top bar (`🐝 hivecommons`, `Waiting: N` count badge, theme toggle, `@operator` account button) and fixed 4-destination bottom bar (`Activity`, `Agents`, `Review`, `More`). Every interactive button uses `min-h-11` (`44px`) for thumb-sized hit targets.
- **Activity detail sheet:** Implemented with Nuxt UI `UDrawer` (`reka-ui` + `vaul-vue`), opening from `Inspect` or `Options…` with linked PRs, CI/review badges, and decision buttons.
- **Overflow containment:** Uses `overflow-x: clip` on `html, body`, `min-w-0` + `truncate` on flex headers, and `max-w-2xl` container.
- **Limitation (not measured in this container):** Headless Chrome/Chromium is not installed in the build container, so `src/scripts/dashboard-mobile-shots.mjs` screenshots and automated `scroll-overflow` / `clipped-by-strip` probes at `390×844` (light and dark) still need to be run in a Chrome-enabled environment.

### 2. CSP

Audited on the production bundle (`dist/assets/app-WXa2gfdl.js` and `chunk-EbznldWb.js`):

| Check | Measured count | Impact |
|---|---:|---|
| `eval(` | `0` | Pass — no `unsafe-eval` |
| `new Function` | `0` | Pass — `vue/dist/vue.runtime.esm-bundler.js` alias forces precompiled templates |
| `insertRule` | `0` | Pass |
| `document.createElement("style")` | `3` | **Needs attention for `style-src-elem`** |
| `style.cssText` | `3` | **Blocks `style-src-attr 'none'`** |
| `setAttribute("style")` | `0` | Pass |
| `.style.<prop> =` | `19` | **Blocks `style-src-attr 'none'`** |

**Details on runtime style injection:**
1. `@nuxt/ui` injects `<style data-nuxt-ui-colors>` via `document.createElement("style")` at runtime to publish semantic CSS custom properties (`--ui-primary`, etc.) without a nonce.
2. `vaul-vue` (backing `UDrawer`) injects a `<style>` element and reads `meta[property=csp-nonce]` for its nonce. `webstatic` pre-gzips `index.html` once at startup with a strong ETag (no per-request nonces), so nonce-based `<style>` injection does not fit `webstatic`'s caching model.
3. `reka-ui` / Vue transition helpers use `.style.<prop> =` and `style.cssText` for drawer drag transforms and `v-show` / scroll-lock.

**Path to `style-src-attr 'none'`:**
- Today's `src/pkg/dashboard/server.go` already allows `style-src-elem 'self' 'unsafe-inline'` and `style-src-attr 'unsafe-inline'`, so Spike A introduces **no new** `unsafe-inline` or `unsafe-eval` requirements compared to today.
- However, reaching `style-src-attr 'none'` (ADR-0015's goal) with `UDrawer` (`vaul-vue`) would require replacing `vaul-vue`'s inline-transform drag sheet with a CSS-class-driven slideover/sheet and statically emitting `@nuxt/ui`'s color tokens into the compiled CSS instead of runtime `<style data-nuxt-ui-colors>`.

### 3. Embedding (`//go:embed` and `webstatic`)

- **Build-twice byte stability:** Verified via `npm run measure` across two clean `vite build` runs (`dist-check-1` vs `dist-check-2`): **100% byte-identical (`true`)** for all 4 emitted files:
  - `index.html`: `462 B` (`sha256: a13ecee0720d...`)
  - `assets/app-WXa2gfdl.js`: `332,765 B` (`sha256: 0978d1e50261...`)
  - `assets/chunk-EbznldWb.js`: `27,702 B` (`sha256: 368690cbfa6b...`)
  - `assets/style-BjutC5lQ.css`: `210,723 B` (`sha256: bb15e81aec4b...`)
- **`//go:embed` & `webstatic` integration:**
  - `vite build` emits content-hashed assets under `dist/assets/` and a `462 B` `dist/index.html` referencing them with `<script type="module" src="/assets/app-....js">`.
  - `webstatic.IndexDocument` can embed `dist/` via `//go:embed`, pre-gzip `index.html` at startup with a strong ETag, and serve `/assets/*` with immutable cache headers.
  - Because Vite emits external module scripts rather than inline `<script>` blocks, `webstatic.ScriptSrcElemSources` (`'self'`) covers them without needing per-script sha256 hashes (inline bootstrap scripts, if added later, are hashed automatically by `ApplyDocumentScriptSrcElem`).

### 4. Weight and speed

| Artifact | Raw bytes | Gzip (`-9`) bytes |
|---|---:|---:|
| Spike A `index.html` | 462 B | 322 B |
| Spike A `assets/style-BjutC5lQ.css` | 210,723 B | 27,159 B |
| Spike A `assets/app-WXa2gfdl.js` | 332,765 B | 108,021 B |
| Spike A `assets/chunk-EbznldWb.js` | 27,702 B | 8,270 B |
| **Spike A total (slice)** | **571,652 B (558.3 KiB)** | **143,772 B (140.4 KiB)** |
| Current `src/pkg/dashboard/static/index.html` (full SPA) | 9,158,205 B (8.73 MiB) | 2,302,469 B (2,248.5 KiB) |

- **Caveat:** Spike A is a 2-section slice (Activity Monitor + 1 Agent Card), whereas `static/index.html` is the full 24-section SPA. The ~140 KiB gzipped baseline includes Vue 3 runtime + Reka UI + Nuxt UI + Tailwind v4 CSS; additional sections would grow incrementally rather than linearly.
- **Limitation:** Mid-range phone first-render timing was not measured in this container (no physical device or headless Chrome available).

### 5. Toolchain and migration

- **Toolchain required:** Node `22+` (`v24.24.0` tested) and `npm` (`11.21.3` tested) to run `vite build` (`@nuxt/ui` `4.13.3`, `vue` `3.5.48`, `vite` `6.4.6`, `tailwindcss` `4.3.5`, `reka-ui` `2.11.0`).
- **Gotcha discovered:** `@nuxt/ui/vite` defaults to `router: true` and fails Rollup bundling on `Link.vue` (`"useRoute" is not exported by "__vite-optional-peer-dep:vue-router:@nuxt/ui"`) unless `router: false` is passed in `vite.config.js` or `vue-router` is installed.
- **Custom CSS:** **`src/style.css` is 21 lines (446 bytes)** — only `overflow-x: clip` and `env(safe-area-inset-*)` helpers beyond `@import "tailwindcss"; @import "@nuxt/ui";`.
- **Migration impact on existing repo:**
  - **105 Go markup tests** (`src/pkg/dashboard/*_test.go`) that parse `static/index.html` for IDs/classes would need either strangler-pattern mounting into existing shell IDs or gradual porting to component/browser tests.
  - **103 `*.test.js` harnesses** that `eval`/load functions from `static/index.html` would need to import ES modules directly.
  - **`dashboard/build-snapshot.mjs`** currently interpolates JSON into inline `<script>` variables in `static/index.html`; a Vue island can read `window._snap*` globals or a `<script type="application/json">` block, while a full Vite cut-over would require updating `build-snapshot.mjs` to inject data into the built `index.html`.
- **Coexistence (strangler pattern):** Components preserve `data-action` attributes (`toggleAgent`, `decideItem`, `openItemDetail`, `hamFilter`, `hamDensitySet`) and `#activity-monitor-section` / `#agent-card-*` IDs so a single section can be mounted into the existing dashboard shell alongside vanilla JS sections.

### 6. Contributor experience

- **Adding a section (agent workflow):**
  1. Create a `.vue` SFC under `src/components/` using Nuxt UI primitives (`UCard`, `UButton`, `UBadge`, `UDrawer`) and `min-h-11` on interactive controls.
  2. Wire it into `src/App.vue` (bottom tab or `More` drawer).
  3. Run `npm run build && npm run measure` to verify precompiled build, byte-stability, and zero new `eval`/inline-style regressions.
- **Catching phone regressions:**
  - Run `src/scripts/dashboard-mobile-shots.mjs` at `390×844` (light & dark) against the built output to assert zero `scroll-overflow` / `past-viewport` / `clipped-by-strip` findings.
  - Run `npm run measure` in CI to catch bundle weight jumps or `eval` / `new Function` regressions.
