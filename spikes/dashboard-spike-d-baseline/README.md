# Dashboard Spike D — baseline: existing tokens, components and `static-src/`

Prototype and scorecard for [hivecommons/hive#29186](https://github.com/hivecommons/hive/issues/29186) (part of [#21298](https://github.com/hivecommons/hive/issues/21298)). This is the baseline the A and C scorecards are judged against: **no new dependency** — the slice is built from `tokens.css`, `components.css` and hand-rolled JavaScript in the `static-src/` idiom, assembled by the current Go generator, with the Part 1 phone shell (`data-ff="phone"` top bar + bottom bar).

> **Spike-only prototype:** self-contained under `spikes/dashboard-spike-d-baseline/`. It is not wired into the served dashboard, touches nothing under `src/`, and merges no spike behavior into release branches.

## What the slice is

The same slice as A and C: the Hive activity monitor plus one agent card with working (mocked) pause and resume, on the shared fixture, with no live API calls.

- Activity monitor: all 5 fixture rows, filter chips (`All` / `Your turn` / `With PRs` / `Issues`) and a density toggle, wired through `data-action="hamFilter"` / `hamDensitySet` like the production toolbar. PR `#16442` carries the decision row (`decision_needed`) with `decide:approve` / `gate:request-changes` / `decide:delegate` buttons — the production gate verbs from `tracker-human-gate.js`; answering one is a mocked state transition. `#16437` is the manual-merge row. Together they drive the top-bar **waiting on you** count (2 → 1 after a decision).
- Agent card: `scanner`, with a state dot, CLI/model/next-kick fields, and a pause/resume button using the production hook shape (`data-action="toggleAgent" data-agent="scanner" data-paused="…"` with `hv-btn btn-toggle running/paused`), patched in place on toggle the way `plan-agent-controls.js` does.
- Phone shell from Part 1: fixed top bar (hive name, waiting-on-you count, theme toggle, account button) and the four-destination bottom bar (Activity, Agents, Review, More) shown only under `<html data-ff="phone">`, detected by a trimmed copy of `form-factors.js` (`?ff=` override included). A detail sheet opens from `Inspect` / `Options…`.
- Review tab: the waiting-on-you rows with their decision actions inline.

## Fixture and commands

- **Shared fixture:** `fixtures/tracker-activity-density.json`, byte-identical to `src/pkg/dashboard/webstatic/testdata/tracker-activity-density.json` — the same shared revision spike A recorded (SHA-256 `820a2b2e43dec1b16bee204dce1222ef07a93986bbe5a7d526e352b955d0e513`, fixture clock `2026-11-03T17:01:36Z`). Copied at `2031117249` (`upstream/v6`). `scripts/measure.mjs` fails if either the file copy or the embedded copy in `js/spike-data.js` drifts.
- **Mocked state:** offline fixture only. Decisions, pause/resume, theme and navigation are local state transitions; nothing is fetched or sent.

```bash
cd spikes/dashboard-spike-d-baseline

# assemble + measure + CSP audit (pure Node, no dependencies, no build)
node scripts/measure.mjs

# same, but also run the real Go generator into a temp file and byte-compare
node scripts/measure.mjs --go

# regenerate the committed document with the current Go generator
cd ../../src && go run ./pkg/dashboard/webstatic/gen \
  -src ../spikes/dashboard-spike-d-baseline/static-src \
  -out ../spikes/dashboard-spike-d-baseline/index.html

# view it: open index.html directly (file:// works — the fixture is embedded),
# or serve the directory and open it at 390×844 wide
python3 -m http.server 8899
```

The committed `index.html` is the generator's output. The spike's CSS sources deliberately carry no `/* */` comments, so the generator's only rewrite (CSS comment stripping) is a no-op and plain concatenation is byte-identical — `measure.mjs` asserts this so the guarantee cannot silently rot.

## How it is built (the baseline claim)

Everything is the production mechanism, nothing new:

- `static-src/` with `manifest.txt`, `head.html`, per-area `css/` `js/` `html/` files and `glue/` script/style boundaries — the layout of `src/pkg/dashboard/static-src/`, assembled by the same generator (`webstatic.ConcatIndex`), not a copy of it.
- `tokens.css` and `components.css` are verbatim copies of `src/pkg/dashboard/static/` — the ADR-0018 token layer and the ratchet-enforced component layer, consumed through `var(--…)` and classes (`.hv-btn`, `.nav-chip`, `.badge-status`, `.chip-entity`) exactly as the dashboard consumes them.
- Rendering is the production idiom: row markup built in JS template strings and assigned with `innerHTML`, behaviour dispatched from one delegated `data-action` click handler (`tooltips-dialogs.js` pattern). The baseline keeps that idiom on purpose — what Part 1's approach costs is part of the measurement.
- The fixture is embedded as a `window.SPIKE_ACTIVITY_FIXTURE` assignment, the way `build-snapshot.mjs` inlines snapshot data into the production document, so the slice runs from `file://` with zero fetches.

## Scorecard

### 1. Phone use (390×844, light & dark)

- **Shell:** fixed top bar (🐝 hivecommons, `⏳ N waiting on you` count chip, 🌗 theme toggle, `@operator` account button) and bottom bar (Activity, Agents, Review, More), the RFC #22969 S-19 layout, keyed on `<html data-ff="phone">`. The count chip and account button are in the fixed bar, so they never scroll off-screen.
- **One-thumb targets:** every interactive control is ≥44px tall (`--spike-tap-target-touch`, mirrored from `base.css`): bottom-bar items, filter chips, decision buttons, the pause/resume button, sheet close.
- **Overflow containment:** `overflow-x: clip` on `html`/`body`, `min-width: 0` + `text-overflow: ellipsis` on every flex text, `overflow-wrap: anywhere` on titles and questions, wrapping badge rows. The layout has **zero `@media` queries** — everything is keyed on `data-ff` attributes, the direction the S-22 raw-`max-width` ratchet pushes toward.
- **Limitation (not measured in this container):** headless Chrome/Chromium is not installed here, so `src/scripts/dashboard-mobile-shots.mjs` screenshots and its automated `scroll-overflow` / `clipped-by-strip` probes at 390×844 in both themes still need a Chrome-enabled environment — the same open item as spike A's scorecard.

### 2. CSP

Measured by `scripts/measure.mjs` over every spike source (all counts are 0):

| Check | Measured count |
|---|---:|
| `eval(` | `0` |
| `new Function` | `0` |
| `insertRule` | `0` |
| `document.createElement("style")` | `0` |
| `style.cssText` | `0` |
| `setAttribute("style")` | `0` |
| `.style.<prop> =` | `0` |
| `style="…"` attributes in markup | `0` |

- The slice introduces **no** `unsafe-inline` or `unsafe-eval` requirement — nothing beyond what the dashboard already needs, and it needs less: no runtime style writes and no inline `style` attributes at all. The theme switch and form-factor detection flip attributes (`data-theme`, `data-ff`), not inline styles.
- **Path to `style-src-attr 'none'`:** for this slice it is already met; the blocker is the wider dashboard's ~1,331 remaining inline styles in JS template strings (ADR-0015/0018's standing burn-down), not the approach. A framework would have to match zero here to tie.
- The document carries 2 inline `<script>` blocks, which is the shape `webstatic.ApplyDocumentScriptSrcElem` already hashes into `script-src-elem` today.

