# Your first skin: from Settings to Skin Studio to a saved, applied, per-device skin

This tutorial walks you through creating your first Hive skin, saving it, and applying it to your dashboard — with per-device layouts so it looks right on phone, tablet and desktop.

## Prerequisites

- A Hive v6 dashboard (v6.146.0 or later)
- Signed in as a viewer (any role)
- The **Appearance** tab in Settings is visible

## Step 1: Open the Skin Studio

1. Open your dashboard and click **Settings** (gear icon, top right)
2. Choose **Appearance** from the left sidebar
3. Click **Skin Studio** — this opens the studio in a new tab

The studio has three panes:
- **Left**: Live preview (phone / desktop toggle)
- **Center**: Form controls for colours, fonts, feel, layout
- **Right**: JSON editor (the raw skin document)

## Step 2: Pick a starting point

At the top of the center pane, choose **Duplicate a built-in**. The dropdown lists every built-in theme (`hive`, `nord`, `cyberpunk`, etc.). Pick one you like — this fills the form and the JSON editor with a valid skin document.

> **Why duplicate?** Built-in skins (`hive/*`) are selectable but not editable in place. Duplicating gives you your own ID (`yourlogin/slug`) so you can save changes.

## Step 3: Give it an identity

In the **Identity** section:
- **Name**: A display name people will see in the skin list (e.g., "Honey Amp")
- **Slug**: A short lowercase name (e.g., `honey-amp`). Your ID becomes `yourlogin/honey-amp`
- **Description**: One sentence shown in the gallery
- **License**: Defaults to `CC-BY-4.0`; choose another if you prefer

Click **Save draft** (top right). The studio validates and shows any problems with codes like `SKIN-ID-002` — each has a plain message and a suggested fix.

## Step 4: Set colours and fonts

### Colours (Theme → Tokens)
The token table shows every allowed CSS custom property. Start with:
- `--brand`: Your accent colour (e.g., `#f4c75f`)
- `--surface-0`: Page background (e.g., `#0b0a07`)
- `--text`: Primary text colour
- `--chart-1`…`--chart-8`: Chart palette (the studio shows a swatch row)

> **Tip**: Only set tokens you want to change. Unset tokens inherit from the base theme.

### Fonts (Theme → Fonts)
- **UI font**: Interface text (e.g., `'IBM Plex Sans', system-ui`)
- **Mono font**: Code, logs, IDs (e.g., `'IBM Plex Mono', monospace`)

### Background (Theme → Background)
- **Image**: Choose **Asset** and pick a file you uploaded in **Assets**, or paste a `data:` URI
- **Opacity**: 0–1 (0.12 is a subtle texture)
- **Scope**: `page` (behind everything), `cards` (behind panels), or `both`
- **Attachment**: `fixed`, `scroll`, or `local`

## Step 5: Adjust the feel

The **Feel** section maps five sliders to design tokens — no CSS needed:

| Slider | Values | What it changes |
|--------|--------|-----------------|
| **Density** | Compact / Cozy / Roomy | Spacing scale (`--sp-*`) ×0.8 / ×1.0 / ×1.25 |
| **Corners** | Sharp / Soft / Round | Border radius (`--r-sm`, `--r`, `--r-lg`) |
| **Shadows** | Flat / Soft / Deep | Elevation shadows (`--shadow-*`) |
| **Motion** | None / Subtle / Full | Animation durations (`--duration-*`, `--ham-move-ms`) |
| **Type scale** | 0.85 – 1.4 | All font sizes (`--fs-*`) |

The preview updates live. `prefers-reduced-motion` always wins over the Motion setting.

## Step 6: Arrange sections per device

This is where a skin becomes more than a theme. Switch the preview between **Phone**, **Tablet**, **Desktop**, **Wide**, **TV**.

### Layout controls (Layouts → Spoke)
For each form factor you see:
- **Order**: Drag section IDs into the order you want. Sections not listed keep template order.
- **Hide**: Check sections to hide. `overview-section` and always-visible items (notices, security prompts, help, work waiting on you) cannot be hidden.
- **Collapse**: Check sections to start collapsed.
- **Spans** (desktop / wide / TV): `full`, `half`, `third` width.
- **Regions**: Assign sections to `main`, `aside`, or `ticker`.
- **Only**: If checked, *only* the ordered sections show on this device.

> **Phone geometry**: The activity monitor's phone layout is fixed at 26px action row, 44px touch targets, 11px minimum text. The `bottom_bar` field in the phone block controls which sections appear in the fixed bottom bar.

### Start simple
1. **Desktop**: Keep the default order, hide `cost-panel` and `debug-section`, collapse `faq-section`.
2. **Phone**: Enable **Only**, set order to `overview-section`, `activity-monitor-section`, `agents-section`. This gives you the focused phone view.
3. **Tablet**: Hide `cost-panel` and `debug-section`, keep the rest.

Click **Preview** (top right) to see the compiled CSS and layout JSON for each device.

## Step 7: Choose widgets and charts

