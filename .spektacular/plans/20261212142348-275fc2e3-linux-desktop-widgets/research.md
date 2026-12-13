---
created_date: "2026-12-12"
document_status: final
closed_date: "2026-12-12"
---

# Research: 20261212142348-275fc2e3-linux-desktop-widgets

All paths are relative to the hive repo root on branch `v6`. Research ran against a read-only `git archive origin/v6` copy, because the session worktree is on v5.

## Alternatives considered and rejected

- **Migrate the legacy single token into a named-key store.** Rejected by the user's scope decision: the macOS and iPhone flows and the legacy key must stay untouched (spec Constraints). The legacy store `widget_token.go:81` (`/data/widget-token.json`) and `mintWidgetToken` `:132-145` stay as they are.
- **Extend `ubersichtwidget.Render` into one multi-target renderer.** Rejected because the package is Übersicht-specific: four regex config lines (`ubersichtwidget/widget.go:45-50`) and tests pinned to the JSX header (`drift_test.go:32-116`). Sibling packages per target keep the macOS path byte-identical.
- **Insert new routes near `api.go:147-151`.** Rejected: it shifts lines cited by `src/docs/api-reference.md:632-634` and `src/docs/api-reference/dashboard-misc.md:103-105`, which `src/scripts/check-api-reference-citations.sh` checks. Append after `api.go:743`, following the "Registered last so the api-reference citations stay put" pattern at `api.go:732-733`.
- **A browser-triggered zip download in the dashboard.** Blocked by `TestNoForcedBrowserDownloadsRatchet` (`src/pkg/dashboard/no_native_dialogs_test.go:30-42`, which forbids `.download=`, `<a download>` and `createObjectURL(`), and by the policy text at `static-src/js/tooltips-dialogs.js:709-711`. See the open decision below.
- **Add `/api/status` to the token's allowed paths so the Linux hive-status matches macOS.** Rejected: it widens the legacy token's scope too (it is the same `widgetReadPaths` set), which breaks the "do not affect other platforms" constraint, and `/api/status` is not aggregate-only. See the open decision below.
- **Add the key-management route to the hub allowlist.** Rejected: owner-only management needs a browser session. Only tokenless read paths belong in `publicExactPaths` (`src/pkg/hub/saas_auth.go:954-997`, rationale at `:1097-1104`).

## Chosen approach — evidence

- **Auth hook.** `server.go:2880-2886` has `if !trusted && widgetTokenAuthenticates(r) { trusted = true; widgetTokenIdentity(r) }`, and the companion hook follows at `:2866`. Plan: a sibling call to a new `linuxWidgetKeyAuthenticates(r)` with the same gates as `widgetTokenAuthenticates` (`widget_token.go:201-209`: path in `widgetReadPaths`, GET/HEAD only), plus a read-role identity.
- **Multi-record store precedent.** `companion_token.go:43-158`: a map of hash records in one JSON file, written via tmp file and rename at mode 0600, with one mutex. `companionTokenOwner` scans with `secureCompare` and throttles `LastUsedAt`.
- **Helpers.** `randomHex` and `sha256Hex` (`contribute_profiles.go:280-289`), `secureCompare` (`server.go:55`), `requireOwnerRole` (`api_agent_control.go:745-752`), `auditFromRequest` (`audit.go:791`), `jsonResponse` and `jsonError` (`api.go:844`, `:862`), `decodeBody` (`api.go:1007`), `widgetHiveURL` (`widget_token.go:351-361`).
- **Target check.** This is the only target gate: `api_widget_skin.go:66-74`. Export has no `target` parameter yet (`api_widget_export.go:35-103`). Note the existing quirk: export mints before it validates `panels` (`:63-77`). The Linux branch must validate first.
- **Zip template.** `api_review_evidence.go:240-306` (`writeReviewEvidenceZip`): in-memory `zip.NewWriter`, `Content-Type: application/zip`, `Content-Disposition: attachment`, selected by `format=zip`.
- **Embed and drift pattern.** `ubersichtwidget/widget.go:16` (`//go:embed`), and `drift_test.go:14-26` (relative path `../../../dashboard/ubersicht/...`, skips when absent).
- **Node-from-Go pattern.** `ubersicht_widget_node_test.go` (LookPath, then `t.Skip`; spec fixture via `HIVE_WIDGET_SPECS`) and `ubersicht_widget.test.js:12-35` (slice out the marked block and run it in `vm`). Node 22 is installed in the `v2-tests.yml` dashboard jobs (setup-node `:685`, `:1785`). `v2-ci.yml:979,1022` runs `node --test src/pkg/dashboard/*.test.js` (top level only).
- **Panel response shapes** are in `api_widget_panels.go`: activity `:59-127`, cost `:150-212`, governor `:216-300`, contributors `:304-369`, customers `:377-428` (no `available`; `derived:true`), activity-detail `:442-602`. Summary is at `widget_token.go:216-255`.
- **OpenAPI parity.** `openapi_route_parity_test.go:352` requires every registered route in `dashboard/openapi.json`. Skin `target` is `enum:["ubersicht"]` around `openapi.json:42222-42230`.
- **Generated UI.** `static/index.html` is generated from `static-src` (`webstatic/indexgen.go:11-20`, `Makefile:8-13`), and `TestIndexHTMLIsGenerated` fails on drift. The export UI is `static-src/js/gh-auth.js:284-325`; the viewer is `tooltips-dialogs.js:634-718` (text only, with Copy and an optional Open link).

