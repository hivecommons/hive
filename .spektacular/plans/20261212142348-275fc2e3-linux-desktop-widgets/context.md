---
created_date: "2026-12-12"
document_status: final
closed_date: "2026-12-12"
---

# Context: 20261212142348-275fc2e3-linux-desktop-widgets

## Current State Analysis

All paths below are on the `v6` branch.

- **Legacy widget token.** One hash-only record lives at `/data/widget-token.json`, managed in `src/pkg/dashboard/widget_token.go:81-209`. It is admitted only on the 8 read-only `widgetReadPaths` (`:65-74`), for GET/HEAD, via the `X-Hive-Widget-Token` header (`:201-209`). It is minted and rotated by the iPhone dialog (`static-src/js/feedback.js:335-393`) and by the macOS export (`api_widget_export.go:56-62`). This plan does not change it.
- **Authentication order** (`server.go:2568-2891`): session, then shared token (`:2855`), then legacy widget token (`:2880-2886`), then companion token (`:2891`).
- **Skin endpoint.** Accepts only `target=ubersicht` (`api_widget_skin.go:66-74`).
- **Export endpoint.** Owner-only, it renders only the Übersicht hive-status (`api_widget_export.go:35-103`, `ubersichtwidget/widget.go:16-105`). It mints before it validates panels (`:63-77`).
- **macOS widgets** (`dashboard/ubersicht/`):
  - The 6 focused widgets poll `/api/widget/<panel>` with the token.
  - hive-status polls `/api/status` with **no** token (`hive-status.widget.jsx:60`).
  - All use the macOS-only `stat -f` skin cache.
  - Since #23633 every widget captures the HTTP status of its poll and shows a "Connect this widget" card when unconfigured, or a "token may be expired" card with the status (for example `governor.widget.jsx:84-108`). The cost and governor panels carry `usage` (`api_widget_panels.go:175-177,270-272`, `api_widget_usage.go`), drawn as horseshoes (`cost.widget.jsx:112-135`). Governor and activity detail carry `backlogIssues`/`backlogPRs` (`api_widget_panels.go:258-262,555-558`).
  - Since #23630 activity detail's counts match the Activity Monitor's rows, computed server-side.
- **Dashboard UI** never triggers browser downloads (`no_native_dialogs_test.go:30-42`). Exports are copy-based (`tooltips-dialogs.js:642-726`). `static/index.html` is generated from `static-src` (`webstatic/indexgen.go:11-20`).
- **CI.** Dashboard Go test jobs have Node 22 (`v2-tests.yml:685,1785`). `v2-ci.yml:979,1022` runs `node --test src/pkg/dashboard/*.test.js`. Any change outside `src/` forces the full Go suite (`.github/scripts/affected-go-packages.sh:84-89`).
- **Hub.** It already waves through every widget read path (`hub/saas_auth.go:975-982`).

## Per-Task Technical Notes

The whole plan targets one repo, `hive` (its root is from `spektacular repo list`), on branch **`v6`**. Branch from `origin/v6`, not v5. Every requirement resolves to that repo. All `src/pkg/dashboard/...` paths below are on v6.

Every task follows the same CI and housekeeping rules:
- Do not run `go test`, `go vet`, lint or the citation guards locally. Push, then read `gh pr checks`. The only local check is `gofmt -l` on changed Go files.
- Each PR adds one `changelog.d/<added|changed>-<slug>.md` single-bullet fragment at the **repo root** when it changes user-visible `src/` code.
- PR titles start with an emoji, and commits are signed off (`-s`).

### Task: Linux widget key store and auth

File changes:
- `src/pkg/dashboard/widget_keys.go` (new). The Linux key store, modelled on `src/pkg/dashboard/companion_token.go:43-158`.
  - `var widgetKeysPath = "/data/widget-keys.json"` (a package var so tests can redirect it) and `widgetKeysMu`.
  - Records `{ID, Name, Target, Widget, Hash, CreatedAt, CreatedBy, LastUsedAt}` in `{"keys": map[id]record}`. Prefix `hwk_`, 32 random bytes via `randomHex` (`contribute_profiles.go:284-293`), `sha256Hex`. `maxWidgetKeys = 20`.
  - `createWidgetKeys(specs []keySpec, createdBy, now) ([]created, error)` is all-or-nothing under one lock. It returns `errWidgetKeyCap` without writing when `len(existing)+len(specs) > 20`.
  - Also: `listWidgetKeys()`, `revokeWidgetKey(id) (bool, error)`, and `validWidgetKey(token) (*record, bool)`. Validation checks the prefix, hashes once, scans with `secureCompare` (`server.go:55`), throttles `LastUsedAt` (10 min, re-checks under the lock so a revoked key is never brought back, as `widget_token.go:183-195` does), and fails closed on any read or parse error.
  - Write via tmp file then rename, at mode 0600 (`companion_token.go:76-89`).