### Widgets (Layouts → Widgets)
For any section that supports widgets (e.g., `overview.kpis`, `throughput.trend`):
- **Tiles**: Pick which KPI tiles show (e.g., `agents-active`, `prs-open`, `merged-24h`, `spend-today`)
- **Chart**: `sparkline`, `bars`, `line`, `donut`, `table`, `heat-strip`, `arc`
- **Range**: `24h`, `7d`, `14d`, `30d`

### Charts (Charts)
- **Defaults**: Which chart kind each generic slot uses (`series`, `share`, `gauge`, `distribution`)
- **Palette**: Up to 8 `--chart-N` tokens
- **Gridlines**: `none`, `subtle`, `strong`
- **Curve**: `linear`, `monotone`, `step`

## Step 8: Add assets (optional)

In the **Assets** section, drag and drop up to 16 images or fonts. Each becomes a `data:` URI you can reference as `asset:filename.svg` in `background.image` or `chrome.brand.logo`. Max 256 KiB per file.

## Step 9: Save and apply

1. Click **Save** (top right). The studio:
   - Validates the document (coded problems if any)
   - Compiles CSS and layouts for all six form factors
   - Shows a **diff** of what changed since the last save
   - Asks **Apply to this device?** (Phone / Tablet / Desktop / Wide / TV)
2. Choose the devices you want this skin on now, or **Apply to all devices**.
3. The skin is saved to your hive's config (`dashboard.skins.documents`) and your selection is recorded per device (`dashboard.skins.by_user[you][device]`).

> **Per-device selection**: You can have one skin on desktop and another on phone. The studio's "Apply to this device" checkbox controls this. The API also supports `PUT /api/skins/selection` with `scope: "device"` for device-wide defaults.

## Step 10: Verify it works

1. Close the studio tab
2. Open your dashboard on desktop — you should see your new skin
3. Open the same dashboard on your phone (or use the phone preview in Settings → Skins) — the phone layout applies
4. In **Settings → Skins**, your skin appears in the gallery with a **Selected** badge

## What just happened

| Action | Where it lives |
|--------|----------------|
| Skin document | `dashboard.skins.documents[]` in `hive.yaml` (on the `/data` volume) |
| Your per-device pick | `dashboard.skins.by_user["yourlogin"]["phone"]` etc. |
| Hive default | `dashboard.skins.selection` (owner-only) |
| Device-wide default | `dashboard.skins.by_device["phone"]` etc. (owner-only) |
| Compiled CSS | Served from `GET /api/skin.css?skin=yourlogin/honey-amp&ff=phone` |
| Compiled layout | Served from `GET /api/skin/layout?skin=yourlogin/honey-amp&ff=phone` |

## Next steps

- **Share it**: Click **Export** in the studio to download a `.hiveskin.json` file. Send it to a teammate — they can import it in **Settings → Skins → Advanced**. Sharing a link is even easier: while a `?skin=` try-on bar is showing, **Copy skin link** copies the URL with the try-on parameter.
- **Remix**: In the studio, choose **Duplicate this skin** to start a variation.
- **Marketplace**: When you're happy, publish to `docs.hivecommons.dev/skins` from the studio (owner role required).
- **Go deeper**: Read the [format reference](skins-format.md), the [agents guide](skins-agents.md), the [layers guide](skins-layers.md) and the [review policy](skins-review-policy.md).

## Troubleshooting

| Symptom | Fix |
|---------|-----|
| "The id is not in the form owner/name" | Use your GitHub login, a slash, and a short lowercase slug: `yourlogin/honey-amp` |
| "The token --foo is not one a skin may set" | Only tokens from the dashboard token list are allowed; see the token table in the studio |
| "The custom CSS is more than 32 KiB" | Move colours into tokens; keep CSS for structural tweaks only |
| "The overview section cannot be hidden" | Remove `overview-section` from the hide list; collapse it instead |
| Skin looks broken after a hive upgrade | The skin fell back to `hive/hive`. Open the studio, fix any validation errors, and save again |
| The hive's default skin is broken or unreadable for everyone | An owner runs `hivectl skins rollback --yes` to clear `dashboard.skin` back to the look derived from the theme; see [hivectl skins](hivectl.md#skins--validate-pack-inspect-and-preview-skin-documents) |
| Want to check a document before uploading it | `hivectl skins validate skin.yaml` prints the same coded problems offline; `hivectl skins dev skin.yaml` previews it on fixture data |
| Phone preview doesn't match | The activity monitor's phone geometry is fixed (26px action row, 44px targets, 11px text floor). Adjust `bottom_bar` instead of hiding the monitor |

## Cross-references

- Format reference: `src/docs/skins-format.md`
- Agents guide: `src/docs/skins-agents.md`
- Layers guide: `src/docs/skins-layers.md`
- Review policy: `src/docs/skins-review-policy.md`
- ADR-0102: `src/docs/adr/0102-dashboard-skins-layers-marketplace.md`
- Skin engine: `src/pkg/dashboard/skin/compile.go`
- Studio routes: `GET /api/skins/preview`, `POST /api/skins`, `GET /api/skins/authoring`