## Files examined

- `src/pkg/dashboard/widget_token.go:34-74` — constants, `widgetReadPaths` (8 paths, closed set)
- `src/pkg/dashboard/widget_token.go:81-209` — single-record store, mint/revoke/validate/touch, auth gate
- `src/pkg/dashboard/widget_token.go:277-379` — owner token handlers, `widgetHiveURL`, `widgetTokenIdentity` (`X-Hive-User: widget-token`, role read)
- `src/pkg/dashboard/companion_token.go:33-248` — multi-record precedent; HTML form page with a `Sec-Fetch-Site` CSRF guard; no cap or list
- `src/pkg/dashboard/server.go:2568-2891` — authenticate order: session, shared token, widget token, companion token
- `src/pkg/dashboard/api_widget_skin.go:16-260` — target gate, palette slots (10), fonts, radius, density, `widgetPanelsForQuery`
- `src/pkg/dashboard/api_widget_export.go:9-104` — owner-only; legacy mint/rotate; JSON files; Übersicht only
- `src/pkg/dashboard/api_widget_panels.go:51-754` — panel handlers, no role check, no-store
- `src/pkg/dashboard/api.go:147-151,732-748` — route blocks; append after `:743`
- `src/pkg/dashboard/ubersichtwidget/widget.go:16-105`, `drift_test.go` — embed, Render, drift
- `src/pkg/dashboard/ubersicht_widget_node_test.go`, `ubersicht_widget.test.js` — Go-driven node palette test
- `src/pkg/dashboard/widget_token_test.go`, `api_widget_skin_test.go`, `api_widget_export_test.go:114` (`RotatesTheToken` pins legacy rotation; must keep passing), `api_widget_panels_test.go`
- `src/pkg/dashboard/no_native_dialogs_test.go:30-73` — download ratchet over the served UI
- `src/pkg/dashboard/static-src/js/gh-auth.js:284-372`, `feedback.js:238-393` (legacy iPhone dialog: do not touch), `tooltips-dialogs.js:634-718`, `static-src/html/topbar.html:104-105`
- `src/pkg/dashboard/api_review_evidence.go:170,240-306` — zip writer template
- `src/pkg/hub/saas_auth.go:954-997,1095-1127` — public exact paths; no change needed if Linux widgets poll only existing paths
- `dashboard/ubersicht/*.widget.jsx` — 7 widgets
  - Per-file config lines, `REFRESH_MS`: hive-status 5000, activity 15000, activity-detail 30000, contributors 30000, cost 30000, customers 60000, governor 10000. `SKIN_REFRESH_S` is 600 in all.
  - The macOS-only `stat -f %m` skin cache.
  - The 6 focused widgets share an identical palette block; hive-status has a variant with `purple`/`cyan`/`dimmed`.