- `src/pkg/dashboard/widget_keys.go` (same file). `linuxWidgetKeyAuthenticates(r)`:
  - Same gates as `widget_token.go:201-209`: `widgetReadPaths[r.URL.Path]`, GET/HEAD only, and the key read from `widgetTokenHeader` only.
  - Requires the `hwk_` prefix, so it never touches the legacy store.
  - Sets `X-Hive-User: widget-key:<name>` and `X-Hive-Role: config.RoleRead`, mirroring `widgetTokenIdentity` (`widget_token.go:376-379`).
- `src/pkg/dashboard/server.go:2883`. Add one sibling line right after the legacy widget-token block (`:2855-2861`): `if !trusted && linuxWidgetKeyAuthenticates(r) { trusted = true }`. Nothing else in `authenticate` changes.
- `src/pkg/dashboard/api_widget_keys.go` (new). `handleWidgetKeysList` (`GET /api/widget/keys` → `{ok, max, keys:[{id,name,target,widget,createdAt,createdBy,lastUsedAt}]}`) and `handleWidgetKeyRevoke` (`DELETE /api/widget/keys/{id}` → `{ok, revoked}`, audit `widget_key_revoke`).
  - Both call `requireOwnerRole` (`api_agent_control.go:745-752`) and set `Cache-Control: no-store`.
- `src/pkg/dashboard/api.go:749`. Append the two routes at the end of `RegisterAPI`, after the manifest route (`:748`), so the api-reference citations of `:147`, `:734` and `:735` stay put.
- `dashboard/openapi.json` (after the `/api/widget/export` entry, about `:42447`). Add `/api/widget/keys` GET and `/api/widget/keys/{id}` DELETE, required by `openapi_route_parity_test.go:352`.
- `src/docs/api-reference.md:634`, `src/docs/api-reference/dashboard-misc.md:105`. Append rows for the two routes, citing their new `api.go` lines. If the citation guard reports drift, fix it only with `check-docs-citations.py --fix`.
- `src/pkg/dashboard/widget_keys_test.go` (new). Use a temp dir for both `widgetKeysPath` and `widgetTokenPath` (`widget_token_test.go:19-24`). Cover:
  - coexistence with a legacy token minted via `mintWidgetToken`;
  - isolation both ways (legacy mint/revoke vs Linux create/revoke);
  - path and method gates through `s.Handler()`, as in `widget_token_test.go:129`;
  - key in `Authorization` → 401;
  - a hash-only file at 0600;
  - the cap returns an error with an unchanged file;
  - idempotent revoke, and no bringing a key back;
  - a corrupt file fails closed;
  - owner-only list and revoke, with no key values in the responses.
- `src/pkg/hub/saas_auth.go`: **no change**. The key routes need a session, like `/api/widget/token`.
- `changelog.d/added-linux-widget-keys.md`.

Complexity: Medium · Token estimate: ~60k · Agent strategy: 2 parallel agents (store + auth + tests; endpoints + openapi + docs rows), with sequential integration of the route lines.

### Task: KDE and GNOME targets for the widget skin

File changes:
- `src/pkg/dashboard/api_widget_skin.go:29`. Add `widgetTargetKDE = "kde"` and `widgetTargetGNOME = "gnome"`, and a `widgetTargets` set.
- `src/pkg/dashboard/api_widget_skin.go:66-74`. Replace `target != widgetTargetUbersicht` with set membership. Keep the empty → `ubersicht` default, and keep the error text format.
- `src/pkg/dashboard/api_widget_skin_test.go`. Add table cases: `kde` and `gnome` return 200 with `target` echoed and all 10 slots in dark and light; `bogus` returns 400; no target returns `ubersicht`, unchanged. Admission through the legacy token is unchanged (`:105`).
- `dashboard/openapi.json:42222-42230`. Change the `target` enum to `["ubersicht","kde","gnome"]` and update the description.
- `src/docs/api-reference.md:633`, `src/docs/api-reference/dashboard-misc.md:104`. Update the row text to "`target` names the widget (`ubersicht`, `kde`, `gnome`)". The citation line does not move.
- `changelog.d/added-widget-skin-linux-targets.md`.

