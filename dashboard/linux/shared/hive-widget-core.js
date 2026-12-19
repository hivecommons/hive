// Hive Linux desktop widgets - shared logic core.
//
// One file, three readers: the KDE Plasma widgets import it as a QML
// JavaScript library, the GNOME Shell extensions import it as an ES module,
// and the node tests load it into a plain vm context. The hive's export adds
// the one-line dialect wrapper when it builds a package (".pragma library"
// in front for KDE, a default-export line for HiveWidgetCore after it for
// GNOME), so this file must stay plain script:
//
//   - no import or export statements;
//   - no browser, QML or GJS API;
//   - one top-level declaration, HiveWidgetCore.
//
// Every decision about what a widget shows lives here: the palette (skin,
// light/dark and the plain offline fallback), the per-widget parsing of the
// read-only widget panel responses, the formatting helpers and the error
// view. The desktop files only poll, lay out the card this core describes
// and draw it. The readouts mirror the macOS Übersicht widgets in
// dashboard/ubersicht/ (including the usage horseshoes and the BP issue/PR
// split); hive status is built from the summary and governor panels only,
// because a widget key cannot read the hive's full status endpoint.
var HiveWidgetCore = (function () {
  "use strict";

  // Paths a widget may poll. Every one is in the hive's read-only widget
  // path set, which is the only place a widget key is admitted.
  var SUMMARY_PATH = "/api/widget/summary";
  var SKIN_PATH = "/api/widget/skin";
  var ACTIVITY_PATH = "/api/widget/activity";
  var ACTIVITY_DETAIL_PATH = "/api/widget/activity-detail";
  var CONTRIBUTORS_PATH = "/api/widget/contributors";
  var COST_PATH = "/api/widget/cost";
  var CUSTOMERS_PATH = "/api/widget/customers";
  var GOVERNOR_PATH = "/api/widget/governor";

  // The staleness bound for the cached skin, like the macOS widgets: a
  // palette older than this is re-read on the next poll even when nothing
  // says it changed. It is also the whole refresh policy for a pinned skin
  // and for a hive that sends no digest header. skinDue() follows a changed
  // digest immediately, so this is the worst case, not the normal path.
  var SKIN_REFRESH_MS = 60000;

  var BUDGET_WARN_PCT = 85;
  var BUDGET_SAFE_PCT = 50;
  var USAGE_ERROR_LEFT = 10;
  var USAGE_WARN_LEFT = 25;
  var USAGE_PCT_MAX = 100;
  var USAGE_MAX_SHOWN = 4;
  var USAGE_START_DEG = 135;
  var USAGE_SWEEP_DEG = 270;
  var MAX_LANES_SHOWN = 4;
  var MAX_ITEMS_SHOWN = 18;
  var TITLE_MAX = 30;
  var RUN_TITLE_MAX = 34;
  var MAX_AGENTS_SHOWN = 12;
  var AGE_MIN_UNIT = 60;
  var AGE_HOUR_UNIT = 3600;
  var AGE_DAY_UNIT = 86400;

  // WIDGETS is the closed widget list, in the macOS order, with the paths
  // each one polls and its refresh interval (each macOS widget's REFRESH_MS).
  var WIDGETS = {
    "hive-status": { title: "HIVE STATUS", paths: [SUMMARY_PATH, GOVERNOR_PATH], refreshMs: 5000 },
    "activity": { title: "ACTIVITY", paths: [ACTIVITY_PATH], refreshMs: 15000 },
    "activity-detail": { title: "ACTIVITY DETAIL", paths: [ACTIVITY_DETAIL_PATH], refreshMs: 30000 },
    "contributors": { title: "CONTRIBUTORS", paths: [CONTRIBUTORS_PATH], refreshMs: 30000 },
    "cost": { title: "COST", paths: [COST_PATH], refreshMs: 30000 },
    "customers": { title: "CUSTOMERS", paths: [CUSTOMERS_PATH], refreshMs: 60000 },
    "governor": { title: "GOVERNOR", paths: [GOVERNOR_PATH], refreshMs: 10000 }
  };
  var WIDGET_IDS = ["hive-status", "activity", "activity-detail", "contributors", "cost", "customers", "governor"];

  // PLAIN is the neutral palette a widget shows offline or when the key is
  // refused, the same values as the macOS widgets' built-in fallback.
  var PLAIN = {
    background: "rgba(15, 15, 25, 0.88)", surface: "rgba(255, 255, 255, 0.04)",
    text: "#e2e8f0", muted: "#8b949e", border: "rgba(255, 255, 255, 0.08)",
    ok: "#3fb950", warn: "#d29922", error: "#f85149", info: "#58a6ff",
    accent: "#39d2c0"
  };
  var SLOTS = ["background", "surface", "text", "muted", "border", "ok", "warn", "error", "info", "accent"];
  var PLAIN_RADIUS = 12;
  var PLAIN_FONT = "monospace";
  var PLAIN_FONT_SIZE = 11;
  var TRACK = "rgba(255, 255, 255, 0.08)";

  // Card opacity (#23879, GNOME counterpart #23885): the steps a settings page
  // offers, in percent. 100 keeps the skin's own background alpha; a lower
  // step scales that alpha, never below the readability floor. Under
  // SHADOW_BELOW the text gets a shadow so it stays legible on a busy
  // wallpaper.
  var OPACITY_STEPS = [100, 90, 80, 70, 60, 50, 40];
  var OPACITY_MIN = 40;
  var SHADOW_BELOW = 80;

  var NAMED = {
    black: [0, 0, 0, 1], white: [255, 255, 255, 1], transparent: [0, 0, 0, 0],
    red: [255, 0, 0, 1], green: [0, 128, 0, 1], blue: [0, 0, 255, 1],
    gray: [128, 128, 128, 1], grey: [128, 128, 128, 1]
  };

  function clamp(v, lo, hi) { return v < lo ? lo : v > hi ? hi : v; }
  function num(v) { var n = Number(v); return isFinite(n) ? n : 0; }
  function str(v) { return v === null || v === undefined ? "" : String(v); }
  function arr(v) { return Array.isArray(v) ? v : []; }
  function hex2(n) { var s = Math.round(clamp(n, 0, 255)).toString(16); return s.length < 2 ? "0" + s : s; }

  // parseColor reads the colour forms a skin palette carries (#rgb, #rgba,
  // #rrggbb, #rrggbbaa, rgb(), rgba() and a few names) into {r,g,b,a} with
  // r/g/b in 0..255 and a in 0..1. Anything else (a gradient, a var() chain,
  // color-mix()) is null, so the caller falls back to the plain slot.
  function parseColor(input) {
    var s = str(input).trim().toLowerCase();
    if (!s) return null;
    if (NAMED.hasOwnProperty(s)) { var nm = NAMED[s]; return { r: nm[0], g: nm[1], b: nm[2], a: nm[3] }; }
    var m = /^#([0-9a-f]{3,8})$/.exec(s);
    if (m) {
      var h = m[1];
      if (h.length === 3 || h.length === 4) {
        return {
          r: parseInt(h[0] + h[0], 16), g: parseInt(h[1] + h[1], 16), b: parseInt(h[2] + h[2], 16),
          a: h.length === 4 ? parseInt(h[3] + h[3], 16) / 255 : 1
        };
      }
      if (h.length === 6 || h.length === 8) {
        return {
          r: parseInt(h.slice(0, 2), 16), g: parseInt(h.slice(2, 4), 16), b: parseInt(h.slice(4, 6), 16),
          a: h.length === 8 ? parseInt(h.slice(6, 8), 16) / 255 : 1
        };
      }
      return null;
    }
    m = /^rgba?\(([^)]*)\)$/.exec(s);
    if (!m) return null;
    var parts = m[1].replace(/\//g, " ").replace(/,/g, " ").trim().split(/\s+/);
    if (parts.length !== 3 && parts.length !== 4) return null;
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var p = parts[i];
      var pct = p.charAt(p.length - 1) === "%";
      var v = parseFloat(pct ? p.slice(0, -1) : p);
      if (!isFinite(v)) return null;
      if (i < 3) out.push(clamp(pct ? v * 255 / 100 : v, 0, 255));
      else out.push(clamp(pct ? v / 100 : v, 0, 1));
    }
    return { r: out[0], g: out[1], b: out[2], a: out.length === 4 ? out[3] : 1 };
  }

  // cssColor writes a colour as #rrggbb, or rgba() when it is translucent:
  // forms GNOME Shell's stylesheet parser and every browser accept.
  function cssColor(c) {
    if (c.a >= 1) return "#" + hex2(c.r) + hex2(c.g) + hex2(c.b);
    return "rgba(" + Math.round(c.r) + ", " + Math.round(c.g) + ", " + Math.round(c.b) + ", " + (Math.round(c.a * 1000) / 1000) + ")";
  }

  // qmlColor writes a colour as #aarrggbb, the only translucent form a QML
  // color property parses.
  function qmlColor(c) {
    return "#" + hex2(c.a * 255) + hex2(c.r) + hex2(c.g) + hex2(c.b);
  }

  function dialectColor(css, dialect) {
    var c = parseColor(css);
    if (!c) return null;
    return dialect === "qml" ? qmlColor(c) : cssColor(c);
  }

  // firstFamily is the first family of a CSS font stack, unquoted: QML and
  // St each take one family name.
  function firstFamily(stack) {
    var first = str(stack).split(",")[0].trim().replace(/^['"]|['"]$/g, "");
    return first || PLAIN_FONT;
  }

  // normalizeOpacity turns a configured percent into the nearest offered
  // step, never below the floor. Anything unusable is fully opaque (100).
  function normalizeOpacity(pct) {
    if (pct === null || pct === undefined || pct === "") return 100;
    var n = Number(pct);
    if (!isFinite(n)) return 100;
    n = clamp(n, OPACITY_MIN, 100);
    var best = OPACITY_STEPS[0];
    for (var i = 0; i < OPACITY_STEPS.length; i++) {
      if (Math.abs(OPACITY_STEPS[i] - n) < Math.abs(best - n)) best = OPACITY_STEPS[i];
    }
    return best;
  }

  // withOpacity scales a colour's alpha by pct (a normalised percent) and
  // writes it in the dialect: #aarrggbb for QML, rgba() for CSS.
  function withOpacity(css, pct, dialect) {
    var c = parseColor(css);
    if (!c) return null;
    c.a = clamp(c.a * pct / 100, 0, 1);
    return dialect === "qml" ? qmlColor(c) : cssColor(c);
  }

  // palette resolves a /api/widget/skin response into the widget's colours:
  // the dark or light block by preferDark, each slot checked and normalised,
  // with the plain value for a missing or unusable slot. A null spec (the
  // hive is unreachable, the key was refused, no skin read yet) is the plain
  // palette. dialect "qml" writes #aarrggbb; anything else writes CSS.
  // opacityPct (optional, see normalizeOpacity) scales the card background.
  function palette(spec, preferDark, dialect, opacityPct) {
    var opacity = normalizeOpacity(opacityPct);
    var hasSpec = !!(spec && typeof spec === "object");
    var block = null;
    if (hasSpec) block = preferDark ? spec.dark : spec.light;
    if (!block || typeof block !== "object") block = {};
    var out = {};
    for (var i = 0; i < SLOTS.length; i++) {
      var slot = SLOTS[i];
      var value = block[slot];
      var resolved = null;
      if (typeof value === "string" && value.indexOf("var(") === -1) resolved = dialectColor(value, dialect);
      out[slot] = resolved || dialectColor(PLAIN[slot], dialect);
      if (slot === "background" && opacity < 100) {
        // Scale the alpha of the source colour (CSS), not the dialect form.
        var srcCss = (typeof value === "string" && value.indexOf("var(") === -1 && parseColor(value)) ? value : PLAIN[slot];
        out[slot] = withOpacity(srcCss, opacity, dialect);
      }
    }
    out.opacity = opacity;
    out.textShadow = opacity < SHADOW_BELOW;
    out.track = dialectColor(TRACK, dialect);
    out.radius = (hasSpec && typeof spec.radius === "number" && spec.radius > 0) ? spec.radius : PLAIN_RADIUS;
    out.font = (hasSpec && spec.fonts && spec.fonts.mono) ? firstFamily(spec.fonts.mono) : PLAIN_FONT;
    out.fontSize = PLAIN_FONT_SIZE;
    out.skin = hasSpec ? str(spec.skin) : "";
    return out;
  }

  // ---- formatting ----

  function usd(n) {
    var v = num(n);
    if (v >= 1000) return "$" + (v / 1000).toFixed(1) + "k";
    if (v >= 10) return "$" + v.toFixed(0);
    return "$" + v.toFixed(2);
  }

  function ageWord(sec) {
    var s = num(sec);
    if (s < AGE_MIN_UNIT) return Math.max(0, Math.round(s)) + "s";
    if (s < AGE_HOUR_UNIT) return Math.floor(s / AGE_MIN_UNIT) + "m";
    if (s < AGE_DAY_UNIT) return Math.floor(s / AGE_HOUR_UNIT) + "h";
    return Math.floor(s / AGE_DAY_UNIT) + "d";
  }

  // time renders an RFC 3339 timestamp as a local HH:MM, "" when unparseable.
  function time(iso) {
    var d = new Date(str(iso));
    if (isNaN(d.getTime())) return "";
    var hh = d.getHours();
    var mm = d.getMinutes();
    return (hh < 10 ? "0" : "") + hh + ":" + (mm < 10 ? "0" : "") + mm;
  }

  function clip(s, n) { s = str(s); return s.length > n ? s.slice(0, n) : s; }

  // sparkPoints maps values onto a unit box (x and y in 0..1, y down) scaled
  // from zero to the maximum, as the activity and customers sparklines do.
  function sparkPoints(values) {
    var vs = arr(values).map(num);
    if (vs.length === 0) return [];
    var max = Math.max.apply(null, [1].concat(vs));
    var n = vs.length;
    return vs.map(function (v, i) {
      return [n <= 1 ? 0 : i / (n - 1), 1 - v / max];
    });
  }

  // sparkPointsMinMax scales from the minimum to the maximum, as the cost
  // sparkline does, so a flat spend still shows its small moves.
  function sparkPointsMinMax(values) {
    var vs = arr(values).map(num);
    if (vs.length === 0) return [];
    var min = Math.min.apply(null, vs);
    var max = Math.max.apply(null, vs);
    var span = (max - min) || 1;
    var n = vs.length;
    return vs.map(function (v, i) {
      return [n <= 1 ? 0 : i / (n - 1), 1 - (v - min) / span];
    });
  }

  // usageArc is one remaining-usage horseshoe: a 270 degree arc from 135
  // degrees (screen coordinates, clockwise), filled by the % left and
  // coloured error at 10% left or less, warn at 25% or less, ok above.
  function usageArc(item) {
    var it = item || {};
    var left = clamp(Math.round(num(it.pctLeft)), 0, USAGE_PCT_MAX);
    var status = left <= USAGE_ERROR_LEFT ? "error" : left <= USAGE_WARN_LEFT ? "warn" : "ok";
    return {
      provider: str(it.provider) || "usage",
      left: left,
      status: status,
      startDeg: USAGE_START_DEG,
      sweepDeg: USAGE_SWEEP_DEG,
      valueDeg: USAGE_SWEEP_DEG * left / USAGE_PCT_MAX
    };
  }

  function usageArcs(rows) {
    return arr(rows).slice(0, USAGE_MAX_SHOWN).map(usageArc);
  }

  function budgetStatus(pct) {
    return pct >= BUDGET_WARN_PCT ? "error" : pct >= BUDGET_SAFE_PCT ? "warn" : "ok";
  }

  function modeStatus(m) {
    return { idle: "ok", quiet: "info", busy: "warn", surge: "error" }[m] || "muted";
  }

  function stateStatus(s) {
    return s === "running" ? "ok" : (s === "idle" || s === "stopped") ? "muted" : "warn";
  }

  function tierStatus(t) {
    return { trusted: "ok", advisor: "info", newcomer: "muted", revoked: "error" }[t] || "muted";
  }

  // backlogSplit is the BP issues/PRs split, or null on an older hive that
  // reports only the single backlog number.
  function backlogSplit(d) {
    if (d && typeof d.backlogIssues === "number" && typeof d.backlogPRs === "number") {
      return { issues: d.backlogIssues, prs: d.backlogPRs };
    }
    return null;
  }

  // ---- error view ----

  // view.offline is the "no data" view: an unreachable hive (code 0, no
  // response), a non-200 answer that is not a refusal, or a healthy answer
  // with nothing to show.
  function viewOffline(code) {
    var c = num(code);
    var reason = c === 0 ? "the hive could not be reached" : c === 200 ? "the hive has nothing to show yet" : "the hive answered HTTP " + c;
    return { kind: "offline", code: c, headline: "no data", detail: reason };
  }

  // view.refused is the refused-key view (HTTP 401 or 403). It says how to
  // get a working key; a Linux widget is always exported configured, so it
  // never asks the owner to edit a file.
  function viewRefused(code) {
    var c = num(code);
    return {
      kind: "refused", code: c, headline: "no data (HTTP " + c + ")",
      detail: "This widget's key was refused. Re-export this widget from the dashboard (Linux widgets) to get a new key."
    };
  }

  function isRefused(code) { var c = num(code); return c === 401 || c === 403; }

  // fetchState folds one poll result {code, data} into ok, refused or
  // offline. A missing result is an unreachable hive.
  function fetchState(result) {
    var r = result || {};
    var code = num(r.code);
    if (code === 200 && r.data && typeof r.data === "object") return { state: "ok", code: code };
    if (isRefused(code)) return { state: "refused", code: code };
    return { state: "offline", code: code };
  }

  // ---- per-widget parsing ----
  // Each parser takes the decoded panel response (or null) and returns a view
  // model whose online flag follows the macOS widget's rule.

  // ---- activity wording ----
  // The same words the macOS activity widget renders (its
  // hive-widget-activity block), so the two desktops cannot disagree about
  // what a number measures. Every count shares the trailing span the
  // payload's windowHours carries; the populations differ:
  //   merges - every merge observed in the repos the hive watches, by any
  //            author (a hive path, a person, or another bot);
  //   PRs    - pull requests the hive's agents opened;
  //   issues - issues the hive filed (agents or the hive itself).
  var ACTIVITY_LEGACY_RUNS_NOTE = "no recent runs";

  // activityWindowSuffix renders the span a stat counts over, so a bare
  // number is never read as all time. windowHours <= 0 (a payload that
  // predates the field) renders no suffix rather than a wrong one.
  function activityWindowSuffix(windowHours) {
    return windowHours > 0 ? " · " + windowHours + "h" : "";
  }

  // activityStatTitles is each stat's population qualifier, carried on the
  // stats block items for hosts that expose accessible names.
  function activityStatTitles(windowHours) {
    var windowText = windowHours > 0 ? " over the trailing " + windowHours + " hours" : "";
    return {
      merges: "Merges observed in the repos the hive watches" + windowText + ", by any author (hive, human or bot)",
      prs: "Pull requests the hive's agents opened" + windowText,
      issues: "Issues the hive filed (agents or the hive itself)" + windowText
    };
  }

  // activitySparkTitle names the sparkline's series and counting span.
  function activitySparkTitle(windowHours) {
    return windowHours > 0
      ? "Merges per hour over the trailing " + windowHours + " hours"
      : "Merges per hour";
  }

  // activitySparkCaption is the visible caption under the sparkline,
  // tying it to merges and the trailing hours.
  function activitySparkCaption(windowHours) {
    return windowHours > 0
      ? "merges per hour · " + windowHours + "h"
      : "merges per hour";
  }

  // activitySubtitle is the one-line explanation of the three headline
  // figures, shown above the stats grid when there is room.
  function activitySubtitle(windowHours) {
    return windowHours > 0
      ? "hive activity in the last " + windowHours + "h"
      : "hive activity";
  }

  // activityRunsEmptyNote distinguishes the two ways the run list can be
  // empty, so an absence of run history is never rendered as an absence of
  // activity. runsKnown is false when the run-history source itself is
  // absent, true when it projected and found no finished runs, and null on a
  // payload from before the field, where the two cannot be told apart.
  //
  // The true wording says "yet" and not a period: recentRuns is the most
  // recent finished runs whenever they completed, never narrowed to a time
  // range.
  function activityRunsEmptyNote(runsKnown) {
    if (runsKnown === true) return "no finished runs yet";
    if (runsKnown === false) return "run history unavailable";
    return ACTIVITY_LEGACY_RUNS_NOTE;
  }

  function parseActivity(d) {
    var online = !!d && d.available !== false;
    if (!online) return { online: false };
    return {
      online: true,
      windowHours: num(d.windowHours),
      runsKnown: d.runsKnown === undefined ? null : !!d.runsKnown,
      merged: num(d.merged), prsOpened: num(d.prsOpened), issuesCreated: num(d.issuesCreated),
      spark: sparkPoints(d.sparkline),
      runs: arr(d.recentRuns).map(function (r) {
        return {
          title: clip(r.title || r.repo || "run", RUN_TITLE_MAX),
          stage: str(r.stage),
          status: r.outcome === "merged" ? "ok" : "info"
        };
      })
    };
  }

  function parseActivityDetail(d) {
    var online = !!d && d.available !== false;
    if (!online) return { online: false };
    var lanes = arr(d.lanes);
    var items = arr(d.items).slice(0, MAX_ITEMS_SHOWN);
    var laneCount = Math.max(1, lanes.length);
    return {
      online: true,
      split: backlogSplit(d),
      backlog: num(d.backlog),
      needsHuman: num(d.needsHuman),
      moving: num(d.moving),
      laneCount: laneCount,
      items: items.map(function (it) {
        var at = clamp(num(it.lane), 0, laneCount - 1);
        // claimant: subtle glyph at end of row (after right meta); only when a live
        // claim holds the row. Shape distinguishes kind (hive/human/clanker),
        // never colour. Tooltip carries holder and claim age.
        var claimant = null;
        if (it.claimantKind || it.claimantName) {
          var kindRaw = str(it.claimantKind).trim();
          var kind = (kindRaw === "hive" || kindRaw === "human" || kindRaw === "clanker")
            ? kindRaw : "hive";
          var parts = [kind + " working"];
          var name = str(it.claimantName).trim();
          if (name) parts.push(name);
          var age = num(it.claimantAgeSeconds);
          if (isFinite(age) && age >= 0) parts.push("claimed " + ageWord(age) + " ago");
          claimant = { kind: kind, tooltip: parts.join(" · ") };
        }
        return {
          title: clip(it.title || ((it.kind || "item") + " #" + num(it.number)), TITLE_MAX),
          lane: at,
          chevrons: laneCount,
          needsHuman: !!it.needsHuman,
          reason: str(it.needsHumanReason),
          right: (it.laneName ? it.laneName + " · " : "") + ageWord(it.ageSeconds),
          claimant: claimant
        };
      }),
      hidden: Math.max(0, num(d.total) - items.length)
    };
  }

  function parseContributors(d) {
    var online = !!d && d.available !== false;
    if (!online) return { online: false };
    var top = arr(d.top);
    var maxPrs = Math.max.apply(null, [1].concat(top.map(function (c) { return num(c.prs); })));
    return {
      online: true,
      registered: num(d.registered), onlineCount: num(d.online), active: num(d.active), totalPrs: num(d.totalPrs),
      top: top.map(function (c) {
        return {
          login: str(c.login), prs: num(c.prs), status: tierStatus(c.trustTier),
          pct: Math.round(num(c.prs) / maxPrs * 100)
        };
      })
    };
  }

  function parseCost(d) {
    var online = !!d && d.available !== false;
    if (!online) return { online: false };
    var pct = num(d.budgetPctUsed);
    return {
      online: true,
      total: usd(d.totalUsd), hour: usd(d.hourUsd), day: usd(d.dayUsd), week: usd(d.weekUsd),
      spark: sparkPointsMinMax(arr(d.sparkline).map(function (p) { return p && p.usd; })),
      budgetPct: pct, budgetStatus: budgetStatus(pct),
      projectedPct: Math.round(num(d.projectedPct)),
      hoursRemaining: Math.round(num(d.hoursRemaining)),
      usage: usageArcs(d.usage)
    };
  }

  var LEVELS = [
    { key: "satisfied", label: "ok", status: "ok" },
    { key: "neutral", label: "neutral", status: "info" },
    { key: "at_risk", label: "at risk", status: "warn" },
    { key: "unknown", label: "unknown", status: "muted" }
  ];

  function parseCustomers(d) {
    // Customers is online only when the hive says the aggregates were
    // derived, exactly as the macOS widget decides.
    var online = !!d && d.derived === true;
    if (!online) return { online: false };
    var growth = num(d.growthPct);
    var sat = (d.satisfaction && typeof d.satisfaction === "object") ? d.satisfaction : {};
    return {
      online: true,
      total: num(d.total),
      growth: (growth > 0 ? "+" : "") + Math.round(growth) + "%",
      growthStatus: growth > 0 ? "ok" : growth < 0 ? "error" : "muted",
      spark: sparkPoints(d.sparkline),
      new7d: num(d.new7d), new30d: num(d.new30d), active7d: num(d.active7d),
      levels: LEVELS.map(function (l) { return { label: l.label, status: l.status, count: num(sat[l.key]) }; })
    };
  }

  // governorStatus derives the governor's headline exactly as the macOS
  // governor widget does: breaker, then budget pause, then active by mode.
  function governorStatus(d) {
    if (!d) return { text: "unknown", status: "muted" };
    var paused = !!(d.budget && d.budget.exhausted);
    if (d.breakerEngaged) return { text: "BREAKER", status: "error" };
    if (paused) return { text: "BUDGET PAUSED", status: "error" };
    if (d.active) return { text: "ACTIVE", status: modeStatus(d.mode) };
    return { text: "PAUSED", status: "warn" };
  }

  function parseGovernor(d) {
    var online = !!d && d.available !== false;
    if (!online) return { online: false };
    var pct = num(d.budget && d.budget.pctUsed);
    var st = governorStatus(d);
    return {
      online: true,
      statusText: st.text, status: st.status,
      mode: str(d.mode) || "-",
      split: backlogSplit(d),
      needsHuman: num(d.needsHuman),
      issues: num(d.issues), prs: num(d.prs),
      hold: num(d.hold && d.hold.total),
      nextKick: str(d.nextKick) || "-",
      budgetPct: pct, budgetStatus: budgetStatus(pct),
      projectedPct: Math.round(num(d.budget && d.budget.projectedPct)),
      usage: usageArcs(d.usage),
      lanes: arr(d.suppressedLanes).slice(0, MAX_LANES_SHOWN).map(str)
    };
  }

  // parseHiveStatus builds the Linux hive status from what a widget key can
  // read: agent names and states from the summary, and the governor's mode,
  // queue, next kick and budget from the governor panel. It has no
  // per-agent activity detail, per-agent metrics or repo chips, because those
  // come only from the full status endpoint, which a widget key cannot read.
  function parseHiveStatus(input) {
    var src = input || {};
    var summary = src.summary;
    var governor = src.governor;
    var online = !!summary && typeof summary === "object";
    if (!online) return { online: false };
    var agents = arr(summary.agents);
    var running = agents.filter(function (a) { return a && a.state === "running"; }).length;
    var gov = (governor && governor.available !== false) ? governor : null;
    var yt = summary.yourTurn && typeof summary.yourTurn === "object" ? summary.yourTurn : null;
    var out = {
      online: true,
      hiveId: str(summary.hiveId),
      running: running,
      total: agents.length,
      agents: agents.slice(0, MAX_AGENTS_SHOWN).map(function (a) {
        return { name: str(a && a.name), state: str(a && a.state) || "unknown", status: stateStatus(a && a.state) };
      }),
      hiddenAgents: Math.max(0, agents.length - MAX_AGENTS_SHOWN),
      governor: null
    };
    if (yt) {
      out.yourTurn = { issues: num(yt.root_issues !== undefined ? yt.root_issues : yt.issues), prs: num(yt.root_prs !== undefined ? yt.root_prs : yt.prs) };
    }
    if (gov) {
      var pct = num(gov.budget && gov.budget.pctUsed);
      out.governor = {
        mode: str(gov.mode) || "?",
        modeStatus: modeStatus(gov.mode),
        status: governorStatus(gov),
        issues: num(gov.issues), prs: num(gov.prs),
        nextKick: str(gov.nextKick) || "-",
        budgetPct: pct, budgetStatus: budgetStatus(pct),
        projectedPct: Math.round(num(gov.budget && gov.budget.projectedPct)),
        hoursRemaining: Math.round(num(gov.budget && gov.budget.hoursRemaining))
      };
    }
    return out;
  }

  // ---- card ----
  // card turns the poll results into everything a desktop file draws: the
  // palette, the title (and heading, the title with the hive label), the live/offline marker, the compact panel text and
  // the ordered blocks of the full card. results maps each polled path to
  // {code, data}; code 0 means the request failed. Colours are already in
  // the requested dialect, so the desktop file only assigns them.

  function block(type, fields) { fields.type = type; return fields; }

  function cardFor(widget, results, skinSpec, preferDark, dialect, hiveLabel, opacityPct) {
    var def = WIDGETS[widget];
    if (!def) throw new Error("unknown widget " + widget);
    var res = results || {};
    // The first polled path decides the fetch state: hive status needs its
    // summary; the governor half of it is optional.
    var primary = fetchState(res[def.paths[0]]);
    var C = palette(primary.state === "ok" ? skinSpec : null, preferDark, dialect, opacityPct);
    var color = function (slot) { return C[slot] || C.muted; };
    var label = str(hiveLabel).trim();
    var out = {
      widget: widget, title: def.title, label: label,
      heading: label ? def.title + " \u00b7 " + label : def.title, state: primary.state, code: primary.code,
      palette: C, online: false,
      live: { text: "○ offline", color: C.error },
      compact: { text: "no data", color: C.muted },
      badge: null,
      blocks: []
    };
    if (primary.state === "refused") {
      var rv = viewRefused(primary.code);
      out.blocks.push(block("note", { text: rv.headline, color: C.error }));
      out.blocks.push(block("note", { text: rv.detail, color: C.muted }));
      return out;
    }
    if (primary.state === "offline") {
      var ov = viewOffline(primary.code);
      out.blocks.push(block("note", { text: ov.headline, color: C.muted }));
      out.blocks.push(block("note", { text: ov.detail, color: C.muted }));
      return out;
    }
    var data = res[def.paths[0]].data;
    var vm;
    switch (widget) {
      case "hive-status": {
        var g = fetchState(res[GOVERNOR_PATH]);
        vm = parseHiveStatus({ summary: data, governor: g.state === "ok" ? res[GOVERNOR_PATH].data : null });
        break;
      }
      case "activity": vm = parseActivity(data); break;
      case "activity-detail": vm = parseActivityDetail(data); break;
      case "contributors": vm = parseContributors(data); break;
      case "cost": vm = parseCost(data); break;
      case "customers": vm = parseCustomers(data); break;
      case "governor": vm = parseGovernor(data); break;
    }
    if (widget === "customers") out.badge = { text: "DERIVED", color: C.background, background: C.accent };
    if (!vm || !vm.online) {
      out.blocks.push(block("note", { text: "no data", color: C.muted }));
      return out;
    }
    out.online = true;
    out.live = { text: "● live", color: C.ok };
    var b = out.blocks;
    var budgetLabels;
    switch (widget) {
      case "hive-status": {
        out.compact = { text: vm.running + "/" + vm.total, color: vm.running > 0 ? C.ok : C.muted };
        if (vm.governor) {
          var gv = vm.governor;
          b.push(block("status", { text: gv.status.text, color: color(gv.status.status), right: gv.mode.toUpperCase(), rightColor: color(gv.modeStatus) }));
          b.push(block("row", { label: "queue", value: gv.issues + " issues · " + gv.prs + " PRs", color: C.muted, valueColor: C.text }));
          b.push(block("row", { label: "next kick", value: gv.nextKick, color: C.muted, valueColor: C.text }));
          b.push(block("bar", { pct: clamp(gv.budgetPct, 0, 100), color: color(gv.budgetStatus), track: C.track, labels: [Math.round(gv.budgetPct) + "% budget", "proj " + gv.projectedPct + "%", gv.hoursRemaining + "h left"], labelColor: C.muted }));
        } else {
          b.push(block("note", { text: "governor: no data", color: C.muted }));
        }
        if (vm.yourTurn) {
          b.push(block("row", { label: "your turn", value: vm.yourTurn.issues + " issues · " + vm.yourTurn.prs + " PRs", color: C.muted, valueColor: (vm.yourTurn.issues + vm.yourTurn.prs) > 0 ? C.warn : C.text }));
        }
        b.push(block("divider", { color: C.border }));
        b.push(block("heading", { text: "agents " + vm.running + "/" + vm.total + " running", color: C.muted }));
        vm.agents.forEach(function (a) {
          b.push(block("item", { lead: "●", leadColor: color(a.status), text: a.name, textColor: C.text, right: a.state, rightColor: C.muted }));
        });
        if (vm.agents.length === 0) b.push(block("note", { text: "no agents", color: C.muted }));
        if (vm.hiddenAgents > 0) b.push(block("note", { text: "+" + vm.hiddenAgents + " more", color: C.muted }));
        break;
      }
      case "activity": {
        out.compact = { text: vm.merged + " merged", color: C.ok };
        var suffix = activityWindowSuffix(vm.windowHours);
        var titles = activityStatTitles(vm.windowHours);
        // Subtitle explaining the three figures.
        b.push(block("note", { text: activitySubtitle(vm.windowHours), color: C.muted }));
        b.push(block("stats", { items: [
          { label: "MERGES" + suffix, value: String(vm.merged), color: C.ok, labelColor: C.muted, title: titles.merges },
          { label: "PRS OPENED" + suffix, value: String(vm.prsOpened), color: C.info, labelColor: C.muted, title: titles.prs },
          { label: "ISSUES" + suffix, value: String(vm.issuesCreated), color: C.accent, labelColor: C.muted, title: titles.issues }
        ] }));
        b.push(block("spark", { points: vm.spark, color: C.ok, title: activitySparkTitle(vm.windowHours) }));
        // Visible caption under the sparkline tying it to merges.
        b.push(block("note", { text: activitySparkCaption(vm.windowHours), color: C.muted }));
        b.push(block("divider", { color: C.border }));
        vm.runs.forEach(function (r) {
          b.push(block("item", { lead: "›", leadColor: color(r.status), text: r.title, textColor: C.muted, right: r.stage, rightColor: C.muted }));
        });
        if (vm.runs.length === 0) b.push(block("note", { text: activityRunsEmptyNote(vm.runsKnown), color: C.muted }));
        break;
      }
      case "activity-detail": {
        out.compact = { text: vm.split ? "BP " + vm.split.issues + "/" + vm.split.prs : "queue " + vm.backlog, color: vm.needsHuman > 0 ? C.warn : C.text };
        if (vm.needsHuman > 0) out.badge = { text: vm.needsHuman + " need you", color: C.background, background: C.warn };
        b.push(block("summary", { items: [
          vm.split ? { label: "BP", value: vm.split.issues + "/" + vm.split.prs, color: C.text } : { label: "queue", value: String(vm.backlog), color: C.text },
          { label: "needs human", value: String(vm.needsHuman), color: vm.needsHuman > 0 ? C.warn : C.text },
          { label: "moving", value: String(vm.moving), color: C.ok }
        ], labelColor: C.muted }));
        b.push(block("divider", { color: C.border }));
        vm.items.forEach(function (it) {
          var itemFields = {
            chevrons: it.chevrons, lane: it.lane, chevronColor: C.accent, chevronTrack: C.border,
            text: it.title, textColor: C.text,
            chip: it.needsHuman ? "NH" : "", chipColor: C.background, chipBackground: C.warn,
            right: it.right, rightColor: C.muted
          };
          if (it.claimant) itemFields.claimant = it.claimant;
          b.push(block("item", itemFields));
        });
        if (vm.items.length === 0) b.push(block("note", { text: "no open work", color: C.muted }));
        if (vm.hidden > 0) b.push(block("note", { text: "+" + vm.hidden + " more", color: C.muted }));
        break;
      }
      case "contributors": {
        out.compact = { text: vm.onlineCount + " online", color: C.ok };
        b.push(block("stats", { items: [
          { label: "REG", value: String(vm.registered), color: C.text, labelColor: C.muted },
          { label: "ONLINE", value: String(vm.onlineCount), color: C.ok, labelColor: C.muted },
          { label: "ACTIVE", value: String(vm.active), color: C.info, labelColor: C.muted },
          { label: "PRS", value: String(vm.totalPrs), color: C.accent, labelColor: C.muted }
        ] }));
        b.push(block("divider", { color: C.border }));
        vm.top.forEach(function (c) {
          b.push(block("item", { text: c.login, textColor: color(c.status), right: c.prs + " PRs", rightColor: C.muted, barPct: c.pct, barColor: color(c.status), barTrack: C.track }));
        });
        if (vm.top.length === 0) b.push(block("note", { text: "no contributor activity yet", color: C.muted }));
        break;
      }
      case "cost": {
        out.compact = { text: vm.total, color: color(vm.budgetStatus) };
        b.push(block("big", { text: vm.total, color: C.text, sub: "estimated total", subColor: C.muted }));
        b.push(block("spark", { points: vm.spark, color: C.info }));
        b.push(block("row", { label: "this hour", value: vm.hour, color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "today", value: vm.day, color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "this week", value: vm.week, color: C.muted, valueColor: C.text }));
        budgetLabels = [Math.round(vm.budgetPct) + "% budget", "proj " + vm.projectedPct + "%", vm.hoursRemaining + "h left"];
        b.push(block("bar", { pct: clamp(vm.budgetPct, 0, 100), color: color(vm.budgetStatus), track: C.track, labels: budgetLabels, labelColor: C.muted }));
        if (vm.usage.length > 0) b.push(block("gauges", { items: gaugeItems(vm.usage, C) }));
        break;
      }
      case "customers": {
        out.compact = { text: vm.total + " people", color: C.text };
        b.push(block("big", { text: String(vm.total), color: C.text, side: vm.growth + " / 30d", sideColor: color(vm.growthStatus), sub: "people", subColor: C.muted }));
        b.push(block("spark", { points: vm.spark, color: C.accent }));
        b.push(block("row", { label: "new · 7d", value: String(vm.new7d), color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "new · 30d", value: String(vm.new30d), color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "active · 7d", value: String(vm.active7d), color: C.muted, valueColor: C.text }));
        b.push(block("divider", { color: C.border }));
        b.push(block("heading", { text: "ENGAGEMENT", color: C.muted }));
        vm.levels.forEach(function (l) {
          b.push(block("item", { lead: "●", leadColor: color(l.status), text: l.label, textColor: C.muted, right: String(l.count), rightColor: C.text }));
        });
        b.push(block("note", { text: "aggregates only · no names or domains", color: C.muted }));
        break;
      }
      case "governor": {
        out.compact = { text: vm.mode.toUpperCase(), color: color(vm.status) };
        b.push(block("status", { text: vm.statusText, color: color(vm.status), right: vm.mode.toUpperCase(), rightColor: C.muted }));
        if (vm.split) {
          b.push(block("row", { label: "BP", value: vm.split.issues + "/" + vm.split.prs + (vm.needsHuman > 0 ? " · " + vm.needsHuman + " need you" : ""), color: C.muted, valueColor: vm.needsHuman > 0 ? C.warn : C.text }));
        }
        b.push(block("row", { label: "queue", value: vm.issues + " issues · " + vm.prs + " PRs", color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "hold", value: String(vm.hold), color: C.muted, valueColor: C.text }));
        b.push(block("row", { label: "next kick", value: vm.nextKick, color: C.muted, valueColor: C.text }));
        b.push(block("bar", { pct: clamp(vm.budgetPct, 0, 100), color: color(vm.budgetStatus), track: C.track, labels: [Math.round(vm.budgetPct) + "% budget", "proj " + vm.projectedPct + "%"], labelColor: C.muted }));
        if (vm.usage.length > 0) b.push(block("gauges", { items: gaugeItems(vm.usage, C) }));
        if (vm.lanes.length > 0) {
          b.push(block("divider", { color: C.border }));
          b.push(block("heading", { text: "PAUSED LANES", color: C.muted }));
          vm.lanes.forEach(function (lane) {
            b.push(block("item", { lead: "⏸", leadColor: C.warn, text: lane, textColor: C.warn }));
          });
        }
        break;
      }
    }
    return out;
  }

  function gaugeItems(arcs, C) {
    return arcs.map(function (a) {
      return {
        label: String(a.left), title: a.provider + ": " + a.left + "% left",
        startDeg: a.startDeg, sweepDeg: a.sweepDeg, valueDeg: a.valueDeg,
        color: C[a.status], track: C.border, textColor: C.text
      };
    });
  }

  // skinDigest is the digest a cached skin response was built from.
  function skinDigest(spec) {
    return spec && typeof spec === "object" && typeof spec.digest === "string" ? spec.digest : "";
  }

  // skinDue reports whether the skin must be re-read now (#22969 S-51):
  //   - nothing is cached yet, or
  //   - the widget follows the hive (skinMode "follow" or unset) and the
  //     digest the data response reported (X-Hive-Skin-Digest, read by the
  //     host into liveDigest) differs from the cached one, so an owner's new
  //     skin pick lands on this poll instead of after the TTL, or
  //   - the cached palette is older than SKIN_REFRESH_MS (the 60 s staleness
  //     bound, which also covers a pinned skin and a hive with no header).
  // A pinned skin is never compared: the widget asked for that look, not the
  // one the hive's selection names.
  function skinDue(now, fetchedAt, liveDigest, cachedDigest, skinMode) {
    if (!fetchedAt) return true;
    if ((!skinMode || skinMode === "follow") && liveDigest && liveDigest !== cachedDigest) return true;
    return now - fetchedAt >= SKIN_REFRESH_MS;
  }

  // skinPath is the skin request for a target: follow mode reads the hive's
  // current look, anything else pins that skin.
  function skinPath(target, skinMode) {
    var q = "?target=" + encodeURIComponent(str(target) || "ubersicht");
    if (skinMode && skinMode !== "follow") q += "&skin=" + encodeURIComponent(skinMode);
    return SKIN_PATH + q;
  }

  function dataPaths(widget) {
    var def = WIDGETS[widget];
    return def ? def.paths.slice() : [];
  }

  return {
    SKIN_REFRESH_MS: SKIN_REFRESH_MS,
    WIDGET_IDS: WIDGET_IDS.slice(),
    widgets: WIDGETS,
    plain: PLAIN,
    OPACITY_STEPS: OPACITY_STEPS.slice(),
    OPACITY_MIN: OPACITY_MIN,
    normalizeOpacity: normalizeOpacity,
    slots: SLOTS.slice(),
    parseColor: parseColor,
    palette: palette,
    parse: {
      hiveStatus: parseHiveStatus,
      activity: parseActivity,
      activityDetail: parseActivityDetail,
      contributors: parseContributors,
      cost: parseCost,
      customers: parseCustomers,
      governor: parseGovernor
    },
    fmt: {
      usd: usd, ageWord: ageWord, time: time,
      sparkPoints: sparkPoints, sparkPointsMinMax: sparkPointsMinMax,
      usageArc: usageArc, cssColor: cssColor, qmlColor: qmlColor
    },
    labels: {
      activityWindowSuffix: activityWindowSuffix,
      activityStatTitles: activityStatTitles,
      activitySparkTitle: activitySparkTitle,
      activitySparkCaption: activitySparkCaption,
      activitySubtitle: activitySubtitle,
      activityRunsEmptyNote: activityRunsEmptyNote
    },
    view: { offline: viewOffline, refused: viewRefused },
    fetchState: fetchState,
    governorStatus: governorStatus,
    card: cardFor,
    skinPath: skinPath,
    skinDigest: skinDigest,
    skinDue: skinDue,
    dataPaths: dataPaths
  };
})();