- `dashboard/ubersicht/hive-status.widget.jsx:60` — **data comes from `curl ${HIVE_URL}/api/status` with no token** (`/api/status` is not in `widgetReadPaths`)
- `dashboard/openapi.json:42017-42447` — widget routes
- `src/docs/dashboard.md:155-179,1784-1811` — Übersicht docs, partly stale
- `src/docs/ios-widget.md` — model for Linux docs
- `src/docs/documentation-map.md:92` — docs index (advisory `docs-index-reminder.yml`)
- `.github/workflows/v2-tests.yml:38-48,259-266,574-585,685,1731-1785` — dashboard Go test jobs (node 22); path filters exclude `dashboard/**`
- `.github/scripts/affected-go-packages.sh:84-89` — non-`src/` changes force the full suite
- `.github/workflows/dashboard-lint.yml:24-36,85-123` — `dashboard/**` trigger; `npm test` runs `dashboard/test/**/*.test.js`; lints only `.html`
- `.github/workflows/go-file-size-ratchet.yml`, `src/.go-file-size-ratchet.txt` — limit 800 (warning-only); `api.go`, `server.go`, `hub/saas_auth.go` already over baseline
- `src/Dockerfile:935` — `COPY dashboard/` copies new widget dirs into the image
- `changelog.d/added-activity-detail-widget.md` — fragment style

## External references

- KDE Plasma 6 plasmoid packaging: `metadata.json` (KPlugin), `contents/ui/main.qml`, installed with `kpackagetool6 -t Plasma/Applet -i <dir|.plasmoid>`. Shows the zip layout a `.plasmoid` must have.
- GNOME Shell 45+ ESM extensions: `metadata.json` (`uuid`, `shell-version`), `extension.js` exporting the default `Extension` subclass, installed with `gnome-extensions install <zip>`. Defines the archive layout and the version floor.
- Qt QML `XMLHttpRequest` (custom request headers allowed) and GJS `Soup` 3 (`Soup.Session`, `Soup.Message`). Confirms both can send `X-Hive-Widget-Token`.
- QML `.import`/`Qt.include` and GJS ESM imports of a plain JS file. Confirms a shared pure-JS logic module is importable from both, if it is written as a dual-format file.

## Prior plans / specs consulted

- `spektacular plan file list` and `spec file list` show no prior plans; the only spec is this one. RFC `docs/rfc-22969-adaptive-experience-skins.md` (S-51) is the origin of the skin and export surface; it is consulted only for intent, not for current behaviour.

## Open assumptions

- Node 22 stays present in the `v2-tests.yml` dashboard jobs. If it is missing, the Go-driven node tests skip silently, and the CI acceptance criterion becomes unverifiable. The implement workflow must check job logs for the skip message.
- A PR touching only `dashboard/plasma|gnome/**` plus a changelog still triggers the full Go suite via `affected-go-packages.sh:84-89`. If that changes, the drift tests would not run for widget-only PRs.
- Plasma 6 QML can import a shared `.js` library that the export ships inside each package. Not verified on a desktop; covered by the manual render check.

## Drafting assumptions

### Spec amended after discovery (discovery)
- **Decision**: User chose 1a (Linux hive-status built only from /api/widget/summary + /api/widget/governor; omits per-agent detail/metrics/repo chips) and 2a (install by pasting one self-contained shell command per widget; real zip via `format=zip` on the API; no browser download). Stored spec amended accordingly (new requirement "Hive status from widget data", "One-step install", new constraint on no browser downloads, AC updated).
- **Rationale**: macOS hive-status reads /api/status with no token (hive-status.widget.jsx:60); TestNoForcedBrowserDownloadsRatchet forbids UI downloads.
- **Rejected**: new /api/widget/status endpoint (1b), anonymous /api/status (1c), ratchet exception (2b).

### Chosen direction (architecture)
- **Decision**: separate Linux key store (`widget_keys.go`, `/data/widget-keys.json`, prefix `hwk_`, cap 20) with a sibling auth hook after server.go:2883; `target=kde|gnome` branch in the existing skin/export handlers dispatching to a new `api_widget_linux_export.go`; authoring tree `dashboard/linux/{shared,plasma,gnome}` embedded by a new `linuxwidget` package with a byte-compare drift test; config injected as a generated per-package config file (not regex); one shared pure-JS core wrapped per dialect at render time; install = pasteable base64 shell one-liner, zip via `format=zip`.
- **Rationale**: keeps every macOS/iPhone path untouched (user constraint), reuses proven patterns (companion_token store, ubersichtwidget drift, review-evidence zip, Go-driven node test), satisfies the no-download policy.
- **Rejected**: per-target regex-patched packages (14× pinned header contracts); single key store (breaks scope decision); browser download (enforced policy).