Complexity: Low · Token estimate: ~15k · Agent strategy: single agent, sequential.

### Task: Linux widget package renderer and shared logic core

File changes:
- `dashboard/linux/shared/hive-widget-core.js` (new). Plain script with no `import`/`export`, no DOM and no desktop APIs (state this in the header comment). It defines `var HiveWidgetCore = { palette, parse: {hiveStatus, activity, activityDetail, contributors, cost, customers, governor}, fmt: {usd, ageWord, time, sparkPoints, sparkPointsMinMax, usageArc}, view: {offline, refused} }`.
  - `fmt.usageArc` ports `usageMiniArc`/`usageMiniStatus` from `cost.widget.jsx:112-123` so both desktops draw the same 270° gauge from `{provider, pctLeft}`.
  - `view.offline(code)` and `view.refused(code)` give the error view-model: an unreachable hive (no status) shows "no data"; 401/403 shows the HTTP status and "re-export this widget from the dashboard (Linux widgets)". The wording never tells the owner to edit a file.
  - Palette logic is ported from the focused widgets' `hiveWidgetPalette` (for example `dashboard/ubersicht/cost.widget.jsx:52-80`), but takes `preferDark` as an argument instead of `matchMedia`.
  - `parse.hiveStatus({summary, governor})` uses only `/api/widget/summary` fields (`widget_token.go:216-255`: agents name/state, yourTurn) and `/api/widget/governor` fields (`api_widget_panels.go:234-337`).
  - The other parsers mirror the macOS widgets' render logic:
    - activity `dashboard/ubersicht/activity.widget.jsx:97-197`
    - activity-detail `activity-detail.widget.jsx:108-240` (BP issues/PRs split, single-backlog fallback)
    - contributors `contributors.widget.jsx:92-181`
    - cost `cost.widget.jsx:113-243` (min–max sparkline; `usage` horseshoes, up to 4, coloured by % left at 10/25)
    - customers `customers.widget.jsx:96-208` (online ⇔ fetch ok and `derived===true`)
    - governor `governor.widget.jsx:111-247` (status derivation at `:179-182`; `usage` horseshoes and BP split as above)
- `dashboard/linux/plasma/.gitkeep`, `dashboard/linux/gnome/.gitkeep` (new). Placeholders until the widget tasks land.
- `src/pkg/dashboard/linuxwidget/` (new package):
  - `assets/` is a byte-identical copy of `dashboard/linux/`, embedded with `//go:embed all:assets`.
  - `widget.go`:
    - `Widgets()`: ids in macOS order, with default refresh ms (hive-status 5000, activity 15000, activity-detail 30000, contributors 30000, cost 30000, customers 60000, governor 10000).
    - `Available(target) bool`: true when the target has package directories.
    - `Render(Config) (Package, error)`:
      - copies `assets/<plasma|gnome>/<widget>/**`;
      - adds the core wrapped for the target: `.pragma library\n` + core for KDE `contents/code/`; core + `\nexport default HiveWidgetCore;\n` for GNOME;
      - adds the generated `config.js` with `json.Marshal` literals (pattern from `ubersichtwidget/widget.go:53-72`).
    - `Archive(Package) ([]byte, error)`: `archive/zip`, following `api_review_evidence.go:240-306`.
    - `InstallCommand(target, pkg, zip) string`:
      - KDE: `t=$(mktemp --suffix=.plasmoid) && printf '%s' '<b64>' | base64 -d > "$t" && (kpackagetool6 -t Plasma/Applet -u "$t" || kpackagetool6 -t Plasma/Applet -i "$t"); rm -f "$t"`
      - GNOME: `… > "$t" && gnome-extensions install --force "$t" && gnome-extensions enable <uuid>; rm -f "$t"`
      - Base64 is standard alphabet with no line breaks, inside single quotes (never contains `'`).
  - `drift_test.go`: walks `../../../../dashboard/linux` and `assets/`, compares bytes and file sets, and skips if the authoring tree is absent (pattern from `ubersichtwidget/drift_test.go:14-26`).
  - `render_test.go`:
    - config escaping with hostile values;
    - KDE and GNOME dialect wrappers present;
    - the archive round-trips to an identical file set;
    - the install command's base64 decodes to the same archive and contains no `$(`/backtick from inputs;
    - `Available` is false for a target with no packages.
