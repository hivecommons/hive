---
created_date: "2026-12-12"
document_status: final
closed_date: "2026-12-12"
---


# Feature: Linux desktop widgets (KDE Plasma, GNOME)

## Overview

This work targets the v6 branch. Hive's desktop widgets, which keep a hive's status, activity, activity detail, cost, governor, contributor and customer readouts always visible, exist today only for macOS. This spec brings all seven widgets to the KDE Plasma and GNOME Linux desktops, released together. An owner exports a widget for their desktop from the dashboard and installs it by pasting a single command. The widget arrives already connected to their hive and styled in its current look, so they don't have to edit or copy files by hand.

Today a hive has only one widget access key, and setting up a widget again replaces it, silently disconnecting widgets elsewhere. So that Linux widgets never disconnect anything, and are never disconnected by anything, each Linux widget gets its own separately named key that can be created and revoked on its own. The macOS and iPhone widgets, and the key they share, are left exactly as they are.

## Requirements

### Linux widgets

- [ ] **All seven widgets on KDE Plasma**
  Each of the seven Hive desktop widgets (hive status, activity, activity detail, contributors, cost, customers, governor) is available as a KDE Plasma widget and shows the same readouts as its macOS counterpart, except where noted under "Hive status from widget data".
- [ ] **All seven widgets on GNOME**
  Each of the seven Hive desktop widgets is available as a GNOME Shell extension and shows the same readouts as its macOS counterpart, except where noted under "Hive status from widget data".
- [ ] **Read-only, using existing widget data**
  Linux widgets only display hive data and cannot change anything on the hive.
- [ ] **Hive status from widget data**
  The Linux hive status widget shows the agent states and governor readouts (mode, queue, next kick, budget) that a widget key can read. Unlike the macOS version it omits per-agent activity detail, per-agent metrics and repo chips, because those are not available to a widget key.
- [ ] **Skin-aware with an offline fallback**
  A Linux widget either follows the hive's current look or uses the skin pinned at export, and follows the desktop's light or dark mode. When the hive can't be reached or refuses the key, it shows a plain palette and a "no data" state instead of failing.

### Skin and export for Linux targets

- [ ] **Palette for KDE and GNOME targets**
  The hive provides its current look (palette, fonts and feel) to KDE and GNOME widgets, as it does for macOS widgets.
- [ ] **Export any widget for KDE or GNOME**
  The owner can export one, several or all seven widgets for KDE or GNOME. Each exported widget comes with the hive's address, a newly created widget key and the chosen skin mode already filled in.
- [ ] **One-step install**
  For each exported Linux widget, the owner can copy a single command from the export view and paste it into a terminal to install the widget with the desktop's standard install tool, with no edits and no browser download. The same widget is also available as an installable archive through the API, and the copy-text export view stays available as well.
- [ ] **Export stays owner-only**
  Only the hive owner can export a widget for any target, because the export reveals a key's plaintext.

### Named keys for Linux widgets

- [ ] **Several named Linux keys per hive**
  A hive can hold several named Linux widget keys at once, alongside its existing macOS/iPhone widget key. Each one authenticates independently of the others.
- [ ] **Linux keys never disconnect another widget**
  Creating or revoking a Linux widget key leaves every other Linux key and the existing macOS/iPhone key working. Re-setting up a macOS or iPhone widget leaves every Linux key working.
- [ ] **Named on creation**
  When creating a Linux widget key, the owner can give it a name. A sensible default derived from the target and widget is suggested.
- [ ] **List and revoke individually**
  The owner can see every Linux widget key with its name, target, creation time and last use, and can revoke any one of them. Revoking a key stops only the widgets using it.
- [ ] **macOS and iPhone unaffected**
  The macOS and iPhone widgets, the iPhone widget dialog, the macOS widget export and the existing widget key look and behave exactly as before. No macOS or iPhone widget has to be reconfigured.
- [ ] **Key limit**
  A hive holds at most 20 Linux widget keys. Trying to create one more is refused with a message telling the owner to revoke an unused key.
- [ ] **Same narrow scope for every key**
  Every Linux widget key gives access only to the same widget data as the existing key, and its value is shown once, at creation.
- [ ] **Works on hosted hives**
  Linux widgets work against a hosted hive exactly as macOS widgets do today.

### Verification and docs

- [ ] **Checked in CI without a desktop**
  Automated checks catch a broken, misconfigured or out-of-date Linux widget package, or wrong palette or data handling, before release.
- [ ] **Install and key-management docs**
  User docs explain how to export, install and remove the widgets on KDE and GNOME, and how to name, list and revoke Linux widget keys.

## Constraints

