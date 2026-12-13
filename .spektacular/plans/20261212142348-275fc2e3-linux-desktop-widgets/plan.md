---
created_date: "2026-12-12"
document_status: final
closed_date: "2026-12-12"
---

# Plan: 20261212142348-275fc2e3-linux-desktop-widgets

<!-- Metadata -->
<!-- Created: 2026-12-12T14:59:53Z -->
<!-- Commit: 17cb5402e (origin/v6; refreshed 2026-12-13 for #23633 and #23630, first planned at a41ad3678) -->
<!-- Branch: v6 (planned from session branch hive-session/f17c2958728e) -->
<!-- Repository: hivecommons/hive -->

## Overview

Port all seven Hive desktop widgets (hive status, activity, activity detail, contributors, cost, customers, governor) from macOS Übersicht to KDE Plasma 6 and GNOME Shell 45+, released together on v6. Owners export a widget from the dashboard and install it by pasting one command; each Linux widget gets its own named, revocable read-only key, so Linux widgets never disconnect — or get disconnected by — any other widget. macOS and iPhone widgets, their dialog, export and shared key are left completely untouched.

## Conventions

The Spektacular knowledge store has no always-applied conventions. The binding conventions below come from the repo's own scoped knowledge entries (`src/docs/knowledge/` on v6), whose `scope.paths` cover `src/pkg/dashboard/**`, `src/docs/**` and `changelog.d/**`:

- **CI is the verdict; never run the suite locally** (`ci-is-the-verdict`, `agent-pane-test-suite-hazard`). `pkg/dashboard` tests manage real processes and can kill an agent's own session, so every task is verified by pushing and reading the PR's CI checks. The only local check is Go formatting of changed files.
- **Changelog fragment rules** (`changelog-fragment-exemptions`). Each PR that changes user-visible `src/` code adds one `changelog.d/<added|changed>-<slug>.md` fragment at the repo root with a single `- ` bullet. `dashboard/` and `src/docs/` changes are exempt but may carry one.
- **Docs citation guard** (`docs-citation-guard`). New routes are appended after `api.go:743` so existing `api.go:<line>` citations don't drift. New api-reference rows cite the new lines, and drift is fixed only with the citation guard's own fix mode, and only when CI reports it.
- **No forced browser downloads and no native dialogs in the served UI** (enforced by `no_native_dialogs_test.go:13-42`). The Linux export uses copyable install commands and `hiveExportViewer`, and the revoke confirmation uses `hiveConfirm`, not `confirm()`.
- **Generated `static/index.html`** (`webstatic/indexgen.go`, `TestIndexHTMLIsGenerated`). UI edits go in `static-src/` and are followed by regenerating the page, committing both.
- **OpenAPI route parity** (`openapi_route_parity_test.go:352`). Every new route and method is added to `dashboard/openapi.json`, and the skin `target` enum is extended.

## Architecture & Design Decisions

All work lands in the single registered repo, `hive`, on branch `v6`. The solution has three layers, and it leaves every macOS/iPhone code path byte-for-byte as it is.

**1. Linux widget keys: a second key store beside the legacy one.**
- A new `src/pkg/dashboard/widget_keys.go` holds named, hash-only records in `/data/widget-keys.json`. It follows the multi-record pattern of `companion_token.go:43-158`: one mutex, a tmp-file-then-rename write at mode 0600, `secureCompare` over the records, and a throttled `lastUsedAt`.
- Each record carries an id, a name, a target (`kde`/`gnome`), the widget, the hash, a created time, a creator, and a last-used time. The store is capped at 20 records.
- Keys use their own `hwk_` prefix, so a presented key is checked against exactly one store. They travel in the same `X-Hive-Widget-Token` header (spec constraint).
- `authenticate` gains one sibling line right after the legacy check at `server.go:2883`. It admits a Linux key only on the existing `widgetReadPaths`, for GET/HEAD only, as a read-role identity. That is the same gate as `widgetTokenAuthenticates` (`widget_token.go:201-209`).
- `widget_token.go`, `/data/widget-token.json`, the `/api/widget/token` handlers and `feedback.js` are not edited. `api_widget_export_test.go:114` (`RotatesTheToken`) keeps passing unchanged as the proof.
- Owners list keys with `GET /api/widget/keys` and revoke one with `DELETE /api/widget/keys/{id}`. Both are owner-only and appended after `api.go:743`, so the api-reference citations stay put. Neither goes on the hub allowlist: they need a browser session, like `/api/widget/token`.

**2. Skin and export gain Linux targets.**
- `handleWidgetSkin` accepts `target=kde|gnome` and returns the same payload with `target` echoed.
- `handleWidgetExport` branches on `target` only. With no target, or `ubersicht`, it runs today's code path untouched. `kde`/`gnome` dispatch to a new `api_widget_linux_export.go`, which does the following:
  1. Validates `widgets=`, `skin=`, `name=` and `format=` **before** creating anything. This fixes, for Linux only, the legacy quirk of minting before validating (`api_widget_export.go:63-77`).
  2. Mints one named Linux key per selected widget, so a single widget can be revoked on its own.
  3. Renders each package from the embedded sources.
  4. Returns, per widget: the key's name and id, its files as text (for the copy viewer), and a self-contained **install command**.
- The install command is a self-contained shell one-liner. It decodes the archive embedded in it to a temporary file and hands that file to the desktop's own install tool: the Plasma package tool (upgrading if the widget is already installed), or the GNOME extensions tool (install, then enable). The owner pastes one line, and the dashboard never triggers a browser download. That satisfies the no-download policy enforced by `TestNoForcedBrowserDownloadsRatchet` (`no_native_dialogs_test.go:30-42`, now a spec constraint).
- `format=zip` with exactly one widget returns the archive itself (`application/zip`, `Content-Disposition: attachment`), modelled on `api_review_evidence.go:240-306`, for API/CLI callers.
- Hub: no change. Linux widgets poll only paths already in `publicExactPaths` (`hub/saas_auth.go:975-982`).

**3. Widget sources: authoring tree, embedded copy, and one shared logic core.**
- Authoring copies live in `dashboard/linux/`:
  - `shared/hive-widget-core.js`: pure functions for palette resolution, per-panel response parsing and formatting (sparkline points, `usd`, `ageWord`, governor status, tier and level colours), plus the offline rule.
  - `plasma/<widget>/`: `metadata.json` and `contents/ui/main.qml` for each of the 7 widgets.
  - `gnome/<widget>/`: `metadata.json`, `extension.js` and `stylesheet.css`.
- A new `src/pkg/dashboard/linuxwidget/` package embeds a byte-identical copy (`//go:embed all:assets`), with a drift test that walks both trees. This is the same contract `ubersichtwidget/drift_test.go:14-26` keeps.
- **Configuration is never regex-patched into source.** The renderer generates one small config file per package (`contents/code/config.js` for KDE, `config.js` for GNOME), holding the hive URL, the key, the skin mode and the refresh interval as JSON-escaped literals. The QML and GJS sources stay constant, so the drift test is a plain byte compare.
- The shared core is written once as plain script defining a single `HiveWidgetCore` object. The renderer adds the dialect wrapper when it writes the package: `.pragma library` for QML, a trailing `export default HiveWidgetCore;` for GJS ESM. Node's `vm` loads the raw file in tests, as `ubersicht_widget.test.js:12-35` does today.
- **Readouts track the macOS widgets as of #23633 and #23630.** The cost and governor panels now carry a `usage` row of up to 4 provider "% left" readings, which macOS draws as small horseshoe gauges. The governor and activity-detail panels carry `backlogIssues`/`backlogPRs`; the widgets show "BP issues/PRs" and fall back to the single backlog number when an older hive omits them. Activity detail counts rows the way the Activity Monitor does, so the Linux widget reads the server's counts and never recounts items. The Linux widgets show all of these.
- **Error state.** Like the macOS widgets since #23633, a Linux widget tells an unreachable hive apart from a refused key, and shows the HTTP status. On a refused key (401/403) it says to re-export the widget from the dashboard's Linux widgets dialog, which creates a new key. It never tells the owner to edit a file. Linux packages are always exported already configured, so there is no "connect this widget" card.
- **Linux hive-status** reads only `/api/widget/summary` (agent states) and `/api/widget/governor` (mode, queue, next kick, budget). That was the user's decision 1a: the macOS widget's `/api/status` data (`hive-status.widget.jsx:60`) is not available to a key.
- Refresh intervals copy each macOS widget's `REFRESH_MS`, and the skin is re-fetched every 600 s (`SKIN_REFRESH_S`). Both are held in memory, so the macOS-only `stat -f` `/tmp` cache isn't needed.

**GNOME presentation.**
- GNOME has no public desktop-widget surface, so each GNOME widget is a top-bar indicator (`PanelMenu.Button`). The bar shows a compact status: a coloured dot plus one key number (for example spend for cost, the mode for governor). The full widget card renders in its dropdown.
- This uses only public Shell API that is stable across 45+. A desktop-background overlay would depend on private `Main.layoutManager` internals that break between Shell releases.
- KDE widgets are normal desktop/panel plasmoids, with the full card as the full representation and the compact status as the compact representation.

**Dashboard UI.**
- A new avatar-menu item, "⬇ Linux widgets", is placed after `topbar.html:105`. It opens an in-app dialog:
  - desktop choice, widget checkboxes, follow/pin skin, and an optional key name;
  - a "Create keys + commands" action that shows each widget's install command with a Copy button, through `hiveExportViewer`/`hiveExportCopy`;
  - the Linux key list (name, target, created, last used) with a Revoke button per key, and a note that the macOS/iPhone key is managed separately.
- `static/index.html` is regenerated from `static-src`; `TestIndexHTMLIsGenerated` checks it.

![The new "Linux desktop widgets" dialog: desktop and widget choice, skin mode, key name, the per-widget install commands, and the Linux key list with revoke](images/linux-widget-export-dialog.svg)

**CI without a desktop.**
- Go tests in `linuxwidget/`:
  - the drift check;
  - the package layout per target, and that `metadata.json` parses and has the required keys (`KPlugin.Id`/`X-Plasma-API-Minimum-Version` for KDE; `uuid`/`shell-version` with ≥45 for GNOME);
  - the generated config;
  - that every install command decodes to a valid archive with the expected layout;
  - a static scan: every URL path in the QML/GJS sources is in `widgetReadPaths`, and the key is only ever sent in `X-Hive-Widget-Token`.
- A Go-driven node test (`linux_widget_core.test.js`, top level of `src/pkg/dashboard` so the `v2-ci.yml:979` glob also runs it) feeds the core every built-in skin and recorded panel payloads from the real handlers. This follows the `ubersicht_widget_node_test.go` pattern. Node 22 is present in the dashboard test jobs (`v2-tests.yml:685,1785`).

**Delivery order.** The user asked for foundation, then KDE, then GNOME, each concern in its own PR:
1. Linux keys plus the auth hook and the key endpoints.
2. The Linux skin target and the export branch, the `linuxwidget` package skeleton and the shared core with its node test.
3. The 7 KDE plasmoids.
4. The 7 GNOME extensions.
5. The dashboard dialog and the docs.

Every macOS-path file stays unedited apart from the `target` branch at the top of `handleWidgetExport` and the target check in `handleWidgetSkin`.

**Why this beats the alternatives.**
- Per-target regex-patched packages cloned from `ubersichtwidget` would duplicate the pinned header contract 14 times.
- A shared key store with the legacy token would break the user's "do not affect other platforms" decision.
- A browser download would break an enforced project policy.

See `research.md#alternatives-considered-and-rejected` for the evidence.

## Component Breakdown

![Install flow: owner, dashboard dialog, hive Linux export (validate, then mint keys and render), pasted install command, desktop install tool, widget polling with the offline fallback](images/linux-widget-install-flow.svg)

- **Linux widget key store (new).** Owns the named, hash-only Linux keys and the 20-key cap: create, list, revoke, validate, and throttled last-use bookkeeping. It is independent of the legacy widget token store, which it never reads or writes. Used by the export (create), the key endpoints (list and revoke) and the request authenticator (validate).
- **Request authenticator (changed, one hook).** Gains a check placed after the legacy widget-token check. A valid Linux key is admitted only on the existing read-only widget paths, for read methods only, as a read-role identity. The legacy check and every other credential path are unchanged.
- **Linux key endpoints (new).** Owner-only list and revoke for Linux keys. They return names, targets, widgets and times, never key values. They sit behind the hosted hub's normal session gate.
- **Widget skin endpoint (changed).** Accepts `kde` and `gnome` targets alongside `ubersicht` and returns the same resolved palette, fonts and feel metrics. Unknown targets are still refused. With no target it behaves as before.
- **Widget export endpoint (changed, dispatch only).** With no target, or `ubersicht`, it runs the existing macOS export unchanged. Linux targets are handed to the Linux exporter.
- **Linux exporter (new).** Validates the request first, then creates one named Linux key per selected widget and asks the package renderer for each package. It returns, per widget, the key's name, the files as text and an install command, or a single archive when an archive is requested. It audits each creation.
- **Linux widget package renderer (new).** Owns the embedded copy of the Linux widget sources. It assembles each widget's package for a target: the widget's own files, the shared logic core wrapped for that desktop's script dialect, and a generated configuration file holding the hive address, the key, the skin mode and the refresh interval. It also builds the archive and the self-contained install command. Its drift test keeps the embedded copy identical to the authoring copy.
- **Shared widget logic core (new).** Pure, desktop-independent JavaScript: palette resolution with an offline fallback and light/dark selection, per-panel response parsing, formatting helpers, and the "online" rule for each panel. Used by all 14 Linux widgets and exercised directly by node tests.
- **KDE Plasma widgets (new, 7).** One plasmoid per widget (hive status, activity, activity detail, contributors, cost, customers, governor). Each one polls its widget endpoint with the key at the macOS widget's cadence, refreshes the skin every 10 minutes, follows Plasma's light/dark colour scheme, and renders a compact representation (status dot and headline number) and a full card. Display logic comes from the shared core.
- **GNOME Shell widgets (new, 7).** One extension per widget. Each is a top-bar indicator with a compact status, and the full card is in its dropdown. Polling, skin, light/dark (from the desktop interface colour scheme) and display logic match the KDE widgets through the shared core.
- **Dashboard "Linux widgets" dialog (new).** The avatar-menu entry and in-app dialog: pick a desktop, widgets, skin mode and key name; show and copy each install command; list and revoke Linux keys. It uses the existing in-app viewer, copy, confirm and toast helpers, with no browser downloads and no native dialogs. The existing "⬇ Widget" (macOS) and iPhone entries are untouched.
- **API description and docs (changed/new).** The OpenAPI description gains the new targets, parameters and key routes. The API reference gains rows for the new routes. A new Linux desktop widgets guide is linked from the documentation map and the dashboard docs.

## Data Structures & Interfaces

**Linux widget key record and store file.** The persisted form of the Linux keys, separate from the legacy single-token record (which is unchanged). The plaintext is never stored.

```
LinuxWidgetKeyFile { keys: map[id] LinuxWidgetKey }          // one JSON file, mode 0600
LinuxWidgetKey {
  id, name, target ("kde"|"gnome"), widget (one of the 7 ids),
  hash (sha256 of "hwk_…" plaintext), createdAt, createdBy, lastUsedAt?
}
```

**Linux key API (owner-only).** List and revoke. Key values never appear.

```
GET    /api/widget/keys        -> { ok, max: 20, keys: [ { id, name, target, widget, createdAt, createdBy, lastUsedAt? } ] }
DELETE /api/widget/keys/{id}   -> { ok, revoked: bool }
```

**Widget skin target.** The existing response shape is unchanged. Only `target` widens.

```
GET /api/widget/skin?target=ubersicht|kde|gnome[&skin=…][&panels=…]
  -> { target, skin, digest?, dark{10 slots}, light{10 slots}, fonts{ui,mono}, radius, density, panels, charts }
```

**Linux export.** A new shape, used only when `target` is `kde` or `gnome`. The macOS export response is unchanged.

```
GET /api/widget/export?target=kde|gnome&widgets=a,b|all[&skin=<ref>|follow][&name=<label>][&format=zip]
  JSON -> { ok, target, hiveUrl, skin,
            widgets: [ { widget, keyId, keyName, token, packageName,
                         files: [ { name, contents } ], installCommand } ],
            keysUsed, keysMax }
  format=zip (exactly one widget) -> application/zip attachment "<packageName>.<plasmoid|zip>"
  errors: 400 bad target/widgets/skin/format, 404 unknown skin, 409 key cap reached (no keys created)
```

**Package render contract (Go, internal to the dashboard).** This is the boundary between the exporter and the renderer.

```
linuxwidget.Render(Config{ Target, Widget, HiveURL, Key, SkinMode, RefreshMs }) -> Package{ Name, Files[] }
linuxwidget.Archive(Package) -> []byte (zip)          linuxwidget.InstallCommand(Target, Package, zip) -> string
linuxwidget.Widgets() -> ordered widget ids + default refresh per widget (mirrors macOS REFRESH_MS)
```

**Generated per-package configuration file.** This is the only per-export content inside a package. Values are JSON-escaped literals. Its dialect follows the target: a QML JS library for KDE, an ES module for GNOME.

```
HIVE_URL, WIDGET_KEY, SKIN_MODE ("follow" | "<owner>/<slug>[@ver]"), REFRESH_MS, WIDGET_ID
```

**Shared widget logic core (JS).** The pure-function contract that every Linux widget and the node tests use.

```
HiveWidgetCore.palette(skinSpec|null, preferDark: bool) -> Palette{ background, surface, text, muted, border, ok, warn, error, info, accent, radius, font, fontSize }
HiveWidgetCore.parse.<widget>(json|null) -> ViewModel{ online: bool, ...display fields }   // one per widget id
HiveWidgetCore.fmt.{ usd, ageWord, time, sparkPoints, sparkPointsMinMax }
```

**Package layouts.** These are the on-disk contracts each desktop's install tool expects.

```
KDE   hive-<widget>/metadata.json (KPlugin.Id=org.hivecommons.hive.<widget>, X-Plasma-API-Minimum-Version "6.0")
                   contents/ui/main.qml   contents/code/{hive-widget-core.js, config.js}
GNOME hive-<widget>@hivecommons.org/metadata.json (uuid, name, shell-version ["45","46","47","48"])
                   extension.js  stylesheet.css  hive-widget-core.js  config.js
```

## Implementation Detail

**Patterns followed rather than invented.**
- The Linux key store copies the per-user companion-token store's shape: one JSON file of hash records, one mutex, an atomic tmp-file-then-rename write, constant-time compare, and a throttled last-use write that re-checks under the lock, so a revoked key is never brought back. Its new parts are the cap and the list metadata.
- The embedded widget package copies the macOS widget's "authoring copy in the repo, embedded copy in the binary, byte-compare drift test" contract. Because the Linux renderer never edits source text, the drift test is a plain tree compare. No header contract is pinned.
- The archive response copies the review-evidence zip endpoint.
- The node test copies the Go-driven palette test. Go builds the inputs from the real handlers (every built-in skin plus recorded panel payloads), writes them to a temp file, and runs `node --test` with the path in an environment variable. It skips when node is absent, and CI has node.

**New pattern: one source, two script dialects.** The shared logic core is plain script with no module syntax, defining a single object. The renderer adds a one-line dialect header or footer per target: QML library pragma for KDE, ES-module default export for GNOME. Developers edit one file, and tests load the same file unwrapped. A comment at the top of the core states the rule: no `import`/`export`, no DOM, no desktop APIs.

**New pattern: generated config file instead of patched source.** Each package gets a tiny generated configuration file. The widget's QML or GJS reads its constants from it, so the hand-written sources are identical in every export, and a reviewer can see at a glance that a package's only per-hive content is that one file. The same rule applies to the install command: it is built only from the archive bytes and fixed tool invocations, and every value is shell-quoted.

**Code-shape changes to existing files are deliberately tiny.**
- The skin handler's target check widens from one value to three.
- The export handler gains an early branch on target that hands Linux requests to the new exporter. The existing macOS body below it is not re-indented or reordered.
- The authenticator gains one sibling line after the legacy widget-token check.
- Route registration gains the key routes at the end of the existing "registered last" block.

These files are already over their size-ratchet baselines, so all new logic lives in new files: the key store, the key endpoints, the Linux exporter and the renderer package.

**Widget source layout.**
- Each desktop gets one directory per widget, named after the macOS widget, so a reader can line up `cost` on macOS, KDE and GNOME directly.
- Each widget's QML or GJS file holds only polling, layout and binding. All decisions about what to show (online or offline, colours, formatted numbers, status words) come from the core's per-widget parse function.
- The polling loop is the same in every widget:
  1. Fetch the panel endpoint with the key header.
  2. Refresh the skin if 10 minutes have passed.
  3. Parse.
  4. Render.
  5. On any failure, keep the plain palette and show "no data".
- Light/dark comes from the desktop: Plasma's colour scheme on KDE, the interface colour-scheme setting on GNOME. It is passed to the core as a boolean.

**Dashboard UI.** The new dialog is built from the existing in-app helpers: viewer, copy, confirm and toast. It gets its own section in a new UI source file, registered in the UI manifest, and the generated page is regenerated. The macOS export and iPhone entries keep their own code.

## Dependencies

- **Design documents this plan was built on: none.** The spec references no design documents.
- **Upstream specs / prior plans:** none. This is the only spec in the store, and no other plan has to land first. It builds on the already-shipped RFC #22969 S-51 widget surface (skin and export endpoints, focused panel endpoints) on `v6`, with no changes to that work.
- **Dashboard widget panel and summary endpoints** (existing, unchanged). These are the data source for all 14 Linux widgets. Linux hive status uses summary plus governor only.
- **Dashboard skin resolution and theme tokens** (existing, unchanged). They supply the palette, fonts, radius and density for the new targets through the same helpers the macOS target uses.
- **Legacy widget token and its handlers** (existing, must not change). The new auth hook runs after it. Its tests (including "rotates the token" on macOS export) are the guard that it stayed untouched.
- **Companion token store** (existing, unchanged). The pattern reference for the Linux key store. Nothing is imported from it.
- **Shared dashboard helpers** (existing, unchanged): random hex and sha256 helpers, constant-time compare, owner-role check, audit-from-request, JSON response, error and body helpers, and the hive-URL derivation.
- **Go standard library** `archive/zip`, `encoding/base64`, `embed`, `encoding/json`. No new third-party Go modules.
- **In-app UI helpers** (existing, unchanged): export viewer, copy, confirm, toast, and the UI manifest and generator.
- **Hosted hub auth allowlist** (existing, no change needed). Linux widgets only poll paths already waved through. The new key routes deliberately stay behind the session gate.
- **Desktop toolchains on the user's machine** (external, not in CI): KDE Plasma 6 (`kpackagetool6`, QML `XMLHttpRequest`, Plasma 6 applet API) and GNOME Shell 45+ (`gnome-extensions`, GJS ESM, `Soup` 3, `PanelMenu`). They are exercised only by the manual pre-release render check.
- **CI runtime:** Node 22 in the dashboard Go test jobs (already present), for the Go-driven core test. The full Go suite is triggered for changes outside `src/` (already the case), so drift tests run on widget-only PRs.
- **POSIX shell tools on the user's machine:** `printf`, `base64 -d`, `mktemp`. These are used by the install command and are standard on every supported Linux desktop.

## Testing Approach

**Verdict comes from CI.** All automated tests run in CI. Per the repo's rule, nobody runs the dashboard test suite locally or from an agent pane; the only local check is formatting. New tests slot into the existing dashboard Go test package, its subpackages, and the Go-driven node pattern, so CI's existing dashboard jobs pick them up with no workflow edits.

**Test types and where coverage concentrates.**

- **Linux key store and auth: Go unit and handler tests. This gets the most coverage, because it is the security boundary.** The load-bearing guarantees:
  - Several Linux keys authenticate at the same time, alongside the legacy key.
  - Creating or revoking a Linux key never changes the legacy key's validity, and replacing the legacy key never invalidates a Linux key.
  - A Linux key is admitted only on the existing read-only widget paths, with read methods. Every other path, any write method, and the key sent in `Authorization` all get 401.
  - The store holds only hashes, at file mode 0600.
  - The cap refuses the 21st key and leaves the list unchanged.
  - Revoke is idempotent, and a revoked key is never brought back by last-use bookkeeping.
  - A corrupt store fails closed.
  - The key endpoints are owner-only and never return key values.
- **Skin and export: Go handler tests.**
  - `kde` and `gnome` return the full palette payload with `target` echoed; unknown targets give 400.
  - Linux export is owner-only and validates before creating any key: a bad widget, skin or format, or the cap being reached, leaves the key list unchanged.
  - It returns exactly the selected widgets, each with a working key and a package containing the hive address, key and skin mode.
  - `format=zip` returns an archive.
- **macOS regression.** The existing macOS skin, export, token and panel tests run unchanged and must stay green. That includes "macOS export rotates the legacy token" and the iPhone token tests. This is the automated proof of the spec constraint that macOS and iPhone are untouched.
- **Package renderer: Go unit tests.**
  - The embedded tree is byte-identical to the authoring tree (drift).
  - Each of the 14 packages has the required files.
  - `metadata.json` parses and carries the required keys: the KDE id and API version; the GNOME uuid and a shell-version list starting at 45.
  - The generated config holds JSON-escaped values, including hostile input such as quotes, newlines and `$(...)`.
  - Every install command decodes to an archive whose layout matches the package, and contains no unquoted interpolation.
- **Static source scan: Go test.** Every URL path referenced in the QML and GJS sources is one of the existing read-only widget paths. The key is only ever sent in `X-Hive-Widget-Token`, never in `Authorization`. No source references the full-status endpoint. This makes "widgets only read" and "hive status uses only widget data" checkable without a desktop.
- **Shared core: Go-driven node test.**
  - Every built-in skin resolves a complete palette with no unresolved CSS variables, in dark and light.
  - The offline input (null, `available:false`, missing `derived`) yields the plain palette and an offline view-model for every widget.
  - Recorded payloads from the real panel handlers parse into the expected view-models for all 7 widgets, including Linux hive status built from summary plus governor.
- **UI: existing guards.** The generated-page drift test, the no-native-dialogs and no-forced-downloads ratchets, and OpenAPI route parity cover the dialog and the new routes. No new browser end-to-end test is added. The dialog is a thin client over the tested endpoints, and its look is covered by the manual review below.

**Deliberate gaps.** QML and GJS rendering is not executed in CI (spec constraint: no desktop toolchains in CI). The rendering layer is kept to binding and layout, with every decision in the tested core, and the static scan plus the manual render check cover the rest.

**Success metrics → verification.**
- *No reports of a Linux export or revoke disconnecting another widget for 90 days*: guarded before release by the behavioural key-isolation tests above. The post-release reading of the issue tracker is **Manual — captured in the implementation test plan**.
- *No reports of macOS/iPhone behaviour changing after the upgrade*: guarded by the unchanged macOS/iPhone regression tests above. The post-release reading is **Manual — captured in the implementation test plan**.
- *A KDE-target and a GNOME-target key on team hives used within the past day, within 90 days*: **Manual — captured in the implementation test plan**. It is read from the Linux key list's last-used column.
- *Manual pre-release render check passes for all 7 widgets on both desktops, with no follow-up fix release*: **Manual — captured in the implementation test plan**.

**Manual reviews before acceptance.**
- **KDE render check** of all 7 plasmoids on Plasma 6: install by pasted command; readouts match macOS (hive status per its reduced set); light/dark follows the desktop; offline shows "no data"; a follow-mode skin change shows within 10 minutes; a pinned skin stays. **Manual — captured in the implementation test plan.**
- **GNOME render check** of all 7 extensions on Shell 45+, covering the same points, plus the top-bar compact status and the dropdown card. **Manual — captured in the implementation test plan.**
- **Hosted-hive check:** a Linux widget against a hosted hive gets data and no sign-in redirect. **Manual — captured in the implementation test plan.**
- **Dashboard dialog UX review** against the mock-up: creating keys, copying commands, listing and revoking keys, and the cap message. **Manual — captured in the implementation test plan.**
- **Docs review:** the KDE and GNOME install, remove and key-management sections are present, and the docs link check passes. **Manual — captured in the implementation test plan.**

## Milestones & Tasks

### Milestone 1: Linux widget keys and Linux-ready skin and export

**What changes:** A hive can now hold up to 20 named Linux widget keys, separate from the macOS/iPhone key, and the owner can list and revoke them through the API. The widget skin service answers for KDE and GNOME. The export endpoint accepts a KDE or GNOME target: it validates the request, creates one named key per widget, and returns the files, an install command and, on request, an archive. The package renderer and the shared logic core are in place, with their drift, layout and node tests. No Linux widget is shipped yet; this milestone lands the foundation and its security tests. Nothing changes for macOS or iPhone users.

**Validation point:** CI is green on the PRs. The key-isolation tests pass: Linux keys coexist with the legacy key, and neither ever invalidates the other. Every existing macOS/iPhone widget, token and export test passes unchanged. A `target=kde` skin request returns the full palette.

### Milestone 2: KDE Plasma widgets you can install from the dashboard

**What changes:** All seven Hive widgets are available as KDE Plasma 6 widgets. The dashboard gains a "Linux widgets" dialog: the owner picks widgets, a skin mode and a key name, copies one install command per widget, and pastes it into a terminal to install it. The same dialog lists Linux keys with last-use times and revokes any one of them. The docs gain the KDE install, remove and key-management guide. This is the point at which the user can try the widgets on a KDE desktop.

**Validation point:** CI is green, including the static source scan and the core test against recorded payloads for all seven widgets. The manual KDE render check passes for all seven plasmoids: install by pasted command, readouts, light/dark, the offline state, and skin follow/pin.

### Milestone 3: GNOME Shell widgets

**What changes:** All seven Hive widgets are available as GNOME Shell 45+ extensions. Each shows a compact status in the top bar and the full card in its dropdown. The dashboard dialog's GNOME choice produces their install commands. The docs gain the GNOME install and remove guide. KDE and GNOME are released together in the same v6 release.

**Validation point:** CI is green. The manual GNOME render check passes for all seven extensions, as do the hosted-hive check, the dialog UX review and the docs review.

---

### Milestone 1: Linux widget keys and Linux-ready skin and export

#### - [ ] Task: Linux widget key store and auth
**Id:** 947ea5d8-3299-4433-874c-de96fa81cac3
**Repo:** hive
**Depends on:** none
**Execution:** agent

Adds a second, independent store of named Linux widget keys (hash-only, capped at 20) next to the legacy macOS/iPhone token. The hive also accepts a valid Linux key on the existing read-only widget endpoints, and the owner gets endpoints to list and revoke Linux keys. The legacy token, its file, its handlers and the iPhone dialog are not touched.

*Technical detail:* [context.md#task-linux-widget-key-store-and-auth](./context.md#task-linux-widget-key-store-and-auth)

**Acceptance criteria**:
- [ ] Several Linux keys and the legacy macOS/iPhone key all authenticate widget requests at the same time.
- [ ] Creating or revoking a Linux key leaves the legacy key working, and replacing the legacy key leaves every Linux key working.
- [ ] A Linux key is refused on any path outside the read-only widget endpoints, on any write method, and when sent in `Authorization`.
- [ ] The key store holds no key plaintext, is readable only by the hive's user, and fails closed if corrupt.
- [ ] Creating a 21st key is refused with a message to revoke an unused key, and the list is unchanged.
- [ ] Only the owner can list or revoke Linux keys, and no response ever contains a key value.
- [ ] Every existing widget-token, iPhone and macOS export test passes unchanged.

#### - [ ] Task: KDE and GNOME targets for the widget skin
**Id:** 4fcef66c-b6c8-4a3e-8f72-10730de25fd2
**Repo:** hive
**Depends on:** none
**Execution:** agent

Lets the widget skin service answer for KDE and GNOME targets with the same palette, fonts and feel metrics it gives macOS. Unknown targets are still refused. The API description and reference are updated to list the new target values.

*Technical detail:* [context.md#task-kde-and-gnome-targets-for-the-widget-skin](./context.md#task-kde-and-gnome-targets-for-the-widget-skin)

**Acceptance criteria**:
- [ ] Asking for the skin with the KDE or GNOME target returns dark and light palettes, fonts and feel metrics, naming the requested target.
- [ ] Asking with an unknown target is refused as a client error.
- [ ] Asking with no target or the macOS target returns exactly what it returned before.

#### - [ ] Task: Linux widget package renderer and shared logic core
**Id:** c14eca4c-cafd-4a7b-be58-a3ba37d53158
**Repo:** hive
**Depends on:** none
**Execution:** agent

Creates the authoring home for Linux widgets and its embedded copy in the binary, with a drift check between them. It adds the shared, desktop-independent logic core (palette, per-widget parsing, formatting, offline rule) for all seven widgets, including Linux hive status built from the summary and governor readouts. The renderer assembles a package for a target and widget, generates its configuration file, builds the archive and builds a self-contained install command. A Go-driven node test checks the core against every built-in skin and real panel payloads.

*Technical detail:* [context.md#task-linux-widget-package-renderer-and-shared-logic-core](./context.md#task-linux-widget-package-renderer-and-shared-logic-core)

**Acceptance criteria**:
- [ ] CI fails if the embedded Linux widget sources ever differ from the authoring copy.
- [ ] Every built-in skin gives a complete light and dark palette through the core, and missing data gives the plain palette and an offline view.
- [ ] Real panel responses for all seven widgets parse into the expected readouts, including the cost and governor usage gauges and the BP issue/PR split (with the single-number fallback); hive status uses only agent states and governor data.
- [ ] The core tells an unreachable hive apart from a refused key, and the refused-key view says to re-export from the dashboard.
- [ ] Rendered configuration safely contains any hive address, key or skin value, including quotes and shell metacharacters.
- [ ] Each install command decodes to an archive with exactly the package's files.

#### - [ ] Task: Linux export through the widget export endpoint
**Id:** 9faf78ab-e3f8-4662-a75b-c0d2abba2738
**Repo:** hive
**Depends on:**
- 947ea5d8-3299-4433-874c-de96fa81cac3 — Linux widget key store and auth
- c14eca4c-cafd-4a7b-be58-a3ba37d53158 — Linux widget package renderer and shared logic core
**Execution:** agent

Teaches the existing export endpoint a KDE or GNOME target. It validates the whole request first, then creates one named Linux key per selected widget and returns each widget's files, key name and install command. It can also return a single widget as an archive. A desktop whose widgets are not shipped yet is refused clearly. The macOS export path stays exactly as it was.

*Technical detail:* [context.md#task-linux-export-through-the-widget-export-endpoint](./context.md#task-linux-export-through-the-widget-export-endpoint)

**Acceptance criteria**:
- [ ] Only the owner can export for a Linux target; anyone else is refused and no key is created.
- [ ] A bad widget, skin or format, or a request that would pass 20 keys, is refused and leaves the key list unchanged.
- [ ] An export returns exactly the selected widgets, each with a key that authenticates and a package holding the hive address and skin mode.
- [ ] Asking for an archive for one widget returns a file the desktop's install tool accepts, with the same contents as the text view.
- [ ] An export with no target or the macOS target behaves exactly as before, including replacing the macOS/iPhone key.

### Milestone 2: KDE Plasma widgets you can install from the dashboard

#### - [ ] Task: KDE Plasma widgets
**Id:** 9dffc938-9264-4872-a242-0066b478f7df
**Repo:** hive
**Depends on:**
- c14eca4c-cafd-4a7b-be58-a3ba37d53158 — Linux widget package renderer and shared logic core
**Execution:** agent

Writes the seven Plasma 6 widgets: hive status, activity, activity detail, contributors, cost, customers and governor. Each polls its widget endpoint with the key at the macOS cadence, refreshes the skin every 10 minutes, follows Plasma's light or dark scheme, and shows a compact status plus a full card. All display decisions come from the shared core. A static scan in CI proves the sources only call read-only widget endpoints and only send the key in the widget header.

*Technical detail:* [context.md#task-kde-plasma-widgets](./context.md#task-kde-plasma-widgets)

**Acceptance criteria**:
- [ ] All seven KDE packages render with valid metadata for Plasma 6.
- [ ] The sources call only the read-only widget endpoints and never the full status endpoint, and send the key only in the widget header.
- [ ] Each widget refreshes at its macOS counterpart's cadence and shows "no data" with the plain palette when the hive is unreachable or refuses the key; a refused key also shows the HTTP status and says to re-export from the dashboard.
- [ ] The cost and governor widgets draw the usage gauges, and the activity-detail and governor widgets show the BP issue/PR split, as their macOS counterparts do.

#### - [ ] Task: Linux widgets dialog in the dashboard
**Id:** 2dc8da15-5501-45e1-b4e2-6c8b4ff4f185
**Repo:** hive
**Depends on:**
- 9faf78ab-e3f8-4662-a75b-c0d2abba2738 — Linux export through the widget export endpoint
**Execution:** agent

Adds a "Linux widgets" entry to the dashboard's account menu. It opens an in-app dialog where the owner picks a desktop, widgets, a skin mode and a key name, then copies one install command per widget. The same dialog lists Linux keys with last-use times and revokes any one after an in-app confirmation. It triggers no browser downloads and opens no native dialogs. The macOS and iPhone menu entries are unchanged.

*Technical detail:* [context.md#task-linux-widgets-dialog-in-the-dashboard](./context.md#task-linux-widgets-dialog-in-the-dashboard)

**Acceptance criteria**:
- [ ] The owner can create keys and copy an install command for each selected widget, without any browser download.
- [ ] The dialog lists every Linux key with name, target, creation and last-use time, and revoking one removes only that key.
- [ ] Hitting the 20-key limit shows the refusal message, and nothing is created.
- [ ] The macOS widget and iPhone widget menu entries look and behave exactly as before.

#### - [ ] Task: Linux desktop widgets guide (KDE and keys)
**Id:** 3704d59e-1bbf-4102-94f6-15e5c3cb92a0
**Repo:** hive
**Depends on:**
- 9dffc938-9264-4872-a242-0066b478f7df — KDE Plasma widgets
- 2dc8da15-5501-45e1-b4e2-6c8b4ff4f185 — Linux widgets dialog in the dashboard
**Execution:** agent

Writes the user guide for Linux desktop widgets: what each widget shows (including the reduced hive status readouts), how to export and install on KDE, how to remove a widget, and how to name, list and revoke Linux keys. It explains that macOS and iPhone keep their own key. The guide is linked from the documentation map and the dashboard docs.

*Technical detail:* [context.md#task-linux-desktop-widgets-guide-kde-and-keys](./context.md#task-linux-desktop-widgets-guide-kde-and-keys)

**Acceptance criteria**:
- [ ] The guide covers KDE export, install, removal and Linux key management, and states what Linux hive status omits.
- [ ] The guide is reachable from the documentation map and the dashboard docs, and the docs link check passes.

### Milestone 3: GNOME Shell widgets

#### - [ ] Task: GNOME Shell widgets
**Id:** 71d78109-ac3f-472b-8755-9ec50f81c727
**Repo:** hive
**Depends on:**
- 9dffc938-9264-4872-a242-0066b478f7df — KDE Plasma widgets
**Execution:** agent

Writes the seven GNOME Shell 45+ extensions. Each is a top-bar indicator showing a compact status, with the full widget card in its dropdown. Polling, skin refresh, light/dark and display logic match the KDE widgets through the shared core. Once they ship, the export and dashboard dialog offer GNOME, and the static source scan covers them too.

*Technical detail:* [context.md#task-gnome-shell-widgets](./context.md#task-gnome-shell-widgets)

**Acceptance criteria**:
- [ ] All seven GNOME packages render with valid metadata for Shell 45 and later.
- [ ] The sources call only the read-only widget endpoints and send the key only in the widget header.
- [ ] Exporting for GNOME now succeeds and returns working install commands.
- [ ] The GNOME widgets show the same usage gauges, BP split and refused-key message as the KDE widgets.

#### - [ ] Task: Linux desktop widgets guide (GNOME)
**Id:** 65500ad9-f992-4e74-88d6-0486f101e94f
**Repo:** hive
**Depends on:**
- 71d78109-ac3f-472b-8755-9ec50f81c727 — GNOME Shell widgets
- 3704d59e-1bbf-4102-94f6-15e5c3cb92a0 — Linux desktop widgets guide (KDE and keys)
**Execution:** agent

Extends the Linux desktop widgets guide with GNOME: how to export and install the extensions, where they appear in the top bar, how to remove them, and the log-out/in needed on Wayland before a new extension loads.

*Technical detail:* [context.md#task-linux-desktop-widgets-guide-gnome](./context.md#task-linux-desktop-widgets-guide-gnome)

**Acceptance criteria**:
- [ ] The guide covers GNOME export, install, enabling, removal and the top-bar presentation.
- [ ] The docs link check passes.

## Open Questions

- **Can a Plasma 6 QML file import a plain JS library from the package's `contents/code/` with `.pragma library`, and use `XMLHttpRequest` custom headers against an `http://` LAN hive?** This depends on the Plasma 6 / Qt 6 runtime, so it can only be confirmed on a real desktop. If either fails during the KDE render check, STOP and ask the user before changing the shared-core or transport approach. A different transport could mean a different trust model for the key.
- **Does GNOME Shell 45+'s extension loader accept a sibling plain-JS module with a trailing `export default`, and does `Soup` 3 honour the custom header on every supported Shell version listed in `shell-version`?** This depends on the GJS/Shell runtime and is confirmed only by the GNOME render check. If not, STOP and ask the user before narrowing the supported Shell versions, because the floor (45+) is a spec constraint.

## Out of Scope

- Any change to the macOS or iPhone widgets, the iPhone widget dialog, the macOS "⬇ Widget" export, or the legacy widget key. Mac and iPhone still share one key that is replaced when either is set up again. Named keys for them would be a separate follow-up spec (spec Non-Goals).
- Exporting the six focused macOS widgets from the dashboard. They stay repo-only. This would be a separate follow-up spec, which could also fix the stale "five focused widgets" text in the dashboard docs, which this plan leaves alone.
- Full macOS hive-status parity on Linux (per-agent activity text, per-agent metrics, repo chips). The user chose summary plus governor only (decision 1a). Parity would need a new key-readable endpoint, which is out of scope under the "no new data endpoints" constraint.
- Browser file downloads from the dashboard. Installation is by pasted command, and archives come only through the API (decision 2a and the existing no-download policy).
- Publishing to store.kde.org or extensions.gnome.org; Plasma 5; GNOME Shell earlier than 45; other desktops (spec Non-Goals and Constraints).
- Narrower per-key scopes and key expiry. Every Linux key has the full read-only widget scope until revoked (spec Non-Goals).
- Auto-updating installed widgets, and editing the hive address, key or skin from the desktop's own settings dialog (spec Non-Goals).
- Widgets from two hives side by side on one desktop. Package ids are per widget, not per hive, so a second hive's export replaces the first. This is a deliberate simplification for now.
- Automated rendering tests on a real desktop in CI (spec constraint). Rendering is covered by the manual pre-release checks.