- `src/pkg/dashboard/linux_widget_core_node_test.go` (new). Follows `ubersicht_widget_node_test.go`: LookPath node, else `t.Skip`. It builds skin specs from `skin.Builtins()` the way that test does. It records panel payloads by calling each handler (`api_widget_panels.go:86,180,275,362,438,611`, plus summary) against a test server with a seeded status snapshot and the empty-snapshot case. It writes both to a temp JSON file and runs `node --test linux_widget_core.test.js` with `HIVE_LINUX_WIDGET_FIXTURES=<path>`.
- `src/pkg/dashboard/linux_widget_core.test.js` (new, top level so `v2-ci.yml:979,1022` also runs it). It loads `linuxwidget/assets/shared/hive-widget-core.js` via `vm` (as `ubersicht_widget.test.js:12-35` does). It asserts:
  - a complete palette for every skin in dark and light, with no `var(`;
  - plain palette and offline view-models for null, `available:false` and customers without `derived`;
  - the refused-key view for 401 and 403, and "no data" for an unreachable hive;
  - usage gauges from a seeded `usage` row (and none for an empty row), and the BP split with its single-backlog fallback;
  - expected view-model fields for each widget from the recorded payloads.

  The fixture pass is skipped when the env var is unset.
- No changelog (not user-visible yet). The PR gets the `no-changelog` label.

Complexity: High · Token estimate: ~90k · Agent strategy: parallel analysis (one agent ports the 7 parsers from the JSX, one builds the Go renderer, archive and command, one writes the Go-driven fixture recorder), then sequential integration and the drift copy last.

### Task: Linux export through the widget export endpoint

File changes:
- `src/pkg/dashboard/api_widget_export.go:35-37`. At the top of `handleWidgetExport`, after `requireOwnerRole`, add `if t := r.URL.Query().Get("target"); t == widgetTargetKDE || t == widgetTargetGNOME { s.handleLinuxWidgetExport(w, r, t); return }`. A non-Linux, non-empty, non-`ubersicht` target returns 400. The macOS body (`:38-103`) is unchanged, with no re-indent.
- `src/pkg/dashboard/api_widget_linux_export.go` (new). `handleLinuxWidgetExport`, in order:
  1. Validate everything before minting. Check `linuxwidget.Available(target)`, else 400 "… widgets are not available yet". Parse `widgets=` (comma list or `all`, ids from `linuxwidget.Widgets()`, de-duplicated). Check `skin=` (`follow` or resolvable via `resolveWidgetSkin`, `api_widget_skin.go:116-140`, giving 404 on unknown). Check `format=` (empty or `zip`; `zip` requires exactly one widget). Check `name=` (≤ 64 runes, trimmed).
  2. Create keys with `createWidgetKeys`. Default names are `"KDE · <widget>"` / `"GNOME · <widget>"`, or `"<name> · <widget>"`. On `errWidgetKeyCap`, return 409 with "This hive already has N of 20 Linux widget keys; revoke an unused key first".
  3. `linuxwidget.Render` per widget, with `HiveURL: widgetHiveURL(r, "")` (`widget_token.go:351-361`).
  4. Audit with `auditFromRequest(r, "widget_key_export", target+":"+widget, "")`.
  5. Respond. For JSON, the shape is from the Data Structures section, with `no-store`. For `format=zip`, send `application/zip` with `Content-Disposition: attachment; filename="<pkg>.<plasmoid|zip>"` and `Content-Length`, as `api_review_evidence.go` does.
- `src/pkg/dashboard/api_widget_linux_export_test.go` (new). Covers:
  - owner-only, with no keys created for a non-owner;
  - validation failures and the cap (409) each leave the key file unchanged;
  - the selection is honoured;
  - each returned token authenticates a panel GET;
  - the package `config.js` contains the hive URL and skin;
  - `format=zip` headers and contents;
  - an unavailable target gives 400.

  The test uses a fake `assets` tree via a package-level hook if real packages are absent.
