# Spoke dashboard

## Pausing an agent

On the hive dashboard, open **Agents** in the sidebar and select the worker.
As a hive owner, choose **⏸ pause** on its card. This pauses the individual
agent, not the fleet, and is separate from disabling the agent or changing
its per-mode cadences.

## Resuming a paused agent

On the agent card, hover or focus the information icon beside **paused** to
see the recorded reason, trigger, actor and time. An owner can lift the pause
with **▶ resume**, or **▶ start & resume** if the session is down. If the
agent is disabled, turn it on first; viewers without owner access must ask an
owner to resume it. The pause is separate from the **Enabled** setting and from
per-mode cadences: after resuming, check **Cadences** if the current governor
mode still has no schedule.

## Merge train visibility

The Activity Monitor shows a compact **Merge train** pill directly above
the actual tracker items and the original train's thin gold side rail through
their rows. Existing train styling and theme tokens supply its spacing, border,
markers and font. A white marker identifies the exact-current front of the train
(the refresh owner); an outlined marker identifies unverified observations.
Neither changes CI /
Review chevrons or creates a ready or native queue seat. The pill is drawn only
when two or more tickets are recorded for a base; a lone owner shows its state
in its row comment instead.

Subdued comments inside the corresponding PR row retain the current pipeline
caption and add base-refresh context, known ticket age, and the hosting issue
when nested. Redundant front and waiting-behind badges are suppressed
only where that inline context is actually rendered. Other review, CI, hold and
ready-train signals remain unchanged. The gold ready-queue popover does not
duplicate train information; native observations stay separate.

Ticket FIFO follows first qualifying admission, not PR creation time or
number. Sorts, filters, pagination, collapsed repositories and linked issue trees
are unchanged: a rail ends before unrelated or backwards-ordered items, with a
continuation pill when the group resumes. A dashed rail marks missing FIFO
members or linked-child order that differs from FIFO. Mixed issue trees mark
only the actual train members, without moving or copying them.

Keyboard-focusable and hoverable node/header help provides exact identities,
snapshot time when known, admission versus current heads, positions not yet
confirmed, and off-page/filtered members. Unknown predecessors prevent confirmed
waiting ordinals. Unreadable snapshots explicitly say unavailable, not zero work.
An omitted refresh policy adds no train; inactive tickets are excluded.

These are read-only lifecycle observations, not review approval, green exact-head
CI or guaranteed merge order. Refreshed heads receive no old-head proof. The
existing tracker cache and refresh paths update comments and rail membership;
the view adds no polling, animation, admission, expiration or promotion.

The spoke dashboard is the operator UI served from
`src/pkg/dashboard/static/index.html`. That file is **generated**: edit the
per-area sources under `src/pkg/dashboard/static-src/` and run `make
dashboard-gen` (see [Dashboard source layout](dashboard-source-layout.md)). For the behavior behind the labels the repository cards show or mutate, see [Hive Labels and Control Signals](labels-and-control-signals.md). Its FAQ panel (`#faq-section` /
`#faq-panel`) is intentionally static HTML: it is not ACMM-gated, does not
fetch data, and is visible to confused L1/L2 users before they understand the
rest of the UI. Its only script is a client-side filter box (`faqFilter`) that
hides non-matching questions.

The FAQ is a summary surface for the current v5 hive. Each question is a
collapsible `<details class="faq-q">` with a `<summary>`, grouped under
getting started (L1/L2), the L3-L6 trust ladder (including `hold` labels and
shadow mode), evidence/releases/upgrades, runs/inception/Experiment Lab,
contributors/relays/models, issue claims/attribution/audit log,
cost/cadence/pausing, and where to get help. Each answer links back to the
relevant `src/docs/*.md` source of truth rather than becoming a second spec,
and a footer points to Discord, the in-dashboard feedback form and the issue
tracker when an answer is missing. `pkg/dashboard/faq_ui_test.go` guards the
structure: section ids, one `<summary>` per question, at least one link per
answer, the filter input, and no inline `style=` inside the panel (styling is
the token-based `.faq-*` class set).

Contributor cards use a client-side “album cover” tint: the dashboard samples each GitHub avatar in a tiny canvas, ignores low-saturation/near-black/near-white pixels, picks dominant and secondary accent colours, and applies them only as subtle background, border, avatar-ring, and role-pill washes. When avatar sampling fails, a deterministic hue derived from the login keeps the card distinct; results are cached in browser storage for seven days.

When the FAQ names a dotted config key inside `<code>...</code>`, keep it in
sync with the Go config schema. `pkg/dashboard` has a guard test that extracts
those keys from the FAQ panel and asserts each path exists in `config.Config`
via YAML tags.

## Section help

Every dashboard section title has a small **?** mark. Hovering or focusing it shows a one-sentence summary; clicking it (or pressing Enter) opens that section's entry in [Dashboard sections explained](dashboard-sections.md), the plain-language help page for operators. The help sentences live in one table in `index.html` (`DASHBOARD_SECTION_HELP`), and `dashboardDocsHref` is the single place that builds every help address: a hive built from the `v6` branch or a `v6.x.y` tag opens the `v6` page, anything else opens `v5`. A guard test fails when a section has no help entry or its sentence drifts from the page.

Settings fields use the same **?** mark, rendered by `settingHelpMark(page, anchor, label, tip)`: hovering or focusing it shows the setting's tooltip, and clicking it opens the guide that explains the setting, or the tab's entry in [Dashboard settings explained](settings.md), through the same `dashboardDocsHref`. Clicking the mark never changes the setting.

Use the [dashboard UI map](dashboard-ui-map.md) to match section headings to
their sidebar locations and Settings tabs.

## Optional Ask AI help

Where an operator has enabled **Ask**, the panel answers dashboard navigation
questions with links to the docs. Answers are AI-generated; check the cited
page before acting. Use the `?` marks or the docs directly if Ask is off,
unavailable, or has no cited answer.

Ask (**Ask Hive** in Settings and the Help menu) is on by default on a hosted
hive and off by default on a self-hosted hive; an owner can turn it off in
Settings, Features. Before your first question, review and accept the
disclosure in the panel. Consent is recorded server-side for your signed-in
dashboard identity, not shared with other users, and can be withdrawn in the
panel. Hive asks again if the disclosure changes. Withdrawal stops future
requests; it does not erase questions already sent.

