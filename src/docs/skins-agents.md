# Agents guide: how Bob, Claude, Copilot and Antigravity author a skin

This page explains the bounded prompt contract, validation flow, preview/diff/confirm loop, and the "no network calls" rule for AI agents that author Hive skins.

## The authoring contract

**GET `/api/skins/authoring`** returns a fixed JSON object that any agent can paste into their context. It contains:

```json
{
  "api_version": "skins.hivecommons.dev/v1",
  "prompt": "Draft one Hive skin document as JSON. Return only the JSON object, with no prose and no code fence.\n\napiVersion: skins.hivecommons.dev/v1\nkind: Skin\nmetadata: id \"<github-login>/<slug>\", name, version \"1.0.0\", license \"CC-BY-4.0\", surfaces [\"spoke\"]\nspec.theme: base is a built-in theme id such as hive, nord or cyberpunk; tokens is an object of allowed CSS custom properties such as --brand, --surface-0 or --text; fonts.ui and fonts.mono are font stacks.\nspec.feel: density compact|cozy|roomy, corners sharp|soft|round, shadows flat|soft|deep, motion none|subtle|full, type_scale 0.85 to 1.4.\nspec.layouts.spoke: one block each for base, phone, tablet and desktop. Each block may set order (dashboard section ids), hide, collapse, only, spans, regions and widgets. Colours and fonts are shared by every device; only layout differs.\nspec.layouts.spoke.<device>.widgets: keys such as \"overview.kpis\" with tiles, chart sparkline|bars|line|donut|table and range 24h|7d|14d|30d.\nspec.charts: defaults slots series|share|gauge|distribution, a palette of --chart-1..--chart-8, gridlines none|subtle|strong, curve linear|monotone|step.\nLimits: at most 1 MiB total, 32 KiB custom CSS, 16 assets, selectors at most 4 levels deep. Never hide overview-section, notices, security prompts, help or work waiting on the viewer. Never include scripts.\n\nThe full JSON Schema is served at /api/skins/schema. The person pastes your JSON into Hive's Skin Studio, which validates it and shows the coded problems before anything is applied.",
  "schema": { ... },
  "limits": {
    "bundle_bytes": 1048576,
    "custom_css_bytes": 32768,
    "assets": 16,
    "asset_bytes": 262144,
    "selector_depth": 4,
    "type_scale_min": 0.85,
    "type_scale_max": 1.4,
    "widgets_per_layout": 16
  }
}
```

### Contract rules for agents

1. **Return only the JSON object** — no markdown, no explanation, no code fence
2. **Use the exact `apiVersion`** — `skins.hivecommons.dev/v1`
3. **Set `metadata.id` to `<github-login>/<slug>`** — the person's GitHub login, a slash, a short lowercase slug (2–48 chars)
4. **Only use allowed tokens** — the schema's `spec.theme.tokens` enum lists every valid key
5. **Only use allowed feel values** — `density`, `corners`, `shadows`, `motion`, `sound` enums
6. **Only use allowed layout form factors** — `base`, `phone`, `tablet`, `desktop`, `wide`, `tv`
7. **Only use allowed chart kinds** — `sparkline`, `bars`, `line`, `donut`, `table`, `heat-strip`, `arc`
8. **Respect limits** — bundle ≤ 1 MiB, CSS ≤ 32 KiB, 16 assets ≤ 256 KiB each, selector depth ≤ 4
9. **Never hide the denylist** — `overview-section`, notices, security prompts, help, work waiting on the viewer
10. **Never include scripts** — no `<script>`, no `javascript:` URLs, no `expression()` in CSS

## Validation flow

The agent's JSON goes through three validation passes before it reaches a browser:

### 1. Schema validation (browser-side, optional)
The person pastes the JSON into **Skin Studio**. The studio loads `/api/skins/schema` and runs browser-side validation. This catches syntax errors and enum violations instantly.

### 2. Go validation (server-side, mandatory)
When the person clicks **Save** or **Preview**, the spoke calls `POST /api/skins/preview` or `POST /api/skins`. The server runs `skin.Validate()` from `src/pkg/dashboard/skin/validate.go`. Every problem returns:
```json
{
  "code": "SKIN-THEME-001",
  "field": "spec.theme.tokens.--not-a-token",
  "message": "The token --not-a-token in spec.theme.tokens is not one a skin may set.",
  "fix": "Use a token from the dashboard token list, such as --brand or --surface-0, or remove it."
}
```

### 3. Compile validation (server-side)
If Go validation passes, the server calls `skin.CompileCSS()` which:
- Resolves `spec.theme.base` through the theme engine
- Layers `spec.feel` tokens on top
- Resolves per-form-factor layouts (`base` → device block)
- Generates the CSS stylesheet
- Computes the `sha256` digest

If compile fails (e.g., a `background.image` references a missing asset), the server returns the coded problems.

## Preview → Diff → Confirm

The studio's **Preview** button calls `POST /api/skins/preview` with the draft document. The response includes:

```json
{
  "ok": true,
  "digest": "sha256:...",
  "css": "...",
  "layouts": { "phone": {...}, "desktop": {...}, ... },
  "charts": {...}
}
```

If `ok: false`, the response carries `problems` (coded validation errors) and `canonical` (the canonical JSON the server computed).

When the person clicks **Save**, the studio:
1. Shows a **diff** of the canonical JSON vs. the previous saved version (if any)
2. Asks **Apply to this device?** with checkboxes for Phone, Tablet, Desktop, Wide, TV
3. Calls `POST /api/skins` with `{ document, select: true, device: "phone", scope: "person" }`