- `src/pkg/dashboard/api_widget_export_test.go`: **unchanged**. `RotatesTheToken` (`:114`) and the others must stay green.
- `dashboard/openapi.json:42447`. Add the `target`, `widgets`, `name` and `format` parameters and a `oneOf` 200 response (macOS JSON | Linux JSON | `application/zip`), plus 409.
- `src/docs/api-reference.md:634`, `src/docs/api-reference/dashboard-misc.md:105`. Extend the export row text with the Linux targets. The citation line is unchanged.
- `changelog.d/added-linux-widget-export.md`.

Complexity: Medium · Token estimate: ~50k · Agent strategy: single agent, sequential.

### Task: KDE Plasma widgets

File changes:
- `dashboard/linux/plasma/<widget>/` for each of `hive-status`, `activity`, `activity-detail`, `contributors`, `cost`, `customers` and `governor` (new):
  - `metadata.json`: `KPlugin.Id` `org.hivecommons.hive.<widget>`, `Name` "Hive · <Widget>", `X-Plasma-API-Minimum-Version` "6.0", `KPackageStructure` "Plasma/Applet".
  - `contents/ui/main.qml` (`PlasmoidItem`):
    - imports `"../code/hive-widget-core.js" as Core` and `"../code/config.js" as Cfg`;
    - a `Timer` at `Cfg.REFRESH_MS` doing an `XMLHttpRequest` GET to `Cfg.HIVE_URL + "/api/widget/<panel>"`, with `setRequestHeader("X-Hive-Widget-Token", Cfg.WIDGET_KEY)`;
    - hive-status fetches `/api/widget/summary` and `/api/widget/governor`;
    - a skin fetch every 600 s with `?target=kde` (and `&skin=` when pinned);
    - dark/light from `Kirigami.Theme.backgroundColor` lightness;
    - `compactRepresentation` (dot plus headline) and `fullRepresentation` (the card), laid out like the macOS render functions;
    - cost and governor draw the `usage` gauges with a QML `Shape`/`PathArc` from `Core.fmt.usageArc`; activity detail and governor show the BP split;
    - the request keeps `xhr.status` so the card can show `Core.view.refused(status)` on 401/403.
- `src/pkg/dashboard/linuxwidget/assets/plasma/**`: the byte-identical embedded copy. Remove the `.gitkeep` files.
- `src/pkg/dashboard/linuxwidget/source_scan_test.go` (new). For every `.qml`/`.js` under `assets/plasma` and `assets/gnome`:
  - every `/api/...` string literal is in the set mirrored from `widgetReadPaths` (`widget_token.go:65-74`), duplicated as a list with a comment;
  - no `/api/status`;
  - no `Authorization`;
  - the key is referenced only as the `X-Hive-Widget-Token` header value.
- `src/pkg/dashboard/linuxwidget/render_test.go`. Add KDE cases: all 7 render; `metadata.json` parses with the required keys; `contents/ui/main.qml` and `contents/code/{hive-widget-core.js,config.js}` are present.
- `changelog.d/added-kde-plasma-widgets.md`.

Complexity: High · Token estimate: ~100k · Agent strategy: parallel agents per widget group (hive-status + governor; activity + activity-detail; cost + customers + contributors), then one agent for the scan test and the embed copy.

### Task: Linux widgets dialog in the dashboard

File changes:
- `src/pkg/dashboard/static-src/html/topbar.html:105`. After the iPhone item, add `<button type="button" id="oc-gh-menu-linux-widgets" class="avatar-menu-item" data-action="openLinuxWidgetsDialog" title="Install Hive widgets on KDE Plasma or GNOME">⬇ Linux widgets</button>`. Lines `:104-105` are unchanged.
- `src/pkg/dashboard/static-src/js/linux-widgets.js` (new):
  - `openLinuxWidgetsDialog()` builds the in-app modal from the mock-up (`images/linux-widget-export-dialog.svg`): desktop radio, 7 checkboxes, follow/pin radio using `window.hiveSkinCurrent()` as `gh-auth.js:293-300` does, and a name input.
  - "Create keys + commands" fetches `/api/widget/export?target=…`. It renders each `installCommand` with a Copy action via `hiveExportCopy`, or through `hiveExportViewer` (`tooltips-dialogs.js:642-708`).
  - A key list from `GET /api/widget/keys`, with revoke via `hiveConfirm` and then `DELETE /api/widget/keys/{id}`.
  - `showToast` for errors, including the 409 cap message.
  - Must not use `.download=`, `<a download>`, `createObjectURL(`, `confirm(`, `alert(` or `prompt(` (`no_native_dialogs_test.go:13-42`).
  - GNOME stays selectable. The server's 400 "not available yet" is shown as a toast until the GNOME task lands.
