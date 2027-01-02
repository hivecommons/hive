# Dashboard Spike C — Tailwind v4 standalone + daisyUI 5

Prototype and scorecard for [hivecommons/hive#29188](https://github.com/hivecommons/hive/issues/29188), part of [#21298](https://github.com/hivecommons/hive/issues/21298).

> **Spike-only prototype:** the directory is deliberately self-contained and is not wired into a release build. It supplies a scorecard for the framework decision; it is not an implementation proposal for merging.

## Fixture and commands

- **Shared fixture:** `fixtures/tracker-activity-density.json`, copied from `src/pkg/dashboard/webstatic/testdata/tracker-activity-density.json`.
- **Base fixture revision:** `f045ec7e0d` (`upstream/v6`).
- **Fixture SHA-256:** `820a2b2e43dec1b16bee204dce1222ef07a93986bbe5a7d526e352b955d0e513`.
- **Fixture clock:** `2026-11-03T17:01:36Z`.
- **Mocked state:** PR `#16442` can be approved through a fixture-only decision flow, and the `scanner` agent can be paused and resumed. The prototype sends no live action and makes no request outside the checked-in fixture.

```sh
cd spikes/dashboard-spike-c-tailwind-daisyui
./scripts/build.sh
python3 -m http.server 8123 -d dist
# open http://127.0.0.1:8123/

./scripts/measure.sh  # build twice, compare bytes, audit CSP and report weight
```

`build.sh` calls `install-tools.sh` and only requires `bash` (the scripts rely on `set -euo pipefail` and `BASH_SOURCE`, which are not POSIX), plus `curl`, `install`, and SHA-256 tooling (`sha256sum` or macOS `shasum -a 256`). It pins:

- Tailwind standalone CLI `v4.3.5`.
- daisyUI bundle `v5.8.3`.

The installer downloads the native Tailwind executable for the current Linux x64/arm64 or macOS x64/arm64 host and verifies its release SHA-256. It verifies daisyUI's checked-in expected digest too. **No Node.js or npm installation is required to build or run this spike.** The daisyUI JavaScript is a Tailwind plugin loaded by the standalone CLI's internal plugin runner:

```css
@plugin "../.tools/daisyui.mjs" {
  themes:
    light --default,
    dark --prefersdark;
}
```

## Scorecard

### 1. Phone use

The shell is designed for a `390×844` phone in both daisyUI themes:

- Sticky top bar keeps the account button and the live `Waiting: N` count visible.
- A fixed four-destination bottom bar provides `44px` or larger tap targets.
- Activity rows use `min-w-0`, truncation, wrapping badges, and responsive grids to avoid horizontal pressure.
- The pause/resume, filter, and density controls reuse the dashboard's existing `data-action` names (`toggleAgent`, `hamFilter`, `hamDensitySet`). The decision and navigation controls introduce new hooks (`decideItem`, `openItemDetail`, `switchPhoneTab`): the dashboard routes decisions through `data-ham-act` elements, so the spike keeps the `decide:*` vocabulary as `data-decision` values rather than as `data-action` names.
- The account menu and item details use native `<dialog>` elements; no framework portal or JavaScript theme stylesheet is needed.

**Not measured in this environment:** `src/scripts/dashboard-mobile-shots.mjs` requires Chrome/Chromium, which is not installed here, so its automated `390×844` overflow, clipped-strip, and one-thumb screenshot probes for light and dark remain to be run on a Chrome-enabled runner. First-render timing on a physical mid-range phone also remains unmeasured.

### 2. CSP

The emitted page uses external scripts and styles and declares:

```text
style-src 'self'; style-src-attr 'none'; style-src-elem 'self'
```

The measured vanilla JavaScript audit reports zero instances of `eval`, `new Function`, `insertRule`, runtime `<style>` creation, `style.cssText`, `setAttribute("style")`, or `.style.<prop> =` assignments. DaisyUI is CSS-only at page runtime and does not add JavaScript. No new `unsafe-inline` or `unsafe-eval` allowance is needed, and the `style-src-attr 'none'` path is already exercised in the prototype.

One known limit of meta-delivered CSP: `frame-ancestors` is a header-only directive per the CSP spec and is ignored in a `<meta>` policy, so it is inert when the page is served the way this README instructs. A production deployment would need to send it as a real header; carry that into the framework comparison.

### 3. Embedding and determinism

`./scripts/measure.sh` produced byte-identical results from two clean builds:

| File | Raw bytes | Gzip -9 bytes | SHA-256 prefix |
| --- | ---: | ---: | --- |
| `index.html` | 6,614 | 1,800 | `b6f7baf65e67` |
| `app.js` | 13,627 | 3,847 | `6dc988abb8c3` |
| `styles.css` | 61,256 | 10,346 | `b5af240cb548` |
| `fixtures/tracker-activity-density.json` | 7,612 | 2,035 | `820a2b2e43de` |
| **Total** | **89,109** | **18,028** | — |

For `//go:embed`, these four files can be embedded as a separate sub-filesystem. The `webstatic.IndexDocument` pattern precompresses `index.html` and stamps a strong ETag from its bytes, while `webstatic.FileServer` applies byte-derived ETags and revalidation to `styles.css`, `app.js`, and fixture assets. A production cut-over would additionally choose the mount prefix and immutable-filename or revalidation policy for generated CSS/JS; this spike does not change the current embed.

### 4. Weight and speed

The two-section slice is 18,028 gzip bytes. Tailwind plus daisyUI contributes 10,346 gzip bytes of generated CSS, so a future island must budget generated CSS separately from its markup. The current full `src/pkg/dashboard/static/index.html` is 2,306,475 gzip bytes on the measured base, but it is a 24-section single-file SPA, not a like-for-like slice.

The browser reports the local fixture-to-first-render duration in the status line, but the host is not a representative phone. Device-level first render is intentionally left unreported rather than presenting a development-machine timing as a mobile result.

### 5. Toolchain and migration

The source input is 32 lines / 491 bytes and contains:

- the Tailwind import and source boundaries;
- the daisyUI plugin declaration;
- `light` and `dark` theme selection;
- two safe-area helpers and two global guards.

This is less JavaScript build machinery than a Vite framework spike, but it introduces a 109 MB native CLI and a 360 KB JavaScript plugin bundle as checked-by-digest build inputs. Both are fetched outside Git. Node is optional for contributors; the existing dashboard's Node-only snapshot and test tooling remains unchanged while the spike stands beside it.

At the current base, replacing the generated dashboard wholesale could affect 156 Go test files that inspect `static/index.html` and 137 JavaScript harnesses that load or evaluate it. `dashboard/build-snapshot.mjs` also expects a self-contained inline document and injects fixture data into its main inline script, so a built island would need an explicit HTML marker or JSON data file contract.

A single section can coexist without that migration by retaining its existing section ID and `data-action` names inside the current page. The standalone compiler only scans the spike's `index.html` and `app.js`, so its CSS can be served beside the existing generated HTML. A gradual migration can replace one marked container while leaving the current shell, snapshot builder, and other harnesses intact.

### 6. Contributor experience

To add a section:

1. Add semantic section markup to `index.html` and preserve the relevant `data-action` hook.
2. Render or update it in `app.js` without assigning inline styles.
3. Run `./scripts/build.sh` to fetch/verify the pinned tools and compile the CSS.
4. Run `./scripts/measure.sh` to catch non-deterministic output, weight changes, and CSP regressions.
5. Run `src/scripts/dashboard-mobile-shots.mjs` on a Chrome-enabled checkout at `390×844` in both themes before comparing a phone layout.

Step 4's two-build byte comparison catches build drift and non-determinism exactly. Its CSP audit is a grep over `app.js` that counts style- and eval-sink patterns in both quote conventions — a source-level screen for regressions, not an enforcement of the served policy. The Chrome/mobile probes are the gate for visual phone regressions and remain an explicit limitation of this run, not a claim that the layout passed them.