### 3. Embedding (`//go:embed` and `webstatic`)

- **Byte stability:** assembly is deterministic concatenation — assemble-twice comparison is `true`, and the committed `index.html` equals the assembly (`measure.mjs` asserts both). `--go` byte-compares against the real generator's output.
- **Serving shape:** one generated document (`index.html`) plus two verbatim CSS files (`tokens.css`, `components.css`) — the same three-file shape the dashboard serves. `//go:embed` of the directory, startup gzip with strong ETags and `ApplyDocumentScriptSrcElem` script hashing apply unchanged; nothing about `webstatic` needs to move.
- **Hashes:** `index.html` sha256 `c776e4d83a33…`, `tokens.css` `833f098396ab…` (identical to production's), `components.css` `59fb43d9a480…` (identical to production's).

### 4. Weight and speed

| Artifact | Raw bytes | Gzip (`-9`) bytes |
|---|---:|---:|
| Spike D `index.html` (generated document) | 51,944 B | 12,570 B |
| `tokens.css` (verbatim production copy) | 14,052 B | 4,666 B |
| `components.css` (verbatim production copy) | 27,270 B | 5,609 B |
| **Spike D total (slice)** | **93,266 B (91.1 KiB)** | **22,845 B (22.3 KiB)** |
| Spike A total (slice, for comparison) | 571,652 B (558.3 KiB) | 143,772 B (140.4 KiB) |
| Current `src/pkg/dashboard/static/index.html` (full SPA) | 9,201,274 B (8.78 MiB) | 2,312,901 B (2,258.7 KiB) |