- The work targets the `v6` branch.
- Linux widgets must use the hive's existing read-only `/api/widget/*` endpoints for the data they poll. They must not need a new data endpoint or new fields in an existing data response. This rule covers only the data widgets poll: owner-facing export and key-management operations may be added or extended.
- The work must not change the macOS or iPhone widgets, the iPhone widget dialog, the macOS widget export, or how the existing widget key is created, rotated, revoked or stored.
- Linux widget keys must never be stored in plaintext, only as a fingerprint, and a key's plaintext must be shown only once, at creation.
- Every widget key must travel in the existing `X-Hive-Widget-Token` header, never in `Authorization`. A hosted hive's hub treats any `Authorization` bearer as a GitHub token and forwards it to GitHub.
- On a hosted hive, widget requests pass through the hub's existing auth gate. Every path a Linux widget polls must be one that gate already lets through, or must be added to it.
- The dashboard must not trigger browser file downloads. This is an existing project policy, enforced by the served-UI no-downloads test. Exports are shown in the in-app viewer with copy affordances.
- Supported desktops are KDE Plasma 6 (Qt 6) and GNOME Shell 45 or later (the ESM extension format). Earlier versions don't need to work.
- CI must verify the Linux widgets without a graphical desktop and without installing the KDE/Qt or GNOME/GJS toolchains. Rendering on a real desktop is a manual pre-release check.

## Acceptance Criteria

### Linux widgets

- [ ] **KDE widgets install and render**
  On a KDE Plasma 6 desktop, each of the seven exported KDE widgets installs by pasting its install command into a terminal, with no edits. Once added to the desktop, each widget shows the same readouts as its macOS counterpart for the same hive. The exception is hive status, which shows the readouts defined in "Hive status from widget data". This is checked by hand before release and recorded in the release notes.
- [ ] **GNOME widgets install and render**
  On a GNOME Shell 45+ desktop, each of the seven exported GNOME extensions installs by pasting its install command into a terminal, with no edits. Once enabled, each widget shows the same readouts as its macOS counterpart for the same hive. The exception is hive status, which shows the readouts defined in "Hive status from widget data". This is checked by hand before release and recorded in the release notes.
- [ ] **Widgets only read**
  With every Linux widget installed and running against a hive, the hive's request log shows only read requests to the widget endpoints, each carrying a widget key.
- [ ] **Skin, light/dark and offline fallback**
  When the owner changes the hive's look, a Linux widget exported in follow mode shows the new palette within 10 minutes, while one exported with a pinned skin keeps the pinned palette. Switching the desktop between light and dark switches the widget's palette. When the hive is unreachable or the key has been revoked, the widget shows the plain palette and a "no data" state instead of an error or a blank widget.

### Skin and export for Linux targets

- [ ] **Skin service answers KDE and GNOME**
  Requesting the widget skin for the KDE target and for the GNOME target, using a valid widget key, returns a successful response with dark and light palettes, fonts and feel metrics. Requesting an unknown target returns a client error.
- [ ] **Export delivers the chosen widgets**
  An owner exporting for KDE or GNOME with a selection of widgets (one, several, all seven) gets every selected widget and no others, each in an installable form. Each one contains the hive's address, a new widget key that authenticates, and the chosen skin mode.
- [ ] **Install command and archive**
  For each exported Linux widget, the export view shows exactly one install command. Pasting it into a terminal on the target desktop leaves the widget installed, with no other step, and the dashboard triggers no browser download. Requesting the same export as an archive through the API returns a file that the desktop's standard install tool accepts unchanged, with the same contents as the copy-text view.
- [ ] **Hive status uses only widget data**
  With the Linux hive status widget running against a hive whose full status endpoint refuses anonymous requests, the widget still shows agent states and governor readouts, and the hive's request log shows it calling only widget endpoints.
- [ ] **Non-owners refused**
  A read-only or read-write user asking for a widget export for any target is refused, and no key is created.

### Named keys for Linux widgets

- [ ] **Keys coexist**
  After three Linux keys are created in a row (for example two KDE exports and one GNOME export), all three, and the existing macOS/iPhone key, authenticate widget requests at the same time.
- [ ] **No cross-platform disconnects**
  After a Linux key is created or revoked, every other Linux widget and every macOS/iPhone widget that worked before keeps receiving data. After the macOS/iPhone key is replaced from the iPhone dialog or a macOS export, every Linux widget keeps receiving data.
- [ ] **Key names**
  A key created with a name the owner gave is listed under that name. A key created without one is listed under a default name that identifies its target and widget.
