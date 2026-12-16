- Add Beginner / Intermediate / Full experience tier selector to the hub My Hives page (hive.hivecommons.dev). Mirrors the spoke dashboard's experience control (RFC #22969, ADR-0102 section 6). The segmented three-button control in the header persists the choice in localStorage per viewer (`hive.hub.experience.tier.<login>`). Tiers gate presentation only and NEVER change permissions or server responses; the read-only/impersonation banner is never gated.

  Beginner (default): simplified view showing My Hives title, own hive rows with plain-language status, "Attention needed" summary line (expands on click), and collapsed Public Hives disclosure. Hidden: release channels, latest image hashes, pulls sparkline, fleet quadrant card, all usage split tables, zero-consumption chips, advanced fleet table columns.

  Intermediate: adds fleet table core columns (Hive, Version, Repos, Agents, Activity), expanded "Attention needed" detail, usage totals row (no per-owner/cluster split), stable release channel only.

  Full: complete current page unchanged (all channels, hashes, sparklines, quadrant evidence, every table column).

  Gated blocks use `data-experience-control` + `data-ux-tier` attributes matching the spoke convention; control IDs: release-channels, latest-images, pulls-sparkline, fleet-quadrant, usage-by-org, usage-by-owner, usage-by-cluster, zero-consumption, fleet-table-advanced, public-hives-expanded, alerts-detail, channel-detail. Early body-class apply in `<head>` avoids flash of full layout. Keyboard-accessible control (Arrow keys, Home/End) with 44×44 px touch targets.