When you submit a question, Hive sends what you typed and, if enabled, a
fixed dashboard section label to Kapa.ai. Project administrators can read
questions in Kapa analytics. Do not paste secrets or private details.
See [Ask data and consent](telemetry.md#ask-ai-help) for the full payload.

## Design system

Dashboard UI changes should follow the shared [dashboard design system](dashboard-design-system.md), [dashboard glossary and sidebar IA](dashboard-glossary.md), and [ADR-0018](adr/0018-dashboard-design-tokens.md). The token layer is the theme contract for future user theme/background work and the migration path away from static inline styles; `go test ./pkg/dashboard/... -run StyleRatchet -v` ratchets inline styles and raw CSS values so the debt only goes down.


## Shared dashboard cards and pinned notices

Top-level dashboard sections use the shared section-card shell for their header, border, collapse state, badges, and collapsed summaries. Notices that must stay above the reorderable dashboard — release channel/upgrade status, install/configuration warnings, and the planning intro — live in the pinned `#dashboard-notices` anchor before Overview so browser-local section reordering cannot move them down the page.

The standalone Platform section is not part of the default dashboard layout. Its forge, mint-token-service, and skills facts appear in **Diagnostics → Platform**, keeping the information available without consuming a top-level card. Diagnostics also includes **Quality stats**, a data-driven card rendered from the `quality` agent's configured Stats entries rather than a fixed set of deployment-specific workflow checks. The topbar health dropdown is limited to real spoke health checks from `deepHealth`, so repository workflow stats do not appear there.

## Topbar and sidebar status

The light dashboard topbar keeps high-signal operational state only: project name, fleet controls, health, auth, and a compact ACMM autonomy chip such as `L5 · Semi-Autonomous`. The chip is display-only and navigates to the ACMM Eval section; changing levels remains in the existing ACMM dialog/sidebar controls.

Build/version details live in the bottom-left sidebar chip. The collapsed chip shows the short SHA, release channel, and an orange `↑` marker only when an upgrade is available. Open the chip for the full commit link, channel/tracking state, compare/release-notes links, last upgrade status when reported, copy-version, and the manual upgrade action. On small screens the sidebar is reachable through the hamburger drawer, so the version menu remains available without returning the long version strip to the topbar. On phones (the phone tier: below 640px wide, or a coarse pointer below 820px) the topbar drops the 🐛 feedback chip, which stays reachable from the drawer and the account (avatar) menu, and the ⚙ Settings chip while the account menu is shown, since it carries Settings too; on the narrowest phones (≤360px) Settings goes regardless. The Waiting on you chip shows only its dot and count (the words stay in its tooltip). If the right-hand chips still don't fit, for example while an upgrade and a provider warning both show, the strip scrolls sideways: it starts at the end, so Help and the account menu stay in view, and keeps that place as chips come and go until you swipe it.

### System alert banners

`/api/status.systemAlerts` drives the warning banners shown above the sections
and in the topbar. Each alert has a stable `id`, a `severity`, and a `message`;
level-triggered producers reassert or clear their own ids each reconciliation
pass, so a banner never duplicates and disappears as soon as its condition
does. Two alert families come from the GitHub integration:

- `webhook-not-configured` and `webhook-no-deliveries` — the hive has no
  webhook secret/relay key, or has one but has accepted no delivery for 30
  minutes and fallen back to polling. Both messages carry the numbered setup
  steps, the per-hive-secret explanation, and the API-budget cost of polling.
  A hive that has never accepted a delivery and whose payload URL GitHub
  cannot reach (private, tailnet or local host) raises neither banner and
  reports `mode_reason_code: not_reachable`; any other hive that cannot
  receive webhooks sets `github.webhooks.polling_only: true` instead, and the
  status reports `mode_reason_code: owner_chose_polling`. See [webhooks.md](webhooks.md#dashboard-banners-for-missing-or-dead-webhooks).
- `github-app-missing-permission:all` — one banner listing every permission the
  installed App lacks versus the source App's declared set (the hub
  permissions manifest merged over the compiled requirement rules). The link
  points at the App owner's permission settings, resolved from `GET /app`; it
  is omitted when the owner cannot be resolved. See
  [github-app-setup.md](github-app-setup.md#permission-preflight-banner).

## Übersicht widget

The account/avatar menu's **Export → ⬇ macOS widgets** row opens the export
dialog at once (owner only): it says that exporting creates a new widget
token and that a widget exported earlier stops updating until it is
re-exported, and it mints the token only when **Export widget** is pressed
(#28844). The ready `hive-status.widget/` for
[Übersicht](https://github.com/felixhageloh/uebersicht) — the canonical
widget source with this hive's origin, a freshly minted read-only widget
token and the skin choice baked in — then lands in the dashboard's in-app
export viewer to copy into `~/Library/Application Support/Übersicht/widgets/`.
Minting rotates the hive's single widget token, which is why the dialog
asks first and sends a `POST /api/widget/export`.

An installed Übersicht widget keeps itself current without a re-export or a
manual re-copy. On start and at most once a day it fetches its own latest
source from `GET /api/widget/source/<name>` with the same read-only widget
token, compares the release digest in the `X-Hive-Widget-Version` header with
the `hive-widget-version` marker in its file, and, when they differ, applies
the monotonic guard before replacing: the `X-Hive-Widget-Built-At` header
carries the serving binary's build time in unix seconds (Go's embedded
`vcs.time`, stable for one build and newer with each newer build), and the
widget only replaces itself when that value is strictly greater than the
`WIDGET_BUILT_AT` line the file records. A hive running an older build
therefore can never downgrade a newer install; an install that records no
built-at yet (an older file, or a hive too old to send the header) migrates
once. A missing or malformed header is treated as unknown and can only
perform that one-time migration, never a downgrade. On an accepted update it
carries its configuration block (`HIVE_URL`, `WIDGET_TOKEN`, `SKIN_MODE`,
`POSITION`, `STORAGE_KEY`, and `PANELS` where the widget has it) into the new
source, writes a `.bak` beside the file and atomically replaces it. Übersicht
watches the widget directory and reloads the changed file. A file that does
not carry the widget's `hive-widget-name` marker, or the original shipped
header line for an install made before the updater existed (which migrates
once), is never touched, so a hand-edited widget is left alone. The update is
fail-safe: any fetch, parse or write error leaves the installed file as it is.
Set `AUTOUPDATE = false` in the widget's Auto-update block to opt out. The
source endpoint is read-only and token-admitted like the panel endpoints; an
unknown widget name is a 404. The same endpoint
(`GET /api/widget/export`) produces one widget per panel
(`?per_panel=1`, panels `governor`, `agents`, `repos`) and a pinned skin
(`?skin=<owner>/<slug>[@version]`; the default follows the hive's current
look). Pass `?widget=<name>` to export exactly one shipped widget —
`hive-status`, `activity`, `activity-detail`, `contributors`, `cost`,
`customers` or `governor` — as `<name>.widget/<name>.widget.jsx`; an unknown
name is a 400. The same `widget=<name>` selector works for the KDE and GNOME
exports (`?target=kde&widget=cost`), so one query names one widget on every
supported host. Without `widget`, the combined or per-panel export above is
unchanged.

The widget is skin-aware: it reads `GET /api/widget/skin` (authenticated by
the widget token in the `X-Hive-Widget-Token` header, like the iPhone
widget's summary) for the resolved palette, fonts and radius of the look the
owner's selection names — person (`dashboard.skins.by_user`, where the theme
menu's quick picker writes), then device (`by_device.desktop`), then the hive
selection, then the hive default — as dark and light variants, following the
macOS appearance. It caches the palette and re-reads it when the digest its
data poll reports in `X-Hive-Skin-Digest` changes, so a new skin pick lands on
the next poll; `SKIN_REFRESH_S` (60 s) bounds the staleness for a pinned skin
or a hive that sends no header, and the widget only re-renders when the skin
digest changes. Offline or unauthenticated, the widget keeps its built-in
plain palette. The raw `GET /api/widget` JSON payload (agent names and
running/paused/busy/next-kick state, governor mode, ACMM level, actionable
issue/open PR counts, 7-day PR throughput, spoke version and upgrade
availability, and the fleet breaker state) remains available for scripts. The same export flow also ships five focused widgets — activity, cost, governor, contributors and customers — described under [Focused Übersicht widgets](#focused-übersicht-widgets) at the end of this page.

The same seven widgets are available for KDE Plasma and GNOME, each with its own named, revocable read-only key: see [Hive widgets on Linux desktops](linux-desktop-widgets.md).

## Form factors

The dashboard detects the device it is rendered on and writes the class on
the root element: `<html data-ff="phone|tablet|desktop|wide|tv">`
(phone under 640px wide or a coarse pointer in portrait under 820px; tablet
for touch pointers up to 1366px, including an iPad with a trackpad; desktop
below 1920px; wide from 1920px; tv for pointer-less screens from 1280px
and `?display=1&density=tv`). Append `?ff=<class>` to any dashboard URL to
pin a class for that tab — the device preview frames and the Skin Studio
use it to preview a layout on another device. On a phone the four primary
destinations move into a bottom bar (the sidebar drawer keeps the full
navigation), safe-area insets and `dvh` sizing are respected, and
`<meta name="theme-color">` follows the applied skin; `dashboard.pwa_display:
standalone` in `hive.yaml` asks for the chrome-less app presentation when
installed to a home screen. On a TV (`?ff=tv`) the type scales up for a
10-foot read, the viewport keeps an overscan-safe inset, arrow keys move
focus spatially and a bottom ticker carries the live status readouts.

The tablet class is touch-first even when a trackpad is attached. iPadOS
reports a fine pointer, so the detector also checks `maxTouchPoints`; a
hardware keyboard or trackpad does not bring hover behaviour back. Targets
keep the 44px touch floor, hover previews are off, row and group actions
stay visible instead of appearing on hover, and the sidebar drops its
resize strip. In landscape the main dashboard lays its sections in two
columns, with Overview and the Activity Monitor full width. A long press of
about half a second on a row that carries row actions opens those same
actions as a menu, which is how a touch user reaches them without hover;
moving the finger, releasing early or pressing Escape closes it.
`<html data-orient="portrait|landscape">` is set next to `data-ff`, and both
are re-resolved on resize and rotation, so Split View and Slide Over need no
separate layout: a Slide Over or a narrow Split View resolves to `phone`,
while a wider split stays `tablet`, by the same width rules above. Keyboard
shortcuts keep working with a hardware keyboard.

## Reorder sections

The main dashboard layout is browser-local and display-only. Use the `⠿` grip in each top-level section header to drag a section, or focus the grip and press Space, Up/Down, then Space/Enter to drop; Escape cancels the keyboard move. The working order is auto-saved in `localStorage` as `hive.dashboard.layout`; ACMM-hidden sections keep their slots, feature-disabled sections are excluded, and the sidebar follows the saved order. Section collapse state, hidden sections, and repository card display tweaks are captured with saved layout presets; sidebar jumps temporarily peek collapsed sections open and restore them on the next different jump unless the operator manually keeps the section open. Open the GitHub avatar menu's **Layout** section to save the current working layout as a named preset (default **My layout**), apply/rename/delete up to five saved layouts, export/import a JSON layout, or **Reset layout to default**. Reset asks for confirmation, clears the working layout on this device, and offers a short undo toast. The avatar shows a small dot whenever the working layout differs from the last applied preset or default.

Clicking the entry of a section your experience level or skin hides, or opening a link to it, shows that section until the page is reloaded. A reload shows only the sections your level and skin show.

## Resize sections

Each dashboard section is a box of a fixed height, and what is inside it scrolls inside the box. Data that arrives, grows, shrinks or fails therefore does not change the height of the page or move the sections below. Every section starts at a recommended height; the Hive activity monitor takes the window height less a strip for the navbar and its neighbours. Until the page has its data, the boxes of the last visit are shown as quiet placeholders of their final size. A collapsed section keeps its header-only height. Kiosk, pop-out, display and reader views show one section full screen and are not sized.

To change a section's height, use the bar on its bottom edge:

- **Mouse or touch:** drag the bar and release it.
- **Keyboard:** Tab to the bar, then press Up or Down to resize it by 24px (Shift for 120px). Home sets the minimum.
- **Reset:** double-click the bar, or press Enter on it, to go back to the recommended height.

Heights stay between 160px and 6000px. They are browser-local, stored per section in `localStorage` as `hive.dashboard.sectionSizes`, are applied before the first paint, and survive reloads, restarts and upgrades. **Reset layout to default** clears them. A height saved by an earlier build under `hive.dashboard.section-heights` is carried over once, the first time the page loads; that key is no longer written.

There is one box and one bar per section. The section itself is the scroll box (`#<section id>`, for example `#activity-monitor-section`), so a menu or popover that must not be clipped by it is attached to the page body and positioned from the viewport. The box is the only scroll box in its section: the lists inside it — the Projects inbox list and the pill columns in its cards, the Review queue panel and the pipeline columns, the Advisory journeys list — grow to what they hold and scroll with the section, never in a fixed-height box of their own. A wheel or finger that reaches the end of a box carries on into the page, in both directions, so a section never traps the scroll at its edge.

A background refresh never moves you inside a box ([#28434](https://github.com/hivecommons/hive/issues/28434)).
At the top you stay at the top, and what is new appears there.
Anywhere else the first row or card on screen stays where it is, and the box is scrolled by exactly what changed above it, a notice over the box included ([#28759](https://github.com/hivecommons/hive/issues/28759)).
Near the end of a page of the activity monitor's list, the page keeps the same number of rows below you, so its end and the pager stay too; it can then hold a few rows more or fewer than the page size.
An update that arrives while you are scrolling, or while a row menu, a text selection or a note is open in the list, is drawn as soon as you are done, or after 30 seconds.
If the hive answers with a short or empty list, as it can while it starts, your page and place come back with the rows for up to two minutes, unless you scroll, change page or change a filter or the view first.
Only your own click, key or scroll moves the list.

**Audit log** also keeps its own resizable table inside its section, with its own saved height, see [Audit Log](#audit-log).

## One section at a time

The dashboard shows one section on screen at a time, chosen from the left menu, with an Overview page to start from. The other layout is one long page with every section. What it does for a reader is in [One section at a time](dashboard-sections.md#one-section-at-a-time). The choice is kept in the browser under `localStorage` key `hive.dashboard.oneSection`: `{"v":1,"on":false}` is the long page, and `{"v":1,"on":true}` or no key is one section at a time. It is not a `hive.yaml` key and nothing on the server changes. The header button switches and loads the page again; the choice in **Settings → Appearance → Dashboard layout** is applied by the next load, so nothing unsaved in Settings is lost.

For contributors:

- `static-src/js/one-section-boot.js` puts the layout and the section the address names on the document before the first paint. `static-src/js/one-section.js` does the rest, and `static-src/css/one-section.css` is keyed on `html.hive-one-section`. On the long page none of them does anything.
- A section is the same element, with the same id and classes and in the same parent, in both layouts, so a skin's rules match in both. Every section but the one on screen has the `hidden` attribute. A section's own `hidden` state (no data yet, a feature that is off) is kept beside it in `data-one-own-hidden`.
- Which sections exist, their order and which are hidden is read from the section elements and the left menu, where the skin, the view level, the feature flags and the viewer's own hiding write it. There is no list to add a new section to. A section without a left menu entry gets one in this layout.
- A loader or a draw is tied to its sections in `DASHBOARD_TASK_SECTIONS` (`static-src/js/progressive.js`) and by the second argument of `dashboardRenderSection()`; it waits while none of them is on screen. A timer of its own is listed in `ONE_SECTION_TIMERS`. A draw that a loader calls directly asks `oneSectionDefer()` first. A loader that something outside its section depends on (the "Your turn" count, the upgrade banner) is listed in `ONE_SECTION_ALWAYS`.
- The window itself never scrolls in this layout. The body clips and is positioned, so an absolute box with no positioned parent (text for a screen reader) does not make the window taller than the screen.
- A section that stays `hidden` until it has data says "Loading" until each of its loaders has had an answer. A loader that got an error, or sets its answer aside, returns `false`; anything else counts as an answer.
- Each section's scroll place is kept under `hive.dashboard.oneSectionPlaces`, and the sections of the last visit under `hive.dashboard.oneSectionLast`.

## Arrange sidebar groups

Each viewer can put the left sidebar's top-level groups (Dashboard, Collaborate, Agents, Resources, Intelligence, Pull requests, Usage, Troubleshooting, Help, Community and Filters) in any order and fold away the ones they rarely open. A group always moves whole: its heading and every link in it move together, no link ever changes group, and the main dashboard sections and agent rows keep their own order.

To move a group:

- **Pointer:** drag the `⠿` grip on the group heading and release it. The group lands between two groups, directly before or after the group under the pointer, never inside another group's links. Dragging a link (Dashboard links, agent rows) still only reorders it inside its own group.
- **Keyboard:** Tab to the grip and press Space or Enter to pick the group up, Up/Down to move it, and Space or Enter to drop it; Escape puts it back where it started. **Alt+Up/Down** on the grip moves it one step without picking it up.
- **Single clicks:** hover or focus a heading to reveal its `↑` and `↓` buttons. `↑` is disabled on the first shown group and `↓` on the last.

Every pick-up, move, drop and cancel is announced to screen readers with the group's name and position (for example "Usage group, position 3 of 9"), and focus stays on the control you used.

To collapse a group, click its name, or Tab to it and press Enter or Space; do the same to expand it. The heading stays visible and reports expanded or collapsed to assistive technology. A collapsed heading shows `●` when the page you are on is inside it and `!` when a link inside it has a non-zero count waiting for you; the `!` clears when the count returns to zero. Every group starts expanded.

A group that has nothing to show (its feature is off, the maturity level or experience tier hides its links, policy or your own hidden sections empty it, or Filters has nothing pinned) is hidden but keeps its saved position and collapsed state. Moves skip over it, and it comes back where you left it.

The arrangement is browser-local, stored as `hive.dashboard.navGroupsOrder` and `hive.dashboard.navGroupsCollapsed`, and is part of the saved layout: presets, **Export layout (JSON)** / **Import layout…**, **Reset layout to default** (and its Undo) and the **(modified)** status all include it, as `navGroupOrder` and `navGroupCollapsed` in the layout JSON. A preset or file saved before this existed, or one naming an unknown group or a group twice, applies the default order with every group expanded, ignoring the unknown and repeated entries; a group added in a later release appears after its default neighbour. Skins do not set a group arrangement, so **Reset to skin** restores the default order with every group expanded. When the skin owner's layout lock is on, the grips and move buttons are gone and groups cannot be reordered, but they can still be collapsed and expanded. In display mode the sidebar shows your saved arrangement and nothing changed there is saved.

## Default collapsed cards

A browser that has never stored any dashboard state (a new hive, or a first visit from a fresh profile) starts with the non-critical cards collapsed so a new operator first sees the cards that say whether the hive is alive and merging: **Overview**, **Governor**, **Projects**, **Review**, **Approvals**, **Control panel** and **Activity** open expanded; **Throughput**, **Tokens**, **Cost**, **Advisory**, **Knowledge**, **Contributors**, **Inception**, **ACMM Eval**, **Diagnostics**, **Audit log**, **Agent Logs**, **Experiment Lab**, **Hive News** and **FAQ** start collapsed with their one-line summaries visible. The set is the `DASHBOARD_DEFAULT_COLLAPSED_SECTIONS` constant in the dashboard page. A browser that already holds dashboard state when it first loads this version is marked `legacy` in `localStorage` (`hive.dashboard.collapseDefaults`) and keeps the historical all-expanded default, including after **Reset layout to default**. An operator's explicit choice always wins: expanding a default-collapsed card stores `hive-section-collapsed-<id>=0`, collapsing any card stores `1`, and saved presets, JSON export/import and reset round-trip those values. The avatar menu's **Layout** section also offers **Expand all sections** and **Collapse all sections**.

To hide a dashboard section, hover or focus its left-menu row and press the small eye-off control. The row remains in the sidebar in a muted state, while the matching dashboard card is removed from the main layout. The same control changes to **Unhide <section>** with an eye icon; choosing it, or clicking the hidden row, restores the card in its saved order and jumps to it. Hidden sections are stored locally as `hive.dashboard.hiddenSections`; Overview cannot be hidden.

The Experiment Lab (`dashboard.experiment_lab`) is hidden by default while
that surface is being reworked. Set `dashboard.experiment_lab: true` to show
the Experiment Lab dashboard section, its sidebar navigation item, and its
Nous status controls. The pre-rename key `dashboard.strategy_lab` is still
honoured as a deprecated alias for one release: it enables the panel, logs a
one-line deprecation at config load, and is folded into
`dashboard.experiment_lab` so the next config save writes the documented key;
see [Experiment Lab](experiment-lab.md).

### Usage gauge

The owner sees a fuel gauge at the top of the **Overview** card with a row for
each provider whose plan the hive's agents spend: Claude, Copilot, Codex,
Gemini, Kiro or DeepSeek. An agent counts against the provider of its
**backend**, not its model: a Claude model run through the Copilot backend
spends Copilot premium requests, so it is listed under Copilot. Each row names
the agents that use it and shows one dial for each limit the plan reports,
with the percentage left and when it resets:

- **Claude**: the weekly limit, plus a 5-hour or model-specific weekly limit
  when the plan has one. A model-specific limit is named after its model the
  way Claude Code's `/usage` names it, for example "Weekly (Fable)".
  Under the dials, one line shows Claude's usage credits (extra usage, which
  keeps the account working past a plan limit) when Claude reports them:
  "Usage credits: on · $0.00 of $350.00 used this month", "off", or "limit
  reached" in amber once the monthly cap is spent. The line is hidden when
  Claude does not report them. It is display only: the hive never turns
  credits on or spends them. Claude's usage endpoint does not report a
  purchased credit balance or banked limit resets, so the gauge cannot show
  those; claude.ai's Settings › Usage page does.
  A login with no plan windows that spends usage credits instead of a
  subscription says so — the row header carries "Plan: usage credits (no
  subscription)" and the single monthly dial is the credit cap, at 0% once
  the cap is spent — instead of "no usage figures", so the owner can tell a
  credits login from a broken probe (#24360). When the credits are off or
  carry no monthly cap, such a login still has no reading.
- **Copilot**: the monthly premium-request quota ("Premium requests"), as
  Copilot itself reports it, resetting at the start of each month.

A dial turns amber at 25% left or less and red at 10% or less, and each row
says how old its reading is and greys out when it is more than 15 minutes old.
When a provider the agents use has no reading, its row says so and why (for
example, the hive is not signed in to Copilot) instead of showing an empty
dial. A hive whose agents all use one provider sees a single block titled
after it, such as "Claude usage left".

The gauge shows the measurements hive already makes on its regular 5-minute
schedule, through provider rotation or the usage reading that runs by default
without it. It never moves or pauses an agent. Each row reflects the account
the hive itself is signed in with for that provider, and it is that plan's
usage, not the hive's own token budget.

The Copilot reading signs in only with the Copilot login the agents use
(`COPILOT_GITHUB_TOKEN`, else the dashboard's Copilot login, else the shared
Copilot CLI config), never with another GitHub token on the host. It is for
display only: no relay or quota guard holds work on it. With provider rotation
on, list `github` under `governor.rotation.providers` to measure Copilot.

Viewers with write access or higher (the owner, merger and read-write) see it;
read-only and anonymous viewers do not. To hide it, untick **Show usage gauge** in the
Overview settings (remembered per browser). To also show it as a small chip in
the header on every page, turn on **Also show the usage gauge in the header**
(`dashboard.subscription_gauge_header`) under Settings → Dashboard. The chip's
needle shows the limit closest to empty across every provider, and clicking it
opens the gauge on the Overview.

While the usage gauge is on, a small block of mini gauges is pinned at the top
right, just under the navbar, whenever the Overview's "Usage left" panel is
off screen: on another section, or once the panel is scrolled away. It has one
horseshoe per provider the hive is signed in with, showing that provider's
total (Claude's weekly limit, Copilot's premium requests); model-specific
limits such as "Weekly (Fable)" stay on the Overview only. Like the Overview
dials, the mini gauges show the share **remaining**: the coloured arc and the
number in the middle are the percentage remaining, amber at 25% remaining or
less and red at 10% or less. Hovering or focusing a gauge shows "Claude · 63%
remaining · resets …"; clicking it goes to the usage panel on the Overview.
The block hides again while that panel is on screen. It flies out of the big
gauges into the corner when they leave the screen and simply fades out on the
way back; with reduced motion turned on it just appears and disappears. It
uses the same readings as the Overview gauge and makes no requests of its own.

If the block is in the way, move it or fold it away. Drag it anywhere in the
window below the navbar with the mouse or a finger, or focus its dotted handle
and use the arrow keys; double-click the handle (or press Enter on it) to put it
back in the corner. The arrow on its right side folds it into a slim tab on the
right edge of the window, whose dot takes the colour of the provider with the
least remaining; the tab opens it again. This browser remembers both choices,
and data refreshes do not change them.

### Signed-in accounts

Viewers with write access or higher (the owner, read-write and merger) see
which accounts the hive's agents use:

- Each **agent card** shows the GitHub account the agents act as (the App bot,
  such as `hive-app[bot]`, or the account behind the hive's token) and the
  account the agent is signed in with at the provider whose plan its backend
  spends, each with its stable ID.
- For those viewers, each
  **Overview** usage row also says "Signed in as" that provider's account, and
  the **mini usage gauges** show it only in the hover tooltip, next to the
  provider name and reset time, never on the gauge itself.

Every provider hive measures is covered:

- **Claude:** the account email Claude Code uses as its login and the account
  UUID. They are read from each agent's own Claude Code record, then the
  shared one.
- **Copilot:** the GitHub login and user ID behind the Copilot token.
- **Codex:** the ChatGPT account email and account ID.
- **Antigravity (`agy`):** the Google account and its Google ID from agy's own
  sign-in.
- **Gemini CLI:** the sign-in the CLI actually uses: the auth type saved in
  `.gemini/settings.json` (`security.auth.selectedType`), else the one its
  environment selects (`GOOGLE_GENAI_USE_GCA`, `GOOGLE_GENAI_USE_VERTEXAI`,
  `GOOGLE_GEMINI_BASE_URL`, `GEMINI_API_KEY`). A Google sign-in shows the
  active Google account and its Google ID; a Gemini API key, or a Vertex AI
  express-mode key (`GOOGLE_API_KEY`), shows "API key (no account login)".
  Vertex AI through application default credentials, a gateway base URL and
  Cloud Shell credentials have no local account record and show nothing, and
  a Google account left over from an earlier login is never shown for an
  agent that now runs on a key.
- **Kiro, DeepSeek and any API-key sign-in:** "API key (no account login)",
  because a key has no account login.

**Muse Code (`muse`)** shows the Meta account email (or display name) from
the saved login. `META_API_KEY` overrides the login; a key set that way or
saved with `muse auth set` shows "API key (no account login)".

CLI backends hive does not measure show their own sign-in, read from the
shared CLI home without a network call:

- **OpenCode, Kilo and Pi:** the `auth.json` entry for the provider the
  agent's model names (`.local/share/opencode/auth.json`,
  `.local/share/kilo/auth.json`, `.pi/agent/auth.json`). An OAuth sign-in
  shows the account email and account ID the CLI records beside it, and
  nothing when it records none; a key entry shows "API key (no account
  login)".
- **Goose, Bob, Aider, OpenHands and Cline:** these authenticate only with a
  key, so they show "API key (no account login)" when one is present: goose's
  `secrets.yaml` or its provider's key variable (nothing for a local provider
  such as Ollama), bob's key variable or managed key file, the key variable of
  aider's model provider, `LLM_API_KEY` or OpenHands' saved key, and the Cline
  worker's API-key provider in `providers.json`.
- **OMP (`omp`):** with `OMP_AUTH_BROKER_URL` set, OMP resolves its sign-ins
  through the fleet's auth broker, so the card says the account is held by
  the auth broker and names the broker's host (no userinfo, path or query).
  The dashboard never contacts the broker or decrypts its credential cache.
  Without a broker, OMP keeps its sign-ins in each agent's `agent.db` SQLite
  store, which the dashboard does not read, so the card shows only the GitHub
  account.

**Omnigent (`omnigent`)** shows only its GitHub account. Hive launches it with
`--server local`, where the account is that of the harness Omnigent picks at
run time; a saved remote-server login (`~/.omnigent/auth_tokens.json`) is not
that account and is never shown. When the dashboard cannot identify an
account, the card shows only the GitHub identity.

Agents on a gateway (a named gateway such as OpenRouter, or the built-in
litellm, vLLM, llm-d and watsonx backends) show the route instead of an
account: the gateway name and kind, the upstream model and endpoint host, and
the key label and watsonx project hive's config records for that gateway. The
endpoint is reduced to its host, so credentials in a URL are never shown.

Only a login and an ID (and, for gateways, the route above) are ever sent:
never a token, key or other credential. A key is recognised by its presence,
never by its value.
The check is made on the server: `GET /api/agents/identity` answers read-only
and anonymous viewers with an empty object, and the `accounts` field of the
usage readings is sent only with the write-tier `GET /api/providers/headroom`.
The identities are refreshed every five minutes.

## Governor card

The dashboard **Governor** card summarizes queue depth, operating mode, budget
posture, and cadence controls for the hive. Its collapsible **PRs by model** nested
sub-section reads `GET /api/governor/pr-models` with the selected `7d`, `30d`,
or `all` window. The nested header keeps the window/sort toggles visible and its
collapsed summary shows the current top-ranked model plus model count. Clicking a
column header in the table sorts by that column (highest first, Model A to
Z; a second click reverses); the rank and PR count toggles clear a column
sort. Each
model row has a **▸ PRs** button that opens that model's pull requests in the
selected window (outcome, review rounds, fix attempts, first pass, author agent
and backend, each linked to GitHub). The list is fetched on demand with
`GET /api/governor/pr-models?window=…&model=<model>` and cached per window and
model.
Each model row's tooltip also shows **Hive review cost**: what the hive's own
agents (reviewers, adjudicator, fixers) are estimated to have spent on that
model's PRs, joined from the cached launch-cost snapshot (see
[Launch attribution](token-tracking.md#launch-attribution)). A note under the
header names the launch-cost window and the spend that could not be tied to any
PR. "—" means no attributed usage, not $0.

The Governor **actionable issues** and **actionable PRs** tiles use the shared
server-side actionable partition described in [Repository card legend, issue
bands, and PR bands](#repository-card-legend-issue-bands-and-pr-bands). Their
subtitles show the per-kind reconciliation from total open work to the
actionable split, and those two results always add back to the Overview
**Actionable now** total.

Governor settings **Features → Auto-Merge** includes the owner-only
**Trusted-author auto-merge** block. It edits
`auto_merge.trusted_authors.{enabled,repos,require_role,require_github_permission,exclude_labels}`
through `/api/config/auto-merge`, with a watched-repo multi-select (no
selection means all watched repositories), role selector, GitHub permission
switch, and excluded-label list.

Governor settings **Features → Review Gate** includes the owner-only
**Only review labelled PRs** toggle with a comma-separated label list. It
edits `review.require_labels` through `/api/config/review`; on, the hive
reviews only PRs carrying one of the labels (enforced in the reviewer kick
list, the review dispatch planner and the hive-review relay — see
[review-swarm.md](review-swarm.md#only-review-labelled-prs-reviewrequire_labels)).
Off (the default) sends an empty list and every open PR stays reviewable.

The cadence table starts each agent row with the same `1`/`0` Agent power
rocker used in the agent settings panel, so owners can enable or disable an
agent from the table; disabled rows are dimmed, and read-only viewers see the
current state without an active control. Per-mode cells are read-only operator
overview cells; continuous modes render as an `∞ continuous` chip, and clicking
a mode cell opens the agent settings dialog to the **Cadences** form where the
operator chooses Off, Interval, or Continuous.
Rows keep the merged/open/closed PR-volume bar, then add compact effectiveness
columns from the same aggregation used by the contributor Operations **Most
effective models** panel: merged PRs, first-pass merge rate, verified-PR run
rate, failure rate, and completed-without-PR ("nothing to ship") rate. Models
that meet the minimum sample (`dashboard.effective_models.min_merged_prs`,
else `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS`, default `5` merged PRs, plus an
optional `dashboard.effective_models.min_runs`) get rank badges;
`dashboard.effective_models.half_life_days` (default 0, off) sets the default
recency half-life behind the score (see
[Model rankings](model-rankings.md#recency-weighting-half_life)); **split by
effort** ranks each model and reasoning effort as its own row. On `/contribute`, Operations-style column headers in Most
effective models, Rankings, and Fleet controls tier limits are keyboard-clickable
sort controls; the selected column and direction are saved in browser
`localStorage`, and a third click restores each card's default live order. The
default row order is effectiveness rank; operators can toggle back to raw PR
count without changing the selected window. The `/contribute` Rankings also
carry public **MTTR** and **Rework** columns (30-day clanker stats; see
[Clanker MTTR and rework](operator-reference/README.md#clanker-mttr-and-rework)),
which sort like the other columns and reflow onto their own line below 1100px.

## Throughput

The Throughput panel is a top-level dashboard section with its own sidebar entry, listed under Overview and Governor; its subtitle uses the small muted dashboard subtitle style. For a plain-language summary see [Throughput](dashboard-sections.md#throughput).

The **Throughput** section (`pr-throughput-section`) summarizes
pull/merge requests and issues across tracked forges. It reads
`GET /api/pr-throughput` for selectable windows and repository filters, keeps
the historical `/api/pr-throughput` path and `pr-throughput-*` element IDs for
compatibility, and reports opened, observed merged, and observed
closed-without-merging terminal states.

Actor attribution splits created, reviewed, and merged/closed activity into
precise buckets:

- `hive`: changes merged or closed by this hive. This includes audited
  sweep/queue/relay/governor paths (`agent_pr_created`, `agent_issue_created`,
  `agent_pr_reviewed`, agent issue comments/claims, relay/sweep merges and
  issue closes) and forge-observed PR terminal events whose `merged_by` actor
  matches this hive's configured identity or GitHub App bot login when no audit
  path exists.
- `human`: any non-bot GitHub login, including maintainers who merge through
  `gh pr merge --admin --squash` or the GitHub UI.
- `other`: non-hive bot accounts only, such as Dependabot, Renovate, GitHub
  Actions, Copilot coding agents, and other `*[bot]` logins.
- `unknown`: terminal observations with no recorded actor/path. Unknown counts
  are kept in the actor matrix as unrecorded evidence but are excluded from the
  trend share math so missing attribution is never mislabeled as automation.

Where each row's counts come from:

- **Created** counts only what the hive opened (`agent_pr_created`,
  `agent_issue_created`, `hive_issue_created`), so its human and other columns
  stay `0`. PRs and issues people open are not counted.
- **Reviewed** — PRs: the hive's own reviews (`agent_pr_reviewed`) fill the
  hive column. The human, other and unknown columns come from
  `pr_review_observed`: when the merged-PR settle scan first sees a PR merged
  or closed inside its window, it reads that PR's reviews (one extra GitHub
  read per newly terminal PR) and records every submitted review the hive did
  not write — approved, changes requested, commented or dismissed — at the
  review's `submitted_at`, classed like merges (`human`, `other` for `*[bot]`
  logins, or `unknown` for a review whose account has since been deleted and
  has no login). The list is cached for later scans of the window and read
  again only when the PR's `updated_at` has moved since — GitHub bumps it on
  review submission, so a review that lands after the first read is picked
  up on the next scan and only the not-yet-seen reviews are recorded. The
  hive's own reviews are
  skipped there so they are never counted twice, pending reviews are ignored,
  and each review counts once by its GitHub review ID across rescans and
  restarts. Issues: the hive's issue comments and claims.
- **Merged·Closed** counts the hive's audited merge/close paths plus the
  settle scan's forge-observed terminal PRs, attributed by `merged_by`.

A person's review is therefore counted once its PR merges or closes, not when
it is submitted: a review on a PR that is still open appears later, in the
bucket of its own `submitted_at`. The settle scan is used rather than the
`pull_request_review` webhook because deliveries can be missed and have no
per-delivery record to reconcile against.

The merged-PR and closed-issue totals that feed the Cost section's
cost-per-merged-PR and cost-per-closed-issue figures (`/api/cost`
`merged_prs` / `closed_issues`) are not re-queried from `/search/issues` on
every collection cycle. `pkg/forgestate.Counts` increments them from
`pull_request closed` (merged) and `issues closed` webhook deliveries whose
actor matches the hive's author and reconciles them against GitHub search once
per `forgestate.CountsReconcileInterval` (one hour), overwriting the webhook
tally. A rate-limited or failed reconcile keeps the last good totals and marks
them stale: `/api/cost` reports `count_stale`, `count_stale_since` and
`count_source`, and the Overview tiles read their open issue / PR totals from
the ForgeState cache when it is ready, exposing `staleSince` on
`/api/status` and `countsStale` / `countsStaleSince` per repository so the page
shows "stale since" instead of zeros.

Issue data comes from the existing issue-request and claim-poller audit stream:
agent-created issues, agent comments/claims as triage/review signals, and
agent issue-close events. Historical human issue creation/review/closure is not
backfilled; the actor matrix and trend chart start accumulating as new audited
or observed events arrive.

The **Hive vs human** tile and expanded trend use the same selected actor role
as the dropdown. The large percent is hive-attributed events divided by
hive + human + other-automation events in the selected window, excluding
unknown actors. For **Merged**, the share covers PR merges plus issue closes;
for **Closed**, it covers PRs closed without merging plus issue closes. The
previous percent compares against the immediately preceding window of the same
length (for example, previous 24 hours for the 24h window).

The expanded trend has a **View** dropdown, remembered per browser:

- **Counts** (default): stacked bars of hive, human and other-automation
  events per bucket, with a count axis and a time axis.
- **Hive share %**: the hive share over a trailing window of about a sixth of
  the selected window. The line breaks where that window had no activity.
- **Share area**: the original 100% stacked area. Every bucket with activity
  reaches full height, so it shows the mix but not when or how much.

Hovering a bucket in **Counts** or **Hive share %** shows its time range and
counts.

## Settings → Knowledge → Connectors

The Knowledge card has a **🔌 Integrations** button that opens an in-app modal for Obsidian setup plus every registered `knowledge.connectors` type. The **Knowledge** tab of the governor config dialog also has a **Connectors** section listing every `knowledge.connectors` entry: name, type, layer, a status pill (`ok`, `syncing`, `error`, `disabled`, or `pending` before the first sync), last sync, pages/facts, and the last error (truncated, full text on hover). Owners also get **Sync now**, **Edit**, **Disable/Enable** and **Remove** per row plus **Add connector**; everyone else sees a read-only table. Add/Edit uses the styled hive dialog with type-specific scope fields and a **Validate** button; credentials are referenced by environment variable name or secret file path only. Saves go through the owner-only `PUT /api/config/knowledge/connectors`. See [Knowledge connectors](knowledge-connectors.md).

## Project Inception and Knowledge

Project Inception is branded as powered by Spektacular with a linked header pill and body note. Knowledge Base collapsed summaries show the total fact count (the same source as the sidebar badge); layer health stays inside the body with a short explanation that layers are knowledge-source scopes for facts.

## Audit Log

The Audit Log viewport defaults to a taller resizable panel. Browser-local height changes are persisted in `localStorage` under `hive.audit.panel.height`, separately from the [section heights](#resize-sections), which size the section around it; the entry cap/search controls remain in the card header area above the scrollable table. The collapsed **sensitive** badge is actionable: it opens the card, applies the visible **Sensitive only** filter for the same 24-hour window as the badge count, and jumps to the first sensitive row.

## Hive Chat

The floating **🐝 Hive Chat** panel is a command-first dashboard assistant. Type
`/help` (or `help`) to render the command registry; the same registry drives
one-line help, `/help <command>` details, examples, and slash-command
autocomplete and argument hints. Current commands are `/help`, `/clear`,
`/search`, `/history`, `/retry`, `/edit`, `/who`, `/agents`, `/beads`,
`/prs`, `/governor`, `/knowledge`, `/jam`, and `/spek`.

`/prs` answers locally from the status snapshot (the same cached rows
`/api/prs` serves, so it costs no GitHub call): the open pull requests grouped
by repo, one row each — `owner/repo#N — title (@author · stage labels · age ·
✅/❌/⏳ CI · approved / changes requested · needs decision · hold · mergeable)`
— under the aggregate count, capped at 25 rows with an "… and N more" footer.
The remainder of the command narrows the list and every filter is a
conjunct: `waiting on review` / `needs review` (not a draft, no approving
review, no outstanding change request), `needs decision` (`stage/085-needs-decision` or
`stage/045-needs-decision`), `hold` (held set or a hold label), `failing ci`,
`mine` (the signed-in viewer) / `by <login>` / `@login`, `repo <owner/repo>` or
a bare `owner/repo` token (the short repo name also works), and `stale`
(untouched for 7 days) / `older than 3d` (`h`, `d`, `w`). Words the parser does
not recognise are reported and ignored, and the list is still printed.

The prompt behaves like a small terminal: `Enter` sends, `Shift+Enter` inserts a
newline, `Tab` completes slash commands, Up/Down cycle prior commands while
preserving the draft, `?` opens the shortcut overlay, `Esc` closes the overlay
or panel, and Cmd/Ctrl+K opens and focuses it. A collapsible left cheat sheet
groups clickable examples for agents, beads/issues/PRs, governor, knowledge,
jam, and Spektacular. Spek/Spektacular examples are enabled when `/api/version`
reports v6/edge; otherwise they are marked `v6/edge`.

Chat UI state is browser-local: transcript, command history, panel size,
maximized/docked mode, cheat-sheet collapsed state, command draft, preferences,
and shortcuts live in localStorage with bounded history sizes. `/clear` clears
the transcript; `/history clear` or the cheat-sheet control clears command
history. `/history <text>` searches command history and `/search <text>`
searches the transcript. `/retry` resends the last prompt, `/edit` restores it
to the draft, suggestion chips seed common prompts, and long/code-heavy output
is collapsible with copy buttons on fenced code blocks. There is no server-side
per-user chat persistence yet because dashboard user settings are not a
general-purpose cross-browser preferences API.

Agent questions are answered from the hive's own agent state (`/api/status`
→ `agents[]`), not by dumping the roster (#14409). Bare `/agents` (or "list
agents") prints the roster, with the block reason inline for every `BLOCKED`
agent. `/agents stuck|blocked|paused|running|idle|failed` filters it: blocked
agents show WHY (`blockedReason`: rate-limit cap, inference auth, policy
stand-down, crash loop, failed starts…) and since when (`blockedSince`);
paused agents show who paused them and why. `/agents <name> [status|why|last|
history]`, `/agents status <name>`, or plain "scanner status" / "status of
scanner" return only that agent's card — state, block reason + since, current
task, last completed turn and its outcome, last kick, last PR/issue acted on,
restart count; an unknown name answers `No agent named X; agents: …`. Natural
language such as "which agent completed last?", "what is scanner doing?",
"why is reviewer-2 blocked?", "when did scanner last run?" and "which agents
are idle?" goes through the same table-driven matcher. An agent question the
matcher does not recognise is handed to the configured chat responder with
the agent state attached as context; without a responder the chat says what
it does understand instead of printing the roster.

### How a message is answered

The server routes every message (`pkg/dashboard/api_chat_router.go`) into
one of three paths, and never discards a message's arguments:

- **Bare command** — `/agents`, `/prs`, `/beads`, `/status` with no
  arguments (or a one-word keyword such as `agents` or `prs?`) prints the
  deterministic summary: the agent roster, per-repo open PR counts, bead
  counts per store, the hive health line.
- **Deterministic argument handlers** — the `/agents` matcher above (and
  the `/prs` filters, #14408) answer the argument vocabularies they
  recognise without a model turn.
- **Grounded answer** — any other command with arguments or plain-words
  question (`/agents what should the hive do next`, `what's waiting on my
  decision`, `which PRs have failing CI`, `what version are we on`) is answered
  by one read-only model turn over a compact snapshot of the hive state the
  dashboard already holds in memory: agents (state, paused/blocked reason,
  awaiting-CI, last kick and outcome, last completed action, last error),
  open PRs (stage labels, review state, requested reviewers, CI and failing
  checks, mergeability, merge verdict, age), actionable issues (stage,
  priority, assignees, age), items parked for a decision, governor mode and
  next kick, system alerts, release/commit and the last landed upgrade. The
  snapshot is scoped to the command's dataset (`/prs …` carries no agents),
  capped at 40 items per list and 24 KiB overall. The model is instructed to
  answer from the snapshot only, to say *"I don't have that data"* rather
  than guess, to cite the agents and `owner/repo#N` items it used, and that
  chat cannot take actions. The turn runs on the governor reviewer endpoint
  (`governor.trajectory`, falling back to `governor.litellm`) with a 25 s
  timeout and at most two turns in flight per dashboard; each attempt writes
  one `chat_grounded_answer` audit line (scope, question, snapshot size,
  outcome). Nothing on this path can mutate hive state.
- **Fallback** — when grounding cannot run (setting off, no reviewer
  endpoint, timeout, backend error, too many in flight) a scoped question
  gets the command's usage naming the reason; it is never answered with the
  bare dump. Unscoped free text falls through to the configured
  `ChatResponder` when one exists, else the "guide agent unavailable"
  message.

**Setting.** `chat.grounded_answers.enabled` (default **true**) gates the
grounded path hive-wide; `chat.grounded_answers.model` overrides the reviewer
model for the grounding turn. `chat.config_assist.enabled` (default **false**)
lets a verified owner's config-shaped message propose one agent config change,
or one hive-wide `governor.explain_mode` or `backends.deny` change with the
agents it affects, as a card to apply or review; `chat.config_assist.model` picks the model for
that proposal turn and falls back to `chat.grounded_answers.model`, then the
reviewer model. Both are set on the owner-only Settings, Features, Chat,
Config assist panel; other roles see an owner-only note there instead of the
controls. See [operator-reference.md](operator-reference.md).

Markdown is rendered from escaped input only: bold, inline code, code fences,
links, GitHub-style `@mentions`, and `#issue` / `owner/repo#N` references are
decorated after escaping. Repeated or long `Status heartbeat` output is folded
to avoid burying the conversation.

`/who` reads `GET /api/presence`. Authenticated users see display-safe
usernames/display names, GitHub avatars for plain GitHub handles, and active vs.
idle state derived from the existing focus-aware presence heartbeat. A local
dashboard with no authenticated identity does not reveal other sessions and
shows only `local`.

## Repository card holds

Repository cards show held issues and PRs beside the actionable pills. A user
who owns the hive, owns the repository, or has GitHub `write`, `maintain`, or
`admin` permission on that repository can click the `⏸ Hold` chip to add a hold
or the `▶ Release` chip to remove one. The server always re-checks that
permission before mutating labels. Adding
a hold applies the hive's canonical `hive-pause/<hive-id>` label. The name
deliberately avoids the substring `hold` so it is matched exactly. Removing a
hold only removes the label(s) that are actually causing the hold
(`hive-pause/<hive-id>` and/or the generic hold labels such as `hold`,
`on-hold`, or `hold/review`). The hive-specific canonical hold is
`hive-pause/<hive-id>`; the former `hive/<hive-id>` provenance label is retired
(#12539) and the boot sweep removes it from open items. On upgrade, Hive writes
`/data/hive-hold-migration-<hive-id>.json`: audit-backed dashboard holds are
copied to the new label, agent-provenance-only items become actionable, and
ambiguous legacy labels stay held under `hive-pause/<hive-id>` for operator
review. The card-level `⏸ pause` / `▶ resume` control uses the same permission
rule.

## Repository card legend, issue bands, and PR bands

The collapsible **Overview** section above Projects summarizes the issues and
PRs of the selected repository view. Its SVG charts take every slice from the
server's your-turn decision (see below), so their totals match the Overview
tiles and respect the Overview settings repo filter without a separate API
call. A compact KPI strip renders the partition as an equation: **Total open
issues + Total open PRs = Actionable now + Your turn + Waiting on someone else
+ Held + Blocked + Outside**. This is the same partition used by the Governor
actionable issue/PR subtitles. **Total open issues** and **Total open PRs** are
forge totals for the selected configured repositories from the existing scanner
tick: open GitHub issues exclude pull requests, while open GitHub pull requests
include drafts. Their subtitles show the per-kind terms without repeating the
headline total.

Both totals are the size of one canonical per-refresh open-items set,
`/api/status.openItems` (server-side: every listed open issue and PR per
repository with its bucket, built from the enumeration snapshot, the ForgeState
cache items and the last-good copy — counted items, never a separately fetched
total; a repo that reports more than it lists surfaces the remainder as
`unlistedIssues` / `unlistedPrs` and a **+N not yet listed** badge instead of
inflating the total). The left-nav **Overview** pill reads `BP = issues/PRs` —
*board pressure*, the open issues and PRs the configured repos put on this
hive's board. It shows the same two values as the tiles when counts are
available, with the stale or restart note in its tooltip for last-good counts.
`BP = —/—` means at least one count is unavailable; `BP = 0/0` means the
counted board was empty. The Hive activity monitor still lists the available
items and marks the counts stale when the scan is incomplete. The
`/api/stage-tracker` response includes `open_counts_stale_reason` in that case.
The Overview pill stays hidden until status arrives and keeps updating when
the KPI strip is off.

The equation is an exact partition: every open issue and pull request counts in
the first term it matches, so the issue equation and the PR equation each sum to
their open counts. With the Overview card the term tiles count the card's
groups instead, including **Needs a person** (key `your-turn`). The separate,
hive-wide **Your turn** tile is not part of the equation. It counts the stage
tracker's `your_turn` set — the same number as the topbar pill, the sidebar
badge and the activity monitor chip; see
[Overview](dashboard-sections/overview-and-metrics.md#overview).
The terms, in the order they are tried:

1. **Your turn** — every item the server decided is waiting on a person (the
   N plus M of the Projects inbox), including held, parked, outside and
   agent-filed items. A parked `needs-decision` issue counts here, not in
   Outside.
2. **Waiting on someone else** — the items the charts put in the slice of the
   same name: a hold whose sources include `person` or `dashboard_pause`, a hive
   `needs-human` PR still within the adjudicator wait, a PR whose Hive review
   asked one named person to decide (for three days, see the review-swarm row
   below), a PR waiting on a fix after a person answered its review, an issue
   awaiting reporter confirmation, an issue an open PR covers, and a `blocked`
   issue with an open GitHub blocked-by link. The PR breakdown names each cause:
   held by a person or paused, within the adjudicator wait, review asked a
   named person, a person answered the review, and waiting for another reason
   for any row no rule names.
3. **Held** — any other item with a hold.
4. **Blocked** — a PR with a blocked verdict, merge conflicts or failing CI.
5. **Outside** — the remaining items the scanner filters out, and draft PRs.
6. **Actionable now** — the rest; the shared server-side count the Overview KPI
   and the Governor collapsed split read.

The following tiles expose issue/PR splits such as `13 = 5 issues + 8 PRs`, and
the operator glyphs between cards make the full strip read like `41 TOTAL OPEN
ISSUES + 17 TOTAL OPEN PRS = 13 ACTIONABLE NOW + 4 YOUR TURN + 6 WAITING ON
SOMEONE ELSE + 13 HELD + 2 BLOCKED + 22 OUTSIDE`. The Your turn, Waiting on
someone else and Outside terms carry a ⓘ breakdown in `/api/status` as
`actionableNow.equation.terms[].breakdown[]`; `actionableNow.outside.breakdown[]`
has each Outside row naming the count, rule, current setting, and how to change
it for this hive. The Outside rows cover hard-suppress labels
(`stage/045-needs-decision` with its retired pre-045 `stage/085-needs-decision`, `needs-decision` / `needs-direction` spellings, `needs-spec`, and `needs-human`) only for
items that are not your turn, exempt labels from `governor.labels.exempt` plus
permanent exempt labels, reporter-trust triage from
`project.issue_filter.reporter_trust`, agent proposal filtering from
`project.issue_filter.agent_proposal`, require-label filtering from
`project.issue_filter.require_labels`, standing hive advisory/meta issues,
bot Dependency Dashboard issues, draft PRs, exempt PR labels, and
hold-adjacent/other remainder rows. See [Outside buckets](#outside-buckets)
for the bucket-by-bucket rules and [labels-and-control-signals.md](labels-and-control-signals.md)
for the label semantics behind hold, exempt, and hard-suppress signals. Its
`actionableNow.issues` and `actionableNow.prs` splits always sum to
`actionableNow.total`. Clicking the separate **Your turn** tile opens the same
Your turn list in the activity monitor as the topbar pill, the sidebar badge
and the monitor chip; the equation tiles filter Projects to the items they
count. No tile or filter on the Overview is labelled blocked/needs-human
any more.

Operators can view each Issues or PRs panel as a donut, pie, horizontal bar,
single 100% stacked bar, line/spark trend, or age histogram. Every shape plots
every item in exactly one slice, taken from the server decision rather than from
the item's band. The slices, in plot order, are listed in `/api/status` as
`overview_slices`, and each issue and PR row carries its slice as `chart_slice`:

- **Your turn** — the items of that kind that are your turn, except `CLOSE`.
- **To close** — the `CLOSE` items (the inbox header's `· M to close`).
- **Waiting on someone else** — not your turn, and gated as under term 2 above.
- otherwise the band the item gets with the waiting, agent-filed and done rules
  skipped: Unclaimed or Claimed for an issue; Merge-eligible, Blocked, In review,
  Open or Draft for a PR.

Parked issues are plotted (they are `nonActionableIssues` rows), and so is every
other non-actionable row that is your turn or waiting on someone else; other
non-actionable rows stay unplotted. The charts no longer have Parked, Needs
triage or Confirm & close slices; the repository cards keep those bands.
Hovering a chart element, an Overview legend row, or a repository-card band
header shows its rule from the Go specs carried in `/api/status` as
`overview_slices` (charts) and `overview_bands` (cards). Each issue and PR row
carries `band`, `signals`, `stale`, `held`, `chart_slice` and `overview_term`
(its equation term); the browser does not classify labels or timestamps again.
Full SSE updates carry the same fields.


### Outside buckets

The Overview and Governor `outside` ⓘ tooltip uses this server-side table. The
Settings → Labels panel repeats it as **Triage buckets: what counts as outside**
and exposes the editable rows.

| Bucket | Definition | Rule/config source | How to change |
| --- | --- | --- | --- |
| `needs-decision` (shown as "needs human decision") | Issue is parked for a maintainer ruling. | `stage/045-needs-decision` always (and the PR-only `stage/085-needs-decision`, which a pre-045 issue may still carry), plus labels in `project.issue_filter.hard_suppress_labels.needs_decision` / `.needs_direction` and the retired `needs-decision` / `needs-direction` spellings until the reconciler migrates them ([#12683](https://github.com/hivecommons/hive/issues/12683)). | Settings → Labels → Triage buckets, or edit `hive.yaml`. |
| `needs-spec` | Issue needs specification or acceptance criteria. | Labels in `project.issue_filter.hard_suppress_labels.needs_spec`; default `needs-spec`. | Settings → Labels → Triage buckets, or edit `hive.yaml`. |
| Exempt labels | Issue or PR carries a deny-list label and is never agent work. | `governor.labels.exempt` plus permanent labels such as `do-not-merge`. | Settings → Labels → Exempt labels, or edit `hive.yaml`. |
| Reporter triage | Reporter trust is enabled and the issue author is not trusted yet. | `project.issue_filter.reporter_trust` trusted associations/logins and untrusted required labels. | Settings → Labels → Reporter trust. |
| Project issue filter | Issue lacks every required allow-list label. It carries `stage/005-excluded` (reason `outside the pipeline: filtered`), and a `/hive approve` on it names the label that would admit it. | `project.issue_filter.require_labels`. | Settings → Labels → Required labels. |
| Agent proposal | A non-human strategist or outreach proposal lacks an approved-direction label, human assignee, or acknowledged split parent, and the self-authorization hold is on for the repo (the gate is skipped where the hold is off, such as ACMM L6 or a per-repo override). The Activity Monitor reason is `Agent proposal awaiting approved-direction`. | `project.issue_filter.agent_proposal` (omitted for defaults; `agent_proposal: {}` disables the gate). | Edit `hive.yaml`; see [Agent-filed direction proposals](agent-configuration.md#agent-filed-direction-proposals). |
| Standing meta/advisory | Hive's own advisory report or issue labelled `hive/advisory`; it is coordination state, not work. | Fixed scanner rule: advisory title/label. | Rename/close the advisory, or remove the advisory label if it should become work. |
| Dependency dashboard | Bot dependency dashboard control panel, not a concrete task. | Fixed scanner rule: Renovate/Dependabot-style bot author plus Dependency/Renovate Dashboard title. | File concrete child issues or close/rename the dashboard issue. |
| Draft PRs | Pull request is open but marked draft. | GitHub draft state. | Use GitHub's **Ready for review** action. |
| Hold-adjacent/other | Safety remainder for open items that did not match a named actionable, held, blocked, or outside classifier. | Fixed scanner fallback. | Check labels and scanner rules; add a dedicated classifier if the remainder is meaningful. |

A standing meta issue (bot Dependency Dashboard, Hive Advisory Report) derives
`stage/005-excluded` (reason `standing meta issue, not work: <bucket>`) rather
than a work stage, in the sweep and out of cycle: a `needs-human` a triage bot puts
on a Dependency Dashboard used to park it at `stage/045-needs-decision`
(projectbluefin/gutenprint-printer-app#45). The stage writer takes such a 045
off; the bot's own labels stay.

The Issues and PRs panels link directly to `/api/overview/issues.csv` and
`/api/overview/prs.csv` by default, or to the matching `.json` endpoints when
JSON export is selected; non-empty legend rows add a `slice` query filter (the
rows that slice counts) and repo-filtered views add one or more `repo` query
filters. Exports use the current cached snapshot and the same Go classifier as
the page, so a download reflects the latest server state even between page
updates. Automation can use the corresponding `.json` endpoints and optional
`band`, `slice`, `repo`, `stale`, and `held` filters. The issue export lists every
open issue, including the non-actionable rows (parked, reporter-triage,
reporter-confirmation, covered-by-PR, exempt and the like): a row with no band of
its own is exported with band `outside` and its `bucket`. Every row of both
exports carries its ownership decision as `your_turn`, `verb`, `reason_code`, `inbox_rank`,
`reason` and `waiting_elsewhere`, plus its chart `slice`. The Overview card's
place for the row comes last: `card_band`, `card_group`, `card_reason` and
`card_reason_code` (see [Overview](dashboard-sections/overview-and-metrics.md#overview)),
and on the issue export `card_churn_prs`, the pull requests behind an issue
churn row (empty on every other row; in the CSV, `owner/repo#N state link`
entries separated by `;`).
The `card_band` and `card_group` query filters (repeatable) keep only the rows
in those card bands or groups (`card_group=your-turn` is the **Needs a
person** group), and the `.json` exports add `card_bands[]`,
`card_groups[]` and `card_remainder`, counted over the rows returned (an item
listed twice counts once; `card_remainder` is 0 when the export filters rows).
Cookie sessions work directly; token-authenticated
pages include their API token in the download link's query string.
A link shared outside the dashboard (for example in an advisory digest on a
GitHub issue) carries no session, so an unauthenticated browser that opens it
gets the hive's sign-in page and is returned to the same export after signing
in; non-browser API clients still receive the `{"error":"unauthorized"}` JSON 401 (#21120).

The Overview header's ⚙️ popover stores browser-local chart preferences under
`hive-overview-charts`: which chart types are in rotation, whether the carousel
is enabled, the 5-second to 5-minute interval, transition style, duration, donut
label mode, KPI visibility, export format, and the bounded
client-side line/spark history. The repo multi-select is stored separately under
`hive.overview.repos`, with All/None shortcuts and an Org shortcut when the
hive spans multiple GitHub organizations. The default remains donut-only with
the carousel off, a 30-second interval, fade transition, normal duration, KPI
strip on, CSV exports, and all repos selected.
Manual arrows and dot indicators are available even when timed rotation is off;
timed rotation pauses while the panel is hovered or the tab is hidden, and
reduced-motion users get instant swaps.

The **Projects** section uses a consistent card header grid: reorder grip, truncated repository name, status badges, labelled auto-merge switch, spacer, and actions. It also includes a compact, collapsible pill legend. It is
stored per browser in `localStorage` and uses the same pill classes as the cards,
so theme changes update the legend automatically. The legend lists the issue
and PR bands (rendered from the shared band table, each with its rule as a
tooltip), issue held pills, plan chips, hold/release controls, issue state
glyphs (`⛔`, `❓`, `👤`, `✓`, role badges, stale `🕒`) and PR states (`✓`,
`◐`, `⚠`, held `⏸`, failing CI `✗ CI`, conflicts `⑂`, stale `🕒`,
reviewed `💬`, auto-merge `🔀`, agent role badges, review-class badges
such as `FIX`, and the red `sentinel` pill). Every legend pill shows its glyph,
if it has one, followed by an uppercase word (for example `⚠ HUMAN`,
`⏸ HELD`, `⑂ CONFLICT`, `👍 APPROVED`); the card rows keep the compact
glyph-only form. A PR that carries the configured
sentinel alert label (`sentinel.label`, default `sentinel-alert`, matched
case-insensitively) is drawn red on its card, status chip and main pill, whether
it is listed as held or open; red wins over the held, needs-human and merge
colours, and the row keeps its other chips. The sentinel flagged it for a
possible security override, privilege escalation or codebase damage, and Hive
will not merge it until a maintainer reviews it and removes the label. Trusted
authors normally get a sentinel comment rather than the label, so their PRs are
usually not red. The label name reaches the page through `/api/role`
(`sentinel_label`, every role); until it is known no row is drawn red. Repository cards also show a labelled auto-merge switch: it is effectively off below the L6 level in force for the repository, switching the hive to L6 turns it on for every active repo except one held below L6 with `project.repo_policies[].acmm_level` ([#28676](https://github.com/hivecommons/hive/issues/28676)), and owners may toggle individual repos afterward.

Actionable issue pills are grouped client-side for display only; enumeration,
holds, filters, ranking, and agent kick behaviour are unchanged. Bands are
named after the action the operator should take (or an explicit "nothing
needed"), not after how the dashboard classified the issue. Each issue appears
in exactly one band, while non-winning states remain as badges on the pill:

1. **Unclaimed** (`unclaimed`) — no other band matched: nobody is assigned,
   nothing claimed it, and no human gate applies. This does not by itself mean
   agents will pick it up.
2. **Claimed** (`claimed`) — a claim is a comment; the `stage/020-claimed` /
   `stage/030-pr-in-progress` label is a mirror Hive keeps in sync (the retired
   `claimed` and `hive/in-progress` spellings are still recognised for the
   migration cycle). The display band also recognises assignees and any
   `hive/claimed-by-*` label — the generic `hive/claimed-by-human`, an
   agent's `hive/claimed-by-<agent>` and the retired per-login spelling
   alike; the claimant's login is shown from the claim record, not the label.
3. **Needs triage** (`triage`) — an `agent/<role>` label and no human has
   acknowledged the proposal under #5117: no `approved-direction` label and no
   human assignee (the snapshot's `human_acknowledged`; a human *comment* only
   satisfies the PR-time gate and is not in the payload). Acknowledge it, or
   close it. Once acknowledged the issue falls through to Unclaimed/Claimed
   with the role badge still on the pill.
4. **Parked** (`parked`) — the parking labels and `blocked` by default:
   `needs-human`, `stage/045-needs-decision` (plus its retired pre-045
   `stage/085-needs-decision`, `needs-direction` / `needs-decision` spellings
   until the issue stage reconciler migrates them), `needs-spec` and `blocked`. `blocked` parks an issue only while the item it names is
   still open — whether it is blocked is read from GitHub at every listing
   and before every claim, not remembered
   ([#29179](https://github.com/hivecommons/hive/issues/29179)) — so the
   issue stops being parked the moment that item closes (the label itself
   can stay on until the sweep takes it off — the sweep runs every five
   minutes, and only its comment budget, forty blocked issues read per
   pass, can stretch that), and a `blocked` with nothing behind it parks
   nothing; the Your turn decision
   still tells a block on another
   item (waiting elsewhere) from one nothing explains (`blocked_unexplained`)
   ([#12376](https://github.com/hivecommons/hive/issues/12376)).
   `2-discussing`, `Epic` and `needs-triage` do not place an issue here by
   default; their row glyphs remain. Parked issues listed under
   `nonActionableIssues` carry band `waiting` too, and the card draws them as
   ordinary issue rows: the same plan, design, hold and linked-PR controls and
   the same stale dimming as an unclaimed row, and they stay listed when an
   Overview band filter covers the band. The band key is still `waiting`; the
   title says the state, not whose turn it is.
   The `blocked` row signal (⛔) says where the reason comes from. With open
   GitHub "blocked by" links (the snapshot's `depends_on`, filled for
   actionable issues only) it reads `blocked by owner/repo#12, owner/repo#15`:
   open links only, in a stable order, with the bare label signal dropped. With
   only the `blocked` label it reads `labelled blocked — the label records no
   reason; see the issue`, which stays true when the links were not read:
   blocked-by links are read for actionable issues only, so a held or parked
   issue shows the label-only text even if it has open links. The card's
   BLOCKED pill (drawn when `blocked` is a waiting label, not on held rows)
   shows that server text first on hover, followed by the row's other signals;
   the pill legend entry points there.
   A held issue (any hold label, the server's `held`) is parked too, with the
   chip `hold` when no parking label names a better one: the stage engine
   leaves it "Open · hold" and agents do not act on it until the hold goes
   (projectbluefin/utah#551 sat in Unclaimed).
5. **Confirm & close** (`close?`) — labels such as `hive/already-done`,
   `hive/covered-by-pr` (or `stage/040-covered-by-pr` and any later mirrored
   PR stage), and `hive/likely-done`: an agent believes the work landed;
   verify and close. An issue also labelled `hive/verified-open` (the
   agent's verdict that the referenced PR did not finish the work) is not in
   this band because of `hive/likely-done`; it falls through to its usual band.
   Nor is an issue that is parked and whose only done label is
   `hive/likely-done`: the park is the later, stronger word
   (projectbluefin/common#1328, an RFC parked on `needs-decision`). Other done
   labels still apply. When the only done evidence is `stage/040-covered-by-pr`
   (or a later mirrored PR stage), the ✓ signal reads `covered by an open PR
   (stage/040) — check it merged before closing`, not `already done`.
   `hive/verified-open` and `hive/already-done` are not worn together for
   long: the issue stage sweep keeps the later verdict and removes the other.

Precedence is confirm & close → parked → claimed → needs triage → unclaimed,
so a label that parks an issue beats an assignment and done beats all other display states.
Within each band, issues the server marked your turn come first, then issues
sort by `updated_at` oldest first. The issue breakdown
also shows `N no activity > 14d` for actionable issues older than the stale
threshold.

Operators can tune only the display taxonomy under `dashboard.issue_bands`:

```yaml
dashboard:
  issue_bands:
    waiting_labels: [needs-human, stage/045-needs-decision, stage/085-needs-decision, needs-direction, needs-decision, needs-spec, blocked]
    done_labels: [hive/already-done, hive/covered-by-pr, hive/likely-done]
    stale_days: 14
```

These settings deliberately do not reuse `governor.labels.exempt`,
`contribute_skip_labels`, or `project.issue_filter`; those decide work
eligibility, while issue bands decide how the dashboard describes already
enumerated work. Linked-PR badges render from the `linked_prs` payload and are not inferred by the card.

PR pills are also grouped client-side for display only. Open and held PRs appear
in exactly one band; held PRs are no longer appended after the actionable list.
First match wins for classification:

1. **Gated** — `needs-human`, held, `stage/085-needs-decision` (or the retired `needs-decision`),
   `2-discussing`, or configured `dashboard.issue_bands.waiting_labels`
   (by default these include `blocked`, so a PR labelled `blocked` is Gated
   and its Your turn row is `pr_gate_label`).
2. **Merge-eligible** — merge verdict `eligible`, or queued for Hive
   auto-merge with no failing CI. A queued PR with failing CI is Blocked
   instead; an `eligible` verdict still wins, because the sweep only returns
   it when the failing checks are not required.
3. **Blocked** — merge verdict `blocked`, conflicts (`mergeable: no`), or
   failing CI with failing check names (including queued PRs with red CI).
4. **In review** — merge verdict `outstanding` (not a hand merge), a recorded Hive review link,
   or a GitHub review decision (see below).
5. **Draft** — draft PRs.
6. **Open** — everything else.

The display order is gated → merge-eligible → blocked → in review →
open → draft. Within a band, PRs the server marked your turn come first, then
PRs sort by oldest `updated_at`, then review class
(`fix`, refactor/docs or unknown, `tests`), oldest `created_at`, and PR number.
The PR snapshot includes `updated_at` specifically so this order can match issue
band aging without extra GitHub API calls. The existing
`dashboard.issue_bands.waiting_labels` and `stale_days` settings are reused for
PR display; changing them does not alter enumeration, holds, review, or merge
queueing.

## Your-turn decision

Every issue and PR row in the status payload carries an `ownership` object,
decided on the server once per status refresh (hivecommons/hive#11507):
`your_turn`, and for your-turn items the `verb` (`INSPECT`, `DECIDE`,
`STEER`, `SPEC`, `REVIEW`, `TRIAGE`, `ADMIT`, `CLOSE`), a stable
`reason_code`, a one-line `reason`, the resolving `action` when the dashboard
already offers one (`release_hold` or `release`), and `inbox_rank`, the item's
position in the inbox across all repositories (grouped by verb in that order,
then least recently active first). A `release` action also carries the exact
`release_tag` and immutable `release_target` from Hive's trusted owner-step
marker. Consumers read these fields and never re-derive them from labels or bands.
The decision makes no GitHub API calls (the newest person comment it reads
on an untrusted reporter's issue comes from the issue enumeration: from the
comment list the reporter-trust wait notice scan already read that pass, or
else one read of the last comments page, repeated only when the issue's
`updated_at` or comment count moves and capped at 10 reads per repository
per pass; an unreadable thread keeps the last comment read, or `ADMIT`
when there is none); the only local
write is the first time a refresh saw a hive PR with `needs-human`, kept in
`/data/ownership-state.json` so the adjudicator's four-hour wait survives a
restart.

### What "your turn" means

An item is your turn only when no agent lane will move it at the repository's
current autonomy level without a human action. The decision accounts for the
repository's effective ACMM level (the hive level, lowered by a
repository-policy override), whether agent-filed proposals need acknowledgment
(the self-authorization hold, resolved at the repository's level in force),
the sources of any hold, reporter trust, which parking label an issue carries,
whether an issue Hive verified as done could not be closed, and whether the
adjudicator lane has already passed on a pull request. It reads only the
status snapshot, so it never calls GitHub, and it never changes how Hive
admits, routes, claims, reviews, merges or closes anything: it only decides
what the dashboard shows.

**Verbs.** Exactly one of: `DECIDE` (parked for a decision), `STEER` (parked
for direction), `SPEC` (parked until it has a spec), `REVIEW` (a person must
review: a `needs-human` issue, an agent PR held by the level gate, a
human-authored `needs-human` PR, an agent PR re-escalated after the
adjudicator's pass, or an item the safety net surfaced), `TRIAGE` (an
agent-filed proposal awaiting acknowledgment), `ADMIT` (an untrusted
reporter's issue awaiting an admission label, unless a maintainer already
replied or it is a design proposal; see the table below), `INSPECT` (a sentinel-flagged
PR) and `CLOSE` (an issue Hive verified as done but could not close, an issue
whose reporter confirmation has gone unanswered for the stale period, a PR
the adjudicator recommended closing, or a contributor PR the supersession
sweep found superseded by a merged PR and left for a close/keep-open
decision). `CLOSE` items always sort after every other verb.

**Reason codes.** Every your-turn decision carries exactly one code from a
fixed set; tests, the review-queue tool and the audit entries key on the code,
so the reason text can change without breaking them.

| Reason code | Verb |
|---|---|
| `sentinel_flagged` | `INSPECT` |
| `parked_needs_human` | `REVIEW` |
| `parked_needs_direction` | `STEER` |
| `parked_needs_decision` | `DECIDE` |
| `parked_needs_spec` | `SPEC` |
| `open_for_discussion` | `DECIDE` |
| `untrusted_reporter` | `ADMIT` |
| `decided_not_admitted`, `agent_finding_not_admitted`, `person_issue_not_admitted` | `ADMIT` |
| `issue_churn` | `DECIDE` |
| `reporter_confirmation_stale` | `CLOSE` |
| `verified_done` | `CLOSE` |
| `cited_lines_gone` | `CLOSE` |
| `agent_filed_unacknowledged` | `TRIAGE` |
| `level_gate_hold`, `outreach_hold`, `policy_hold`, `hold_source_unknown` | `REVIEW` |
| `hive_pr_needs_human` (L3–L4) | `REVIEW` |
| `adjudicator_wait_elapsed`, `reviewer_unavailable` | `REVIEW` |
| `adjudicator_recommended_close` | `CLOSE` |
| `superseded_recommended_close` | `CLOSE` |
| `abandoned_recommended_close` | `CLOSE` |
| `superseded_extra_files_review` | `REVIEW` |
| `adjudicator_reescalated` | `REVIEW` |
| `adjudicator_handed_off` | `REVIEW` |
| `person_pr_needs_human` | `REVIEW` |
| `review_requires_human`, `review_rejected`, `review_dispatch_hold`, `review_loop_cap`, `review_answered_required_check_missing` | `REVIEW` |
| `bot_pr_review_changes`, `bot_pr_review_rerun` | `REVIEW` |
| `bot_pr_optional_red` | `DECIDE` |
| `workflow_runs_held` | `DECIDE` |
| `stale_safety_net` | `REVIEW` |
| `run_checkpoint`, `run_stale_plan`, `run_stage_exhausted` | `REVIEW` |
| `approval_pending` | `REVIEW` |
| `blocked_unexplained` | `REVIEW` |
| `blocked_owner_action` | `REVIEW` |
| `review_decision_required` | `REVIEW` |
| `pr_gate_label` | `REVIEW` |
| `hand_merge_required` | `REVIEW` |
| `hand_merge_runs_awaiting_approval` | `REVIEW` |
| `hand_merge_required_check_missing` | `REVIEW` |
| `ci_reporting_stalled` | `REVIEW` |
| `merge_gate_failed_run` | `REVIEW` |
| `hive_pr_fix_stalled` | `DECIDE` |

**Ownership by level.** "Parked" means an issue in one of the four hard-suppress
buckets the scanner records (`needs_human`, `needs_direction`,
`needs_decision`, `needs_spec`; default labels `needs-human`, `needs-direction`,
`needs-decision`, `needs-spec`, which owners can rename: the bucket decides).
**Yours** is your turn with the verb shown; **Not yours** shows no marker; **—**
means the situation cannot occur at that level.

Where a row turns on an ACMM level, the level is the one in force for the
item's repository — the hive's level, lowered by a repository-policy override
(`project.repo_policies[].acmm_level`, hivecommons/hive#28677) — so a
repository held below the hive's level keeps the rows of its own level: on an
L6 hive, a hive PR with `needs-human` in a repository held below L5 is a
person's at once, with no adjudicator wait and no adjudicator-recommended-close
row, and an agent PR opened in a repository held at L3–L5 carries the level
gate's hold exactly as it would if the whole hive ran at that level. The
self-authorization hold row is no exception: the hold, too, is resolved at
the level in force for the repository — on by default below L6, off at L6 —
so on an L6 hive a repository held below L6 keeps the hold on, and an
agent-filed issue there is yours to triage. The repository's own hold switch
(`project.repo_policies[].self_authorization_hold`), or the hive-wide
`github.self_authorization_hold` override, can turn the hold on or off at any
level.

The PR rows below have two additional exceptions at every applicable level.
A person's PR carrying `needs-human` waits on the hive (`fork_rehome_takeover`)
when its current head has a recorded fork-rehome refusal, maintainer edits are
now allowed, and the takeover guards are clear. The takeover is refused, and
the PR stays a person's, while adoption is off, the review on the current head
hands it to a person, or only fork-guarded checks are red. A
`ready-for-review` or `decision-needed` gate that the stage record attributes
to the hive itself is not a takeover hold; the same gate applied by a person,
or one the record cannot attribute to the hive, still is. The gate still parks
the row while the engine takes the fork over through it (the ownership pass
reads the hold-class label before this wait), so the item keeps its decision
row until the takeover's copy pull request closes the original. An owner-authored PR
with a `requires_human` review hold waits on a second trusted account
(`review_second_approver`) once its author has recorded an approval decision on
the current head after the question; when somebody else recorded it, the row
asks for the approval they can leave. The second account can lift the review hold
with a GitHub Approve review or `/hive approve`. Nothing notifies that
account, so the wait is bounded: after three days with no second approval the
row returns to a person's turn, asking the operator to bring a second trusted
account to the head. An unanswered question keeps its normal ownership,
including the named-decider window and fix-cycle-cap rules.
Contributor-authored PRs with a recorded approval decision still ask for the
approval that releases their hold.

| Item | L1–L2 | L3–L4 | L5 | L6 |
|---|---|---|---|---|
| Unclaimed issue filed by a person | Not yours — backlog | Not yours — backlog, or a lane will act | Not yours — a lane will act | same |
| Issue filed by an agent, not yet acknowledged, while the self-authorization hold is active (by default below L6) | — (no agent files issues) | Yours — `TRIAGE` | Yours — `TRIAGE` | Not yours by default (agents self-authorize); Yours — `TRIAGE` when the hold is configured on |
| Issue from an untrusted reporter awaiting an admission label | Yours — `ADMIT` | same | same | same |
| Same, carrying `stage/018-open-for-discussion` (a design proposal) and not `approved-direction` | Yours — `DECIDE` (`open_for_discussion`: "Design proposal open for discussion: decide or close"; admitting it is still a separate step) | same | same | same |
| Same, neither a design proposal nor carrying `approved-direction`, where the newest comment by a person is by an `OWNER`, `MEMBER` or `COLLABORATOR` who did not file the issue, and is younger than the stale period. Bots, Hive's own accounts, slash commands (a first line starting with `/`) and comments carrying a `<!-- hive:` marker do not count as a person's comment | Not yours — waiting on someone else. When the comment mentions exactly one login besides the reporter, the commenter and bots (mentions in code and quoted lines are ignored), the reason names it ("Waits on jeefy: maintainer castrojo asked on Nov 16"; the year is added when it is not this year); otherwise "Maintainer castrojo replied on Nov 16; waiting on a reply". A newer comment by anyone else, the reporter included, or the stale period passing makes it `ADMIT` again | same | same | same |
| Issue the issue filter (`project.issue_filter.require_labels`) refuses that carries `approved-direction` (a `/hive decision` or `/hive approve` applies it, not the filter's label) | Yours — `ADMIT` (`decided_not_admitted`; the reason names the labels that admit it) | same | same | same |
| Agent-filed issue the issue filter refuses, where the TRIAGE row above does not apply (agents self-authorize, by default at L6) | — (no agent files issues) | — (TRIAGE applies) | — (TRIAGE applies) | Yours — `ADMIT` (`agent_finding_not_admitted`: admit it, or close it if it no longer applies) |
| Person-filed issue the issue filter refuses, undecided (only the missing `require_labels` keeps it out: holds, exempt, tracking, `blocked`, parks, reporter confirmation, reporter triage and standing dashboards are decided before the filter and keep their own rows; a bot's issue stays Not yours) | Yours — `ADMIT` (`person_issue_not_admitted`: admit it so the hive works it, or close it) | same | same | same |
| Parked: `needs-decision` / `needs-direction` / `needs-human` | Yours — `DECIDE` / `STEER` / `REVIEW` | same | same | same — no lane ever takes a parked issue |
| Parked: `needs-spec` | Yours — `SPEC` | same | same | same |
| Agent PR held by the level gate (decided from the hold's recorded source, not from the repository's level) | — (no agent opens PRs) | Yours — `REVIEW` | Yours — `REVIEW` | A level hold placed before the level was raised stays until released: Yours — `REVIEW`. Outreach-lane PRs keep their hold: Yours — `REVIEW` |
| PR with a hold whose sources include `person` | Not yours — own parking | same | same | same |
| Hive PR with `needs-human`, adjudicator has not passed | — | Yours — `REVIEW` | Not yours until the adjudicator wait rule elapses, then Yours — `REVIEW` | same |
| Hive PR with `needs-human`, adjudicator recommended close, PR still open | — | — (no adjudicator lane below L5) | Yours — `CLOSE` | same |
| Hive PR re-escalated with `needs-human` after an adjudicator pass | — | — | Yours — `REVIEW` | same |
| Contributor PR the supersession sweep detected as superseded by a merged PR, without `hive/keep-open` | Yours — `CLOSE` (`superseded_recommended_close`: close as superseded or keep open, whether or not `supersession_sweep.close_contributor_prs` is on) | same | same | same |
| Same, but the PR touches files the merged PR did not | Yours — `REVIEW` (`superseded_extra_files_review`: names the extra files; keep open recommended until the extra change is reviewed) | same | same | same |
| Contributor PR flagged abandoned by the idle clock (`governor.labels.stage.abandon_after`: parked at 071 or at an `adoption-stalled:` 085 with no outside activity past the threshold), unheld | Yours — `CLOSE` (`abandoned_recommended_close`: "Stale: close or take over — abandoned Nd: <blocker>", ending "(trusted contributor timer)" when `abandon_after_trusted` flagged it; close it as stale or have a person take it over) | same | same | same |
| Hive PR with `needs-human` the adjudicator handed to a maintainer (`reviewer-handoff`) | — | — | Yours — `REVIEW` (`adjudicator_handed_off`) | same |
| Person's PR with `needs-human` | Yours — `REVIEW` | same | same | same |
| PR of any author that `/api/review/pipeline` holds in `human_hold` for a review-swarm reason: a `requires_human` verdict (`review_requires_human`; one on an earlier head counts until a merge-eligible `approve` is recorded after it), a `reject` verdict (`review_rejected`) — either one released once a person's `APPROVED` review or `/hive approve` reply after the verdict has been recorded by the self-merge sweep, the release the sweep itself honours ([review-swarm.md](review-swarm.md)), a dispatch hold on the current head — reviews exhausted their retries, fix cap reached, no fixer agent (`review_dispatch_hold`; a hold on an older head does not count) — or the fix-cycle cap (`review_loop_cap`). `review.human_decision_label` does not change the decision. Once a person has answered the `requires_human` / `reject` verdict on the current head with an instruction (`/hive decision <instruction>` or a `CHANGES_REQUESTED` review, recorded after the verdict) the row is Not yours — "@who answered Hive's review on this head …; the hive is fixing it" — until a new head or a newer verdict, except on a PR the hive adopted whose branch it cannot push (fork-rehome-refused on the head, a fork without maintainer edits, an adoption escalated for a workflow-file diff, or a recorded capability blocker), which stays Yours — `DECIDE` (`adopted_push_refused`, naming why), or a `requires_human` verdict the fix cycle cap placed on the head, where no fix kick follows the answer, which stays Yours — `REVIEW` (`review_loop_cap`, "… the fix cycle cap is reached on this head and no fix kick will be sent", naming the ways out); a dispatch hold or the loop cap stays `REVIEW`, and a bare approval is left to the release rules above, except that the accepted approver's GitHub Approve review given on the current head after the verdict answers a `requires_human` question the row asked when every review-swarm hold on the head is a `requires_human` one (a `reject` keeps `review_rejected`, and a dispatch hold or the loop cap keeps its own ask) (hivecommons/hive#28611): the row is Not yours — "@who approved this head on GitHub, which answers Hive's review; the hive merges it once its checks, soak and holds are clear" — unless no Hive lane merges the pull request (the hand-merge rows below: a hand-merge verdict such as auto-merge off or a breaking change, an author no merge lane admits), where those rules still decide and the row asks for the hand merge (hivecommons/hive#28620). A `requires_human` decision request on the current head whose question names one person with an at-mention (outside code spans) waits on that person: exactly one login other than the PR author, or only the author when the question does not ask a maintainer, owner or approver; bots, app accounts, the policy's `@maintainer` placeholder and the hive's own logins (App bot, additional bot logins, AI author) are not people, and a team, two or more logins or nobody names no one. The row is Not yours, for example `Waits on carol: Hive's review asked on Nov 16` (Waiting on another item on the card), for three days from the first verdict of the unbroken run that asked that person, so a new head asking again does not restart it; then it is Yours, `REVIEW` (`review_requires_human`, `Hive's review needs a human decision: carol has not answered since Nov 16`; the year is added when it is not the current one). A question naming a dashboard owner, a fix-cycle-cap verdict, a reject, a fix-cap or no-fixer dispatch hold and the loop cap keep the rules above; a person's recorded answer is read first. This is display only: the hold, the review and the merge are unchanged | Yours — `REVIEW` | same | Yours — `REVIEW`; a Hive PR that also carries `needs-human` waits for the adjudicator first, as in the row above | same |
| Another bot's PR (not this hive's App, not hive-attributed, not adopted in place) whose current head the hive's review returned for changes (`changes_requested`) and whose fix the review dispatcher withheld because that bot owns the branch (the withheld-fix record for that head with the `other-bot-author` exclusion, set by `review.bot_authors`), with no fix for that head pending, unheld and not sentinel-flagged. A person's answer on the head or a hold release does not change it: the hive does not carry out an answer on another bot's branch, and a release applies only to a `requires_human` or reject hold | Yours: `REVIEW` (`bot_pr_review_changes`: "Hive's review asked for changes on a bot's PR, and the hive will not push fixes to it. The repo's maintainers decide: close it, or wait for the bot's next version."). When a check the base requires failed or timed out on that head it is `bot_pr_review_rerun` instead, which names the check and, when the check links to an Actions run in the same repository, gives the `gh run rerun <id> --failed` command; while a required check on the head is still queued or running (a re-run included) it is not your turn, unless the check has been pending past the CI track's stuck threshold (`HIVE_TRACKER_CHECK_STUCK_AFTER`, 2 hours by default), has no start time, or waits on a deployment approval. Once a required check that was red when the verdict's reports reached the relay has passed, with no required check red or running, the review planner asks the head once more (see [review-swarm.md](review-swarm.md#who-may-be-pushed-to-all_authors-and-the-retired-fix_human_prs-push)): an approve takes the PR off this row, a second `changes_requested` leaves it at `bot_pr_review_changes`. The Overview card shows both under Your turn, on the Other row | same | same | same |
| Sentinel-flagged PR | Yours — `INSPECT` | same | same | same |
| Issue Hive verified as done but could not close | Yours — `CLOSE` | same | same | same |
| Agent finding the issue filter refuses whose every cited permalink (`…/blob/<sha>/<path>#L<n>`, same repository) is gone from the default branch: none of the cited lines of 16 to 400 characters is still a line of the file. A file the default branch no longer has is not enough (a rename or move keeps the lines), nor is a citation with no such line or a path the pinned commit lacks. The enumeration checks it for up to 3 findings per repository per pass and trusts a result for 6 hours; the evidence lines read at a pinned SHA are kept (never the file), and a citation that settles as unknown costs no further reads | Yours — `CLOSE` (`cited_lines_gone`, naming the citation: close it, or admit it if the finding still holds) | same | same | same |
| Issue covered by an open PR | Not yours — the PR closes it on merge | same | same | same |
| Issue parked on a decision (`needs_decision`) that an open or held PR authored by this hive's App closes (GitHub closing reference) | Not yours — "Waits on hive PR #N, which closes it"; the park label stays, so the ask comes back if the PR closes unmerged. A closing PR by anyone else leaves it `DECIDE` | same | same | same |
| Issue the issue filter refuses that an open or held PR of any author closes (GitHub closing reference), unless the TRIAGE row above applies first | Not yours — "Waits on PR #N, which closes it"; none of the filter's `ADMIT` rows apply, and the ask comes back if the PR closes unmerged | same | same | same |
| `blocked` with an open GitHub blocked-by link | Not yours — waiting on the linked item | same | same | same |
| Actionable `blocked` issue with no blocked-by link recorded | As the unclaimed row until it has had no activity for the stale period, then Yours — `REVIEW` (`blocked_unexplained`: name the blocker or lift the label). Held and filtered issues keep their earlier row: their links are not read | same | same | same |
| `blocked` issue whose marker is an owner action (filtered `blocked owner-action: <reason>`) | Yours — `REVIEW` (`blocked_owner_action`, with the marker's reason line): the step is a person's alone, the row reads Needs human and its popover offers `Let hive decide`, which answers with the step the issue waits for and never lifts the block; the row then offers **Unblock** (lifts `blocked`) and **Put on hold** | same | same | same |
| Held issue whose hold is the hive's record of a wait (`blocked_wait` source, decided by precedence rule 1b; the blocked sweep moved a hive-applied `blocked` waiting on a date, an outside event, an owner's action or a missing file onto `hold` — never a maintainer's ops-tracking soak checklist, which keeps the blocked-until-evidence path — [#29179](https://github.com/hivecommons/hive/issues/29179)) | An owner's action: Yours — `REVIEW` (`blocked_owner_action`, with the recorded reason line), the same ask as the blocked owner-action row above. A date or an outside event: Not yours — "On hold, waiting on <the wait> (the hive looks again on <date>)"; the sweep lifts its own hold once the recheck date passes and the issue is re-triaged. A missing file: Not yours — "On hold, waiting on an attached file: <the file> (the hive lifts the hold once a comment links it)"; the sweep lifts its own hold once the link arrives | same | same | same |
| `Epic` · `2-discussing` · `needs-triage` on an issue | As the unclaimed row — still in the agent queue | same | same | same |
| PR with a label that puts it in the Gated band (`needs-decision`, `2-discussing`, `needs-direction`, `needs-spec`, a renamed parking label, or a configured waiting label), no `needs-human`, unheld | Yours — `DECIDE` (`needs-decision`, `2-discussing`) / `STEER` / `SPEC` with the parking reason codes; any other gate label `REVIEW` (`pr_gate_label`) | same | same | same |
| Non-draft, unheld PR (not this hive's App, agents or a contributor agent, not hive-attributed; the stage pass vetted the author as another bot before it wrote the reason, so a trusted bot or a machine user's login counts too) with no `needs-human`, `hold`, `do-not-merge` or `needs-rebase` label, no conflict and no required check reported red, whose stage record is at `stage/085-needs-decision` for its current head with reason `bot-author:optional-red:<check>` (the stage pass's park of a bot's PR that only a person merges, red only on failed checks the base does not require; see [stage-labels.md](labels-and-control-signals/stage-labels.md)) | Yours, `DECIDE` (`bot_pr_optional_red`: "Only the non-required check `<check>` is red; this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive won't fix a bot's branch. Merge it by hand if the failure is acceptable, or close or hold the update."). It is read from the stage record, never from the raw CI facts, so a bot's PR the lanes merge on their own is never in the inbox for it, and another 085 reason keeps its own row. It is decided ahead of the gate labels and stays the same while the park stands, check re-runs on that head included. Before, such a PR was `hand_merge_required` only while the check re-ran: where `auto_merge.required_checks` is not declared the merge classifier files a red head as CI failing, so the row left the inbox each time the check went red ([projectbluefin/dakota-iso#417](https://github.com/projectbluefin/dakota-iso/pull/417)) | same | same | same |
| Non-draft, unheld PR labelled `stage/085-needs-decision` whose stage record, for its current head, has reason `workflow-approval-required:held-runs:<ids>` (GitHub holds the head's workflow runs behind its approve-workflows gate and the hive's approval policy did not approve them) | Yours, `DECIDE` (`workflow_runs_held`: "GitHub is holding workflow runs `<ids>` on this head for a maintainer's approval, and the hive does not approve them on its own. Review the change, then click Approve and run on GitHub (or approve it on the Activity monitor), or close it."), decided ahead of the gate labels. A PR the stage pass moves to 085 after the snapshot's decisions were made (it re-parks such a PR after each review pass) is re-decided when the webhook patch carrying the label lands, so its row and card never read "No rule matched" until the next full refresh ([#22870](https://github.com/hivecommons/hive/issues/22870)) | same | same | same |
| Non-draft, unheld PR at `stage/085-needs-decision` whose stage reason is `merge-refused:review-required` (GitHub refused the hive's merge or merge-queue enqueue for a missing approving review; the stage store's reason, the one the Activity monitor shows, read for the head the stage pass last saw), whose GitHub review decision is not `CHANGES_REQUESTED`, that the review decision still blocks as in the row below (`REVIEW_REQUIRED`, or a null decision with a code owner's review outstanding), and that carries no other label of the Gated-band row above | Yours: `REVIEW` (`review_decision_required`), with the same reason as the row below, ahead of the 085 parking label: it waits on the same approval as a PR the hive has not tried to merge yet, and the Overview card shows both under Approve. The refusal keeps `DECIDE` (`parked_needs_decision`) when GitHub reports `CHANGES_REQUESTED` (approving is not the step), when the PR's head is no longer the one the stage pass refused, and when GitHub reports no review decision and no code owner's review is outstanding (approved, or not read). Every other 085 reason keeps `DECIDE` too: a fork guard, a reviewer's `requires_human`, a sign-off, a refused merge method (`merge-refused:method-not-allowed`, `native-merge-queue-method`), a merge queue that kept failing the head (`native-merge-queue-rejected-repeatedly`), an enqueue GitHub refused for a failing required check (`merge-refused:required-check-failing:<check>`) and unresolved review conversations | same | same | same |
| Non-draft, unheld PR whose GitHub review decision is `REVIEW_REQUIRED` or `CHANGES_REQUESTED` with a named branch-protection rule, or whose decision is null while GitHub reports it `blocked` with green required checks on a base branch that requires a code owner's review (`protection.code_owner_review_required`) — the merge classifier's skip | Yours — `REVIEW` (`review_decision_required`, with the rule as the reason; for the code-owner case "code-owner review required by `<rule source>`"), except when the latest trusted person's `CHANGES_REQUESTED` review was submitted against the PR's current head and the author has not pushed since: the author's push is the next move, so the PR is not your turn and waits as Blocked -> Author to update the PR, and the approval returns once a new head is pushed ([#23981](https://github.com/hivecommons/hive/issues/23981)) | same | same | same |
| Non-draft, unheld PR the merge classifier calls eligible whose author no Hive merge lane admits (self-authored, trusted bot, trusted author, contributor lane) | Yours — `REVIEW` (`hand_merge_required`) | same | same | same |
| Non-draft, unheld PR that no earlier rule made your turn, whose merge verdict carries a confirmed CI reporting stall (`ci_reporting_stall`): GitHub still reports a required check unfinished after its Actions job finished, seen twice across the propagation grace on the head the verdict judged, on any PR whose CI reads pending and whose merge waits on that check unless its head conflicts with its base — a contributor-lane PR whose merge relay the lane refused for it among them ([CI reporting](hive-merge.md)). The merge classifier attaches the observation the CI evaluation recorded for that exact head; the decision reads only that, never reason text. Not `ci-reporting-unverified` (an API refusal), not a mismatch still inside the grace, not a conflicting head, not a hand merge, and not a head the review returned for changes. The stage stays CI-pending and every gate is unchanged; on its own (App-authored) PRs the hive asks GitHub for one re-run of that job and the row says the hive re-runs it, asking a person only when that fails ([#29015](https://github.com/hivecommons/hive/issues/29015)); on every other PR the hive re-runs nothing. The row clears on the first pass whose verdict no longer reports the stall (a new attempt, a new head, or the check finishing) | Yours: `REVIEW` (`ci_reporting_stalled`: "GitHub still shows check 'NAME' running though its job finished (run R, attempt A). Look at the run (link), then re-run that job: gh run rerun R --job J -R owner/repo."). The Overview card shows it under Your turn, on the Other row, and the Activity monitor lists it in Waiting on you | same | same | same |
| Non-draft PR with no hold or needs-human label that no earlier rule made your turn, which the stage store has at `stage/080-awaiting-merge-admission` on its current head with a `ci-failed-run:` reason: the merge gate (`auto_merge.ci_awareness.block_on_failed_runs`) holds it on a failed workflow run that no required check reports; the hive re-runs a run that timed out (including one GitHub cancelled at a job's time limit) unless `auto_merge.ci_rerun` switches that off, and where `auto_merge.ci_rerun.enabled` is `true` one that ended `failure` only because GitHub never gave its jobs a runner (never a run a person cancelled), and on another bot's pull request the failed jobs of any red run that was not cancelled, at most `max_per_head` times per run ([#27329](https://github.com/hivecommons/hive/issues/27329)); it re-runs no other red run, except on a head a worker reported as needing no change or whose every red run was cut off, and fixes none | Yours: `REVIEW` (`merge_gate_failed_run`, naming the failed runs). The Overview card shows it under Your turn, on the Other row | same | same | same |
| Non-draft, unheld PR that passes every merge gate but that no Hive sweep will merge: its repo's auto-merge is off, or a sweep's merge into its base branch was refused because the base only accepts merges through GitHub's merge queue (`merge-queue-required`; Hive merges over REST and cannot enqueue). A PR that wears an `auto_merge.human_merge_labels` label (or `needs-owner-merge`, which the human-merge-path rule adds) or a breaking-change title is one too, whoever opened it, a trusted bot and the App included: every merge lane skips it with `human-merge-required`, so its verdict reason starts `human-merge-required:` and it leaves `merge-eligible.json`. In a repo whose auto-merge is off, a PR held only by a Hive-side gate (outstanding verdict: a contributor-lane refusal, a red check nobody declared required, a soak) is a hand merge too, and the reason names that gate and the switch; a PR GitHub itself blocks (a conflict, a failing required check) stays the author's. So is one whose verdict is unknown because GitHub's mergeability (or a forge's CI) was not read, for example while GitHub reads fail on a secondary rate limit: no sweep merges in that repo whatever GitHub says, so the PR stays in the inbox through the read failure, and once a pass reads a PR GitHub blocks it goes back to its author ([#22405](https://github.com/hivecommons/hive/issues/22405)). A PR blocked only because CI is still pending (`blocked — CI pending`, for example after a restart) is a hand merge there too: there is no conflict and no red required check to fix, and no sweep merges in that repo once the checks report either; elsewhere the Overview card shows it as Other reason (`stage:090:ci_pending`) until the checks report ([#22582](https://github.com/hivecommons/hive/issues/22582)); either way it is not your turn while the checks are still running: the one human-need rule (`pkg/dashboard/human_need.go`) keeps the row's reason and shows it waiting elsewhere, and once the checks report it returns to the inbox where no sweep merges it, while a repo whose auto-merge is on has its sweep merge the green head instead ([#25763](https://github.com/hivecommons/hive/pull/25763)). In a repo whose auto-merge is on, a PR that passes every merge gate but whose merge relay the contributor lane refuses for a reason no Hive lane will clear is a hand merge too: a trust or admission reason such as `contributor-lane:no-linked-issue`, `contributor-lane:no-claim`, a claim tier outside `require_tiers` or the author's association, the lane itself switched off (`contributor-lane:disabled`) or scoped to other repos (`contributor-lane:repo-not-allowed`), or a diff fence the lane never lifts by itself (`contributor-lane:workflow-path`, cleared only by a person's approval of the head or merge, and `contributor-lane:tests-removed`). The reason names the refusal and ends `no Hive lane merges this PR, so a person merges it`, and on the Overview card a `stage/090-ready-for-human-merge` PR of that shape is Merge by hand instead of Unexplained. A temporary refusal (a soak, a head too new, no reviewer verdict yet) is not: the lane merges the PR itself once it clears. A PR still awaiting the hive's review of its head (`awaiting review approval`) is a hand merge too once that review lands; while its stage reason is `review-gate:awaiting-review-approval` the review is in flight, so the row keeps its reason, waits elsewhere and is not your turn (unless it is held: a held PR's ask is never withdrawn by a stage reason frozen from before the hold), and so is a `requires_human` or reject head (the review's own hold brings it to a person first; once a person releases that hold, the hand merge is the ask). A PR whose current head the review returned for changes (`changes_requested`, not also held for a person) is not offered as a merge, whoever opened it and whichever gate stopped it first: its verdict carries `review_changes_requested`, and when the review gate is the one that stopped it the reason says `the hive's review did not approve this head (changes requested)`. A person's or a contributor agent's such PR waits on its author; another bot's PR the hive will not push fixes to is `bot_pr_review_changes` (above). It is not in the Merge-eligible band | Yours — `REVIEW` (`hand_merge_required`, with the classifier's reason) | same | same | same |
| Non-draft, unheld hive-authored PR wearing `stage/070-fixing` and `stage/stalled` (nothing worked it for the 070 dwell and it was not waiting on the hive) that nothing in the hive is moving: no failing required check (the stuck-PR reaper owns those; with the base branch's required set unknown any red check counts as required), no check still running, no conflict or `needs-rebase` (the fix lane rebases those), no claim or task lease, no agent busy on it, and no fix pending for the head in the review dispatch state. An unreadable dispatch state decides nothing. A head whose red is deferred to an open `[shared-ci]` incident — through the `<!-- hive-shared-ci-<n> -->` marker, or with no marker by being listed on a tracker the hive's own shared-CI issue sweep filed ([#27772](https://github.com/hivecommons/hive/issues/27772)) — or to external CI (every failing check run carries the external-CI marker) is left out: it waits on that, as the dependency-bot red-CI hand-off already treats such a head. Applied last, after the hand-merge rules above; it replaces the stale safety net. The usual shapes are a head red only on checks the base branch does not require, and a head the hive's reviewer left findings on while `review.require_approval` or `review.fan_out` is off (the review planner then kicks a fix only for a head a maintainer answered). Where `auto_merge.required_checks` is not declared for the repo the merge classifier reads every red check as failing, so the PR is in ci-failing.json and its author agent is shown it in every kick, but may decline an advisory check. Not read: unresolved review-bot threads and `turn.pr_follow_up`; an agent acting on them is busy on the PR or clears the stall. The stalled label is read from GitHub; on a repository whose write-back mode is off or that is paused the hive cannot write it, and the row does not apply. No level gate: a hive PR left open below L3 is the owner's too | Yours: `DECIDE` (`hive_pr_fix_stalled`: "Stalled at 070 fixing, and nothing in the hive is moving it: request changes or reply `/hive decision <instruction>` to send it to its author agent, or fix, merge or close it yourself"; with a red non-required check and no `auto_merge.required_checks` for the repo: "Stalled at 070 fixing, and nothing in the hive is moving it: auto_merge.required_checks is not declared for this repo, so its red advisory checks block it; declare them, or request changes or reply `/hive decision <instruction>` to send it to its author agent, or fix, merge or close it yourself"). The Overview card shows it under Your turn on the Decide row, and the Activity monitor lists it in Waiting on you with the same reason. Display only: the stage, the gates and the review plan are unchanged. It clears when `stage/stalled` goes, CI starts, a fix is dispatched, a lane claims it or an agent picks it up. With the red deferred: waiting elsewhere, with the reason "Red because of shared-CI incident #N; it moves on once the incident closes" or, for external CI, "Red on checks an agent traced to an upstream repository; it waits on the upstream fix, and a re-run of the check or a new head clears the deferral". The Overview card shows it on Waiting on another item (`wait:shared_ci` or `wait:external_ci`), and the Activity monitor's next move is nobody's with that reason, not a person's. A shared-CI wait ends when the incident closes; the shared-CI rerun sweep then re-runs the PR's failed jobs (or, on a hive-authored PR whose incident closed through a merged build-file fix, merges the base in instead) unless the incident was closed as not planned, and a re-run or new head that fails again brings it back to `hive_pr_fix_stalled`. An external-CI wait ends on a push, a newly failing check or a re-run of the check, which nothing in the hive makes, so a PR past the stale period keeps the stale safety net instead of waiting | same | same | same |
| `needs-reporter-confirmation` | Not yours — the reporter's turn; after the stale period with no activity, Yours — `CLOSE` | same | same | same |

**Precedence.** When an item matches more than one row, the first matching rule
decides: (1) a hold whose sources include `person` or `dashboard_pause` → Not
yours, except a person-attributed issue held only by the decision-needed gate
(including its configured name) proceeds to the rules below; a dashboard pause
or another hold label still takes precedence. For pull requests held only by
the decision gate, see "Decision gate on a pull request" below;
(1b) a held issue whose hold source is `blocked_wait` — the wait a moved
block rests on, read from the hold-source record with no GitHub call
([#29179](https://github.com/hivecommons/hive/issues/29179)): an owner's
action is the owner's turn, `REVIEW` (`blocked_owner_action`, with the
recorded reason line, the same reason code the blocked owner-action rule
uses), and a date or an outside event is Not yours, reading "On hold, waiting
on <the wait> (the hive looks again on <date>)", until the sweep lifts its
own hold on the recorded recheck date and the issue is re-triaged; a missing
file is Not yours too, reading "On hold, waiting on an attached file: <the
file> (the hive lifts the hold once a comment links it)", until the sweep
lifts its own hold on that link;
(2) sentinel-flagged → `INSPECT`; (3) a pull request the supersession
sweep detected as superseded by a merged PR, without `hive/keep-open` →
`CLOSE` (`superseded_recommended_close`), or `REVIEW`
(`superseded_extra_files_review`) when it touches files the merged PR did not,
ahead of any other hold source; (3b) an unheld contributor PR flagged
abandoned → `CLOSE` (`abandoned_recommended_close`); (4)
covered by an open PR → Not yours; (5) on an issue, a parking bucket, checked
in the order `needs_human`, `needs_direction`, `needs_decision`, `needs_spec`
→ `REVIEW`, `STEER`, `DECIDE`, `SPEC`, except that a `needs_decision` park an
open hive-authored PR closes is Not yours; (6) untrusted reporter awaiting
admission → `ADMIT`, except a design proposal (`stage/018-open-for-discussion`
without `approved-direction`) → `DECIDE` (`open_for_discussion`), and an issue
without `approved-direction` whose newest comment by a person is a
maintainer's (not the reporter's), younger than the stale period → Not yours,
waiting on whoever that comment asked; (7) awaiting reporter confirmation → Not yours until it
has had no activity for the stale period, then `CLOSE`
(`reporter_confirmation_stale`); (8) verified done but not closed → `CLOSE`;
(8b) an agent finding whose cited lines are gone from the default branch →
`CLOSE` (`cited_lines_gone`);
(9) agent-filed and unacknowledged where acknowledgment is required →
`TRIAGE`; (9b) an issue the issue filter refuses that an open or held PR
closes → Not yours ("Waits on PR #N, which closes it"); otherwise one that carries
`approved-direction` → `ADMIT` (`decided_not_admitted`), that an agent filed
→ `ADMIT` (`agent_finding_not_admitted`), or that a person filed → `ADMIT`
(`person_issue_not_admitted`); (9c) an issue the admission ladder withholds for issue
churn (several PRs merged or closed on it) → `DECIDE` (`issue_churn`: close it if it is
done, or give it back to agents); (10) for a pull request with a hold, the hold sources decide and no
later row applies; for any other pull request, the PR rows of the table; (11)
otherwise Not yours. The safety net then applies
only to items that came out Not yours, and never to an issue labelled `epic`,
`tracking` or `tracker`. Last, the gate rules apply to items
that came out Not yours or only through the safety net (never to a held PR or
an item waiting elsewhere): an issue labelled `blocked` is waiting elsewhere
with an open blocked-by link and, when actionable (the only rows whose links
are read), `blocked_unexplained` without one once stale;
a pull request takes, in order, a missing approval GitHub refused its merge
for at 085 (above), its gate label, its review decision, the
hand-merge rule, then a confirmed CI reporting stall. `hive/verified-open` (the agent found
the work unfinished) cancels `hive/likely-done` for rules (6) and (7) and for
the safety net, so an issue carrying both is neither awaiting the reporter nor
verified done; `hive/already-done` and `hive/covered-by-pr` are unaffected.
An issue does not keep both `hive/verified-open` and `hive/already-done`: the
issue stage sweep keeps the later verdict and removes the other.

**Runs and the approval desk.** Two waits live outside GitHub, so no label
records them. An active run the Runs tab shows as `waiting_on: human` makes the
issue it works on your turn: `run_checkpoint` for a plan, spec or implement
checkpoint, a design review or unanswered interview questions (approve or
reject it), `run_stale_plan` for a stale plan, and `run_stage_exhausted` when
the stage used up `runs.max_stage_retries` (reset the stage or abandon the
run). A pending approval-desk item makes its pull request (self-merge, queued
merge) or issue (plan approval, plan from label) your turn with
`approval_pending` and the desk rule in the reason; agent tool calls have no
row. These rows link to the Runs tab or the Approvals card, need no escalation
sink, and replace any Not yours decision (a claim, a lease, a hold or an open
PR) and the safety net; another your-turn reason is kept. The row clears on the
next refresh once the run is approved, reset or abandoned, or the approval is
resolved; with the approval desk disabled there are no approval rows.

**Decision gate on a pull request.** A held PR whose only hold label is the
decision gate (`decision-needed`, or its configured name), with no
`do-not-merge` or `do-not-merge/*` label and no dashboard pause, is Yours: `DECIDE` (`parked_needs_decision`), whatever its hold sources
say. Sentinel and supersession decisions still come first.

**Hold sources.** Every held issue or PR carries the set of sources currently
requiring its hold (`hold_sources` in the payload): `level_gate` (the ACMM
level gate), `outreach` (the outreach lane's hold), `self_authorization`,
`reporter_trust`, `sha_hold`, `holdguard`, `human_merge_path` (a `hold` an
older build applied to a PR touching a path only a person may merge; the rule
now applies `needs-owner-merge`, which is not a hold), `standby_donation`, `dashboard_pause` (the
dashboard's pause hold, label `hive-pause/<hive-id>`), `blocked_wait` (the
hive's own hold for a wait no open item can settle — a date, an outside event,
an owner's action or a missing file — written at once when the report is recorded, or, for a report from an older relay, moved once off a `blocked` label the hive itself applied, [#29179](https://github.com/hivecommons/hive/issues/29179); the
recorded wait also says what the item waits on and, for a date or an outside
event, when the hive looks again, and for a missing file, that the hive lifts
its hold once a comment links the file), `person` (a person
applied or re-applied the hold) and `unknown` (Hive cannot establish who
applied it). A hold can have several sources. For a PR, ownership follows the
set: a set including `person` or `dashboard_pause` is Not yours; a set of only
`level_gate` is `REVIEW` with `level_gate_hold`, only `outreach` is `REVIEW`
with `outreach_hold`; any other set including `unknown` is `REVIEW` with
`hold_source_unknown`; any other set is `REVIEW` with `policy_hold`. "Release
hold" is offered only when `level_gate` is the hold's only source, and an
`unknown` source never hides a PR and never offers it. A held issue is decided
by precedence rules 1 to 8, the held-wait rule 1b among them, and is otherwise
Not yours; a hold Hive's own record
does not attribute to a Hive source counts as `person`.

**Adjudicator wait rule.** A hive-authored `needs-human` PR in a repository
whose level in force is L5 or L6 is your turn immediately, with `reviewer_unavailable`,
when no agent that runs the reviewer lane serves the repository or every such
agent is paused or unscheduled in the current mode (the advisory `reviewer`
agent does not count). It is also your turn immediately, with
`adjudicator_handed_off`, once the adjudicator delivers a HAND-OFF verdict
(`reviewer-handoff`): the change is fine but only a maintainer can unblock it,
and the verdict comment's first line is the **Next step for a maintainer**. The
reason tells the maintainer to remove `reviewer-handoff` together with
`needs-human` once the step is done: Hive never removes reviewer labels, and a
`reviewer-handoff` left on makes a later re-escalation repeat the hand-off
reason for a step already taken.
Otherwise it waits elsewhere, with a reason such as "Waiting for the
adjudicator (escalated 14:32Z); your turn at 18:32Z if it doesn't act", and
becomes your turn four hours after escalation, with `adjudicator_wait_elapsed`
("Escalated over 4 hours ago and no verdict Hive recognises was recorded" — a
comment without a verdict label is not a verdict). Escalation time is the
escalation ledger's label-applied time, or the first status refresh that saw
the label. Once the adjudicator adds `reviewer-passed`,
`reviewer-recommend-close` or `reviewer-handoff`, or removes `needs-human`, the
rows for an adjudicated PR apply instead.

**Safety net.** Anything Hive should be progressing can wait unnoticed at most
one stale period (`dashboard.issue_bands.stale_days`, default 14; there is no
separate setting). The net covers only (a) an issue in the Unclaimed or Claimed
band, or an actionable `hive/likely-done` issue without `hive/verified-open`,
whose routed lane may open pull requests at the repository's level, and (b) a
non-draft, unheld hive-authored PR at L3 or above. Such an item that came out
Not yours, has no lane claim (no claims-ledger entry and no unexpired
contribute task lease) and has had no activity for longer than the stale period
is your turn with `REVIEW` and `stale_safety_net`, and the reason "untouched
for N days". A machine wait the item's frozen stage reason still names (a
check that never reports, a red check a fixer lane would pick up) does not
withdraw it: the net exists for exactly the waits that do not resolve, so its
decision is never downgraded to waiting elsewhere. "Activity" means
a change to the item's GitHub `updated_at`, which Hive's own comments and labels
also move. Held items, issues covered by an open PR, issues awaiting reporter
confirmation, and backlog an agent lane may not take at the repository's level
(for example any issue at L1–L2) are excluded.

**Level changes and the audit log.** After a change to the ACMM level, a
repository's level override, or a lane's mode or pause state, the next status
refresh recomputes every item. Each time an item's ownership identity (your
turn or not, verb, reason code) changes, the refresh records an
`ownership_transition` audit entry; a change of reason text alone records
nothing.

### The ☐ marker, the inbox and the section counter

The Projects section renders the decision above and derives nothing from labels
or bands (hivecommons/hive#11566).

- **The marker.** A row that is your turn shows a ☐ glyph before its state
  chip. It is a menu button (`aria-haspopup="menu"`), reachable by keyboard:
  Enter or Space opens the menu, the arrow keys, Home and End move between
  entries, Escape closes it and returns focus to the marker, Tab closes it and
  carries on from the marker. Hovering or focusing the marker shows the verb and
  the one-line reason; the opened menu repeats both at its top. Nothing
  happens on the click itself. The glyph means "your turn" and appears nowhere
  else on the dashboard except the legend entry that explains it; the rest of
  the row behaves as before (number and title open the item on GitHub, the
  state chip toggles the pill filter).
- **The menu** lists only actions the dashboard already offers to the viewer,
  always offers "Open on GitHub", and gives reply commands a copy control:
  `DECIDE`, `STEER` and `REVIEW` on a parked issue offer `/hive approve` and
  `/hive decision <text>`, except on a label-driven repository without label
  approval, where the sweep refuses both and the menu says to use the
  repository's triage labels instead; `SPEC` offers "Design before planning" to an owner
  at L5 and above (it hands the issue to the architect) and says that adding
  the spec or removing the label releases it; `TRIAGE` and `ADMIT` and
  `INSPECT` say what releases the item (the admission label comes from
  `project.issue_filter.reporter_trust`); `REVIEW` on a held agent PR whose only
  hold source is the level gate offers "Release hold" (the existing hold
  toggle, with its existing permission check, re-checked against the current
  snapshot when chosen); a parked trusted `kind=release` issue offers
  "Release `<tag>`" when `release_on_approve` is enabled, using that same
  repository-write/owner gate and the same preflight checks and executor as
  `/hive approve` (and the same refusal: on a `label_driven` repository neither
  the command nor the button executes a release); a reporter-confirmation
  `CLOSE` offers `/fixed`.
- **Sort.** Within each band, your-turn rows precede all others; among them the
  rows that unblock the most come first (see "The critical path" below).
- **The Your turn strip.** Above the cards, the strip lists every your-turn item
  of the repositories shown, grouped by verb (`INSPECT`, `DECIDE`, `STEER`,
  `SPEC`, `REVIEW`, `TRIAGE`, `ADMIT`, `CLOSE`), within a verb by `unblocks`
  (most first) and then the server's `inbox_rank`. Each row shows repository,
  number, title, verb and reason, the critical-path chips and named action
  described below, an "Options" button that opens the same menu, and, for a
  held agent PR, the reviewer agent's most recent verdict. The strip follows the same repository
  selection and pill filters as the cards (the ☐ legend entry filters to your-turn
  rows). The header reads `Your turn · N`, with `· M to close` added when there
  are `CLOSE` items; N excludes them. With nothing to show, the strip says why:
  Hive is advisory when every repository shown is at L1–L2, there are no
  exceptions when every one is at L5–L6, and otherwise that nothing is waiting.
- **The section counter** beside the Projects title reads `· N your turn`, plus
  `· M to close` when M is non-zero: the strip's own counts, hidden only when
  both are zero.
- **L5 and L6 cards.** A repository whose effective ACMM level
  (`acmmLevel` on each repository in the payload: the hive level, lowered by a
  repository-policy override) is L5 or L6 shows its your-turn rows and folds
  every other row into one summary line with per-band counts; the operator can
  expand it, and the choice is remembered per browser. Repositories at L1–L4
  draw every band as before.
- **Legend and wording.** The pill legend has one entry for the marker, and its
  former "needs you" colour key now reads "waiting / gated" (same colour). The
  needs-human badge tooltip names the label ("Labelled needs-human: automated
  fix attempts exhausted. ☐ appears when it is your turn."); band titles, chip
  words and tooltips say what state or label an item has, never whose turn it is.
  The one exception is a row that is waiting on someone else: its PR tooltip and
  its needs-human tooltip end with the ownership reason in the form
  `[waiting on someone else: Waiting for the adjudicator (escalated 14:32Z);
  your turn at 18:32Z if it doesn't act]`, because no marker renders that reason
  (#13183).

### The critical path

Every your-turn row also says what it waits on, how much it unblocks and the one
action that moves it (hivecommons/hive#13646). The server computes this after
the your-turn decision and never changes that decision: which items are your
turn, trust levels, the trusted-merger definition and the L6 self-merge floor
are untouched.

- **Hard edges (`waits_on`).**
  - A `Depends-on: #N` line in a PR body is authoritative: the PR waits on #N
    (`owner/repo#N` names another repository). Agents write it when they know
    the order. A prerequisite in a tracked repository that is no longer open is
    done and drops out; one in an untracked repository stays as `external`.
    The line also holds the merge: while a pull request it names is open, the
    blocked sweep puts `blocked` on the PR and no merge lane merges it, and
    the row reads `Blocked on PR #N — lifts when it merges`. See
    [`blocked`](labels-and-control-signals/reference.md#blocked). A
    prerequisite that is an issue stays display-only here.
  - An issue waits on the open PR whose closing link (`Fixes`, `Closes`,
    `Resolves #N`, or GitHub's own closing reference) names it, and on its open
    GitHub "blocked by" issues.
  - A PR whose failing check is also red on its base branch waits on that
    check (`base-check`) and on the open PR fixing the red default branch.
  - A PR GitHub still wants an approving review for waits on `approval`.
  - A PR that waits on nothing else waits only on `merge`.
- **Soft hint (`may_conflict_with`).** Open PRs of the same repository that
  close the same issue, or touch the same file when both file lists are known,
  are shown as a dashed, muted "may conflict with #N" chip. It is never an edge.
- **Unblocks.** `unblocks` counts the your-turn items that wait on the row,
  directly or through other items; cycles are counted once.
- **Root causes and collapse.** A row that waits on no other your-turn item is
  a root cause (in a cycle with no way out, its lowest-numbered item stands in).
  Every other row names its `blocker`, the root cause it collapses under: on the
  strip and on the cards, dependents whose blocker is shown fold into one
  expandable row under it ("8 PRs waiting on #255 (dakota-iso)").
- **The named action.** Each row names one of `merge`, `release-hold`,
  `rebase` (conflicting or behind, or after the PR it depends on), `rerun`
  (after the red-main fix) or `approve` (including a PR GitHub reports
  `blocked` — a required review or status missing — which a rebase would not
  fix; a draft is never told to rebase), shown next to the queue-auto-merge
  button on the cards and before "Options" on the strip.
- **Red main.** The repository card's red-main banner says "main red since …
  on `<check>`; fix #N is waiting on you" when the fix PR is your turn.
- **Root-cause counts.** `repos[].yourTurn` and the top-level `yourTurn` carry
  the counts with and without collapse (`CLOSE` items excluded, as in the
  strip's N); the phone widget's YOUR TURN cells show the root causes.

### Other consumers of the decision

The Your turn set is the same on every surface. With every repository selected,
no pill filter and the Overview scope set to all, these all describe the same
N plus M items: the ☐ markers on the cards, the strip's rows, the Overview
**Your turn** term, the Overview chart slices (Your turn plus To close), the
admin MCP `review_queue` tool, the weekly owner advice, and the Projects counter
(which shows that set's N and M). The automated agreement check
(`TestYourTurnSurfacesAgreeOnTheSameSet11569`) drives each of them through its
own code path over the level table at every level and a mixed fixture, and fails
on any difference.

- **Admin MCP `review_queue`** ("give me things to review") returns exactly the
  your-turn items, parked issues included, each with its `verb`, `reason_code`
  and `reason`, in `inbox_rank` order, from the same Overview export rows the
  CSV/JSON endpoints serve. It filters on the stored decision and never
  recomputes it from labels or bands. `counts.your_turn` is the strip header's N
  and `counts.to_close` its M; `verbs` counts each verb. With `repo` set it lists
  only that repository's items, each still carrying its position across the whole
  hive.
- **Weekly owner advice** (`GET /api/hive-advice`, the advisory digest) counts
  the items that need a human from the same stored decision: the
  `clear-human-gate-prs` and `unblock-human-issues` rules fire when the your-turn
  share of open PRs or issues reaches `needs_human_pr_pct` or
  `needs_human_issue_pct`, quote the per-verb split, and link the your-turn and
  to-close slices of the Overview export. `counts.yourTurn` and `counts.toClose`
  are the inbox's N and M for the snapshot the advice was computed from. Open
  issues now include parked and other non-actionable rows, which are open issues
  and can be your turn.

## Linked PR issue signals

Repository issue pills show a `🔗` badge when Hive has verified a pull request related to that issue. Open PRs apply `stage/040-covered-by-pr` (the retired `🐝 covered by PR`; draft and `do-not-merge` PRs do not apply it, since they can never deliver the work); merged PRs on still-open issues apply `hive/likely-done`. The badge's tooltip grades the claim: "closes via PR #N" (the PR carries a closing keyword, or Hive linked it from the branch name), "covered by PR #N (partial)" (the PR says `Refs #N` / `Part of #N` and merging it will not close the issue), or "merged via PR #N". These are pending signals, not resolution: the issue remains in the actionable list until GitHub closes it, GitHub reports the PR in `closingIssuesReferences`, or an operator confirms coverage.

The badge is derived from Hive's own PR-claim evidence — the same source that applies the label — not from GitHub's closing-link data, so it is present for every covered issue whether the claim is closing or partial, and whether the issue is actionable or suppressed into the card's "covered by PR" group ([#12144](https://github.com/hivecommons/hive/issues/12144)). One badge renders per issue; when several PRs cover it the closing PR is primary, the count is appended (`🔗×2`), and the tooltip lists the rest. The status payload exposes the evidence as `linked_prs: [{number, state, merged, url, closing, reference}]` plus `claim_context` on each actionable `github.Issue` and on each `claimed_by_pr` entry in `nonActionableIssues`.

## Review pipeline board

The **Review** section opens with a separately collapsible **Pipeline** tile that shows every open PR as a card in the column for its review stage, from `GET /api/review/pipeline`: unreviewed, reviewing, changes requested, fixing, human hold, approved (merged and abandoned columns stay empty until the API returns those PRs). Each card shows the PR link, an agent or contributor marker, time in stage, reviewer chips, P0–P3 finding counts, the fix-loop counter (red once it is within one of the cap) and the next-action link. Filter by repo, author kind or stage; column headers carry counts. A ⚡ marker on the card means a webhook push or review request triggered the review of the current head (`trigger: event`), ⏳ that one is queued; see [Event-driven dispatch](review-swarm.md#event-driven-dispatch). The board refreshes every 30 seconds and keeps its scroll position. The sibling **Queue** tile is separately collapsible too, ranking the same open PRs in Hive’s suggested review order from `GET /api/review/queue` without hiding the Pipeline tile. A contributor PR the supersession sweep detected as superseded by a merged PR is tagged **superseded** there, with a link to the merged PR, whether or not `supersession_sweep.close_contributor_prs` is on; only when auto-close is on does the tag also show when the grace window ends and the sweep will close it, otherwise it reads "close as superseded or keep open" with no countdown. Owners get **Close now** and **Keep open** (adds `hive/keep-open`, which the sweep never auto-closes). Each queue row reflects the PR's `stage` from the stage-label store ([labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#stagestalled--nobody-is-working-this)): the `stage/stalled` label's tooltip reads "no activity for Xh — nobody is working this PR", a red **waiting on hive Xh** pill marks a PR past its stage dwell while the hive itself holds it (checks running or reviewer verdict pending — the reviewer lane, not the author, needs attention), and an **N hops, M back** pill carries the stage transition history (`stage.history[]`) in its tooltip, replacing the retired `stage/regressed` label.

## Hive activity monitor

The **Hive activity monitor** section (sidebar, Dashboard group; expanded by default) is the "where is my pizza" view of the hive: one entry per open issue and PR from `GET /api/stage-tracker`, each a title line over a thin tracker strip. Issues and PRs share one set of columns — `Open → Actionable → Claimed → PR in progress → CI / Review → Merge gate → ✓` — with the step names printed once in a column header. Covering PRs nest under their issue: an issue with no PR yet draws the whole strip like any other row (its lit step is Open/Actionable/Claimed with the steps ahead faint); once exactly one PR covers it the issue and PR collapse into a single entry: the issue's `#N title` on the left, `[author icon] #PR title` in the *PR in progress* column of the same title line, and one continuous strip beneath — Open/Actionable/Claimed passed, then the PR's stage drives the lit chevron through `CI / Review → Merge gate → ✓` (chips, tooltip and `since` come from the PR). With two or more covering PRs the issue's own strip stops at Claimed — all passed, nothing lit — and directly beneath, one indented sub-row per open covering PR (furthest along first) carries `[author icon] #N title` at the *PR in progress* column and that PR's own strip from there on with its own lit chevron, modifier chip, tooltip and `since`. A PR linked to an open issue in the list has no top-level row of its own (`nested_under`); PRs with no linked issue keep a full-width row. The *Pull requests* filter flattens the list (every PR a top-level row); *Issues* and *All* show the nested view. Only the current step is coloured (amber, named in words; the ✓ chevron turns green once merged). Whether it moves depends on its *motion bucket* (`stageTrackerMotion()` in `index.html`): **static** — a steady fill — for Open, Open · hold (any hold label, whatever else is on the item), Actionable (010), Claimed (020), a PR in progress / Covered by PR (030/040) by a human author, Merged, and any stage the dashboard does not recognise; **active** — a gentle pulse — when the hive is acting (030/040 with a hive or clanker author, 050 review pending, 060 reviewed, 070 fixing, 074 adopted by hive, 080 merge gate, 095 pre-merge soak, 100 merge queue); **needs-human** — a slower amber→red breathe — when a person must move (015 triage needed, 045/085 needs decision, 071 needs author, 072 returned to contributor, 090 ready for a human merge, or any `stalled` / `blocked` / `needs-human` / `needs-decision` / `needs-triage` modifier). Under `prefers-reduced-motion` nothing animates and a needs-human step keeps a steady red tint instead; passed and upcoming steps are low-contrast shapes with a small grey glyph each. Side stages ride the step they branch from — 070/071/072/074 light *CI / Review* as "Fixing" / "Needs author" / "Returned to contributor" / "Adopted by hive", 085/090 light *Merge gate* as "Needs human decision" / "Ready for human merge". The lit chevron ends with a small icon of whose move it is, in the chevron's ink (person = human, robot = clanker, hexagon = hive): the claimant on *Claimed*, the PR author on *PR in progress* and *Returned to contributor*, hive on *CI / Review* / *Adopted by hive* / *Queued for merge*, a human on *Triage needed* / *Needs human decision* / *Ready for human merge* — except that a 070/072 row a live worker holds lights *CI / Review* as **Remediating** wearing that worker's face and name, not the author's, while the face beside the PR number stays the author's ([#25986](https://github.com/hivecommons/hive/issues/25986); see [Whose face the row wears](dashboard-sections/activity-monitor.md#live-holder-070072)); *Open* and *Actionable* carry none; 015 (an actionable issue no maintainer has triaged yet) and 045 light *Actionable* as "Triage needed" / "Needs human decision"; 040 shares *PR in progress* with 030, 060/080/100 light *Merge gate* as "Queued for merge" (the chevron tooltip distinguishes "not yet admitted — reason" from "admitted, merging") (the chevron tooltip names the exact stage). Every PR stage has a word: 050/060 "CI / Review", 070 "Fixing" (the author's move — a `needs-rebase` chip beside it says *what* is being fixed; the stage labeller always puts a needs-rebase PR at 070/071/072, never 050/060), 071 "Needs author" (a human-authored PR the author must act on), 072 "Returned to contributor" (a clanker PR handed back to its hive), 074 "Adopted by hive", 080/100 "Queued for merge", 085 "Needs human decision", 090 "Ready for human merge". A PR with no linked issue is named exactly once: its title line reads `[kind icon] [author icon] #N title` on the left (no entry in the *PR in progress* column) over one continuous strip with Open/Actionable/Claimed passed and its own stage lit; the `[author icon] #N title` entry under the *PR in progress* header appears only for covering PRs (single-PR entries and nested sub-rows). The author icon is coloured by `author/*` kind (hive blue, clanker purple, human teal). A PR is never an issue in this list: when the same number arrives through both the issues feed and the pulls feed, the PR record wins and the issue-feed copy is dropped server-side (pairing is keyed by repo, kind and number, so a PR can never be its own parent), and the *Issues* filter never shows one. A `since` column on the title line gives time on the current step (red when stalled), with at most one muted health-modifier chip to its left; the reason sentence, actor, nudges, flags and the last stage hops live in the hover tooltip. Titles never wrap: an issue title is cut with an ellipsis before it would reach the *PR in progress* column (leaving a clear gap, so the PR entry always starts at the column's left edge) and a PR title before the chips and `since`; the full title is on the title element's own hover tooltip, separate from the strip's reason tooltip. Rows are sorted furthest-along first by default (a covered issue ranks by its furthest-along PR, not its own 040), then longest-waiting first; the *Sort* select also offers longest waiting, newest and number, with an arrow button that reverses the direction. A genuinely New row (no stage yet, and the payload `new` block — not a held, blocked, draft or filtered stage-0 row) is the one exception: it leads the board in both directions instead of sorting last, so the newest item is always on page 1; the server payload keeps the strict stage order, so chat `/prs` still lists an unstaged PR last. The list is complete: every open issue and PR of the watched repos is an entry — including claimed, in-progress, needs-human / needs-decision / needs-triage-filtered and reporter-held issues, draft PRs and PRs carrying an exempt label — and an item with no stage yet sits at *Open*. Standing meta issues (bot Dependency Dashboards and the Hive Advisory Report) are the exception: they stay in the payload, so the counts still equal the Overview tile, but are not drawn as rows. The toolbar filters the cached payload in the browser: *All / Pull requests / Issues*, *Repo*, a search box (`#number`, number or title substring, also matching a covering PR), *Since* (any / opened over 1 hour / 1 day / 1 week — the item's own age, from when it was opened; the default basis, so the window does not move when a stage-label rewrite changes `stage_since` — / in stage over 1 hour / 1 day — how long it has sat in its current stage — / or *past the stage dwell* = stalled or longer than the step's configured dwell; an item with no readable timestamp for the chosen basis is excluded rather than guessed at), *Author* (human / clanker / hive) and a *Needs attention* toggle; a row of label chips built from the labels present (`stage/*`, `needs-*`, `author/*`, `role/*`, then any other label shared by two or more items) narrows further — chips of one family OR together, families AND together. *Clear filters* appears whenever something is narrowed. Filter, sort and page size persist in the browser (`localStorage`); the page does not. Pages hold 25 / 50 / 100 rows (default 50) with Prev / Next above and below the list and a "showing X–Y of N (M filtered out)" line; the section header reads "N items (I issues / P PRs) · M need attention" for the whole list (N, I, P come from `open_issues` / `open_prs` in the payload — the same `openItems` set behind the Overview tile, so N equals the tile's total open issues + PRs — with "· X match filters" appended while a filter is on) while the sidebar badge shows a row count from the same render pass (never a separately computed number): the default view's rows while Since reads *any* — so the kind tabs, repo, search and chip filters do not move it — and the filtered rows once a Since window is chosen, so the badge can never disagree with the list under it with the needs-attention count (modifiers present, or on 071/072/085/090, counted over every item) in its hover tooltip and as the warn-coloured header suffix. The meta line also says "updated Ns ago · cache|fresh": the payload is built server-side at most once per `dashboard.stage_tracker.cache_ttl_s` (default = `governor.eval_interval_s`) from the spoke's existing GitHub snapshot and served with an `ETag`, so the 30-second poll costs a 304 and never a GitHub call (it turns amber once the payload is older than two TTLs). A GitHub webhook naming a listed PR or issue re-reads just that item (one `GET`, debounced by `dashboard.stage_tracker.webhook_refresh_debounce_ms`, default `2000`; off with `dashboard.stage_tracker.webhook_refresh: false`) and patches its row within seconds, ahead of the next eval cycle; see [Webhook-driven PR cache invalidation](operator-reference.md#webhook-driven-pr-cache-invalidation) and, for how that patch relates to the cadence tick and the reconcile that overwrites it (and what `/api/status.webhooks.mode` means when it reads `polling`), [webhooks.md](webhooks.md). Section details: [dashboard-sections.md](dashboard-sections.md#hive-activity-monitor); stage semantics: [labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine).
**Phones.** At phone widths (`max-width: 640px`, or a coarse pointer up to 820px) the *Furthest along* and *Longest waiting* sorts order rows attention-first: every row that needs a person sits above the rest, ahead of the stage column (held and draft rows keep sinking to the bottom); *Newest* and *Number* are unchanged. A sticky line above the list ("⚠ N waiting on you · M need attention") toggles the Waiting on you filter; it is drawn only while at least one row is waiting on you or needs attention. The `attentionFirst` field is stored with the other tracker filter fields and defaults on; it has no toolbar control yet, so the ordering cannot be switched off from the page. Desktop ordering and the toolbar are unchanged. The gate is `webstatic/testdata/tracker-phone-attention-first.js`, run by `dashboard-mobile-shots.mjs` against the activity-density fixture at 390×844 (attention rows lead, count line inside the viewport at rest).

**Sounds (opt-in).** The speaker chip at the right end of the toolbar (🔇 off / 🔊 on; default off, remembered per browser under the `localStorage` key `hive.tracker.sound`) enables two short sounds, both synthesised in the browser with the Web Audio API (no audio file, no network request). The **merge zap** — just under half a second of bug-zapper arc: a ~4 ms high-voltage "snap", then a sputtering electric sizzle (bright noise and a 240 Hz square chopped by a 120 Hz mains pulse train, dropping out and re-striking at random) that holds ~80 ms and dies away, high-passed at 700 Hz — plays when a pull request the tab was already showing merges while the page is open. The trigger compares tracker payloads: a PR counts as merged when its stage reaches the ✓ cap or when its key appears in the payload's `recently_merged` list (the hive's `pr_merged` audit entries of the last 30 minutes — sweep, queue, relay and human merges the PR poller observed alike — which is how a PR that simply dropped out of the open list is told apart from one closed unmerged). Entries that name the repo by its configured short name are qualified to the `owner/name` the rows carry, and a PR that drops off the list a poll before its audit entry lands is still remembered as open until `recently_merged` settles it, so the two never have to arrive in the same payload. It never fires on the first load, for rows that were already merged, for issues, or for a PR it has already zapped; several merges in one refresh play at most two zaps. The **new-item buzz** — a quieter 0.18 s sawtooth near 120 Hz with a ~30 Hz tremolo through a lowpass — plays when an issue or pull request appears on the list that the previous payload did not have; it never fires on the first populated payload, buzzes once per item, and plays at most two buzzes per refresh. Nothing plays while the tab is hidden. Turning the chip on plays one zap then one buzz so you can hear both. The audio context is created on a user gesture and resumed if the browser suspended it; if the autoplay policy still holds it suspended when a sound is due, that sound is skipped and the next click or key press re-arms it. Detection runs over the union of every configured repo's rows, keyed `owner/name/kind#number`, so the sounds fire for each repo the hive governs. Either sound can be replaced from the card's ⚙ settings modal with a user-supplied file (WAV or anything `decodeAudioData` accepts, capped at 4 MB) stored in the browser's IndexedDB (`hive-tracker-sounds`); a stored file that fails to decode falls back to the built-in voice. The modal also carries the **Play sounds** master toggle and a 0–100 **Volume** slider (`localStorage` key `hive.tracker.sound.volume`) that scales the master gain of both built-in and uploaded sounds. Closed issues are not an event the tracker payload carries, so nothing plays for them.

The endpoint returns `stages` (the stage table with `short`, `branch_from`, configured dwell and `falls_to` — the lower same-kind stages a move to which is a regression per the stage engine, so the event line says "fell back to" only for those; 015 → 010 triage accepted, 085 → 080 decision made and 072 → 070 author resuming read "moved to"), `items` (one per open issue/PR represented by the status snapshot, including actionable and held items plus display-only non-actionable issues, drafts, and exempt PRs: `labels`, `created_at`, `updated_at`, `bucket`, `bucket_reason`, stage, `stage_since`, humanised `reason`/`caption`, `actor`, `modifiers`, `author_kind` + `author_kind_source` (`label`, `inferred`, `relay` — hub-verified audit-trail evidence that a contributor's relay pushed or opened the PR, which outranks the App login and stale `author/*` labels, or `registry` — the author has a contributor-hub profile on this hive, so their clanker pushed it; the row icon, tooltip and claimant all read this one value), `lane`, `tier`, `linked_pr`, `linked_prs` (number, title, url, author, author kind, stage, `stage_since`, `caption` and `modifiers` of each open covering PR — enough to draw the nested sub-row without a second lookup), `nested_under` (on a PR: the issue it is listed under), nudge info and the last eight `history` hops from the stage store) and `author_kind_labels`. It answers `{"status":"initializing"}` until the first scan.

### Maintainer notes

Each row (and each PR sub-row under an issue) carries a small **🗒** button
beside its decision controls — the item's **maintainer notes**: short notes
one maintainer leaves for the others ("waiting on legal", "don't merge before
the v5 cut", "asked the author about the test on Discord"), the way the
decision badge records what was decided. A count rides on the button once
the item has any (`🗒 2`), the row's hover tooltip repeats it, and clicking
opens an inline expander listing every note (author avatar and login,
relative time, text) over a one-line composer — **Add note**, or
⌘/Ctrl+Enter. The author is always the dashboard session's GitHub login.

What they are, and are not:

- **Private to the hive's maintainers.** Notes are stored on the spoke in
  the append-only `/data/maintainer-notes.jsonl` next to the decision
  ledgers and are **never written to GitHub** — no comment, no label, no
  mention. Anyone signed in to the dashboard sees them; adding one takes
  write on the repository (the same check as the hold chip and the decision
  buttons); a note is deleted by its author or an owner, and a delete is a
  tombstone record, not a rewrite.
- **Shared live.** Every add or delete is broadcast on the dashboard event
  stream as a `maintainer-notes` frame, so the other maintainers' rows
  update without a reload. A draft a maintainer is typing survives the
  monitor's own refreshes.
- **Read by the agents.** The scheduler types an item's live notes into the
  agent's kick under a `# Maintainer notes` heading (newest first, capped at
  1 KB with "… and N more note(s) on the dashboard"), so what a maintainer
  wrote on the row reaches whoever picks the item up — the same seam that
  injects decisions and in-flight context ([Kick size and the list
  caps](operator-reference/sweeps-and-operations.md#kick-size-and-the-list-caps)).
  Write them as instructions to a colleague, not as GitHub prose.

API: `GET /api/notes?repo=&number=`, `POST /api/notes` `{repo, number,
text}` (≤ 2000 characters), `DELETE /api/notes/{id}` — see the
[REST reference](api-reference/packs-and-acmm.md). Audit log actions:
`maintainer_note_add`, `maintainer_note_delete`.

## Code activity reader

The code activity reader is a kiosk view at `?kiosk=1&view=reader` that shows
pushed changes as readable paragraphs. It supersedes the Matrix code view
([#16137](https://github.com/hivecommons/hive/issues/16137)). The Activity Monitor
topbar has one **Code activity** entry, opening the reader in a new tab when
`dashboard.matrix.enabled` is set. The decorative Matrix view and its rain,
cascade, ghost and terminal effects are retired; there is no side-by-side
legacy view. Saved `?kiosk=1&view=matrix` display URLs keep working as a
deprecated alias that opens the reader; prefer `?kiosk=1&view=reader`. The
`mx.*` URL options and `hive.matrix.*` browser preferences are ignored.

The internal `dashboard.matrix.*` configuration names and `/api/matrix/lines`
endpoint are deprecated names retained for compatibility; do not rename existing
configuration. They continue to enforce the same public repository allowlist,
author restriction, dashboard read authorization and scrub/path filters. Code
activity stays **off by default**: this cutover enables no capture or broadcast.
When inactive, the content endpoint answers 404 and the reader says it is not
enabled. There is no anonymous access or workspace/pre-push capture.

- **Cards.** Each card is a complete contiguous add/remove region from a
  validated unified-diff hunk at an actual published PR head. Indentation, blank lines
  and repeated lines are kept. Additions start with a green `+`, and removals
  start with a red `−`. Long lines wrap at a
  fixed font size and are never truncated. Every card shows the repository
  and PR number, the file, the source label (`Pushed PR`), and when hive
  observed the change. The repository links to the real pull request. Code is
  always shown as text and is never parsed as HTML.
- **Pacing.** One card is read at a time. A card stays in focus for a few
  seconds plus a little more for each line, up to 30 seconds, and then the
  next card scrolls into view. New work waits behind the paragraph being read.
  When the reader is caught up, it holds quietly. Opening backlog is labelled
  **Buffered snapshot**. **Replay buffered snapshot** explicitly replays only
  the retained regions with a replay label; automatic replay is off. There is
  no filler, typing effect or sound.
- **Pause.** Press **P**, press **Space**, or use the **Pause** button to pause
  or resume. Scrolling with the wheel, touch, arrow keys, Page Up/Page Down,
  Home or End also pauses the reader so you can inspect the text. The feed is
  native, scrollable text.
- **Motion.** With `prefers-reduced-motion`, every card is shown at once and
  nothing scrolls by itself. Hiding the tab clears buffered browser code;
  returning obtains a new buffered snapshot.

The reader requests `GET /api/matrix/lines?format=regions&since=<seq>` through
existing dashboard read authorization. The sentinel's existing optional patch
observer feeds this memory-only projection; no new poller or workspace collector
is installed. Only positively identified Hive/clanker PRs from explicitly
allowlisted, verified-public repositories are eligible. Private or unknown
visibility fails closed. The source reports its last completed ingest pass and
next expected pass; a cold empty feed does **not** mean no work happened. Its
freshness is bounded by sentinel polling, unchanged-head suppression and budgets,
not a live editor stream.

Changed regions preserve both signs, indentation, blanks and repeated lines.
An unsafe addition **or removal** drops its entire region. Built-in path denies
and configured exclusions still apply. Admission, pagination, deduplication and
eviction operate on whole regions. Limits are 4,096 runes per line, 16 KiB per
region, 200 changed lines per head, 600 per minute, and 2,000 lines / 512 KiB of
server text. Browser history holds at most 1,200 lines / 256 KiB of UTF-16 text
and 32 visible cards, evicting whole regions. These are text bounds, not total
process-memory measurements. Secret filtering remains heuristic.

Policy changes clear server buffers and rotate a policy epoch. The browser
clears its retained code and replay history on a changed epoch, disabled or
unauthorized response, failed pull, or hidden tab. A 30-second authorized pull
recovers missed sequence-only SSE nudges; code is never sent on SSE or logged.
Buffers no longer persist across restarts, including the legacy Matrix line
projection. Existing `/data/matrix-lines.json` files are neither restored nor
updated; operators may remove such historical files according to their own
retention policy. The sentinel evaluated-head map remains separate and persists.
There is no `dashboard.matrix.workspaces` setting or pre-push capture.

## PR review and link signals

PR pills also carry GitHub's own review state and conversation evidence
([#8968](https://github.com/hivecommons/hive/issues/8968)). Every field is
display-only: no enumeration, review, hold, or merge gate reads any of them.

- **Review decision.** `protection.review_decision` (`APPROVED`,
  `CHANGES_REQUESTED`, `REVIEW_REQUIRED`), with `protection.approvals_given`
  and `protection.changes_requested_by`, comes from the one-per-repository
  GraphQL query the sweep already runs for branch-protection facts
  (`protectionCollector`, `pkg/github/protection_facts.go`). The pill shows
  👍 approved, 👎 changes requested (tooltip names the reviewers), or 👀
  review required. GitHub reports a null decision on a base branch that
  requires no review; the decision then stays unknown — it is never inferred
  — and the reviewer opinions GitHub did return are shown as opinions
  ("2 approvals on GitHub — no review decision", "changes requested by @x —
  no review decision from GitHub"). A null decision can also mean an
  outstanding code-owner review: with no other approvals required, GitHub
  reports `reviewDecision` null even while it waits on a code owner
  ([#12953](https://github.com/hivecommons/hive/issues/12953)). For a
  `blocked` PR with a null decision the sweep looks up the base branch's
  rules and records `protection.code_owner_review_required` with
  `protection.code_owner_rule_source` (the ruleset or classic protection
  rule behind it); when the required checks are also green, that review is
  what GitHub is waiting on, the merge classifier skips the PR, and the
  your-turn table above marks it `review_decision_required`. The reason
  names code-owner review only while a reviewer or team is requested (GitHub
  auto-requests the code owner); with none it reads "blocked by a branch rule
  Hive does not read (<rule source> requires code-owner review)" — still a
  block. Any decision
  or opinion places the PR in the **In review** band unless a higher band
  already claimed it.
- **Requested reviewers and teams.** `requested_reviewers` (logins) and
  `requested_teams` (slugs) come from the list payload at enumeration time —
  no additional request — on actionable, held, and stale-draft PRs alike. The
  pill shows 👥; the tooltip lists them.
- **Conversation volume.** `comment_count` and `review_thread_count` are
  GitHub totals (`totalCount` only, no thread nodes) added to the same
  per-repository GraphQL request as the review decision, so they cost
  response size rather than an additional request. The pill shows `🗨 N`
  with the sum; the tooltip splits comments from review threads. Nothing is
  shown when both are zero.
- **Linked issues.** `linked_issues: [{number, title, repo, state, url}]`
  are the `closingIssuesReferences` GitHub reports for the PR: the first 10
  from the batch PR query when it answered for the repository (the default
  path), else the first 20 from that same per-repository review-signals
  request. Both producers fill every field. The pill's action cluster shows
  a `🔗` badge that opens the first still-open one (else the first); the
  tooltip lists all. This is the PR-side mirror of the issue column's
  `linked_prs` badge, and like it comes only from the snapshot — the card
  never infers or fetches relationships. The
  [activity monitor](#hive-activity-monitor) uses `title` and `state` to
  name a linked issue that is not itself listed in the snapshot. A reference
  that reaches the cycle with only its number — an older persisted snapshot,
  or an issue already closed by an earlier PR while a superseded PR's body
  still says `Fixes #N` — is completed after the review-signals pass
  (`EnrichLinkedIssueTitles`, `pkg/github/linked_issue_titles.go`): from the
  forgestate cache when it still holds the issue, else one targeted issue
  read per issue, remembered for 24 hours (a failed read for one hour, a 404
  for the full day), at most eight reads per cycle — never one per cycle per
  issue.

The extended request is tried first; a forge that rejects one of the added
fields (an older GHE) is asked the decision-only query instead, so the review
decision the merge-block wording depends on is never lost to a display
field. Stale drafts, which `EnrichCIStatus` never touches, receive these
signals through `EnrichReviewSignalsAndWorkPRs` — the same per-repository
query and no per-PR mergeability or check-run fetch, since a draft is not a
merge candidate. The same call stamps `linked_issues` onto the sidelined PRs
(drafts, exempt-labelled) in each repository's work details, so a draft whose
body says `Fixes #N` pairs with that issue in the activity monitor; a
repository with both stale drafts and sidelined PRs still costs one query, and
none when the batch PR query already answered.


### Settings → Labels → Reporter trust: clanker-requested

The Reporter trust block also controls the opt-in `clanker_requested` policy, which parks, closes or reports pull requests from authors the hive has not approved and steers them to the [ClankeR relay](contributor-relay.md#steering-outside-prs-to-the-relay-clanker_requested). That section has the full rules; this one covers the controls.

Hive-wide controls, under **Clanker-requested PRs**:

- **Toggle** for `project.issue_filter.reporter_trust.clanker_requested`, the hive-wide switch (off by default). While it is off, repositories that inherit do nothing, and a repository with its own action still runs it.
- **Label name** (placeholder `clanker-requested`) for `clanker_requested_label`; it must not be blank.
- **Comment addendum** textarea for `clanker_requested_addendum` (optional, max 1000 bytes), appended to the issue comment and to both PR notices. A live **preview** of the issue comment updates as you type.
- **Action for unapproved PRs**: `park` (the default: label, hold and one notice), `close` (one close notice, then close) or `report` (no change on GitHub; a `clanker_requested_would_close` audit entry).
- **Approved tiers**: one checkbox per contributor trust tier for `clanker_requested_approved_tiers`. Unconfigured, `trusted`, `merger` and `advisor` are checked. A tier approves an author only with a verified GitHub login and never when the contributor is revoked.
- **Approved accounts**: add a GitHub login and the dashboard looks up its account ID (`POST /api/clanker-requested/accounts/resolve`, owner only; an unknown login returns `404` and is not added). Each entry shows the login and the ID, and is matched on the ID, so it survives a rename.
- **Close notice** and **Park notice** textareas (max 4000 bytes; empty uses the built-in wording) with the `{linked_issues}`, `{relay_setup_url}` and `{contribute_url}` placeholders. `{contribute_url}` renders a link to this hive's contributor page (`dashboard.public_url`, else `hub.dashboard_url`, plus `/contribute`); a line that carries it is left out when neither is set. **Preview** renders the notice for both cases the built-in wording splits on — a PR that links an example issue and one that links none — with the relay link and the addendum through `POST /api/clanker-requested/notice/preview`, and posts nothing to GitHub. **Reset** restores the built-in wording.

Association approval (the trusted associations and trusted logins above in the same block) always applies, and PRs from the hive's App and identities, from GitHub bot accounts and through the relay are always exempt; no control removes them.

Per-repository overrides are on each repository's row in **Settings → Repos**:

- **Clanker-requested action**: `inherit`, `off`, `park`, `close` or `report`. A repository with its own action runs it even while the hive-wide switch is off, so one repository can opt in alone.
- **Approved tiers**: a comma-separated list that replaces the hive-wide set for this repository. Blank inherits; `none` saves an empty set, so no tier approves anyone there.
- **Extra approved accounts**: added by login through the same lookup. They add to the hive-wide list and never remove from it.
- **Close notice** and **Park notice** overrides; blank inherits the hive notice.
- **Clear all overrides** returns the repository to the hive-wide policy.

`GET /api/config/governor` returns the hive-wide values in `reporterTrust` (`clankerRequested`, `clankerRequestedLabel`, `clankerRequestedAddendum`, `clankerRequestedAction`, `clankerRequestedApprovedTiers`, `clankerRequestedApprovedUsers`, `clankerRequestedCloseMessage`, `clankerRequestedParkMessage`, plus `knownClankerActions`, `knownClankerRepoActions`, `knownContributorTiers` and the built-in `defaultClankerCloseMessage` and `defaultClankerParkMessage`), and each repository's `effective` and own `value` in `repoClankerRequested`. `PUT /api/config/governor` saves the hive-wide values and `PUT /api/config/governor/repos` saves `repoClankerRequested`. Both validate the values and audit each change with its before and after values.

**Clearing the parked backlog.** For a repository whose effective action is `park` or `close`, an owner can close the PRs this policy parked: `POST /api/clanker-requested/backlog/preview` lists the eligible PRs with a fingerprint, and `POST /api/clanker-requested/backlog/confirm` queues them. A confirmation for a list that changed since the preview is refused with `409` and the new list. Hive closes at most 10 per poll, after new PRs, re-checks each one first, posts the close notice, does not count these closes toward the hourly safety limit, and records the run as the operator's action. The Repos row has no backlog button yet; call the endpoints with an owner session.

**Seeing it work.** Automatic closes are capped at 60 per repository per hour; beyond that a PR is parked and a `clanker_requested_safety_deferred` entry is written. Every park, close, re-close, would-close, deferral, release and backlog run is in the **Audit Log** section: filter by action `clanker_requested_*` and the repository. The recommended rollout is to set one repository to `report`, read its would-close entries, then switch it to `close`. On a hub-managed hive, upgrade the hub before changing these settings; an older hub's configuration sync drops them.

See [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#clanker-requested-policy-for-outside-prs).

## Appearance themes

Owners can choose a hive-wide dashboard theme in **Settings → Appearance** or by
editing the persisted config through `PUT /api/config/dashboard/theme`. The
config surface is:

```yaml
dashboard:
  theme: hive           # built-in id from /api/themes, or custom
  theme_overrides:
    tokens:
      "--accent": "#e0a33a"
    light_tokens:       # applied in light mode only
      "--surface-0": "#fdfaf3"
    background:
      image: https://example.org/bg.svg  # https or data: URI only
      opacity: 0.08
      attachment: fixed
    custom_css: |
      .panel { border-radius: 2px; }
```

### Skins

Skins are the look layer above themes (RFC #22969, `dashboard.skins`). A skin
document carries a theme (a built-in base plus tokens and fonts), a feel
(density, corners, shadows, motion, text scale), per-device layouts and
widget/chart choices. The topbar palette button swaps skins in one click;
**Settings → Skins** is the look layer's tab: a Gallery (every built-in,
installed and saved skin, with hover preview and one-click apply), and for the
owner Layouts (per-device picks), Policy (`viewer_choice`, `allowed_sources`,
`min_tier`, `channel`, `auto_update`), Advanced (library import, export, saved
document management, the authoring contract) and **Skin Studio**, which creates
and edits them. A `?skin=<ref>` URL parameter tries a skin on for that tab
only; a slim bar offers **Copy skin link**, **Apply** and **Dismiss**.

```yaml
dashboard:
  skins:
    selection: clubanderson/honey-amp   # hive default; empty keeps the theme look
    viewer_choice: true                 # false pins everyone to selection
    by_user: { alice: clubanderson/honey-amp }
    by_device: { phone: clubanderson/compact }
    documents:
      - apiVersion: skins.hivecommons.dev/v1
        kind: Skin
        metadata: { id: clubanderson/honey-amp, name: Honey Amp, version: 1.0.0 }
        spec:
          theme: { base: hive, tokens: { --brand: "#f4c75f" } }
          feel: { density: compact, corners: sharp, type_scale: 1.0 }
          layouts:
            spoke:
              base: { order: [overview-section, activity-monitor-section] }
              phone: { order: [overview-section, activity-monitor-section], only: true }
```

A selection names a saved document or a built-in skin (`hive/<theme>`). Resolution is person, then device, then hive default, then the built-in theme. Saved documents may not use the reserved `hive/` owner; edit a built-in by duplicating it. A caller who is not the owner saves only under their own login prefix, so one viewer cannot overwrite another person's saved skin by id.
A selection that names no saved document, or a document that no longer
validates, falls back to the default look instead of breaking the dashboard.
The spoke renders CSS from the validated document server side; the browser
never turns a stored string into a style rule. The activity monitor's phone
geometry (26px action row, 44px tap targets, 11px text floor) is preserved when
a skin is applied. Documents are validated by `pkg/dashboard/skin`; the schema
is served at `GET /api/skins/schema` and the agent prompt contract at
`GET /api/skins/authoring`.

Built-ins are loaded from one YAML file per theme under `src/pkg/dashboard/theme/themes/`. Initial themes include `hive`, `hive-dark`, `hive-light`, `star-wars`, `dungeons-and-dragons`, `star-trek`, `cyberpunk`, `terminal`, `solarized-dark`, `nord`, `sandstone`, and migrated contributor profile skins such as `contributor-violet-advisor`. Theme files can set `scopes: [dashboard, contributor]` so the same catalog drives dashboard Appearance and contributor profile styling. Tokens are
validated against the dashboard's `:root` CSS custom properties so typos fail
fast. Custom CSS is capped at 32 KiB, strips HTML/style-breakout characters, and
only permits `https:` or bounded `data:` URLs; inlined backgrounds are capped at
256 KiB. `/api/theme.css` serves the effective theme with an ETag and is linked
from the document head so the themed stylesheet is available before first paint.

Skins build on that catalog: every theme preset is a built-in skin
`hive/<id>@1.0.0`, and the authored launch collection (RFC #22969 S-47/S-48)
ships beside it — one YAML document per skin under
`src/pkg/dashboard/skin/launch/` (Mixtape 2000, Boomstick '96, Neon Coast,
Laserdisc Quest, Insert Coin, Cartridge, Mission Control, Blueprint,
Broadsheet, Honeybee Junior, Calm Hive and the Wallboard TV default). Each
document carries its own palette, typography, feel, per-device layouts and
chart choices, loads through the same `Validate` an imported skin passes,
and resolves through `?skin=hive/<slug>` like a preset.

A dark preset (and `custom`) without its own `light_tokens` derives its
light-mode surfaces, lines, text, scrim and shadows rather than reusing its
dark values, so a `tokens` override of one of those changes dark mode only,
while light mode is the dashboard's default view. `light_tokens` takes the same
allowlisted tokens and applies them in light mode only, after `tokens`: on top
of the preset's own `light_tokens` when it has them, otherwise on top of the
derived palette, so tokens you do not list keep their light-mode values.

### Settings → Appearance

The **Appearance** tab in Settings renders the built-in preset gallery with
swatches for background, panel, accent, and text colors. Hovering a card previews
it, **Apply** persists the preset, **Reset to preset** removes overrides, and
**Apply background/CSS** saves the background URL, opacity, honeycomb watermark,
fonts, the CSS token and light-mode token overrides, and the custom CSS textarea
(with byte counter). The existing dark/light button asks
the theme API for the closest light or dark built-in variant and refreshes
`/api/theme.css` without reloading the dashboard.

Preset screenshots are committed in `src/docs/images/themes/` for the shipped catalog.

The contributor profile page uses the same theme catalog. Its former local profile
style numbers map to `contributor-*` theme ids, so existing browser-local choices
continue to work while new themes appear in the profile picker. Contributor CSS is
layered after shared theme variables and hive-wide custom CSS: theme vars → admin
Appearance custom CSS → contributor `?style=owner/repo/path.css@ref` stylesheet.


### How to add a dashboard theme

Create one YAML file in `src/pkg/dashboard/theme/themes/` and give it a unique
`id`, display `name`, original `description`, `author`, `dark` flag, `tokens`,
optional `background`, optional `custom_css`, and `fonts` stacks. The directory
README documents the full schema and guardrails. The theme loader embeds every
`*.yaml` file with `embed.FS`; adding a file automatically makes it appear in
`GET /api/themes`, `GET /api/theme.css?theme=<id>`, and Settings → Appearance.
CI runs `pkg/dashboard/theme` tests that parse every file, enforce unique IDs,
and reject unsupported dashboard CSS variables, so theme-only changes are a good
first issue when the palette is original and avoids logos, copyrighted imagery,
quotes, or bundled proprietary fonts.

## UI conventions: no native browser dialogs

Hive hub and spoke UI code must not call browser-native dialog APIs such as `prompt()`, `alert()`, `confirm()`, `showModalDialog()`, or native-styled `<dialog>.showModal()`. Use the themed in-app helpers instead (`hivePrompt`, `hiveConfirm`, `hiveAlert`/toast, or the contribute admin modal) so dialogs match the dashboard, are accessible, and do not block the whole tab. The ratchet tests `TestNoNativeBrowserDialogsRatchet` in `pkg/dashboard` and `pkg/hub` scan shipped UI sources and should be updated only to make the rule stricter.

## Settings → Compliance

The **Compliance** tab in Settings (merger or owner) shows how this hive's
configuration lines up with the selected compliance framework profiles. It
opens with a banner: Hive is not certified; the tab maps your configuration
to control requirements.

- **Framework profile** — tick the frameworks to evaluate
  (`compliance.frameworks`); saved by the footer **Save & close** through the
  owner-only `PUT /api/config/governor/compliance`.
- **Controls** — every control grouped by domain with its implementing
  setting(s), current → recommended value and a status pill. Owners get an
  inline toggle for boolean settings and **Apply recommended** per domain
  (a themed confirmation lists each change); other settings link to their
  owning tab with **Open setting**. Changes are staged in the owning section
  and written only on Save. Mergers see the tab read-only.

Details, including which settings can be toggled inline, are in
[Compliance controls](compliance.md#using-the-compliance-tab).

## Focused Übersicht widgets

Beyond the combined `hive-status.widget.jsx`, the repository ships five focused
widgets under `dashboard/ubersicht/` — one panel each, phone-widget sized, so an
operator can place only the readout they want on a desktop. Each is skin-aware
in the same way as the combined widget: it reads `GET /api/widget/skin` with
the read-only widget token in the `X-Hive-Widget-Token` header, follows the
same selection order, re-reads the palette when the `X-Hive-Skin-Digest` its
data poll reports changes (60 s `SKIN_REFRESH_S` as the staleness bound),
re-renders only when the skin digest changes, and keeps its built-in plain
palette when the skin or the data is absent. Every widget polls on a bounded,
named interval and carries no hive-specific strings.

| Widget | File | Reads | Shows |
| --- | --- | --- | --- |
| Activity | `activity.widget.jsx` | `GET /api/widget/activity` | Recent runs, PRs and issues opened, merges, and a compact per-bucket merge sparkline over the last 24 hours. |
| Cost | `cost.widget.jsx` | `GET /api/widget/cost` | Estimated total spend, the hour/day/week/month windows, the budget projection, token totals, a cumulative-spend sparkline, and up to four mini remaining-usage horseshoes (provider + % left). |
| Governor | `governor.widget.jsx` | `GET /api/widget/governor` | Status first (active, mode, breaker, budget-exhausted), then the BP issues/PRs split with the needs-human count, the budget, hold counts, queue, paused lanes, and the same mini usage horseshoes. |
| Contributors | `contributors.widget.jsx` | `GET /api/widget/contributors` | Pool counters (registered, online, active, abandoned, PRs) and the top contributors by reported PRs. |
| Customers | `customers.widget.jsx` | `GET /api/widget/customers` | **Derived aggregates only:** total people, 7/30-day growth, activity levels, a satisfaction distribution and a new-per-day sparkline. The widget carries a visible **derived** badge and states "no names or domains". The panel is owner, merger and read-write for interactive sessions; the read-only widget token and Linux widget keys get the derived aggregate, and a plain read-role session gets the empty derived fallback. |

Every focused widget carries the same self-update block as the combined
widget: it fetches its own latest source from `GET /api/widget/source/<name>`
at most once a day and replaces itself, keeping its configuration block, so a
focused install also never needs a manual re-copy. Each widget's name is its
file name without `.widget.jsx`.

The five endpoints are read-only and aggregate-only, registered like
`/api/widget/summary` and `/api/widget/skin`, and admitted by the widget token
only — a request carrying the token against any other path, or any non-GET
method, is refused. The customers endpoint returns counts and distributions
only: no customer name, identity, domain or repository can appear in its
payload, the same boundary the data-sharing rule draws between derived
aggregates (fine, labelled) and private domains (never).