- [ ] **List and revoke**
  The owner's Linux widget key list shows each key's name, target, creation time and last-used time. After the owner revokes one Linux key, requests with it are refused, and requests with every other Linux key and with the macOS/iPhone key still succeed.
- [ ] **macOS and iPhone unchanged**
  On a hive that had a widget key before the upgrade, the same key value still authenticates afterwards, with no reconfiguration. The iPhone widget dialog and the macOS export show and do exactly what they did before the change. An export with no target, or with the macOS target, returns the same file names and the same widget contents as before, apart from the key value.
- [ ] **Limit enforced**
  When a hive holds 20 Linux widget keys, creating a 21st is refused with a message telling the owner to revoke an unused key, and the key list is unchanged.
- [ ] **Scope and storage**
  A request with any widget key to a non-widget endpoint is refused. The hive's stored key data contains no key plaintext. After creation, no response anywhere reveals a key's plaintext again.
- [ ] **Hosted hive**
  A Linux widget pointed at a hosted hive, with a key from that hive, gets data, and does not receive the hub's sign-in redirect.

### Verification and docs

- [ ] **CI checks without a desktop**
  The project's CI, running without a graphical desktop and without the KDE or GNOME toolchains, fails when any of these happens: a Linux widget the hive would export is incomplete, fails the desktop's package format, ships without its configuration filled in, or is out of date with the maintained widget; or any widget would show the wrong palette or readouts for any built-in skin.
- [ ] **Docs published**
  The user docs contain sections on installing and removing the widgets on KDE and on GNOME, and on naming, listing and revoking Linux widget keys. The docs link checker passes.

## Technical Approach

- **Where the code lives:** keep the copies people edit next to the existing Übersicht widgets, in a directory per desktop beside `dashboard/ubersicht/`. Embed a shipped copy of each in the hive binary, with a drift test against the edited copy, in the same way the Übersicht widget is embedded today. A spoke can then hand out a ready widget without a source checkout.
- **Packaging:** ship one package per widget (seven plasmoids, seven GNOME extensions) rather than one package with a panel picker, matching the one-file-per-widget model of Übersicht. The export fills in configuration values (hive address, key, skin mode, panels) at fixed, checkable spots in the package, and refuses to export if a spot is missing.
- **Skin and export targets:** extend the existing widget skin and export endpoints with a target choice that adds KDE and GNOME, rather than adding new endpoints. Übersicht stays the default when no target is given.
- **Archive download:** serve the zip archive from the same export flow as the copy-text view, so both always carry the same files and key.
- **Named keys:** keep Linux keys as a set of named, hash-only records stored separately from the existing single-key record, and leave that record and its mint/revoke flow untouched. The hive admits either kind of key on the same read-only widget endpoints. The existing per-user desktop companion keys (several hash-only records in one store) are the precedent to follow.
- **Logic CI can check:** keep palette resolution and response parsing in plain JavaScript shared between the KDE and GNOME widgets (QML and GJS can both import plain JS), so `node:test` can check it against every built-in skin, as the Übersicht palette test does. Go tests cover package structure, metadata validity, filled-in configuration and archive layout.
- **Known risk: GNOME has no native desktop-widget surface.** A Shell extension can draw only on the top panel, in its menus, or in an overlay on the desktop background. The plan should choose a presentation for each of the seven widgets. The taller ones (activity detail, hive status) may need a popup or desktop overlay rather than a panel indicator.
- **Known risk: polling cost.** Seven widgets on each of three desktop types multiply requests to the hive. Linux widgets should keep the refresh intervals and skin caching the Übersicht widgets already use.

## Success Metrics

- No reports in the issue tracker, in the 90 days after release, of a Linux widget export or revoke disconnecting another widget (Linux, macOS or iPhone).
- No reports, after the upgrade, of a macOS or iPhone widget, the iPhone widget dialog or the macOS export behaving differently.
- Within 90 days of release, at least one KDE-target key and one GNOME-target key on hives the team runs show a last-used time within the past day. This is visible in the hive's own widget key list.
- The manual pre-release render check passes for all 7 widgets on both desktops, with no follow-up fix release needed for a widget that fails to install or render.

## Non-Goals

- Publishing the widgets to store.kde.org or extensions.gnome.org. Widgets are installed only from the hive's own export.
- Fixing macOS and iPhone widgets disconnecting each other. They still share one key that is replaced when either is set up again; named keys for them, and exporting the six focused macOS widgets, would be separate follow-up specs.
- Narrower per-key scopes, such as a key limited to one widget's endpoints, and key expiry.
- Auto-updating installed widgets when the hive is upgraded. Picking up a newer widget means exporting and installing it again.
- Changing the hive address, key or skin from the desktop's own widget settings dialog. These are set by the export.