- The two CSS files are the *shared* token and component layers the whole dashboard already ships, so the marginal cost of the slice logic itself is the document: **12.3 KiB gzipped**, of which ~2.2 KiB is the embedded fixture data.
- **Limitation:** first render on a mid-range phone was not measured in this container (no device, no headless Chrome) — the same open item as spike A. What can be said structurally: no framework runtime, no compile/hydrate step; first render is one parse of a 51.9 KB document and three template-string renders.

### 5. Toolchain and migration

- **Toolchain required: Go, and nothing else, to change the slice.** The document is produced by the repo's own generator (`make dashboard-gen`'s `gen` command) — the same one command as the production dashboard. Node (22+) is needed only for the optional `measure.mjs` reporting script, and the repo already requires Node 22 in CI for mobile shots and `src/proxy/`. No `package.json`, no lockfile, no `npm install`, no Vite, no Tailwind CLI.
- **Custom CSS:** `static-src/css/spike.css` — 452 lines, 10,740 bytes, every value a token (`var(--…)`); the only raw values are layout constants mirrored from production `base.css` (44px touch target, 16px nav glyph, z-index 9400) and the 640px content cap. Zero `@media` breakpoints (all form-factor keyed). For comparison, spike A's custom CSS was 21 lines / 446 bytes on top of a 210.7 KB framework stylesheet.
- **Rendering code:** 705 lines of JS across 6 files (`form-factors` 99, `data` 89, `state` 150, `activity` 114, `agent-card` 59, `boot` 194) plus 67 lines of shell HTML — hand-rolled, imperative, `innerHTML`-rendered. This is the baseline's honest cost: A and C must beat 22.3 KiB gzipped and zero CSP findings while paying for their toolchain.
- **Migration impact on the existing repo: none.** The spike touches nothing under `src/`: the 105 Go markup tests, the 103 `*.test.js` harnesses and `dashboard/build-snapshot.mjs` that read `static/index.html` are untouched, because this is a separate document. Wiring the slice's look into the real dashboard is ordinary ADR-0018 work (edit `static-src/**`, run `make dashboard-gen`).
- **Coexistence (strangler pattern):** the slice keeps production ids (`#activity-monitor-section`, `#agents-section`, `#agent-card-scanner`) and `data-action` verbs (`toggleAgent`, `hamFilter`, `hamDensitySet`, `openItemDetail`, `decideItem`), so the same markup could be mounted inside the existing shell section by section with the delegated dispatcher unchanged.

### 6. Contributor experience

- **Adding a section (agent workflow):** write an `html/*.html` fragment, add it (and any `css/`/`js/` files) to `static-src/manifest.txt`, run the generator, commit both — the exact production loop, one file per area, no conflicts with other sections. Then run `node scripts/measure.mjs`, which fails on any `eval`, runtime style write, inline `style=` attribute, drifted fixture copy or stale artifact.
- **Catching phone regressions:** `src/scripts/dashboard-mobile-shots.mjs` against the built page at 390×844 in both themes (zero `scroll-overflow` / `past-viewport` / `clipped-by-strip` findings is the gate Part 1 sets for shell changes), plus the `measure.mjs` audit above. Because layout is `data-ff`-keyed rather than media-query-keyed, a desktop-only review cannot silently ship a phone layout change.

## Limitations

- No headless Chrome or physical phone in this container: mobile-shots probes and mid-range first-render timings remain to be run where Chrome exists (same open item as spike A).
- `More` is a section list, not the production slide-over drawer; the slice has no sidebar to draw.
- The scorecard compares the slice against the full dashboard's 8.78 MiB document — a 2-section slice against a 24-section SPA — so the per-section economics, not the totals, are the fair comparison.