- `src/pkg/dashboard/static-src/manifest.txt:236`. Register `js/linux-widgets.js` after `js/gh-auth.js` (`:235`).
- `src/pkg/dashboard/static/index.html`: regenerated with `make dashboard-gen` (`Makefile:8-13`), then committed. `TestIndexHTMLIsGenerated` checks it.
- `src/pkg/dashboard/static-src/js/gh-auth.js` and `feedback.js`: **unchanged**.
- `changelog.d/added-linux-widgets-dialog.md`.

Complexity: Medium · Token estimate: ~45k · Agent strategy: single agent, sequential.

### Task: Linux desktop widgets guide (KDE and keys)

File changes:
- `src/docs/linux-desktop-widgets.md` (new), structured like `src/docs/ios-widget.md`:
  - what each widget shows, with Linux hive status as summary plus governor and what it omits versus macOS;
  - install from the dashboard on KDE (paste the command), and by API (`format=zip` + `kpackagetool6 -i`);
  - remove (`kpackagetool6 -t Plasma/Applet -r org.hivecommons.hive.<widget>`);
  - Linux widget keys (named, up to 20, list, revoke, separate from the macOS/iPhone key);
  - skin follow vs pin; troubleshooting ("no data", a refused key with its HTTP status and re-export, hosted hive).
- `src/docs/documentation-map.md:93`. Add `- [Hive widgets on Linux desktops](linux-desktop-widgets.md) - KDE Plasma and GNOME desktop widgets with named, revocable read-only keys.` after the iOS line.
- `src/docs/dashboard.md:179`. Add a one-line pointer to the Linux guide after the Übersicht section. The existing Übersicht text is unchanged.
- `dashboard/README.md:15`. Add a line describing `linux/`.
- No changelog (docs are exempt).

Complexity: Low · Token estimate: ~20k · Agent strategy: single agent, sequential.

### Task: GNOME Shell widgets

File changes:
- `dashboard/linux/gnome/<widget>/` for each of the 7 widgets (new):
  - `metadata.json`: `uuid` `hive-<widget>@hivecommons.org`, `name`, `description`, `shell-version` `["45","46","47","48"]`.
  - `extension.js`: ESM. `import HiveWidgetCore from './hive-widget-core.js'` and `import * as Cfg from './config.js'`. `export default class extends Extension`:
    - `enable()` adds a `PanelMenu.Button` with a compact `St.Label` (dot plus headline) and a `PopupMenu` section holding the full card;
    - a `GLib.timeout_add` loop at `Cfg.REFRESH_MS` doing a `Soup.Session` GET with the `X-Hive-Widget-Token` header;
    - skin every 600 s with `?target=gnome`;
    - dark/light from `org.gnome.desktop.interface color-scheme`;
    - cost and governor draw the `usage` gauges in an `St.DrawingArea` with Cairo arcs from `HiveWidgetCore.fmt.usageArc`; the BP split and the refused-key view come from the core as on KDE;
    - `disable()` removes the source, the session and the indicator.
  - `stylesheet.css`: base classes only. Colours come from the core palette and are applied inline.
- `src/pkg/dashboard/linuxwidget/assets/gnome/**`: the byte-identical embedded copy. Remove `.gitkeep`.
- `src/pkg/dashboard/linuxwidget/render_test.go`. Add GNOME cases: all 7 render; `metadata.json` has `uuid`, and `shell-version` includes "45" and no version below it; the GNOME core wrapper has `export default`. `Available("gnome")` is now true.
- `src/pkg/dashboard/linuxwidget/source_scan_test.go`: already walks `assets/gnome`, so it now covers these sources with no edit.
- `src/pkg/dashboard/api_widget_linux_export_test.go`. Add a GNOME export success case.
- `changelog.d/added-gnome-shell-widgets.md`.

Complexity: High · Token estimate: ~100k · Agent strategy: parallel agents per widget group (as for KDE), then one agent for tests and the embed copy.

### Task: Linux desktop widgets guide (GNOME)