### One key per exported widget (architecture)
- **Decision**: a Linux export mints one named key per selected widget (default name "KDE · cost"), not one key per export batch.
- **Rationale**: spec's default name "identifies its target and widget" and per-widget revoke; 7 widgets × 2 desktops = 14 ≤ cap 20.
- **Rejected**: one key per batch — can't revoke a single widget; owners re-exporting often may hit the cap, which is surfaced by the cap message.

### Export stays a GET (architecture)
- **Decision**: Linux export is `GET /api/widget/export?target=…` like the existing export, even though it creates keys.
- **Rationale**: spec Technical Approach says extend the existing export endpoint; legacy export already mints on GET; owner-only + no-store.
- **Rejected**: a new POST endpoint — contradicts the "extend, not add" direction.

### GNOME presentation: top-bar indicator + dropdown card (architecture)
- **Decision**: each GNOME widget is a `PanelMenu.Button` with a compact status in the top bar and the full card in its dropdown.
- **Rationale**: public, stable Shell API on 45+; the spec left the choice to the plan.
- **Rejected**: desktop-background overlay — needs private `Main.layoutManager` internals that break across releases.

### Conventions source (architecture)
- **Decision**: conventions taken from the repo's own `src/docs/knowledge/` entries whose scope matches, since the Spektacular store is empty.
- **Rationale**: AGENTS.md says to read entries whose scope.paths match the touched files.
- **Rejected**: declaring "no conventions apply" — would ignore binding repo rules.

### Package ids and shell-version list (data_structures)
- **Decision**: KDE `KPlugin.Id` `org.hivecommons.hive.<widget>`; GNOME uuid `hive-<widget>@hivecommons.org`, `shell-version` listing 45–48 (extend as releases ship).
- **Rationale**: reverse-DNS ids are the KDE convention; GNOME refuses unlisted shell versions, so an explicit list is required.
- **Rejected**: one id per hive (would prevent two hives' widgets side by side — acceptable limitation recorded below).

### Key cap returns 409 (data_structures)
- **Decision**: export refuses with 409 and creates no keys when the selection would exceed 20 Linux keys.
- **Rationale**: spec requires refusal with an unchanged key list; partial creation would leave orphans.
- **Rejected**: create up to the cap — leaves a half-exported selection.

### Dashboard dialog lands with KDE (milestones)
- **Decision**: the "Linux widgets" dialog ships in Milestone 2 with KDE (GNOME choice enabled in Milestone 3), not as a separate final milestone.
- **Rationale**: user wants to try KDE as soon as it is done; without the dialog, KDE install would need the raw API.
- **Rejected**: dialog after GNOME — delays the KDE try-out.

### GNOME export gated by package availability (tasks)
- **Decision**: the export refuses a Linux target whose packages are not shipped yet (400 "not available yet"); GNOME becomes available when its task lands, with no flag.
- **Rationale**: lets Milestone 1–2 PRs merge independently while GNOME is in progress; both still ship in the same v6 release.
- **Rejected**: a feature flag — extra config surface for a temporary state.

### GNOME task depends on the KDE task (tasks)
- **Decision**: GNOME widgets are written after KDE so the per-widget layouts and the static scan are settled once.
- **Rationale**: user's stated order (KDE first) and less rework.
- **Rejected**: parallel KDE/GNOME — doubles layout churn if the core's view-models change during KDE.

### One hive per desktop (out_of_scope)
- **Decision**: package ids are per widget, not per hive; a second hive's export of the same widget replaces the first.
- **Rationale**: keeps ids stable for upgrade-in-place (`kpackagetool6 -u`, `gnome-extensions install --force`); multi-hive was never requested.
- **Rejected**: hive-suffixed ids — complicates removal docs and upgrades for an unrequested case.

## Rehydration cues

- `spektacular spec file read 20261212142348-275fc2e3-linux-desktop-widgets`
- `git archive origin/v6 | tar -x -C <scratch>/v6`, then re-read `src/pkg/dashboard/widget_token.go`, `companion_token.go`, `api_widget_{skin,export,panels}.go`, `ubersichtwidget/`, `no_native_dialogs_test.go`, and `dashboard/ubersicht/*.widget.jsx`
- Repo knowledge: `src/docs/knowledge/{changelog-fragment-exemptions,agent-pane-test-suite-hazard,docs-citation-guard,ci-is-the-verdict}.md`