The server:
- Validates again (idempotent)
- Compiles CSS and layouts
- Upserts the document in `dashboard.skins.documents`
- Records the per-device selection in `dashboard.skins.by_user[user][device]`
- Returns the updated `effective` payload (CSS + layouts for that device)

## No network calls

**Agents must not make network calls when authoring a skin.** The contract is fully self-contained:

| What the agent needs | Where it comes from |
|----------------------|---------------------|
| Schema | `GET /api/skins/schema` (copied into the prompt) |
| Token allowlist | Listed in the prompt and schema enum |
| Feel values | Listed in the prompt |
| Form factors | Listed in the prompt |
| Chart kinds | Listed in the prompt |
| Limits | Listed in the prompt and `limits` object |
| Denylist | Listed in the prompt |

The person copies the prompt from `/api/skins/authoring` into their agent. The agent returns JSON. The person pastes it into the studio. The studio validates against the server. No agent-to-server round trip is needed or allowed.

## Common agent mistakes and how to fix them

| Mistake | Code | Fix |
|---------|------|-----|
| Using a token not in the allowlist | `SKIN-THEME-001` | Only use tokens from the schema's `spec.theme.tokens` enum |
| Setting `type_scale` outside 0.85–1.4 | `SKIN-FEEL-002` | Clamp to 0.85–1.4 |
| Hiding `overview-section` | `SKIN-LAYOUT-003` | Remove it from `hide`; use `collapse` instead |
| Hiding a notice or security banner | `SKIN-LAYOUT-004` | Remove it from `hide`; these are always visible |
| Custom CSS over 32 KiB | `SKIN-CSS-001` | Move colours to tokens; keep CSS ≤ 32 KiB |
| Selector depth > 4 | `SKIN-CSS-002` | Flatten selectors (e.g., `.my-class` not `.parent .child .grandchild .my-class`) |
| `asset:` reference missing | `SKIN-ASSET-005` | Add the file to `spec.assets` under that name |
| Bundle over 1 MiB | `SKIN-BUNDLE-001` | Reduce asset count/size; assets are usually the bulk |
| Duplicate section in `order` | `SKIN-LAYOUT-006` | Keep only the first mention |
| Unknown form factor (e.g., `watch`) | `SKIN-LAYOUT-002` | Use only `base`, `phone`, `tablet`, `desktop`, `wide`, `tv` |
| Unknown chart kind | `SKIN-WIDGET-002` | Use only `sparkline`, `bars`, `line`, `donut`, `table`, `heat-strip`, `arc` |
| Too many widgets/tiles | `SKIN-WIDGET-001` | Max 16 widgets per layout, 12 tiles per widget |
| Chart palette > 8 entries | `SKIN-CHART-002` | Max 8 `--chart-N` tokens |

## Example: a minimal valid skin

```json
{
  "apiVersion": "skins.hivecommons.dev/v1",
  "kind": "Skin",
  "metadata": {
    "id": "octocat/minimal",
    "name": "Minimal",
    "version": "1.0.0",
    "license": "CC-BY-4.0",
    "surfaces": ["spoke"]
  },
  "spec": {
    "theme": {
      "base": "hive",
      "tokens": {
        "--brand": "#f4c75f",
        "--surface-0": "#0b0a07"
      }
    },
    "feel": {
      "density": "compact",
      "corners": "sharp",
      "type_scale": 1.1
    },
    "layouts": {
      "spoke": {
        "base": {
          "order": ["overview-section", "activity-monitor-section", "agents-section"]
        },
        "phone": {
          "order": ["overview-section", "activity-monitor-section"],
          "only": true
        }
      }
    }
  }
}
```

## Testing your agent's output

1. Start a local hive (or use a hosted one)
2. Open **Settings → Skins → Skin Studio**
3. Paste your agent's JSON into the **JSON** tab
4. Click **Preview** — the studio shows coded problems or the compiled CSS/layouts
5. Iterate until `ok: true`

Without a running hive, check the output from a terminal or from the agent's own tool loop with [`hivectl skins`](hivectl.md#skins--validate-pack-inspect-and-preview-skin-documents). These commands need no server or token:

```bash
hivectl skins schema > skin.schema.json                  # give the agent the schema
hivectl skins validate agent-skin.json -o json           # {"ok": false, "problems": [...]} until it passes
hivectl skins pack agent-skin.json -o json | jq -r .canon > agent-skin.hiveskin.json
hivectl skins dev agent-skin.json                        # preview on fixture data at http://127.0.0.1:8080/
```

With `-o json`, `validate` reports problems in the same `{code, field, message, fix}` shape as the server and exits 0, so the agent reads `ok` rather than the exit code.

## Cross-references

- Format reference: `src/docs/skins-format.md`
- First-skin tutorial: `src/docs/skins-first-skin.md`
- Layers guide: `src/docs/skins-layers.md`
- Review policy: `src/docs/skins-review-policy.md`
- Authoring endpoint: `src/pkg/dashboard/api_skins.go` (`handleSkinAuthoring`)
- Prompt contract: `skinAuthoringPrompt()` in `src/pkg/dashboard/api_skins.go`
- Validation: `src/pkg/dashboard/skin/validate.go`, `src/pkg/dashboard/skin/codes.go`
- Compile: `src/pkg/dashboard/skin/compile.go`