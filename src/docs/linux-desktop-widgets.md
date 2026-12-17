# Hive widgets on Linux desktops (KDE Plasma and GNOME)

The seven Hive desktop widgets that macOS gets through Übersicht are also
available for **KDE Plasma 6** (as plasmoids) and **GNOME Shell 45 or later**
(as Shell extensions): hive status, activity, activity detail, contributors,
cost, customers and governor. You export them from the dashboard and install
each one by pasting a single command into a terminal. The widget arrives
already connected to your hive and styled in its current look; there is no
file to edit or copy by hand.

Linux widgets are read-only. They poll only the hive's read-only widget
endpoints (`/api/widget/*`) with their own key, and cannot change anything on
the hive.

## What each widget shows

Each Linux widget shows the same readouts as its macOS counterpart (see
[Focused Übersicht widgets](dashboard.md#focused-übersicht-widgets)), with the
exception of hive status.

| Widget | Reads | Shows | Refresh |
| --- | --- | --- | --- |
| Hive status | `/api/widget/summary`, `/api/widget/governor` | Agent states (running out of total, each agent's state), governor status and mode, queue, next kick, budget bar, and the your-turn counts. | 5 s |
| Activity | `/api/widget/activity` | Merges, opened PRs and created issues, a sparkline, and the latest runs. | 15 s |
| Activity detail | `/api/widget/activity-detail` | The BP issues/PRs split (or the single backlog number on an older hive), needs-human, on-hold and moving counts, and each open item with its lane chevrons, NH and H chips, age, and the row's decision affordances (Let hive decide, Approve / Approve and let hive merge, Accept triage, Hold / Release hold). A decision is a labelled link to that exact item in the dashboard activity monitor — the widget token is read-only, so the action runs there. | 30 s |
| Contributors | `/api/widget/contributors` | Registered, online, active and PR counters, and the top contributors by PRs. | 30 s |
| Cost | `/api/widget/cost` | Estimated total, this hour, today and this week, the budget bar with projection, a spend sparkline, and up to four remaining-usage horseshoes. | 30 s |
| Customers | `/api/widget/customers` | Derived aggregates only: total and 30-day growth, new and active counts, a sparkline, and engagement levels. The panel is owner, merger and read-write for interactive sessions; the widget token and Linux widget keys receive the derived aggregate (no names or domains), and a plain read-role session gets the empty fallback. | 60 s |
| Governor | `/api/widget/governor` | Status (active, paused, breaker, budget paused), mode, the BP split with the needs-human count, queue, hold, next kick, budget, usage horseshoes and paused lanes. | 10 s |

**Linux hive status is smaller than the macOS one.** The macOS hive status
widget reads the hive's full `/api/status`, which a widget key cannot read.
The Linux version is built only from the summary and governor panels, so it
shows agent states and the governor readouts (mode, queue, next kick, budget)
but **omits per-agent activity detail, per-agent metrics and repo chips**.

**Skin.** Each widget either follows the hive's current look or keeps the skin
you pinned at export. It re-reads the skin at most every 10 minutes, so a
change of look shows up within 10 minutes. It picks the skin's light or dark
palette from the desktop: Plasma's colour scheme on KDE, the GNOME
*Appearance* (light/dark) setting on GNOME.

**Card opacity (KDE).** The KDE card can be translucent so the wallpaper shows
through. Pick the default in the export dialog (*Card opacity (KDE)*, 100% to
40% in steps of 10) or with `opacity=` on the export API; change it later in the
widget's own settings (*Configure → Appearance*). 100% keeps the skin's own
background; lower values scale its alpha, never below the 40% readability
floor, and below 80% the text gets a shadow so it stays legible. GNOME widgets
ignore the setting.

**Offline and refused keys.** When the hive cannot be reached, the widget shows
a plain palette and "no data". When the hive refuses the key (HTTP 401 or
403, for example because the key was revoked), it shows the plain palette,
"no data", the HTTP status, and asks you to re-export the widget from the
dashboard's **Linux widgets** dialog, which creates a new key.

## Export and install

1. In the dashboard, open the avatar menu and choose **⬇ Linux widgets**
   (owners only; the export shows a new key's value).
2. Pick the desktop (**KDE Plasma** or **GNOME**), the widgets (one, several or
   all seven), the skin mode (follow the hive's look, or pin the current skin)
   and, optionally, a key name and a hive label. The label (default: the
   hive's name, shortened) is shown small in each card header, in the tooltip,
   in the Plasma widget title and in the GNOME indicator name. The widget's
   name in Plasma's **Add Widgets** picker and GNOME's **Extensions** app also
   includes the label, for example **Hive Status (knuckle)**.
3. Choose **Create keys + commands**. Each widget gets its own key and one
   install command. **Copy install command** copies it; **Show command** opens
   it in the in-app viewer; **Files** shows the package files for review.
4. Paste each command into a terminal on the desktop. No edits, no browser
   download.

The command is self-contained: it decodes the widget package embedded in it to
a temporary file, hands that file to the desktop's own install tool, and
deletes the temporary file.

You can install the same widget from several hives side by side. Re-exporting
from the same hive upgrades its package in place, even if you change the
label. The package ID includes a short slug based on the dashboard origin
(`dashboard.public_url`, then `hub.dashboard_url`, or the address used to
export when neither is set). If neither is set, use the same dashboard
address when re-exporting so it upgrades the installation you expect.

### KDE Plasma 6

The command runs `kpackagetool6 -t Plasma/Applet`, upgrading a widget that is
already installed and installing it otherwise. Then right-click the desktop or
a panel, choose **Add Widgets…**, search for "Hive" and drag the widget out.
On the desktop it shows the full card; in a panel it shows a coloured dot and
one headline (for example spend for cost, the mode for governor) and opens
the card on click.

To remove a KDE widget, remove it from the desktop or panel, then uninstall the
package:

```bash
kpackagetool6 -t Plasma/Applet -r 'org.hivecommons.hive.<hive-slug>.<widget>'
```

Use the exact ID in the install command. `<widget>` is one of `hive-status`,
`activity`, `activity-detail`, `contributors`, `cost`, `customers`, `governor`.

### GNOME Shell 45 or later

GNOME has no public desktop-widget surface, so each Hive widget is a **top-bar
indicator**: the bar shows a coloured dot (green when live, red when offline)
and one headline, and clicking it opens the full widget card in a dropdown.

The command runs `gnome-extensions install --force` and then
`gnome-extensions enable 'hive-<hive-slug>-<widget>@hivecommons.org'`. GNOME Shell loads a
newly installed extension only at the next session on Wayland, so if the
command says so, **log out and back in**, then run the printed
`gnome-extensions enable …` line (or enable it in the *Extensions* app). On
X11 you can instead restart the Shell with Alt+F2, `r`, Enter.

**Card opacity (GNOME).** Each GNOME widget has its own preferences page
(*Extensions* app → the widget → *Settings*, or
`gnome-extensions prefs 'hive-<hive-slug>-<widget>@hivecommons.org'`) with a **Card
opacity** choice from 100% (solid, the default) down to 40% in steps of 10,
the same steps as the KDE card. Below 100% the card background becomes
translucent and the widget's own dropdown drops the Shell's opaque menu
background, border and padding, so the desktop shows through; no other Shell
menu changes. 40% is the readability floor, and below 80% the card's text gets
a soft shadow. The setting is stored per hive and widget in GSettings
(`org.gnome.shell.extensions.hive-<hive-slug>-<widget>`, key `card-opacity`) and applies
at once, without exporting the widget again.

To remove a GNOME widget, use the exact UUID from the install command:

```bash
gnome-extensions uninstall 'hive-<hive-slug>-<widget>@hivecommons.org'
```

### Replace widgets installed before multi-hive support

Existing widgets with IDs that contain no hive slug keep working. To migrate,
export and install the new package first, add it to the Plasma desktop or
enable it in GNOME, and confirm it shows the right hive. Then remove the old
card from the Plasma desktop or panel and uninstall the old package with the
command for your desktop (replace `<widget>` with its name, such as `cost`):

```bash
# KDE Plasma
kpackagetool6 -t Plasma/Applet -r 'org.hivecommons.hive.<widget>'
# GNOME
gnome-extensions uninstall 'hive-<widget>@hivecommons.org'
```

Set the old card's appearance again on the new widget if you customized it;
the new package does not inherit the old settings. You can revoke the old
widget key once no remaining widget uses it.

### Install by API

The same export is available to scripts. With an owner session or the
dashboard's shared token:

```bash
# JSON: every widget's files, key name and install command
curl -H "Authorization: Bearer $HIVE_TOKEN" \
  "$HIVE/api/widget/export?target=kde&widgets=cost,governor&skin=follow&name=Desk"

# KDE with a translucent card: opacity= is 40..100 in steps of 10 (default 100)
curl -H "Authorization: Bearer $HIVE_TOKEN" \
  "$HIVE/api/widget/export?target=kde&widgets=cost&opacity=70"

# One widget as the installable archive (.plasmoid for KDE, .zip for GNOME)
curl -H "Authorization: Bearer $HIVE_TOKEN" -o hive-cost.plasmoid \
  "$HIVE/api/widget/export?target=kde&widget=cost&format=zip"
kpackagetool6 -t Plasma/Applet -i hive-cost.plasmoid

curl -H "Authorization: Bearer $HIVE_TOKEN" -o hive-cost.zip \
  "$HIVE/api/widget/export?target=gnome&widget=cost&format=zip"
gnome-extensions install --force hive-cost.zip
```

`widget=<name>` names exactly one of the seven widgets — the same spelling the
macOS export uses — and returns only that widget's package and install
command. `widgets=a,b|all` still exports several at once; the two selectors
are mutually exclusive. An unknown name is a 400 that lists the shipped names,
and a rejected request creates no key.

Each export call creates new keys; the archive and the copy-text view carry
the same files.

## Linux widget keys

Each exported Linux widget has its **own named, read-only key**, separate from
the key the macOS and iPhone widgets share:

- **Creating or revoking a Linux key never disconnects another widget.** Every
  other Linux key, and the macOS/iPhone key, keep working. Setting up the
  iPhone widget again, or re-exporting the macOS widget, replaces only the
  macOS/iPhone key and leaves every Linux key working.
- **Named.** Keys are named `<name> · <widget>`, for example `Desk · cost`.
  With no name the desktop's name is used (`KDE · cost`, `GNOME · governor`).
- **Up to 20 per hive.** Creating one more is refused with a message to revoke
  an unused key first, and nothing is created.
- **Same narrow scope as the macOS/iPhone key.** A Linux key reads only the
  read-only widget endpoints, only with `GET`, and only from the
  `X-Hive-Widget-Token` header (never `Authorization`). Any other endpoint
  refuses it.
- **Shown once.** The hive stores only a fingerprint (SHA-256) of each key, in
  its own file next to the macOS/iPhone key's. A key's value appears only in
  the export that created it.

**List and revoke.** The **⬇ Linux widgets** dialog lists every Linux key with
its name, desktop, creation time and last use (updated at most every 10
minutes). **Revoke** asks for confirmation in the dialog, then removes that
key only; the widgets using it show "no data" with the refusal and stop
updating. The same operations by API (owner only):

```bash
curl -H "Authorization: Bearer $HIVE_TOKEN" "$HIVE/api/widget/keys"
curl -X DELETE -H "Authorization: Bearer $HIVE_TOKEN" "$HIVE/api/widget/keys/<id>"
```

The macOS/iPhone key is not listed here; manage it from the iPhone widget
dialog (see [Hive on your iPhone Home Screen](ios-widget.md)).

## Hosted hives

Linux widgets work against a hosted hive exactly as the macOS widgets do: the
hub already lets the read-only widget endpoints through to the hive with the
key in `X-Hive-Widget-Token`, so a widget gets data rather than the hub's
sign-in redirect. Exporting, listing and revoking keys need a dashboard
session, like the rest of the owner settings.

## Troubleshooting

- **"no data" and "the hive could not be reached".** The desktop cannot reach
  the hive address in the widget. Check the address the dashboard was opened
  at; the export uses it.
- **"no data (HTTP 401)" or "(HTTP 403)".** The key was revoked or the hive no
  longer has it. Re-export the widget from **⬇ Linux widgets** and paste the new
  command; it replaces the installed widget.
- **"…widgets are not available yet".** This hive's build does not ship that
  desktop's widgets; upgrade the hive.
- **A widget does not follow a new look.** A follow-mode widget re-reads the
  skin at most every 10 minutes; a pinned one keeps its skin on purpose.
  Re-export to change the mode.
- **Updating a widget.** Installed widgets do not update themselves when the
  hive is upgraded. Export and paste the command again.