File changes:
- `src/docs/linux-desktop-widgets.md`. Add a GNOME section:
  - export and paste the command;
  - `gnome-extensions enable`;
  - Wayland needs a log-out/in before a newly installed extension loads (on X11, Alt+F2 `r`);
  - widgets appear as top-bar indicators with a dropdown card;
  - removal with `gnome-extensions uninstall hive-<widget>@hivecommons.org`;
  - a by-API install with `format=zip`.
- No changelog (docs are exempt).

Complexity: Low · Token estimate: ~10k · Agent strategy: single agent, sequential.

## Testing Strategy

Per task (CI is the only verdict; never run the suite locally):

- **Linux widget key store and auth.** Store unit tests, plus handler tests through `s.Handler()`. They cover:
  - coexistence with, and isolation from, the legacy token, in both directions;
  - path, method and `Authorization` gates;
  - a hash-only file at 0600;
  - the cap leaving the file unchanged;
  - idempotent revoke, with no bringing a key back;
  - a corrupt file failing closed;
  - owner-only list and revoke.

  The existing `widget_token_test.go`, `api_widget_export_test.go` and `api_widget_skin_test.go` must stay green, unchanged.
- **KDE and GNOME targets for the widget skin.** Table-driven handler test across `kde`, `gnome`, unknown and empty targets. OpenAPI parity covers the enum.
- **Linux widget package renderer and shared logic core.**
  - Drift test (the tree compare).
  - Render, config-escaping, archive round-trip and install-command decode tests.
  - A Go-driven node test of the core against every built-in skin and payloads recorded from the real panel handlers, covering both seeded and empty snapshots.
- **Linux export through the widget export endpoint.**
  - Handler tests: owner-only, validation and cap leaving the key file unchanged, selection honoured, each returned key authenticating a panel GET, zip headers and contents, an unavailable target giving 400.
  - The macOS export tests stay unchanged.
- **KDE Plasma widgets.** Render tests for all 7 packages and their metadata, plus the static source scan (only `widgetReadPaths`, no `/api/status`, no `Authorization`).
- **Linux widgets dialog in the dashboard.** The existing guards: generated-page drift, the no-native-dialogs and no-forced-downloads ratchets, and OpenAPI parity. The UX is checked manually.
- **Docs tasks.** The docs link check and citation guard in CI. Content is checked manually.
- **GNOME Shell widgets.** GNOME render and metadata tests, the source scan (which now covers GNOME), and a GNOME export success case.
- **Manual items** for the implementation test plan:
  - KDE render check;
  - GNOME render check;
  - hosted-hive check;
  - dialog UX review;
  - docs review;
  - post-release success-metric readings (issue tracker for 90 days; the Linux key list's last-used column).

## Project References

- Spec: `20261212142348-275fc2e3-linux-desktop-widgets`. It was amended after discovery with the user's decisions 1a (Linux hive status from summary plus governor) and 2a (install by pasted command; zip only via the API).
- Design documents: none.
- Repo knowledge (v6, `src/docs/knowledge/`): `ci-is-the-verdict.md`, `agent-pane-test-suite-hazard.md`, `changelog-fragment-exemptions.md`, `docs-citation-guard.md`.
- Repo root: `hive` from `spektacular repo list`. Work on a branch from `origin/v6`.
- Plan images: `images/linux-widget-export-dialog.svg`, `images/linux-widget-install-flow.svg`.

## Token Management Strategy

| Tier | Token Budget | Agent Strategy |
|------|-------------|----------------|
| Low | ~10k | Single agent, sequential |
| Medium | ~25k | 2-3 parallel agents |
| High | ~50k+ | Parallel analysis, sequential integration |

The renderer, KDE and GNOME tasks are High: parallelise per widget group, and integrate the embed copy and tests sequentially.

## Migration Notes

There is no data migration. `/data/widget-keys.json` is created on the first Linux export, and the legacy `/data/widget-token.json` is never read or rewritten by the new code. Rolling back to a build without this feature leaves an unused `widget-keys.json` behind; Linux widgets then get 401 and show "no data", while macOS and iPhone keep working.

## Performance Considerations

- Each Linux widget polls at its macOS cadence (5–60 s) and fetches the skin once every 600 s. All 14 installed would add load comparable to the macOS set.
- Each panel handler is a cheap read of the status snapshot.
- Key validation scans at most 20 records with one sha256, so it is negligible.
- The last-use write is throttled to once per 10 minutes per key.
- Export renders in memory: archives are tens of KB, and base64 install commands are well under clipboard limits.
