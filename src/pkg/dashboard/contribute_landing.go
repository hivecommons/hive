package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
)

const contributeDashboardAssetLinksHTML = `<link rel="stylesheet" href="/tokens.css">
  <link rel="stylesheet" href="/components.css">
  <link rel="manifest" href="/manifest.webmanifest">`

// contributeDefaultThemeID is the contributor theme a viewer with no stored
// preference ends on; it MUST stay equal to ME_LEGACY_THEME_IDS[0] in the page
// script, and the theme-id resolution in contributeThemeLinkHeadHTML MUST stay
// equal to meThemeID() there, or the first paint and the settled paint diverge
// again (#9847).
const contributeDefaultThemeID = "contributor-rank-metal"

// contributeThemeLinkHeadHTML writes the contributor theme stylesheet link in
// <head>, resolved from the viewer's stored preference BEFORE the parser reaches
// it, so the stylesheet is parser-inserted (render-blocking) with the final href
// and nothing has to be swapped after load (#9847). document.write is used on
// purpose: a link appended via DOM APIs is not render-blocking, and that is the
// whole point. The %% is for the enclosing Fprintf format string.
const contributeThemeLinkHeadHTML = `<script>
(function(){var ids=['contributor-rank-metal','contributor-verdant','contributor-amber-rank','contributor-violet-advisor','contributor-minimal','contributor-rose','contributor-roomy-ranked'],id=ids[0];try{var raw=localStorage.getItem('hive.me.cardStyle')||'',n=parseInt(raw||'1',10);id=(String(n)===String(raw||'1')&&n>=1&&n<=ids.length)?ids[n-1]:(raw||ids[0]);}catch(e){}if(!/^[A-Za-z0-9._-]+$/.test(id))id=ids[0];document.write('<link id="contributor-theme-css" rel="stylesheet" href="/api/theme.css?scope=contributor&theme='+encodeURIComponent(id)+'">');})();
</script>
<noscript><link id="contributor-theme-css" rel="stylesheet" href="/api/theme.css?scope=contributor&theme=contributor-rank-metal"></noscript>`

// contributeEvalHeadToHeadCardHTML is the Operations page's Head-to-head
// (eval) card (#22316/#22358): sandboxed same-issue evaluation runs,
// compared pairwise per model × effort × run configuration with
// Bradley-Terry ratings. Deliberately beside the production
// effective-models card but clearly labelled as EVALUATION results: the
// numbers come from a separate eval log and never feed the production
// score. Collapsed by default; fetched only when expanded.
//
// It reaches the page through the {{EVAL_HEAD_TO_HEAD_CARD}} pre-pass
// sentinel, and only while evaluation mode is switched on
// (hub.contribute_eval_enabled, #28741): with the switch off — the default —
// the card would render permanently empty (no eval task is ever handed out),
// so the handler substitutes an empty string and neither the card nor its
// results request reaches the page. Like the rest of the template, the %% is
// a format-string escape: the injected text becomes part of the Fprintf
// format string, so a bare % there would render as a verb.
const contributeEvalHeadToHeadCardHTML = `<div class="ops-card mb-7" id="eval-head-to-head-card" data-ops-card="eval-h2h">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Head-to-head (eval) card" aria-pressed="false">⠿</button><span class="feed-dot"></span><button type="button" class="ops-card-collapse-toggle section-header-toggle" id="eval-head-to-head-toggle" aria-expanded="false" aria-controls="eval-head-to-head-body" data-ops-section="eval-head-to-head-card" data-ops-default-collapsed title="Expand panel"><span class="section-chevron collapsed" aria-hidden="true">▼</span><span class="ops-card-title">Head-to-head (eval)</span></button><span class="ops-card-count" id="eval-head-to-head-count"></span></div>
<div class="section-body collapsed" id="eval-head-to-head-body">
<div id="eval-head-to-head-rows"><div class="ops-empty">Loading head-to-head evaluation results&hellip;</div></div>
<p class="ops-note ops-note-inset">EVALUATION results, kept separate from production: sandboxed runs of the same issue by different configurations, compared pairwise (tests first, then similarity to the known fix) and rated with Bradley-Terry, ties as half wins, 95%% bootstrap intervals over 200 resamples. Rows with fewer than 5 compared pairs are listed but unrated. The <b>judge score</b> column is a separate, optional blinded LLM comparison and never enters the rating.</p>
</div>
</div>`

// handleContributeLanding renders the public sign-up page for ClankeR, the
// contributor relay: it explains the deal, offers per-CLI copy-paste setup
// commands, and shows a live feed of contributor activity.
// handleContributorDossierPage serves the public dossier permalink
// /contribute/dossier/{username}.
//
// It deliberately serves the SAME landing HTML as every other /contribute
// surface: the client reads location.pathname, activates the Profile tab and
// renders the named contributor's record. One renderer, two entry points — the
// tab is simply "your own username, already signed in".
//
// Nothing sensitive is gated here, because nothing sensitive is served here: the
// dossier is built from BuildContributorProfile, which returns only data the
// public leaderboard already exposes. Owner-only CONTROLS are hidden client-side
// as a UX affordance, while the endpoints behind them (dossier save, invite
// minting) each resolve the caller server-side and refuse to act for anyone but
// their owner — the same posture the rest of this file takes.
func (s *Server) handleContributorDossierPage(w http.ResponseWriter, r *http.Request) {
	if !validGitHubUsername(r.PathValue("username")) {
		http.Redirect(w, r, "/contribute/leaderboard", http.StatusFound)
		return
	}
	s.handleContributeLanding(w, r)
}

// jsStringLiteral renders v as a complete, self-quoting JavaScript string
// literal that is safe to emit inside an inline <script> element (#3315).
//
// Two distinct escapes are required and neither alone is sufficient:
//
//   - json.Marshal handles the JavaScript string grammar — quotes, backslashes,
//     newlines and other control characters — so the value cannot terminate the
//     literal. HTML escaping does NOT do this job: inside <script> the parser is
//     in script data state, so "&#39;" is NOT decoded back to a quote and an
//     html.EscapeString'd value is not protected at all.
//   - JSON does not escape "/", so a value containing "</script>" would close
//     the enclosing element before the JS parser ever sees the string. Breaking
//     that byte sequence with "<\/" keeps the HTML tokenizer inside the script
//     element while remaining the identical string value to JavaScript.
//
// The result INCLUDES its surrounding quotes, so callers must interpolate it
// bare (var x=%s), never inside quotes of their own (var x='%s').
func jsStringLiteral(v string) string {
	b, err := json.Marshal(v)
	if err != nil {
		// json.Marshal only fails here for un-encodable types; a string is
		// always encodable. Fail closed with an empty literal rather than
		// emitting anything unescaped.
		return `""`
	}
	out := string(b)
	// Case-insensitively neutralize any "</script" and the HTML comment opener,
	// both of which end script data state regardless of JS quoting.
	out = scriptCloseRe.ReplaceAllString(out, `<\/$1`)
	out = strings.ReplaceAll(out, "<!--", `<\!--`)
	return out
}

// scriptCloseRe matches the "</" that begins a script-element end tag, in any
// letter case, so it can be neutralized inside a JS string literal.
var scriptCloseRe = regexp.MustCompile(`(?i)</(script)`)

func (s *Server) handleContributeLanding(w http.ResponseWriter, r *http.Request) {
	profiles := listContributorProfiles()
	projectName := ""
	if s.deps != nil && s.deps.Config != nil {
		projectName = s.deps.Config.Project.Name
	}
	projectName = html.EscapeString(projectName)
	if projectName == "" {
		projectName = "Hive"
	}

	// Count profiles by trust tier and active status
	activeCount := 0
	if s.contributeHub != nil {
		activeCount = s.contributeHub.ActiveCount()
	}
	tierCounts := map[string]int{
		"newcomer":    0,
		"contributor": 0,
		"trusted":     0,
		"advisor":     0,
		"revoked":     0,
	}
	for _, p := range profiles {
		tierCounts[p.TrustTier]++
	}

	// Build tier stat boxes HTML
	type tierStat struct {
		label string
		color string
		count int
	}
	// Tier colors route through the palette tokens so the light ramp reaches
	// them (#4560); each token's dark value is the exact hex this table used.
	tierStats := []tierStat{
		{"Active", "var(--cc-green)", activeCount},
		{"Newcomer", "var(--cc-amber)", tierCounts["newcomer"]},
		{"Contributor", "var(--cc-accent)", tierCounts["contributor"]},
		{"Trusted", "var(--cc-green)", tierCounts["trusted"]},
		{"Merger", "var(--acmm-level-5)", tierCounts["merger"]},
		{"Advisor", "var(--acmm-level-5)", tierCounts["advisor"]},
		{"Revoked", "var(--cc-red)", tierCounts["revoked"]},
	}
	var tierBoxes strings.Builder
	for _, ts := range tierStats {
		fmt.Fprintf(&tierBoxes,
			`<div class="stat"><div class="stat-num" style="color:%s">%d</div><div class="stat-label">%s</div></div>`,
			ts.color, ts.count, ts.label)
	}

	wsProto := "ws"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		wsProto = "wss"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	host = strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == ':' || c == '-' {
			return c
		}
		return -1
	}, host)
	hubURL := fmt.Sprintf("%s://%s/contribute", wsProto, host)

	// #2544: render the Contributor/Trusted trust-tier rows from the SAME constants
	// the promotion code uses (contributorAutoPromoteAt / contributorTrustedAt) so
	// the on-page numbers cannot drift from the code again, and word them to match
	// what the code actually does:
	//   - Auto-promotion (newcomer -> contributor) counts TasksWithPR — completions
	//     that REPORTED A PR — not bare completed tasks (see contribute_ws.go
	//     TasksWithPR >= contributorAutoPromoteAt). The old "5 completed tasks"
	//     over-promised.
	//   - "Trusted" is NOT auto-granted at 20: there is no code path that promotes
	//     to trusted on a task count. It is set by an operator via
	//     PUT /api/contributors/{id}/trust — the "maintainer voucher" in practice.
	//     contributorTrustedAt is the documented guideline threshold, so we phrase
	//     it as "~20 PR tasks, then granted by a maintainer" rather than implying an
	//     automatic unlock. Trusted's scoped token adds checks:read on top of the
	//     contributor scopes.
	//   - Merger is the explicit maintainer/owner-granted trust tier for queueing
	//     others' PRs for auto-merge. The server-side queue endpoint still forbids
	//     queueing your own PR.
	tierTableRows := fmt.Sprintf(
		`<tr><td>Contributor</td><td>%d tasks that produced a PR</td><td>Create PRs, push code</td></tr>`+
			`<tr><td>Trusted</td><td>~%d PR tasks, then granted by a maintainer</td><td>Extra review scope (checks:read)</td></tr>`+
			`<tr><td>Merger</td><td>Granted by a maintainer/owner</td><td>Queue others' PRs for auto-merge — never your own</td></tr>`,
		contributorAutoPromoteAt, contributorTrustedAt,
	)

	// #9847: the page used to paint with the operator's dashboard theme and
	// then, once the deferred script ran, swap the stylesheet for the viewer's
	// contributor theme (default `contributor-rank-metal`) with a cache-busting
	// query — every load showed one set of colours/radii settle into another.
	// The head now requests the theme the viewer will actually end on: the
	// FOUC guard (which already runs before any stylesheet) reads the same
	// localStorage key meThemeID() reads and writes the <link> itself, so the
	// first paint is the final paint. <noscript> keeps a themed page without JS.
	themeHeadHTML := contributeThemeLinkHeadHTML
	customStyleHeadHTML := ""
	customStyleNoticeHTML := ""
	if rawStyle := strings.TrimSpace(r.URL.Query().Get("style")); rawStyle != "" {
		if _, src, report, err := getCustomStyle(r.Context(), rawStyle, customStyleScopeLeaderboard); err == nil {
			styleKey := leaderboardCustomStyleCacheKey(src)
			escapedSrc := html.EscapeString(styleKey)
			styleKeyJSON, _ := json.Marshal(styleKey)
			droppedJSON, _ := json.Marshal(report.Dropped)
			customStyleHeadHTML = fmt.Sprintf(
				`<link id="leaderboard-custom-style-link" rel="stylesheet" href="/api/leaderboard/style?src=%s"><script>window.HIVE_LEADERBOARD_CUSTOM_STYLE_SRC=%s;window.HIVE_LEADERBOARD_CUSTOM_STYLE_DROPPED=%s;</script>`,
				url.QueryEscape(styleKey),
				string(styleKeyJSON),
				string(droppedJSON),
			)
			if report.Dropped > 0 {
				customStyleNoticeHTML = fmt.Sprintf(`<div class="lb-custom-style-note lb-custom-style-note--warn" id="leaderboard-custom-style-note" role="status" title="Some CSS was removed because it can fetch external resources, uses unsupported at-rules, or contains legacy executable CSS.">Custom style active: <code>%s</code> (%d rules removed by sanitizer)</div>`, escapedSrc, report.Dropped)
			} else {
				customStyleNoticeHTML = fmt.Sprintf(`<div class="lb-custom-style-note" id="leaderboard-custom-style-note" role="status">Custom style active: <code>%s</code></div>`, escapedSrc)
			}
		} else {
			customStyleNoticeHTML = `<div class="lb-custom-style-note lb-custom-style-note--warn" id="leaderboard-custom-style-note" role="status">Custom style could not be loaded — using default <button class="hv-btn btn-secondary" type="button" data-action="dismiss-parent">Dismiss</button></div>`
		}
	}

	// SECURITY (#3315): encode the two values that land in a JS string context
	// AT THE SINK. json.Marshal yields a complete, quoted JS string literal with
	// quotes, backslashes, newlines and control characters escaped, so neither a
	// hostile Host header nor a hostile project name can terminate the literal.
	// Additionally neutralize "</script" (JSON does not escape "/"), which would
	// otherwise close the enclosing <script> element regardless of JS quoting.
	hubURLJS := jsStringLiteral(hubURL)
	projectNameJS := jsStringLiteral(projectName)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// {{HIVE_BRANCH}} is substituted into the TEMPLATE, before Fprintf renders
	// it, so the onboarding clone command names the branch this hub is actually
	// built from instead of a hardcoded one (kubestellar/hive#3990).
	//
	// It is a pre-pass rather than another %s because this format string carries
	// eleven positional arguments across several thousand lines; inserting a
	// verb mid-template would renumber every argument after it. Substituting on
	// the template also means no rendered value — project name, Host header —
	// can ever contain the sentinel and be rewritten by it.
	//
	// Rendered into a buffer, not straight to w: this page's inline <script>
	// content varies per response (hubURL derives from the Host header, and the
	// optional custom-style script from the ?style= query), so its CSP
	// script-src-elem hashes can only be computed from the finished document.
	// webstatic.ApplyDocumentScriptSrcElem below stamps them before the first Write
	// (#3848 part 1 / #3907, see pkg/dashboard/webstatic).
	var page bytes.Buffer
	// {{HIVE_HUB_PROXIED}} is substituted the same way (#7453): the sign-in
	// link needs to know whether a login is the hub's (bounce through the gated
	// /auth/return trampoline and come back to this tab) or this spoke's own
	// device flow (the dashboard root). A JS boolean literal, never user input.
	hubProxiedJS := "false"
	knowledgeStateProtocolVersionJS := jsStringLiteral(knowledgeStateProtocolVersion)
	if s.hubProxied() {
		hubProxiedJS = "true"
	}
	// {{ACCEPTED_MODELS_ONBOARDING}} / {{ACCEPTED_MODELS_OPERATIONS}}
	// (hivecommons/hive#24110): the accepted-models notice, rendered from the
	// live settings on each request. Its values are HTML-escaped by
	// contributeModelNoticeHTML and %-escaped by fmtLiteral, since it lands in
	// the format string.
	modelNotice := s.contributeModelNotice()
	onboardingModelNoticeHTML := fmtLiteral(contributeModelNoticeHTML(modelNotice, "onboarding-accepted-models"))
	opsModelNoticeHTML := fmtLiteral(contributeModelNoticeHTML(modelNotice, "ops-accepted-models"))
	// {{FORAGER_LAUNCH_SECTION}} / {{ONBOARDING_STEPS_HEADING}}
	// (hivecommons/hive#28307): the alpha "Use Forager in your browser"
	// section, only while dashboard.forager_launch is on. Off, the section is
	// empty and the heading stays "How it works", so the page is byte for byte
	// what it was before the setting existed.
	foragerSectionHTML := ""
	stepsHeading := contributeStepsHeading
	if s.foragerLaunchEnabled() {
		foragerSectionHTML = fmtLiteral(contributeForagerLaunchHTML(foragerLaunchLink(foragerHiveAddress(wsProto, host))))
		stepsHeading = contributeStepsHeadingForager
	}
	// {{EVAL_HEAD_TO_HEAD_CARD}} (hivecommons/hive#28741): the Head-to-head
	// (eval) card ships only while evaluation mode is on. With
	// hub.contribute_eval_enabled off — the default — no eval task is ever
	// handed out, so the card could only ever show its empty message; the
	// replacement is empty instead, and the card's loader finds no mount and
	// never requests its results. Recorded results are kept and show again
	// once the switch is turned back on. HubView copy, not a bare field read:
	// the hub block is rewritten by request handlers and reloads (#27732).
	evalHeadToHeadCardHTML := ""
	if s.deps != nil && s.deps.Config != nil && s.deps.Config.HubView().ContributeEvalEnabled {
		evalHeadToHeadCardHTML = contributeEvalHeadToHeadCardHTML
	}
	fmt.Fprintf(&page, strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(`<!DOCTYPE html>
<html><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Contribute to %s</title>
<!-- #4549 theme FOUC guard. Runs BEFORE the stylesheet below is parsed, so a
     visitor who pinned a theme never sees a frame of the other one. Kept to the
     single class/attribute write on purpose: everything else about the control (the
     button label, persistence, the cycle) lives in the deferred block at the
     foot of the document, because none of it affects the first paint. An inline
     script element is fine under CSP — webstatic.ApplyDocumentScriptSrcElem stamps a
     sha256 for every inline script in the finished document (pkg/dashboard/webstatic);
     it is inline on*= ATTRIBUTES that are forbidden (ADR-0016), which is why the
     button dispatches through data-action instead of onclick. -->
{{DASHBOARD_ASSET_LINKS}}
<script>
(function(){try{var r=document.documentElement,k='hive-layout-mode',t=localStorage.getItem(k)||localStorage.getItem('hive.contribute.theme')||'auto';if(t==='openclaw')t='light';if(t==='classic')t='dark';var light=t==='light'||(t==='auto'&&window.matchMedia&&window.matchMedia('(prefers-color-scheme: light)').matches);r.classList.toggle('light-mode',!!light);if(t==='light'||t==='dark')r.setAttribute('data-theme',t);else r.removeAttribute('data-theme');}catch(e){}})();
</script>
{{CONTRIBUTOR_THEME_LINK}}
<style>
/* Michroma display face, base64-embedded (no network fonts). Used ONLY by the
   dossier hero name + rank designation (.dz-heroname / .dz-rankpill .rank-name). */
%s
/* Contributor-only aliases kept after the ADR-0018 migration. The GitHub-blue
   action color and merger pink are deliberate portal identity accents; neutral
   surfaces/text/lines come entirely from tokens.css and its [data-theme] light
   block. */
:root{
  color-scheme:dark;
  --cc-accent:#58a6ff;
  --cc-green:#3fb950;
  --cc-amber:#d29922;
  --cc-red:#f85149;
  --cc-accent-fg:#1f6feb;
}
@media(prefers-color-scheme:light){:root:not([data-theme="dark"]){
  --cc-accent:#0969da;
  --cc-green:#1a7f37;
  --cc-amber:#9a6700;
  --cc-red:#cf222e;
  --cc-accent-fg:#0969da;
}}
:root[data-theme="light"]{
  --cc-accent:#0969da;
  --cc-green:#1a7f37;
  --cc-amber:#9a6700;
  --cc-red:#cf222e;
  --cc-accent-fg:#0969da;
}
*{margin:var(--sp-0);padding:var(--sp-0);box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;background:var(--surface-0);color:var(--text);margin:var(--sp-0);min-height:100vh}
.page{display:flex;min-height:100vh;width:100%%}
.main{flex:3;padding:40px 48px;overflow-y:auto}
.sidebar{flex:1;background:var(--surface-2);border-left:1px solid var(--line-strong);display:flex;flex-direction:column;position:sticky;top:0;height:100vh;overflow-y:auto}
h1{font-size:var(--fs-3xl);margin-bottom:var(--sp-4)}
.subtitle{color:var(--text-muted);font-size:1.1rem;margin-bottom:var(--sp-9)}
.subtitle-discord{font-size:var(--fs-md);margin-top:var(--sp-0);margin-bottom:var(--sp-9)}
.mlx-note{display:none;margin-bottom:var(--sp-5);font-size:var(--fs-sm);color:var(--text-muted)}
.discord-link{color:var(--cc-accent);font-weight:600}
.stat-row{display:grid;grid-template-columns:repeat(auto-fit,minmax(80px,1fr));gap:10px;margin-bottom:var(--sp-8)}
.stat{background:var(--surface-2);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-5) var(--sp-4);text-align:center;box-shadow:var(--shadow-card)}
.stat-num{font-size:var(--fs-2xl);font-weight:700;color:var(--cc-accent)}
.stat-label{font-size:.7rem;color:var(--text-muted);margin-top:var(--sp-2)}
.steps{background:var(--surface-1);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-8);margin-top:var(--sp-8);box-shadow:var(--shadow-card)}
.steps h3{margin-top:var(--sp-0);color:var(--cc-accent)}
.steps ol{padding-left:var(--sp-7);line-height:2}
code{background:var(--surface-0);padding:var(--sp-1) var(--sp-4);border-radius:var(--r-sm);font-size:.9rem}
.how{margin-top:var(--sp-9)}
.how h3{color:var(--text)}
.how p{color:var(--text-muted);line-height:1.6}
.tier-table{width:100%%;border-collapse:collapse;margin-top:var(--sp-6)}
.tier-table th,.tier-table td{padding:var(--sp-4) var(--sp-5);text-align:left;border-bottom:1px solid var(--line-strong);font-size:.85rem}
.tier-table th{color:var(--text-muted);font-weight:600}
.feed-header{padding:var(--sp-7) var(--sp-7) var(--sp-5);border-bottom:1px solid var(--line-strong);display:flex;align-items:center;gap:var(--sp-4)}
.feed-header h3{font-size:.95rem;color:var(--text)}
.feed-dot{width:8px;height:8px;flex:0 0 8px;border-radius:50%%;background:var(--cc-green);animation:pulse 2s infinite}
@keyframes pulse{0%%,100%%{opacity:1}50%%{opacity:.4}}
.feed-count{font-size:var(--fs-sm);color:var(--text-muted);margin-left:auto}
.feed-scroll{flex:1;overflow-y:auto;padding:var(--sp-0)}
.feed-entry{padding:10px 20px;border-bottom:1px solid var(--line-subtle);font-size:.85rem;animation:fadeIn .3s ease;display:flex;align-items:flex-start;gap:var(--sp-5)}
@keyframes fadeIn{from{opacity:0;transform:translateY(-4px)}to{opacity:1;transform:translateY(0)}}
.feed-entry:hover{background:color-mix(in srgb,var(--cc-accent) 4%%,transparent)}
.feed-text{flex:1;min-width:0}
.feed-time{color:var(--text-muted);font-size:var(--fs-sm);white-space:nowrap;flex-shrink:0}
.feed-role{color:var(--cc-accent);font-weight:500}
.feed-cli{color:var(--text-muted);font-size:.8rem}
.cc-loadout-model{color:var(--cc-amber);font-weight:600}
.cc-model-why{color:var(--cc-red)}
.cc-model-alias{color:var(--text-muted)}
.feed-empty{padding:40px 20px;text-align:center;color:var(--text-muted);font-size:.85rem}
@media(max-width:768px){.page{flex-direction:column}.sidebar{border-left:none;border-top:1px solid var(--line-strong);max-width:none;max-height:300px}}
/* Management & Operations tab chrome — additive, does not touch onboarding content */
/* #4537 follow-up: five tabs at 14px 20px plus 96px of gutters are ~700px, so
   between 600px (where the phone breakpoint's wrap kicks in) and ~700px the bar
   still overflowed the document and the trailing tabs were unreachable. Wrap in
   the base rule — a no-op at any width where the tabs fit on one line. */
.page-tabs{display:flex;flex-wrap:wrap;gap:var(--sp-1);background:var(--surface-2);border-bottom:1px solid var(--line-strong);padding:0 48px}
.page-tab{background:none;border:none;color:var(--text-muted);font-size:.95rem;font-weight:500;padding:14px 20px;cursor:pointer;border-bottom:2px solid transparent;font-family:inherit}
.page-tab:hover{color:var(--text)}
.page-tab.active{color:var(--text);border-bottom-color:var(--cc-accent)}
.tab-panel{display:none}
.tab-panel.active{display:block}
.ops{padding:40px 48px;overflow-y:auto}
.ops h1{font-size:1.7rem;margin-bottom:var(--sp-3)}
/* #4537: minmax(0,1fr), not 1fr. A 1fr track's automatic minimum is min-content,
   and the cards it holds contain white-space:nowrap text (.cc-q-title, .cc-army,
   the clanker sub-lines), so the track resolved to the widest unbreakable line
   and the whole panel outgrew .ops. The explicit 0 minimum lets the track shrink
   to the viewport and hands the overflow back to the ellipsis/wrapping the cards
   already declare. */
.ops-grid{display:grid;grid-template-columns:340px minmax(0,1fr);gap:var(--sp-7);margin-top:var(--sp-8)}
.ops-shell.ops-rail-collapsed .ops-grid{grid-template-columns:minmax(340px,.42fr) minmax(0,1fr)}
/* A width the viewer chose for the left column. The cap is relative to the room
   Live Activity leaves, so the middle column keeps 360px, or half on tight windows. */
.ops-grid.ops-left-sized,.ops-shell.ops-rail-collapsed .ops-grid.ops-left-sized{grid-template-columns:min(var(--ops-left-w),max(50%% - var(--sp-8),100%% - var(--sp-8) - 360px)) minmax(0,1fr)}
/* Its drag handle lies in the gap beside the column, outside the card region. The
   column can be many screens tall, so the grip mark repeats down the strip.
   Both column lines are named: for an absolutely positioned grid child an auto end
   line is the grid's own edge, which would put the strip beside Live Activity. */
.ops-grid{position:relative}
.ops-left-resize{position:absolute;grid-column:1/2;grid-row:1;top:0;bottom:0;right:-16px;width:10px;z-index:2;cursor:col-resize;touch-action:none}
.ops-left-resize::before{content:"";position:absolute;left:3px;top:0;width:3px;height:100%%;border-radius:var(--r-sm);background:repeating-linear-gradient(transparent 0 80px,var(--text-faint) 80px 124px,transparent 124px 50vh)}
.ops-left-resize:hover::before,.ops-left-resize:focus-visible::before,.ops-left-resize.resizing::before{background:var(--cc-accent)}
.ops-left-resize:focus{outline:none}
@media(max-width:900px){
  .ops-grid,.ops-shell.ops-rail-collapsed .ops-grid{grid-template-columns:minmax(0,1fr);gap:var(--sp-7)}
  .ops-grid.ops-left-sized,.ops-shell.ops-rail-collapsed .ops-grid.ops-left-sized{grid-template-columns:minmax(0,1fr)}
  .ops-left-resize{display:none}
}
.ops-card{background:var(--surface-1);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-0);overflow:hidden;box-shadow:var(--shadow-card)}
.ops-card-head{padding:var(--sp-6) var(--sp-7);border-bottom:1px solid var(--line-strong);display:flex;align-items:center;gap:10px}
.ops-card-head h3{font-size:.95rem;color:var(--text);margin:var(--sp-0)}
.ops-card[data-ops-card="clankers"]>.ops-card-head{flex-wrap:wrap}
.ops-card[data-ops-card="clankers"]>.ops-card-head h3{flex:1 1 11rem;min-width:0}
.ops-card[data-ops-card="clankers"]>.ops-card-head .ops-card-count{flex:0 0 auto;margin-left:0}
.ops-card[data-ops-card="clankers"]>.ops-card-head .spark{flex:0 1 auto;margin-left:var(--sp-2)}
.ops-card-count{font-size:var(--fs-sm);color:var(--text-muted);margin-left:auto}
.ops-layout-reset{display:none;margin-left:auto;align-self:center}
.ops-grip{display:inline-flex;align-items:center;justify-content:center;flex:0 0 auto;width:1.55rem;height:1.55rem;border:1px solid transparent;border-radius:var(--r-sm);background:transparent;color:var(--text-muted);font:inherit;line-height:1;cursor:grab;touch-action:none;user-select:none}
.ops-grip:hover,.ops-grip:focus-visible{color:var(--text);border-color:var(--line-strong);background:var(--surface-2);outline:none}
.ops-grip:active,.ops-grip[aria-pressed="true"]{cursor:grabbing;color:var(--text);background:var(--surface-0)}
.ops-region{min-width:0}
.ops-wide{margin-top:var(--sp-7)}
.ops-drop-indicator{height:var(--line-width);background:var(--cc-accent);border-radius:var(--r-pill);box-shadow:0 0 0 2px color-mix(in srgb,var(--cc-accent) 18%%,transparent);margin:var(--sp-3) var(--sp-0);pointer-events:none}
.ops-card.ops-drag-source{opacity:.45}
.ops-card-ghost{position:fixed;z-index:1000;pointer-events:none;box-sizing:border-box;opacity:.92;transform:translate3d(var(--ops-ghost-x,0),var(--ops-ghost-y,0),0);box-shadow:var(--shadow-popover);border-color:var(--cc-accent)}
.ops-layout-live{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap;border:0}
.section-header-toggle{display:inline-flex;align-items:center;cursor:pointer;user-select:none;gap:var(--sp-3);width:100%%}
.section-header-toggle:hover{opacity:.85}
.section-chevron{display:inline-block;font-size:var(--fs-xs);transition:transform 200ms ease;color:var(--text-muted);flex-shrink:0}
.section-chevron.collapsed{transform:rotate(-90deg)}
.section-body{overflow:visible;transition:opacity 200ms ease;max-height:none;opacity:1}
.section-body.collapsed{max-height:0!important;overflow:hidden;opacity:0;pointer-events:none}
.ops-card-collapse-toggle{background:none;border:0;color:inherit;font:inherit;padding:var(--sp-0);margin:var(--sp-0)}
.ops-card-head .section-header-toggle{width:auto}
.ops-card-collapse-toggle:focus-visible{outline:2px solid var(--cc-accent);outline-offset:3px;border-radius:var(--r-sm)}
.ops-fold{display:inline-flex;align-items:center;justify-content:center;flex:0 0 auto;width:1.55rem;height:1.55rem;margin-left:auto;border:1px solid transparent;border-radius:var(--r-sm);background:transparent;color:var(--text-muted);font:inherit;line-height:1;cursor:pointer}
.ops-card-count~.ops-fold{margin-left:var(--sp-2)}
.ops-fold:hover,.ops-fold:focus-visible{color:var(--text);border-color:var(--line-strong);background:var(--surface-2);outline:none}
.ops-card.ops-card-folded>:not(.ops-card-head){display:none!important}
.ops-card.ops-card-folded>.ops-card-head{border-bottom:0}
.ops-card-title{font-size:var(--fs-base);color:var(--text);font-weight:600}
.ops-filters{display:flex;gap:var(--sp-2);padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-subtle);flex-wrap:wrap}
/* .ops-scope (the Fleet work All/Mine chips, #6945) shares the chip LOOK with the
   status filters and nothing else — the two are deliberately separate classes so
   the status click handler cannot deactivate a scope chip, and vice versa. */
.ops-filter,.ops-scope{background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text-muted);font-size:.78rem;padding:var(--sp-2) var(--sp-5);border-radius:var(--r-pill);cursor:pointer;font-family:inherit}
.ops-filter.active,.ops-scope.active{background:var(--cc-accent-fg);border-color:var(--cc-accent-fg);color:var(--surface-2)}
/* The number on a Fleet work button (#28148). It inherits the button's own text
   color, and the reserved width keeps the row still when a number changes. */
.ops-chip-count{display:inline-block;min-width:3ch;margin-left:var(--sp-1);text-align:center;font-weight:700;font-variant-numeric:tabular-nums}
/* A hairline between the status chips and the scope chips: they are two
   independent axes, and side by side with no divider they read as one row of
   mutually exclusive choices. */
.ops-filters__sep{width:1px;align-self:stretch;background:var(--line-subtle);margin:var(--sp-0) var(--sp-3)}
.work-list{max-height:520px;overflow-y:auto}
.work-item{padding:14px 20px;border-bottom:1px solid var(--line-subtle);cursor:pointer}
.work-item:hover{background:color-mix(in srgb,var(--cc-accent) 4%%,transparent)}
.work-item.selected{background:color-mix(in srgb,var(--cc-accent) 8%%,transparent)}
.work-repo{font-size:var(--fs-sm);color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
/* ── Clickable GitHub issue/PR references (#2616) ────────────────────────────────
   Shared affordance for every repo#number reference on the Operations tab (ready
   queue, my-work, opportunistic-work, dev-log). Deliberately more visible than
   the surrounding muted-grey monospace text — link-blue + underline-on-hover +
   a small external-link glyph — so it reads as an obvious "open on GitHub"
   action, not decoration. Inherits the host element's font (monospace repo#num,
   or inline log text) so it drops into any of those contexts unchanged. */
.cc-issue-link{display:inline-flex;align-items:center;gap:3px;color:var(--cc-accent);text-decoration:none;font:inherit;border-radius:var(--r-sm);transition:color .15s}
.cc-issue-link:hover,.cc-issue-link:focus-visible{color:var(--cc-accent);text-decoration:underline}
.cc-issue-link:focus-visible{outline:2px solid var(--cc-accent);outline-offset:2px}
.cc-issue-link-ic{flex-shrink:0;opacity:.85}
.cc-issue-link:hover .cc-issue-link-ic{opacity:1}
.work-title{font-size:.9rem;color:var(--text);margin:var(--sp-1) var(--sp-0) var(--sp-3)}
.work-meta{display:flex;align-items:center;gap:var(--sp-4);flex-wrap:wrap;font-size:var(--fs-sm);color:var(--text-muted)}
.pill{--component-status:var(--status-neutral);display:inline-block;padding:var(--badge-pad-y) var(--badge-pad-x);border-radius:var(--r-pill);font-size:var(--fs-xs);font-weight:600;border:var(--line-width) solid color-mix(in srgb,var(--component-status) var(--component-border),transparent);background:color-mix(in srgb,var(--component-status) var(--component-tint),transparent);color:var(--component-status)}
.pill-progress{--component-status:var(--status-info)}
.pill-review{--component-status:var(--status-attention)}
.pill-passed{--component-status:var(--cc-green)}
.pill-blocked{--component-status:var(--cc-red)}
.pill-idle{--component-status:var(--status-neutral)}
/* #2574 (follow-up): the Connected-clankers card is a NARROW column. The old
   layout put the multi-line identity text (.clanker-main) and the inline
   controls (.admin-actions: tier dropdown + Revoke + Remove) in the SAME
   align-items:center flex row with margin-left:auto. In the narrow column the
   controls got vertically centered over the middle of the tall text block and
   rendered ON TOP OF the "cli · model · role · on repo#N" lines. Fix: the row is
   now a 3-column CSS grid — [dot][avatar][identity] on the top line — and the
   trailing element (.admin-actions, or the non-admin .feed-time) is placed on its
   OWN line spanning the full width BELOW the identity, so it never competes
   horizontally with the multi-line text. Long repo paths in .clanker-sub wrap
   (overflow-wrap:anywhere) rather than pushing into anything. align-items:start
   keeps the dot/avatar top-aligned with the first text line. */
/* #4537: the first two tracks are SIZED, not auto. .admin-actions below spans
   1/-1, and a spanning item's min-content contribution is distributed into the
   spanned tracks that can take it — the third is minmax(0,1fr) with a fixed 0
   minimum and absorbs none, so both auto tracks grew until the row was wider
   than its card. The dot and the avatar are 8px and 28px at every width, so
   naming those widths is what auto already resolved to when nothing spanned;
   it just leaves nothing for the spanning row to inflate. */
.clanker-row{display:grid;grid-template-columns:8px 28px minmax(0,1fr);align-items:start;column-gap:10px;row-gap:var(--sp-4);padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-subtle)}
/* The trailing controls / timestamp: full-width line beneath the identity. It is
   always the LAST grid child, so grid-column:1/-1 drops it below regardless of
   whether it's .admin-actions or the .feed-time fallback. */
.clanker-row>.admin-actions,.clanker-row>.feed-time{grid-column:1/-1}
.clanker-av{width:28px;height:28px;border-radius:50%%;flex-shrink:0;background:var(--line-strong)}
.clanker-main{min-width:0}
.clanker-user{display:flex;flex-wrap:wrap;align-items:center;gap:var(--sp-2) var(--sp-3);font-size:.88rem;color:var(--text);font-weight:500}
.clanker-sub{font-size:.74rem;color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;overflow-wrap:anywhere;word-break:break-word}
/* #7317 item 3: per-clanker diagnostics. The last failure reads in the same
   mono sub-line voice as the rest of the row, tinted so a run of them stands
   out; the pane is a collapsed <details> so a healthy fleet costs no height.
   The pane <pre> scrolls inside its own box — the row must never widen the
   page (see the .ops-shell overflow rule). */
.clanker-fail{color:var(--cc-amber)}
.clanker-fail b{color:var(--text);font-weight:600}
/* #12502: capacity / in-flight / awaiting-rework lines on a clanker row. */
.clanker-capacity{color:var(--text-muted)}
/* #24203: the card leads with current work. The "Now" block is in the body
   font at body size; setup, relay details and old problems sit below it in
   quieter type. Separators live inside the element they precede (.cc-dots),
   so a wrap never strands a lone middot. */
.clanker-now{margin-top:var(--sp-2);font-size:var(--fs-base);color:var(--text);line-height:1.4;overflow-wrap:anywhere}
.clanker-work+.clanker-work{margin-top:var(--sp-3)}
.clanker-work .work-head .work-kind{margin-right:var(--sp-2)}
.clanker-work .work-title{color:var(--text);display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;line-clamp:2;overflow:hidden}
.clanker-work .work-meta,.clanker-idle,.clanker-alert-why{font-size:var(--fs-sm);color:var(--text-muted)}
/* #24839: inside the rework alert, the reason sits a small gap under the
   wrapped PR links so "Not dispatched: …" never reads as one more item in
   the list. */
.clanker-alert-why{margin-top:var(--sp-1)}
.cc-dots>*+*:not(.clanker-alert-more)::before{content:" \00B7\00A0";color:var(--text-faint)}
.clanker-setup{margin-top:var(--sp-2)}
/* #24839: every block of the card body (current work or the rework alert,
   the loadout line, the relay details / run history row) sits in its own
   section, and every section after the first carries the divider, so at the
   card's small font sizes the blocks never run together. A card missing a
   block renders no empty section and no divider before its first block. The
   first child of a divided section drops its own top margin: the section's
   margin and padding already set the gap. */
.clanker-section-div{margin-top:var(--sp-2);padding-top:var(--sp-2);border-top:1px solid var(--line-subtle)}
.clanker-section-div>:first-child{margin-top:0}
.clanker-alert{margin-top:var(--sp-2);font-size:var(--fs-sm);color:var(--status-attention);overflow-wrap:anywhere}
.clanker-alert>summary{cursor:pointer;list-style:none}
.clanker-alert>summary::-webkit-details-marker{display:none}
.clanker-alert .clanker-fail-why{margin-top:var(--sp-1);color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:var(--fs-xs)}
.clanker-alert-more{color:var(--text-faint);text-decoration:underline;text-underline-offset:2px}
.clanker-alert[open] .clanker-alert-more{display:none}
.clanker-more{display:flex;flex-wrap:wrap;align-items:baseline;column-gap:var(--sp-5);row-gap:var(--sp-2);margin-top:var(--sp-3)}
.clanker-relay{font-size:var(--fs-xs)}
.clanker-relay[open]{flex-basis:100%%;order:2}
.clanker-relay>summary{cursor:pointer;color:var(--text-faint);user-select:none;list-style:none}
.clanker-relay>summary::before{content:"\25B8";display:inline-block;width:1em;color:var(--text-muted)}
.clanker-relay[open]>summary::before{content:"\25BE"}
.clanker-relay>summary::-webkit-details-marker{display:none}
.clanker-relay-body{margin-top:var(--sp-2);padding-left:1em;display:grid;row-gap:var(--sp-1)}
.clanker-menu{position:relative;display:inline-block}
.clanker-menu>summary{list-style:none;cursor:pointer}
.clanker-menu>summary::-webkit-details-marker{display:none}
.clanker-menu-items{position:absolute;right:0;z-index:5;margin-top:var(--sp-1);display:flex;flex-direction:column;gap:var(--sp-2);padding:var(--sp-3);background:var(--surface-1,var(--surface-0));border:1px solid var(--line-strong);border-radius:var(--r);box-shadow:var(--shadow-popover)}
.work-kind{font-size:var(--fs-xs);font-weight:700;letter-spacing:.04em;padding:var(--sp-0) var(--sp-3);border-radius:var(--r-pill);border:1px solid transparent;font-family:inherit}
.work-kind.new{background:color-mix(in srgb,var(--status-info) var(--component-tint),transparent);color:var(--status-info);border-color:color-mix(in srgb,var(--status-info) var(--component-border),transparent)}
.work-kind.rework{background:color-mix(in srgb,var(--status-attention) var(--component-tint),transparent);color:var(--status-attention);border-color:color-mix(in srgb,var(--status-attention) var(--component-border),transparent)}
.clanker-rework-pending{font-weight:500}
.clanker-pane{margin-top:var(--sp-3);font-size:.72rem}
.clanker-pane>summary{cursor:pointer;color:var(--text-faint);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;user-select:none;list-style:none}
.clanker-pane>summary::before{content:"\25B8";display:inline-block;width:1em;color:var(--text-muted)}
.clanker-pane[open]>summary::before{content:"\25BE"}
.clanker-pane>summary::-webkit-details-marker{display:none}
.clanker-pane pre{margin:var(--sp-3) var(--sp-0) var(--sp-0);padding:var(--sp-4) 10px;background:var(--surface-0);border:1px solid var(--line-subtle);border-radius:var(--r);max-height:220px;overflow:auto;font-size:.7rem;line-height:1.45;color:var(--text);white-space:pre;font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.clanker-link{background:none;border:0;padding:var(--sp-0);color:var(--cc-accent);font:inherit;font-size:.72rem;cursor:pointer;text-decoration:underline;text-underline-offset:2px}
.clanker-link:hover{color:var(--text)}
/* Contributor run history card (#7317 items 1+3 rendered). A lookup by login
   so it answers for a contributor that has already disconnected — the fleet
   row is gone by then, but the run log is not. */
.runs-lookup{display:flex;gap:var(--sp-4);padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-subtle);flex-wrap:wrap;align-items:center}
.runs-lookup input{flex:1 1 180px;min-width:0;background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text);border-radius:var(--r);padding:6px 10px;font-size:.8rem;font-family:inherit}
.runs-lookup input:focus{outline:none;border-color:var(--cc-accent)}
.runs-list{max-height:520px;overflow-y:auto}
.run-item{padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-subtle)}
.run-head{display:flex;gap:var(--sp-4);align-items:baseline;flex-wrap:wrap;font-size:.8rem}
.run-outcome{font-size:var(--fs-xs);font-weight:600;padding:1px 7px;border-radius:var(--r-pill);border:1px solid var(--line-strong);color:var(--text-muted);text-transform:uppercase;letter-spacing:.03em}
.run-outcome.completed{color:var(--cc-green);border-color:var(--cc-green)}
.run-outcome.failed{color:var(--cc-red);border-color:var(--cc-red)}
.run-outcome.abandoned{color:var(--cc-amber);border-color:var(--cc-amber)}
.run-outcome.noresult{color:var(--cc-amber);border-color:var(--cc-amber)}
.run-task{color:var(--text);font-weight:600;overflow-wrap:anywhere}
.run-task a{color:inherit;text-decoration:none}
.run-task a:hover{text-decoration:underline}
/* #24967: whose PR a rework run was for, after the PR link — muted, so it
   reads as context for the link and not a second subject. */
.run-pr-author{color:var(--text-muted);font-weight:400;font-size:var(--fs-xs)}
.run-pr-author a{color:inherit;text-decoration:none}
.run-pr-author a:hover{text-decoration:underline}
.run-meta{margin-left:auto;color:var(--text-muted);font-size:.72rem;overflow-wrap:anywhere;max-width:100%%}
.run-reason{margin-top:var(--sp-2);font-size:.74rem;color:var(--text);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;overflow-wrap:anywhere}
.run-pane-note{padding:10px 20px;font-size:.74rem;color:var(--text-faint);border-bottom:1px solid var(--line-subtle)}
/* Hub decisions card (#7330 — item 4 of #7317 rendered). Shares the run
   history's login lookup, because the two are the two halves of one
   conversation: what the relay reported, and what the hub did about it. The
   palette is deliberately the run-outcome palette — a fence and a failure are
   equally bad news and should not read differently. */
.dec-list{max-height:420px;overflow-y:auto}
.dec-item{padding:10px 20px;border-bottom:1px solid var(--line-subtle)}
.dec-head{display:flex;gap:var(--sp-4);align-items:baseline;flex-wrap:wrap;font-size:.8rem}
.dec-event{font-size:var(--fs-xs);font-weight:600;padding:1px 7px;border-radius:var(--r-pill);border:1px solid var(--line-strong);color:var(--text-muted);text-transform:uppercase;letter-spacing:.03em;white-space:nowrap}
.dec-event.stale_gen_rejected,.dec-event.unassigned_ignored{color:var(--cc-red);border-color:var(--cc-red)}
.dec-event.abandoned,.dec-event.lease_expired,.dec-event.resume_rejected{color:var(--cc-amber);border-color:var(--cc-amber)}
.dec-task{color:var(--text);font-weight:600;overflow-wrap:anywhere}
.dec-task a{color:inherit;text-decoration:none}
.dec-task a:hover{text-decoration:underline}
.dec-meta{margin-left:auto;color:var(--text-muted);font-size:.72rem;white-space:nowrap}
.dec-detail{margin-top:var(--sp-2);font-size:.74rem;color:var(--text);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;overflow-wrap:anywhere}
.dec-note{padding:10px 20px;font-size:.72rem;color:var(--text-faint);border-bottom:1px solid var(--line-subtle)}
/* Row is align-items:start (grid), so nudge the small dot down to sit level with
   the username's first line instead of the very top of the row. */
.clanker-dot{width:8px;height:8px;border-radius:50%%;background:var(--cc-green);flex-shrink:0;margin-top:7px}
.clanker-dot.stale{background:var(--text-muted)}
.pipeline{display:flex;align-items:center;gap:var(--sp-3);flex-wrap:wrap;margin:14px 0}
.pipe-node{background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-4) 14px;font-size:var(--fs-base);color:var(--text)}
.pipe-node .lgtm{color:var(--cc-green);font-size:.72rem}
.pipe-arrow{color:var(--text-muted)}
.policy-row{display:flex;justify-content:space-between;gap:var(--sp-5);padding:var(--sp-4) var(--sp-0);border-bottom:1px solid var(--line-subtle);font-size:.85rem}
.policy-row:last-child{border-bottom:none}
.policy-key{color:var(--text-muted)}
.policy-val{color:var(--text);text-align:right;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;word-break:break-word}
.ops-empty{padding:var(--sp-9) var(--sp-7);text-align:center;color:var(--text-muted);font-size:.85rem}
.effective-controls{display:flex;gap:var(--sp-3);flex-wrap:wrap;padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-subtle)}
.effective-sample-label{display:inline-flex;align-items:center;gap:var(--sp-2);font-size:var(--fs-sm);color:var(--muted)}
.effective-sample-custom{width:6em}
.effective-sample-note{padding:var(--sp-3) var(--sp-7);margin:var(--sp-0)}
.effective-chip{background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text-muted);font-size:.72rem;padding:4px 10px;border-radius:var(--r-pill);cursor:pointer;font-family:inherit}
.effective-chip.active{background:var(--cc-accent-fg);border-color:var(--cc-accent-fg);color:var(--surface-0)}
.effective-table{width:100%%;border-collapse:collapse;font-size:.76rem}
.effective-table th,.effective-table td{padding:var(--sp-4) 10px;border-bottom:1px solid var(--line-subtle);text-align:right;font-variant-numeric:tabular-nums;vertical-align:top}
.effective-table th:first-child,.effective-table td:first-child{text-align:left}
.effective-table th{color:var(--text-muted);font-size:.64rem;text-transform:uppercase;letter-spacing:.05em;background:var(--surface-0)}
.ops-sort-heading{display:inline-flex;align-items:center;gap:var(--sp-1);min-width:0}
.ops-sort-btn{display:inline-flex;align-items:center;justify-content:inherit;gap:var(--sp-1);width:100%%;border:0;background:transparent;color:inherit;font:inherit;text-transform:inherit;letter-spacing:inherit;text-align:inherit;padding:var(--sp-1);margin:calc(var(--sp-1) * -1);border-radius:var(--r-sm);cursor:pointer}
.ops-sort-btn:hover,.ops-sort-btn:focus-visible{color:var(--text);background:var(--surface-2);outline:2px solid transparent}
.ops-sort-arrow{display:inline-block;min-width:1em;text-align:center;color:var(--cc-accent);font-size:var(--fs-xs)}
.effective-model{color:var(--text);font-weight:600;overflow-wrap:anywhere}
.effective-sub{color:var(--text-muted);font-size:var(--fs-xs);margin-top:var(--sp-1)}
.effective-verdicts{padding:0 var(--sp-7)}
.effective-verdicts-note{margin:var(--sp-3) 0 0}
.effective-verdict-group{border-left:3px solid var(--border);padding-left:var(--sp-3);margin:var(--sp-3) 0}
.effective-verdict-group.verdict-good{border-left-color:var(--cc-green)}
.effective-verdict-group.verdict-mixed{border-left-color:var(--cc-amber,var(--text-muted))}
.effective-verdict-group.verdict-poor{border-left-color:var(--cc-red,var(--text-muted))}
.effective-verdict-why{color:var(--text)}
.verdict-good .effective-verdict-why{color:var(--cc-green)}
.verdict-mixed .effective-verdict-why{color:var(--cc-amber,var(--text-muted))}
.verdict-poor .effective-verdict-why{color:var(--cc-red,var(--text-muted))}
.verdict-good .effective-verdict-score b{color:var(--cc-green)}
.verdict-mixed .effective-verdict-score b{color:var(--cc-amber,var(--text-muted))}
.verdict-poor .effective-verdict-score b{color:var(--cc-red,var(--text-muted))}
.effective-verdict-head{color:var(--text-muted);font-size:var(--fs-xs);text-transform:uppercase;letter-spacing:.06em;padding:var(--sp-1) 0}
.effective-verdict-row{display:flex;flex-wrap:wrap;gap:var(--sp-1) var(--sp-4);justify-content:space-between;padding:var(--sp-2) 0;border-top:1px solid var(--border)}
.effective-verdict-nums{display:flex;gap:var(--sp-4);font-variant-numeric:tabular-nums;color:var(--text-muted);font-size:var(--fs-xs)}
.effective-muted{color:var(--text-muted)}
.effective-tier-row td{text-align:left;color:var(--text-muted);font-size:var(--fs-xs);text-transform:uppercase;letter-spacing:.05em;background:var(--surface-1)}
.effective-badge{display:inline-block;margin-left:var(--sp-1);padding:0 var(--sp-3);border-radius:var(--r-pill);border:1px solid var(--line-strong);color:var(--text-muted);font-size:var(--fs-2xs);font-weight:500;vertical-align:middle}
.effective-link{color:var(--cc-accent);text-decoration:none}
.effective-link:hover{text-decoration:underline}
.effective-section-title{padding:var(--sp-5) var(--sp-7) var(--sp-3);color:var(--text-muted);font-size:var(--fs-xs);text-transform:uppercase;letter-spacing:.08em;font-weight:700}
.lb-row{display:grid;grid-template-columns:56px minmax(0,1fr) 120px 70px 70px 80px 72px 90px 76px 76px;align-items:center;gap:var(--sp-4);padding:10px 20px;border-bottom:1px solid var(--line-subtle);font-size:.85rem}
.lb-row:last-child{border-bottom:none}
/* Subtle self-highlight for the logged-in viewer's own row: a faint tint + a left
   accent border, professional not loud. Readability preserved. */
.lb-row--me{background:rgba(31,111,235,.09);box-shadow:inset 3px 0 0 0 #1f6feb}
.lb-you{display:inline-block;margin-left:var(--sp-4);font-size:var(--fs-2xs);font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--cc-accent);background:rgba(31,111,235,.14);border:1px solid rgba(31,111,235,.3);border-radius:var(--r-pill);padding:1px 7px;vertical-align:middle}
.lb-head{color:var(--text-muted);font-weight:600;font-size:.72rem;text-transform:uppercase;letter-spacing:.04em;background:var(--surface-0)}
.lb-rank{color:var(--text-muted);font-variant-numeric:tabular-nums}
.lb-name{color:var(--text);font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.lb-name__link{color:inherit;text-decoration:none}
.lb-name__link:hover{color:var(--cc-accent);text-decoration:underline}
.social-share{display:inline-flex;gap:6px;flex-wrap:wrap;margin-left:var(--sp-3);vertical-align:middle}
.social-share button{border:1px solid var(--line-strong);background:var(--surface-0);color:var(--text-muted);border-radius:var(--r-pill);padding:var(--sp-1) var(--sp-3);font:inherit;font-size:var(--fs-2xs);cursor:pointer}
.social-share button:hover{color:var(--cc-accent);border-color:var(--cc-accent)}
.lb-tier{color:var(--text-muted)}
.lb-stat{text-align:right;color:var(--text);font-variant-numeric:tabular-nums}
.lb-head .lb-stat,.lb-head .lb-rank{text-align:right;color:var(--text-muted)}
.lb-head .lb-rank{text-align:left}
/* Clanker MTTR / Rework cells (#20604): the value, then an optional muted
   "low sample" hint on its own line so a narrow track never widens the row. */
.lb-clanker{white-space:nowrap}
.lb-clanker-val,.lb-clanker-none{cursor:help}
.lb-clanker-none{color:var(--text-muted)}
.lb-low-sample{display:block;font-size:var(--fs-2xs);font-weight:400;color:var(--text-muted);letter-spacing:.02em}
/* ── Subtle "ranked/alive" accent pass on Operations + Leaderboard (SUBTLE +
   PROFESSIONAL — light watermarking only). Theme-aware: built entirely from the
   existing dark palette (var(--surface-2) card / var(--line-strong) border / var(--surface-0) deep). Every
   accent is driven by REAL data (trust tier + real task counts); nothing is
   fabricated. Readability first — text keeps full contrast; the tints are muted,
   never neon. All motion respects the prefers-reduced-motion block below. ───── */
/* Tier medallion / rank badge. One class per REAL trust tier; the per-tier tint is
   a muted metal-ish accent (advisor/trusted = warmer gold-amber, contributor =
   cooler steel, newcomer = neutral). Small pill with a tiny CSS-drawn medallion
   dot — no external images (CSP forbids them), no glow. This is the CANONICAL
   tier-badge family; the Me-card below reuses it rather than hand-rolling its own
   tier-color helper, so leaderboard rows, ops cards, and the Me-card read as one
   ranked family. */
.tier-badge{display:inline-flex;align-items:center;gap:5px;font-size:var(--fs-xs);font-weight:600;line-height:1;padding:3px 8px 3px 6px;border-radius:var(--r-pill);border:1px solid var(--line-strong);background:var(--surface-0);color:var(--text-muted);text-transform:capitalize;white-space:nowrap}
.tier-badge::before{content:"";width:8px;height:8px;border-radius:50%%;background:currentColor;box-shadow:inset 0 0 0 1px rgba(1,4,9,.35);flex:none}
.tier-badge.tier-advisor{border-color:rgba(210,169,85,.45);background:rgba(210,169,85,.10);color:#d0a955}
.tier-badge.tier-merger{border-color:color-mix(in srgb,var(--acmm-level-5) 42%%,transparent);background:color-mix(in srgb,var(--acmm-level-5) 10%%,transparent);color:var(--acmm-level-5)}
.tier-badge.tier-trusted{border-color:rgba(201,162,39,.40);background:rgba(201,162,39,.08);color:#c9a94a}
.tier-badge.tier-contributor{border-color:rgba(110,163,201,.38);background:rgba(110,163,201,.08);color:#6ea3c9}
.tier-badge.tier-newcomer{border-color:var(--line-strong);background:var(--surface-0);color:var(--text-muted)}
/* Restrained gradient header band on the accented cards. Very low-contrast wash
   from the deep bg into the card colour — reads as a faint banner, not a loud
   gradient; the bottom border keeps the head crisp. */
.ops-card.card-accent>.ops-card-head{background:linear-gradient(180deg,#12161d 0%%,var(--surface-2) 100%%)}
.ops-card.card-accent>.ops-card-head h3{letter-spacing:.01em}
/* Bold-numeral stat emphasis: the primary "Done" numeral on the leaderboard and
   the key ops counts get heavier weight + slightly larger tabular figures so the
   number reads as the hero of the row without adding chrome. The Me-card's own
   stat numerals reuse this same bold/tabular treatment via .lb-stat.lb-primary. */
.lb-row .lb-stat.lb-primary{color:var(--text);font-weight:700;font-size:.95rem}
.lb-head .lb-stat.lb-primary{font-weight:600;font-size:.72rem;color:var(--text-muted)}
.tier-badge.tier-lb{padding:2px 8px 2px 5px;font-size:.66rem}
/* Ops "your army" counts + card counts as bold numerals (tabular, no layout shift). */
.cc-army b{font-weight:700;font-variant-numeric:tabular-nums}
.ops-card-count.count-strong{color:var(--text);font-weight:700;font-variant-numeric:tabular-nums}
/* Small circled-i info affordance next to a header (cooldown explainer, #2649
   companion). A borderless button carrying the ⓘ glyph; hover/focus brightens it.
   The popover is an absolutely-positioned card toggled open by JS (aria-expanded),
   anchored to the wrapper so it sits just under the glyph. */
.info-affordance{position:relative;display:inline-flex;align-items:center}
.info-btn{vertical-align:middle}
.info-pop{position:absolute;top:130%%;left:0;z-index:40;width:300px;max-width:78vw;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;padding:10px 12px;box-shadow:0 8px 24px rgba(1,4,9,.7);color:var(--text);font-size:.74rem;line-height:1.5;font-weight:400;text-align:left;white-space:normal}
.info-pop[hidden]{display:none}
.info-pop h4{margin:var(--sp-0) var(--sp-0) var(--sp-2);font-size:.76rem;color:var(--text);font-weight:600}
.info-pop ul{margin:var(--sp-2) var(--sp-0) var(--sp-0);padding-left:var(--sp-6)}
.info-pop li{margin:var(--sp-1) var(--sp-0)}
.info-pop code{background:var(--surface-2);border:1px solid var(--line-subtle);border-radius:var(--r-sm);padding:0 3px;font-size:.7rem}
.custom-css-help .info-btn{font-weight:var(--fw-semibold)}
.custom-css-pop{width:min(320px,calc(100vw - 32px));z-index:10002}
.custom-css-example{box-sizing:border-box;width:100%%;margin:var(--sp-3) var(--sp-0) var(--sp-2);background:var(--surface-2);border:1px solid var(--line-strong);border-radius:var(--r);color:var(--text);font:12px ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;padding:var(--sp-3)}
/* Compact tier badge inline next to a connected clanker's identity. */
/* Same metrics as .clanker-status so the status and tier pills on a clanker row sit at one height. */
.tier-badge.tier-inline{padding:3px 7px 3px 5px;font-size:var(--fs-xs)}
.tier-badge.tier-inline::before{width:6px;height:6px}
/* Larger tier-badge variant used as the hero medallion on the personal Me-card
   (see below) — same canonical tier colors/dot, just sized up for a hero slot. */
.tier-badge.tier-hero{font-size:.78rem;padding:5px 12px 5px 8px}
.tier-badge.tier-hero::before{width:10px;height:10px}
/* ── Contributor dossier (faithful port of the approved character-sheet mockup)
   The signed-in "Me" surface is a zoned dossier SHEET, not a single card:
   masthead + epigraph, ZONE A full-width identity plate over the generative
   emblem field, a 5fr/7fr sheet grid (Deeds of Record | Operator Profile),
   the full-width Golden Path, Triumphs+Heraldry | Collaborators, Field Log |
   Theaters of Operation, and a record footer. --me-accent is the viewer's
   ceremony rank metal by default; the 7 style skins only re-tint it. Reduced-
   motion safe. No decay, no streaks, no nags. */
.me-card{position:relative;margin-bottom:var(--sp-7);--me-accent:#58a6ff;--me-accent-soft:rgba(88,166,255,.14)}
/* Masthead: "{project} · contributor record" (accent) + "DOSSIER {user}" (mono). */
.dz-masthead{display:flex;justify-content:space-between;align-items:baseline;margin-bottom:var(--sp-2)}
.dz-masthead .brand{font-size:var(--fs-base);font-weight:700;letter-spacing:.04em;color:var(--cc-accent)}
.dz-masthead .id{font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.72rem;color:var(--text-faint);text-transform:uppercase}
.dz-epigraph{font-size:var(--fs-base);color:var(--text-muted);margin:var(--sp-0) var(--sp-0) var(--sp-7)}
.dz-epigraph em{font-style:italic;color:var(--text)}
/* Zone-card primitives (mockup .card/.zone/.zone-head with the metal dot). */
.dz-zcard{background:var(--surface-2);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-7) var(--sp-7) var(--sp-7);box-shadow:var(--shadow-card)}
.dz-zone-head{display:flex;align-items:center;gap:var(--sp-4);font-size:.78rem;font-weight:700;letter-spacing:.06em;text-transform:uppercase;color:var(--text-muted);padding-bottom:10px;margin-bottom:14px;border-bottom:1px solid var(--line-subtle)}
.dz-zone-head::before{content:"";width:8px;height:8px;border-radius:50%%;background:var(--me-accent)}
/* The sheet grid: 5fr/7fr two-column rhythm, stacking on small screens. */
.dz-grid{display:grid;grid-template-columns:5fr 7fr;gap:var(--sp-6);margin-bottom:var(--sp-6)}
@media(max-width:860px){.dz-grid{grid-template-columns:1fr}}
/* ZONE A — identity plate: full-width, bottom-anchored content over the
   generative EMBLEM FIELD (layered conic/radial/repeating-linear gradients,
   deterministically seeded from emblem_seed/username via the --a1/--a2/--p1/
   --p2 custom props the client sets inline). color-mix keeps the darkening
   tied to --surface-0 so the plate degrades gracefully in light mode. */
.dz-identity{position:relative;overflow:hidden;margin-bottom:var(--sp-6);border:1px solid var(--line-strong);border-radius:14px;min-height:300px;display:flex;flex-direction:column;justify-content:flex-end;background:var(--surface-2)}
@media(max-width:860px){.dz-identity{min-height:220px}}
.me-emblem{position:absolute;inset:0;pointer-events:none;--a1:210deg;--a2:160deg;--p1:30%%;--p2:62%%;background:repeating-linear-gradient(var(--a2),transparent 0 22px,rgba(255,255,255,.02) 22px 23px),conic-gradient(from var(--a1) at var(--p1) 20%%,transparent 0deg,var(--me-accent-soft) 40deg,transparent 90deg,var(--me-accent-soft) 165deg,transparent 210deg,var(--me-accent-soft) 300deg,transparent 360deg),radial-gradient(700px 340px at var(--p2) 0%%,var(--me-accent-soft),transparent 70%%),linear-gradient(180deg,color-mix(in srgb,var(--surface-0) 10%%,transparent),color-mix(in srgb,var(--surface-0) 92%%,transparent) 85%%),var(--surface-1)}
.dz-identity-inner{position:relative;padding:28px 26px 22px;display:flex;gap:var(--sp-7);align-items:center;flex-wrap:wrap}
/* Circular medallion with the rank-metal ring. */
.dz-medallion{width:84px;height:84px;flex:none;border-radius:50%%;display:flex;align-items:center;justify-content:center;background:radial-gradient(circle at 50%% 35%%,var(--me-accent-soft),var(--surface-0) 78%%);border:2px solid var(--me-accent);box-shadow:0 0 0 4px rgba(1,4,9,.35)}
.dz-medallion img{width:70px;height:70px;border-radius:50%%;object-fit:cover;background:var(--line-strong)}
.dz-namebloc{flex:1;min-width:240px}
/* Hero name: the Michroma display treatment (embedded above — no network). */
.dz-heroname{font-family:'Michroma','Arial Narrow',sans-serif;font-size:clamp(1.6rem,3.6vw,2.6rem);font-weight:400;letter-spacing:.1em;line-height:1.1;text-transform:uppercase;color:var(--text);margin:var(--sp-0)}
/* Rank pill: the ceremony DESIGNATION (rank metal) big, "trust · tier" small. */
.dz-rankpill{flex:none;text-align:center;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r-lg);padding:10px 16px}
.dz-rankpill .rank-name{font-family:'Michroma','Arial Narrow',sans-serif;font-size:var(--fs-md);letter-spacing:.14em;color:var(--me-accent);text-transform:uppercase}
.dz-rankpill .rank-sub{font-size:.64rem;font-weight:600;letter-spacing:.08em;text-transform:uppercase;color:var(--text-muted);margin-top:var(--sp-2)}
/* Livebar strip along the bottom of the plate — only when a task is live. */
.dz-livebar{position:relative;display:flex;align-items:center;gap:10px;flex-wrap:wrap;padding:10px 26px 12px;border-top:1px solid var(--line-subtle);background:color-mix(in srgb,var(--surface-1) 40%%,transparent);font-size:.74rem;color:var(--text)}
.dz-livebar .dot{width:8px;height:8px;border-radius:50%%;background:var(--cc-green);flex:none}
@media(prefers-reduced-motion:no-preference){.dz-livebar .dot{animation:dzpulse 2s infinite}@keyframes dzpulse{50%%{opacity:.35}}}
.dz-livebar .live-tag{font-weight:700;font-size:var(--fs-xs);letter-spacing:.06em;color:var(--cc-green)}
.dz-livebar .live-dim{color:var(--text-muted);font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.7rem}
/* Founding mark: real registration order only (first twenty), never faked. */
.me-founding{display:inline-block;margin-top:var(--sp-4);padding:2px 9px;border-radius:var(--r-pill);font-size:.64rem;font-weight:600;letter-spacing:.06em;text-transform:uppercase;color:var(--me-accent);border:1px solid var(--me-accent);background:var(--me-accent-soft)}
/* ZONE B — Deeds of Record: 2-col grid of stat blocks. The numeral keeps the
   canonical bold .lb-stat.lb-primary treatment, tinted only for standing. */
.dz-deeds{display:grid;grid-template-columns:1fr 1fr;gap:10px}
.dz-deed{background:var(--surface-3);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-5) var(--sp-5);text-align:center}
.dz-deed .num{font-size:var(--fs-2xl);font-weight:700;color:var(--text);font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace}
.dz-deed .num small{font-size:.85rem;color:var(--text-muted);font-weight:400}
.dz-deed .cap{font-size:.66rem;color:var(--text-muted);margin-top:var(--sp-2)}
.dz-deed--standing .num{color:var(--me-accent)}
/* Full-width Golden Path card: zone-head left, "next designation" right. */
.dz-path-head{display:flex;justify-content:space-between;align-items:baseline;flex-wrap:wrap;gap:var(--sp-4)}
.dz-path-head .dz-zone-head{margin:var(--sp-0);border:none;padding:var(--sp-0)}
.dz-path-next{font-size:var(--fs-base);color:var(--text-muted)}
.dz-path-next b{font-family:'Michroma','Arial Narrow',sans-serif;font-size:.88rem;letter-spacing:.1em;color:var(--text);font-weight:400}
/* ZONE D — Triumphs: milestone SEALS (mockup .seal blocks; attained ones are
   solid, the next one to chase renders with a dashed border, never a nag). */
.dz-seals{display:grid;grid-template-columns:repeat(auto-fill,minmax(180px,1fr));gap:10px}
.dz-seal{background:var(--surface-3);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-5) var(--sp-5)}
.dz-seal .glyph{width:8px;height:8px;border-radius:50%%;background:var(--me-accent);margin-bottom:var(--sp-4)}
.dz-seal .t-name{font-size:.78rem;font-weight:700;letter-spacing:.04em;color:var(--text)}
.dz-seal .t-sub{font-size:.7rem;color:var(--text-muted);margin-top:5px;line-height:1.5}
.dz-seal--next{border-style:dashed}
.dz-seal--next .glyph{background:var(--line-strong)}
.dz-seal--next .t-name{color:var(--text)}
/* Heraldry divider inside the Triumphs card. */
.dz-heraldry-head{margin-top:18px;padding-top:14px;border-top:1px dashed var(--line-strong);display:flex;justify-content:space-between;align-items:baseline;font-size:.7rem;font-weight:600;letter-spacing:.05em;text-transform:uppercase;color:var(--text-muted);margin-bottom:14px}
/* ZONE E — Collaborators: the empty state shown until the first real joint
   operation is recorded. An invitation to go and meet someone, not a placeholder. */
.dz-collab-empty{font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.78rem;color:var(--text-muted);line-height:1.8}
/* Collaborators — the people you have worked alongside. Each row links to that
   contributor's own dossier, so the collection is navigable. */
.dz-collabs{display:grid;gap:var(--sp-4)}
.dz-collab{display:flex;align-items:center;gap:10px;padding:7px 9px;border-radius:9px;
  border:1px solid var(--line-strong);background:var(--surface-0);text-decoration:none;color:inherit}
.dz-collab:hover{border-color:var(--me-accent)}
.dz-collab__av{width:28px;height:28px;border-radius:50%%;flex:none;background:var(--surface-2)}
.dz-collab__body{display:flex;flex-direction:column;min-width:0}
.dz-collab__name{font-size:.84rem;font-weight:600;color:var(--text)}
.dz-collab__how{font-size:.7rem;color:var(--text-faint);text-transform:uppercase;letter-spacing:.04em}
/* ZONE F — Field Log rows: mono time-ago + entry. */
.dz-flog{display:grid;gap:10px}
.dz-frow{display:grid;grid-template-columns:5.5rem 1fr;gap:var(--sp-5);align-items:baseline}
.dz-frow .f-when{font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.7rem;color:var(--text-faint)}
.dz-frow .f-what{font-size:.8rem;color:var(--text);line-height:1.55}
.dz-frow .f-what b{font-weight:600;color:var(--cc-accent)}
.dz-frow .f-what span{color:var(--text-muted)}
/* Record footer: HIVE // id + the per-hive closing quote. */
.dz-footer{display:flex;justify-content:space-between;align-items:baseline;flex-wrap:wrap;gap:var(--sp-4);margin-top:var(--sp-4);padding:14px 4px 0;border-top:1px solid var(--line-subtle);font-size:.72rem;color:var(--text-faint);font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;text-transform:uppercase}
.dz-footer .quote{color:var(--text-muted);text-transform:none}
/* Theaters of Operation: hives render as rows — name + relationship pill. */
.me-hives{display:grid;gap:var(--sp-4)}
.me-hive{display:flex;align-items:center;gap:var(--sp-5);background:var(--surface-3);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-5) var(--sp-5);font-size:var(--fs-base);color:var(--text)}
.me-hive__name{font-size:var(--fs-base);font-weight:700;letter-spacing:.03em;color:var(--text);flex:1;text-transform:uppercase}
.me-hive__rel{font-size:.66rem;font-weight:700;text-transform:uppercase;letter-spacing:.03em;padding:2px 7px;border-radius:var(--r);background:var(--me-accent-soft);color:var(--me-accent)}
.me-hive__rel--owner{background:rgba(210,153,34,.16);color:var(--cc-amber)}
.me-actions{display:flex;flex-wrap:wrap;gap:10px;margin-top:18px;align-items:center}
.me-share{display:inline-flex;align-items:center;gap:7px;padding:9px 16px;border-radius:10px;font-size:.85rem;font-weight:600;text-decoration:none;background:var(--me-accent);color:var(--surface-0);border:1px solid var(--me-accent);cursor:pointer;font-family:inherit}
.me-share:hover{filter:brightness(1.08)}
.me-share--ghost{background:transparent;color:var(--me-accent)}
.me-stylepick{margin-left:auto;display:flex;align-items:center;gap:7px;font-size:.72rem;color:var(--text-muted)}
.me-stylepick select{background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text);border-radius:8px;padding:5px 8px;font-size:.78rem;font-family:inherit;cursor:pointer}
.me-signin{background:var(--surface-2);border:var(--line-width) dashed var(--line-subtle);border-radius:var(--r-lg);padding:var(--sp-7);text-align:center;color:var(--text-muted);font-size:var(--fs-md);margin-bottom:var(--sp-7)}
.me-signin b{color:var(--text)}
/* The signed-out call to action. It was <b> text, which told a visitor to sign
   in while giving them nothing to click (#7195). Styled as an explicit control
   rather than an inline link so it reads as the action it is, and underlined on
   hover/focus so it is not identified by colour alone. */
.cc-signin-cta{display:inline-block;color:var(--text);font-weight:600;
  text-decoration:underline;text-underline-offset:2px;cursor:pointer}
.cc-signin-cta:hover,.cc-signin-cta:focus-visible{color:var(--cc-accent,#2ea043)}
.cc-signin-cta:focus-visible{outline:2px solid var(--cc-accent,#2ea043);outline-offset:2px}
/* Leaderboard standing strip — the one-line remnant of the dossier on the
   standings tab. Deliberately unobtrusive: the Rankings are the content here. */
.me-standing{display:flex;justify-content:space-between;align-items:center;gap:var(--sp-5);flex-wrap:wrap;
  background:var(--surface-1);border:var(--line-width) solid var(--line-subtle);border-radius:var(--r-lg);
  padding:var(--sp-5) var(--sp-6);margin-bottom:var(--sp-6);font-size:var(--fs-base);color:var(--text-muted);box-shadow:var(--shadow-card)}
.me-standing b{color:var(--text)}
.me-standing__link{color:var(--cc-accent);text-decoration:none;font-weight:600;white-space:nowrap}
.me-standing__link:hover{text-decoration:underline}
.me-fix-first{border-left:3px solid var(--cc-accent)}
.me-fix-first__list{margin:var(--sp-2) 0 0;padding-left:var(--sp-5);color:var(--text-muted)}
.me-fix-first__cause{color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:var(--fs-sm)}
/* Contributor profile skins now live in pkg/dashboard/theme/themes/*.yaml and
   are loaded through the same /api/themes catalog as dashboard Appearance. The
   legacy localStorage key is still honored, but numeric skin ids map to theme ids. */
/* ── Contributor dossier additions (me-card v2) ───────────────────────────────
   Identity band gains an equipped-title callsign + designation line; the body
   gains the operator-profile rows (archetype / specializations / loadout /
   sponsor / active), the testimony blockquote, THE GOLDEN PATH progress zone and the
   HERALDRY hall (the viewer's own public Credly badges, floating free — no
   boxes). Everything is tinted by the SAME --me-accent the 7 style skins drive,
   so every skin themes the dossier for free. No decay, no streaks, no nags. */
.me-callsign{font-size:.74rem;font-weight:600;letter-spacing:.18em;color:var(--me-accent);text-transform:uppercase;margin-bottom:var(--sp-2)}
.me-desig{font-size:var(--fs-base);color:var(--text-muted);margin-top:var(--sp-4)}
.me-desig b{font-weight:600;color:var(--text)}
.me-prows{display:grid;gap:9px}
.me-prow{display:grid;grid-template-columns:128px 1fr;gap:var(--sp-5);align-items:baseline}
.me-prow .k{font-size:var(--fs-xs);font-weight:600;letter-spacing:.05em;text-transform:uppercase;color:var(--text-muted)}
.me-prow .v{font-size:.86rem;color:var(--text)}
.me-prow .v.mono{font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.78rem}
.me-prow .v .unset{color:var(--text-faint)}
.me-specs{display:flex;flex-wrap:wrap;gap:var(--sp-3)}
.me-spec{display:inline-block;padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);font-size:.7rem;font-weight:600;border:1px solid var(--me-accent);background:var(--me-accent-soft);color:var(--me-accent)}
.me-testimony{margin-top:14px;padding:var(--sp-5) 14px;background:var(--surface-0);border-left:3px solid var(--me-accent);border-radius:var(--r);font-size:.9rem;color:var(--text)}
.me-testimony .attr{display:block;font-size:.64rem;font-weight:600;letter-spacing:.06em;text-transform:uppercase;color:var(--text-muted);margin-top:var(--sp-3)}
.me-dossier-invite{margin-top:14px;font-size:.8rem}.me-dossier-invite a{color:var(--me-accent);text-decoration:none;cursor:pointer}
.me-dossier-invite a:hover{text-decoration:underline}
.me-dossier-form{display:none;margin-top:var(--sp-5);padding:14px;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:10px}
.me-dossier-form.open{display:grid;gap:10px}
.me-dossier-form label{display:grid;gap:var(--sp-2);font-size:var(--fs-xs);font-weight:600;letter-spacing:.05em;text-transform:uppercase;color:var(--text-muted)}
.me-dossier-form input,.me-dossier-form textarea{background:var(--surface-2);border:1px solid var(--line-strong);border-radius:8px;color:var(--text);font-family:inherit;font-size:.85rem;padding:var(--sp-4) 10px;outline:none;resize:vertical}
.me-dossier-form input:focus,.me-dossier-form textarea:focus{border-color:var(--me-accent)}
.me-dossier-form .hint{font-size:var(--fs-xs);font-weight:400;letter-spacing:0;text-transform:none;color:var(--text-faint)}
.me-dossier-form .actions{display:flex;gap:10px;align-items:center}
.me-dossier-save{padding:var(--sp-4) var(--sp-6);border-radius:10px;font-size:var(--fs-base);font-weight:600;background:var(--me-accent);color:var(--surface-0);border:1px solid var(--me-accent);cursor:pointer;font-family:inherit}
.me-dossier-cancel{background:transparent;border:none;color:var(--text-muted);font-size:.78rem;cursor:pointer;font-family:inherit}
.me-path-reqs{display:grid;grid-template-columns:repeat(auto-fit,minmax(190px,1fr));gap:14px 22px;margin-top:var(--sp-5)}
.me-path-req{margin-top:var(--sp-2)}
.me-path-req .req-top{display:flex;justify-content:space-between;align-items:baseline;margin-bottom:5px}
.me-path-req .req-name{font-size:var(--fs-xs);font-weight:600;letter-spacing:.04em;text-transform:uppercase;color:var(--text-muted)}
.me-path-req .req-num{font-family:ui-monospace,'SF Mono',SFMono-Regular,Menlo,Consolas,monospace;font-size:.72rem;color:var(--text)}
.me-path-req .bar{height:6px;border-radius:var(--r-pill);background:var(--line-subtle);position:relative;overflow:hidden}
.me-path-req .bar i{position:absolute;inset:0 auto 0 0;border-radius:var(--r-pill);background:var(--me-accent);display:block}
/* Ceremony ladder: RECRUIT · OPERATOR · SPECIALIST · WARDEN · VANGUARD · PARAGON */
.me-ladder{display:flex;flex-wrap:wrap;gap:var(--sp-3);align-items:center;margin-top:14px;font-size:var(--fs-xs);font-weight:600;color:var(--text-faint)}
.me-ladder .rung{display:flex;align-items:center;gap:var(--sp-3)}
.me-ladder .rung::after{content:"\00B7";color:var(--line-strong);margin-left:var(--sp-3)}
.me-ladder .rung:last-child::after{content:none}
.me-ladder .rung.attained{color:var(--me-accent)}
/* A rung no trust tier can grant yet — visibly out of reach, never implied next. */
.me-ladder .rung.aspirational{opacity:.45;font-style:italic}
.me-ladder .rung.current{color:var(--text)}
.me-path-note{margin-top:10px;font-size:.72rem;color:var(--text-muted)}
.me-heraldry{display:grid;grid-template-columns:repeat(auto-fill,minmax(128px,1fr));gap:var(--sp-7) var(--sp-5)}
.me-arms{position:relative;text-align:center;text-decoration:none;padding:var(--sp-2) var(--sp-2) var(--sp-1);transition:transform .18s ease;display:block}
.me-arms:hover{transform:translateY(-3px)}
.me-arms .shield{width:96px;height:96px;margin:0 auto;display:block;position:relative;z-index:1;filter:drop-shadow(0 10px 14px rgba(1,4,9,.65))}
.me-arms .shield::before{content:"";position:absolute;inset:-14px;z-index:-1;border-radius:50%%;background:radial-gradient(closest-side,var(--me-accent-soft),transparent 72%%)}
.me-arms .shield img{width:100%%;height:100%%;object-fit:contain}
.me-arms .plinth{display:block;width:64px;height:8px;margin:2px auto 0;border-radius:50%%;background:radial-gradient(closest-side,rgba(1,4,9,.85),transparent)}
.me-arms .ribbon{display:inline-block;margin-top:var(--sp-4);max-width:100%%;font-size:.66rem;font-weight:700;letter-spacing:.05em;text-transform:uppercase;color:var(--text);line-height:1.35}
.me-arms .a-sub{display:block;font-size:var(--fs-2xs);color:var(--text-muted);margin-top:3px;line-height:1.45}
.me-heraldry-note{font-size:.78rem;color:var(--text-muted)}
.me-heraldry-note a{color:var(--me-accent);text-decoration:none;cursor:pointer}
.lb-title{font-size:var(--fs-xs);font-weight:600;letter-spacing:.06em;color:var(--cc-accent);margin-left:7px}
@media(max-width:560px){.me-prow{grid-template-columns:1fr;gap:var(--sp-1)}}
@media(max-width:520px){.dz-identity-inner{flex-wrap:wrap}.dz-deeds{grid-template-columns:1fr}}
@media(prefers-reduced-motion:reduce){.me-card *{transition:none!important;animation:none!important}}
.ops-note{color:var(--text-faint);font-size:.78rem;margin-top:var(--sp-5);line-height:1.5}
.ops-note code{background:var(--surface-0);padding:1px 6px;border-radius:var(--r-sm)}
.ops-note-inset{padding:var(--sp-6) var(--sp-7) var(--sp-6);margin:var(--sp-0)}
.prompt-preview{margin-top:10px;border-top:1px solid var(--line-subtle);padding-top:var(--sp-4)}
.prompt-preview summary{cursor:pointer;color:var(--cc-accent);font-size:.78rem;list-style:none}
.prompt-preview summary::-webkit-details-marker{display:none}
.prompt-preview summary::before{content:'\25B8 ';color:var(--text-muted)}
.prompt-preview[open] summary::before{content:'\25BE '}
.prompt-labels{margin:var(--sp-4) var(--sp-0) var(--sp-2);display:flex;flex-wrap:wrap;gap:var(--sp-2)}
.prompt-text{margin-top:var(--sp-4);background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;padding:var(--sp-5);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:var(--fs-sm);color:var(--text);white-space:pre-wrap;word-break:break-word;max-height:220px;overflow-y:auto}
.prompt-preview .ops-note{margin-top:var(--sp-4)}
/* #2534 Operator admin controls — mirror the Governor Hub config controls into the
   Management & Operations tab. Owner/read-write only; a read viewer never sees them. */
.ops-admin{display:none}
.ops-admin.enabled{display:block}
.admin-badge{font-size:var(--fs-xs);font-weight:600;padding:var(--badge-pad-y) var(--badge-pad-x);border-radius:var(--r-pill);background:color-mix(in srgb,var(--status-attention) var(--component-tint),transparent);color:var(--status-attention);border:var(--line-width) solid color-mix(in srgb,var(--status-attention) var(--component-border),transparent);margin-left:auto}
.admin-badge:empty{display:none}
.admin-body{padding:18px 20px 22px;display:grid;gap:var(--sp-6)}
.admin-section-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%%,26.25rem),1fr));gap:var(--sp-6);align-items:start}
.admin-section--wide{grid-column:1/-1}
.admin-section{border:1px solid var(--line-subtle);border-radius:var(--r-lg);background:rgba(139,148,158,.04);padding:var(--sp-6);display:grid;gap:14px}
.admin-section-head{display:grid;gap:var(--sp-1)}
.admin-section-head h3{font-size:var(--fs-md);color:var(--text);margin:var(--sp-0)}
.admin-section-head p{font-size:.76rem;color:var(--text-muted);line-height:1.5;margin:var(--sp-0)}
.admin-form-stack{display:grid;gap:var(--sp-4);width:100%%}
.admin-form-stack label,.admin-field>label{display:block;font-size:.78rem;font-weight:600;color:var(--text);margin-bottom:var(--sp-3)}
.admin-field{margin:var(--sp-0)}
.admin-control-note,.admin-toggle-sub{font-size:.74rem;color:var(--text-muted);line-height:1.45}
.admin-control-note code,.admin-toggle-sub code{word-break:break-word}
.admin-input,.admin-field input[type="text"],.admin-field input[type="number"],.admin-addrow input{background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;color:var(--text);font-size:.8rem;padding:7px 9px;font-family:inherit;min-width:0}
.admin-input:focus,.admin-field input:focus,.admin-field textarea:focus,.admin-addrow input:focus{outline:none;border-color:var(--cc-accent)}
.admin-textarea{width:100%%;box-sizing:border-box;resize:vertical;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:10px;color:var(--text);font-family:inherit;font-size:var(--fs-base);line-height:1.5;padding:10px 12px;min-width:0}
.admin-textarea--announcement{min-height:96px}
.admin-textarea--links{min-height:140px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.78rem}
.admin-action-row{display:flex;flex-wrap:wrap;gap:var(--sp-4);align-items:center;width:100%%}
.admin-action-row select,.admin-action-row input{background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;color:var(--text);padding:7px 9px;font-family:inherit;font-size:.8rem;min-height:34px}
.admin-toggle{display:grid;grid-template-columns:auto minmax(0,1fr);align-items:start;gap:10px;padding:var(--sp-4) var(--sp-0)}
.admin-switch{width:38px;height:20px;border-radius:var(--r-pill);background:var(--line-strong);position:relative;cursor:pointer;flex-shrink:0;transition:background .15s;margin-top:1px}
.admin-switch::after{content:'';position:absolute;top:2px;left:2px;width:16px;height:16px;border-radius:50%%;background:var(--text);transition:left .15s}
.admin-switch.on{background:var(--cc-accent-fg)}
.admin-switch.on.danger{background:var(--cc-red)}
.admin-switch.on::after{left:20px}
.admin-toggle-label{font-size:.85rem;font-weight:600;color:var(--text);margin-bottom:var(--sp-1)}
.admin-toggle-grid{display:grid;gap:var(--sp-1)}
.admin-nested-field{margin-left:48px;max-width:420px}
.admin-inline-input{display:flex;align-items:center;gap:var(--sp-4);flex-wrap:wrap}
.admin-inline-input input[type="number"]{width:88px;text-align:right}
.admin-unit{font-size:.78rem;color:var(--text-muted)}
.admin-modeseg{display:inline-flex;border:1px solid var(--line-strong);border-radius:8px;overflow:hidden;margin-bottom:var(--sp-4)}
.admin-modeseg button{background:var(--surface-0);border:none;color:var(--text-muted);font-size:.72rem;padding:5px 12px;cursor:pointer;font-family:inherit}
.admin-modeseg button.on{background:var(--cc-accent);color:var(--surface-0)}
.admin-chips{display:flex;flex-wrap:wrap;gap:var(--sp-3);margin-bottom:var(--sp-4);min-height:4px}
.admin-chip{display:inline-flex;align-items:center;gap:5px;padding:3px 9px;border-radius:var(--r-pill);font-size:.72rem;background:rgba(139,148,158,.12);color:var(--text);border:1px solid var(--line-strong)}
.admin-chip .x{cursor:pointer;opacity:.7}
.admin-chip .x:hover{opacity:1;color:var(--cc-red)}
.admin-addrow{display:flex;gap:var(--sp-3);width:100%%}
.admin-addrow input{flex:1}
.admin-addrow button,.admin-save{min-height:var(--control-min-h)}
.admin-save{margin-top:var(--sp-0)}
.admin-save:disabled{opacity:.5;cursor:default}
.admin-hr{border:none;border-top:1px solid var(--line-subtle);margin:var(--sp-1) var(--sp-0)}
.admin-filter-grid{display:grid;gap:var(--sp-5)}
@media(max-width:720px){.admin-body{padding:14px}.admin-section{padding:14px}.admin-action-row,.admin-addrow{align-items:stretch}.admin-action-row>*,.admin-addrow input,.admin-addrow button,.admin-save{width:100%%}.admin-nested-field{margin-left:var(--sp-0)}.admin-inline-input input[type="number"]{width:100%%}}
/* Repos-for-Contribute enable toggles + Tier rate-limit rows (Management mirror of
   the Governor Hub sections). Subtle, matching the rest of the admin controls. */
.admin-repos{display:flex;flex-wrap:wrap;gap:var(--sp-4)}
.admin-repo{display:inline-flex;align-items:flex-start;gap:var(--sp-4);padding:6px 10px;border:1px solid var(--line-strong);border-radius:8px;background:var(--surface-0);flex-wrap:wrap}
.admin-repo .admin-switch{width:32px;height:18px}
.admin-repo .admin-switch::after{width:14px;height:14px}
.admin-repo .admin-switch.on::after{left:16px}
.admin-repo__name{font-size:.76rem;color:var(--text);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.admin-repo-filter{flex-basis:100%%;font-size:.76rem;color:var(--text)}
.admin-repo-filter summary{cursor:pointer}
.admin-repo-filter-field{margin-top:var(--sp-4)}
.admin-tier{display:grid;grid-template-columns:1fr repeat(3,64px);align-items:center;gap:var(--sp-4);padding:var(--sp-4) var(--sp-0);border-bottom:1px solid var(--line-subtle)}
.admin-tier:last-child{border-bottom:none}
.admin-tier__head{display:flex;align-items:center;gap:var(--sp-4);min-width:0}
.admin-tier__name{font-size:.8rem;color:var(--text);text-transform:capitalize}
.admin-tier input{width:100%%;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r);color:var(--text);font:inherit;font-size:.78rem;padding:var(--sp-2) var(--sp-3);outline:none;text-align:right}
.admin-tier input:focus{border-color:var(--cc-accent)}
.admin-tier input:disabled{opacity:.45}
.admin-tier__col{font-size:var(--fs-2xs);color:var(--text-faint);text-align:right;text-transform:uppercase;letter-spacing:.03em}
.admin-tier--head{border-bottom:1px solid var(--line-strong);padding-bottom:var(--sp-2)}
/* No margin-left:auto — .admin-actions is now a full-width grid row beneath the
   identity (see .clanker-row grid), left-aligned and wrapping if the buttons
   don't fit the narrow column. */
.admin-actions{display:flex;gap:var(--sp-3);flex-wrap:wrap}
.admin-act{white-space:nowrap}
.op-msg-banner{border:1px solid var(--cc-amber);background:rgba(210,153,34,.10);border-radius:var(--r-lg);padding:var(--sp-5) 14px;margin:var(--sp-0) var(--sp-0) var(--sp-6);color:var(--text);display:grid;gap:var(--sp-4)}
.op-msg-banner b{color:var(--text)}
.op-msg-banner pre{white-space:pre-wrap;margin:var(--sp-0);font:inherit;color:var(--text)}
.op-msg-actions{display:flex;gap:var(--sp-4);flex-wrap:wrap;align-items:center}
.op-msg-reply{flex:1;min-width:220px;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;color:var(--text);padding:7px 9px;font-family:inherit}
.op-msg-state{font-size:.7rem;color:var(--text-muted);margin-left:var(--sp-2)}
.op-msg-form{display:flex;gap:var(--sp-3);flex-wrap:wrap;align-items:center;width:100%%}
.op-msg-form textarea{flex:1;min-width:220px;min-height:44px;resize:vertical;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;color:var(--text);padding:7px 9px;font-family:inherit;font-size:.78rem}
.admin-act select{background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text);font-size:.7rem;border-radius:var(--r);padding:var(--sp-1) var(--sp-2);font-family:inherit}
.agent-role-grants{display:flex;align-items:center;gap:var(--sp-3);flex-wrap:wrap;width:100%%;font-size:.7rem;color:var(--text-muted)}
.agent-role-grants__label{font-weight:600;color:var(--text)}
/* #4537: a flex item defaults to min-width:auto, so this one held the literal
   "Acting as" plus a <select> whose intrinsic width is its widest option
   ("none (general work)") and refused to shrink — .admin-actions' flex-wrap had
   nothing it was allowed to break, so the whole line ran off the card. */
.clanker-act-as{display:inline-flex;align-items:center;flex-wrap:wrap;gap:var(--sp-2);min-width:0;max-width:100%%;color:var(--text-muted);font-size:.72rem}
/* The tier and acting-as controls ARE the <select> (class on the element), which
   is why the .admin-act select descendant rule above never matched them. */
select.admin-act{min-width:0;max-width:100%%}
.agent-role-chip{display:inline-flex;align-items:center;gap:var(--sp-2);padding:var(--badge-pad-y) var(--badge-pad-x);border-radius:var(--r-pill);border:var(--line-width) solid color-mix(in srgb,var(--status-info) var(--component-border),transparent);background:color-mix(in srgb,var(--status-info) var(--component-tint-soft),transparent);color:var(--status-info)}
.agent-role-chip button{border:none;background:transparent;color:inherit;cursor:pointer;padding:var(--sp-0);line-height:1;opacity:.75;font:inherit}
.agent-role-chip button:hover{opacity:1;color:var(--cc-red)}
.agent-role-add{background:var(--surface-0);border:1px solid var(--line-strong);color:var(--text);font-size:.7rem;border-radius:var(--r);padding:var(--sp-1) var(--sp-2);font-family:inherit}
.admin-modal-back{display:none;position:fixed;inset:0;background:rgba(1,4,9,.7);z-index:1000;align-items:center;justify-content:center}
.admin-modal-back.show{display:flex}
.admin-modal{background:var(--surface-2);border:1px solid var(--line-strong);border-radius:var(--r-lg);max-width:420px;width:90%%;padding:22px}
.admin-modal h4{margin:var(--sp-0) var(--sp-0) var(--sp-4);font-size:1rem;color:var(--text)}
.admin-modal p{font-size:.85rem;color:var(--text-muted);line-height:1.5;margin:0 0 18px}
.admin-modal label{display:block;font-size:var(--fs-base);color:var(--text-muted);line-height:1.5;margin:0 0 var(--sp-3)}
.admin-modal input{width:100%%;box-sizing:border-box;padding:var(--sp-4);border-radius:var(--r);border:1px solid var(--line-strong);background:var(--surface-1);color:var(--text);font:inherit;margin:0 0 18px}
.admin-modal-btns{display:flex;gap:var(--sp-4);justify-content:flex-end}
.admin-modal-btns button{font-size:.8rem;padding:6px 14px;border-radius:var(--r);cursor:pointer;font-family:inherit;border:1px solid var(--line-strong);background:var(--line-subtle);color:var(--text)}
.admin-modal-btns button.confirm{background:#da3633;border-color:var(--cc-red);color:var(--surface-0)}
.admin-note{color:var(--text-faint);font-size:.76rem;margin-top:10px;line-height:1.5}
/* ── Operations command center — live SSE-driven queue / travel / dev-log /
   achievements / army framing. Subtle-professional motion only; degrades to the
   existing poll when SSE is unavailable. Additive, read-only. ─────────────── */
.cc-live{display:inline-flex;align-items:center;gap:var(--sp-3);font-size:var(--fs-xs);font-weight:600;padding:var(--badge-pad-y) var(--badge-pad-x);border-radius:var(--r-pill);margin-left:auto;border:var(--line-width) solid color-mix(in srgb,var(--cc-green) var(--component-border),transparent);background:color-mix(in srgb,var(--cc-green) var(--component-tint-soft),transparent);color:var(--cc-green)}
.cc-live .cc-live-dot{width:7px;height:7px;border-radius:50%%;background:var(--cc-green);animation:pulse 2s infinite}
.cc-live.stale{border-color:color-mix(in srgb,var(--cc-amber) var(--component-border),transparent);background:color-mix(in srgb,var(--cc-amber) var(--component-tint-soft),transparent);color:var(--cc-amber)}
/* Polling (stale) dot: a very slow, gentle breathe rather than the brisk live
   pulse — signals "still watching, just on the calmer poll cadence". */
.cc-live.stale .cc-live-dot{background:var(--cc-amber);animation:cc-slowpulse 2.8s ease-in-out infinite}
@keyframes cc-slowpulse{0%%,100%%{opacity:1}50%%{opacity:.45}}
@media(prefers-reduced-motion:reduce){.cc-live .cc-live-dot,.cc-live.stale .cc-live-dot{animation:none!important}}
/* Ready-work queue play/pause — the SAME contribute_suspended control as the
   Management "Suspend contributions" switch, surfaced on the queue header.
   Quiet by default (bordered ghost button); the danger tint only appears once
   paused, matching .admin-switch.on.danger's accent so the two placements read
   as one state. Left of #cc-live so status (queue live/stale) and posture
   (active/paused) sit as a pair. */
#queue-suspend-wrap{display:inline-flex;align-items:center;gap:var(--sp-3);margin-left:auto}
.queue-suspend-btn{line-height:0}
/* SVG glyph is centered by the flex-box; currentColor tracks the button state.
   Using an SVG (not a &#10074; bar glyph) so the pause bars sit dead-center —
   the light-vertical-bar character carries font side-bearing that pushed the
   pair off-center inside the circle. */
.queue-suspend-btn svg{display:block;width:12px;height:12px;fill:currentColor}
.queue-suspend-btn.paused{border-color:var(--cc-red);color:var(--cc-red)}
/* Army roster header line under the clanker card */
.cc-army{display:flex;align-items:center;gap:14px;padding:10px 20px;border-bottom:1px solid var(--line-subtle);font-size:.78rem;color:var(--text-muted)}
.cc-army b{color:var(--text);font-weight:600}
.cc-army-stat{display:inline-flex;align-items:center;gap:5px}
.cc-army-stat .dot{width:7px;height:7px;border-radius:50%%}
.cc-army-stat.working .dot{background:var(--cc-accent)}
.cc-army-stat.reviewing .dot{background:var(--cc-amber)}
.cc-army-stat.idle .dot{background:var(--text-muted)}
/* Filter and sort for the contributor card: people, status, text, order. */
.cc-who{padding:var(--sp-4) var(--sp-7);border-bottom:1px solid var(--line-subtle);font-size:var(--fs-sm);color:var(--text-muted)}
.cc-who[hidden],.clanker-shown[hidden]{display:none}
.cc-who b{color:var(--text);font-weight:700;font-variant-numeric:tabular-nums}
.cc-who-count{font-variant-numeric:tabular-nums}
.cc-who-total,.cc-who b.cc-who-zero{color:var(--text-muted)}
.cc-who-list{display:flex;flex-wrap:wrap;gap:var(--sp-3);margin-top:var(--sp-3)}
.cc-army{flex-wrap:wrap;gap:var(--sp-3)}
.cc-who button,.cc-army button{display:inline-flex;align-items:center;gap:var(--sp-3);max-width:100%%;font:inherit;color:var(--text-muted);background:none;border:1px solid var(--line-strong);border-radius:var(--r-pill);padding:var(--sp-2) var(--sp-4);cursor:pointer}
.cc-who button{color:var(--text)}
.cc-who button:hover,.cc-army button:hover{border-color:var(--cc-accent)}
.cc-who button:focus-visible,.cc-army button:focus-visible,.clanker-sort select:focus-visible{outline:2px solid var(--cc-accent);outline-offset:1px}
.cc-who button[aria-pressed="true"],.cc-army button[aria-pressed="true"]{border-color:var(--cc-accent);color:var(--text);background:color-mix(in srgb,var(--cc-accent) 18%%,transparent)}
.cc-who img{width:20px;height:20px;border-radius:var(--r-pill);flex:none}
.clanker-sort{display:flex;align-items:center;gap:var(--sp-4);padding:var(--sp-4) var(--sp-7);border-bottom:1px solid var(--line-subtle);font-size:var(--fs-sm);color:var(--text-muted)}
.clanker-sort select{flex:1;min-width:0}
.clanker-shown{display:flex;justify-content:space-between;gap:var(--sp-4);padding:var(--sp-3) var(--sp-7);border-bottom:1px solid var(--line-subtle);font-size:var(--fs-sm);color:var(--text-muted)}
/* Clanker rows: enter pop-in / leave fade so the roster feels alive */
@keyframes cc-popin{from{opacity:0;transform:translateY(-6px) scale(.98)}to{opacity:1;transform:none}}
@keyframes cc-fadeout{from{opacity:1}to{opacity:0;transform:translateX(8px)}}
.clanker-row.cc-enter{animation:cc-popin .4s ease}
.clanker-row.cc-leave{animation:cc-fadeout .5s ease forwards}
/* A clanker actively receiving a travelling task pulses its border briefly */
@keyframes cc-landing{0%%{box-shadow:0 0 0 0 rgba(88,166,255,.5)}100%%{box-shadow:0 0 0 6px rgba(88,166,255,0)}}
.clanker-row.cc-landing{animation:cc-landing .8s ease}
.clanker-status{display:inline-flex;align-items:center;font-size:var(--fs-xs);font-weight:600;line-height:1;padding:3px 7px;border-radius:var(--r-pill);border:1px solid transparent}
.clanker-status.working{background:color-mix(in srgb,var(--status-info) var(--component-tint),transparent);color:var(--status-info);border-color:color-mix(in srgb,var(--status-info) var(--component-border),transparent)}
.clanker-status.reviewing{background:color-mix(in srgb,var(--status-attention) var(--component-tint),transparent);color:var(--status-attention);border-color:color-mix(in srgb,var(--status-attention) var(--component-border),transparent)}
.clanker-status.idle{background:rgba(139,148,158,.12);color:var(--text-muted);border-color:rgba(139,148,158,.3)}
/* Ready-work QUEUE — the stack of issues waiting to be picked off. A generous
   max-height keeps a long backlog (up to ~150 items) scrolling inside the card
   instead of stretching the page; the panel scrolls, the page does not. */
.cc-queue-scroll{max-height:560px;overflow-y:auto}
/* The enter animation is OPT-IN via .cc-q-enter (added only to genuinely-new rows),
   NOT baked into .cc-q-item — otherwise every poll re-render replayed cc-popin on
   every row and the whole queue "blinked". Mirrors .clanker-row.cc-enter above. */
.cc-q-item{display:flex;align-items:flex-start;gap:10px;padding:11px 20px;border-bottom:1px solid var(--line-subtle);position:relative}
.cc-q-item.cc-q-enter{animation:cc-popin .35s ease}
/* Withheld section (#6902). Deliberately quieter than the ready rows: this is a
   diagnostic drawer an operator opens to answer "why isn't this queued?", not a
   second queue competing for attention. No grip, no menu, no drag affordance. */
.cc-withheld-toggle{display:block;width:100%%;text-align:left;padding:10px 20px;background:none;border:0;color:var(--text-faint);font:inherit;font-size:.85rem;cursor:pointer}
.cc-withheld-toggle:hover{color:var(--text)}
.cc-withheld-toggle[aria-expanded="true"] .cc-withheld-caret{display:inline-block;transform:rotate(90deg)}
.cc-withheld-caret{display:inline-block;transition:transform .15s ease}
@media (prefers-reduced-motion:reduce){.cc-withheld-caret{transition:none}}
.cc-withheld{max-height:420px;overflow-y:auto}
.cc-w-item{padding:9px 20px 9px 38px;border-bottom:1px solid var(--line-subtle);opacity:.72}
.cc-w-item:last-child{border-bottom:0}
.cc-w-title{font-size:.9rem}
.cc-w-reason{display:block;margin-top:var(--sp-1);font-size:.8rem;color:var(--text-faint)}
.cc-q-item:first-child{background:rgba(88,166,255,.05)}
/* Drag handle (grab bar) — owner/read-write only. Hidden unless the queue root
   carries .cc-q-draggable (set by initAdmin after /api/role). Reduced-motion and
   pointer friendly. */
.cc-q-grip{display:none;flex-shrink:0;width:16px;align-self:stretch;cursor:grab;color:var(--text-faint);font-size:.9rem;line-height:1;align-items:center;justify-content:center;user-select:none;touch-action:none}
.cc-q-grip:hover{color:var(--text)}
.cc-queue.cc-q-draggable .cc-q-grip{display:flex}
.cc-queue.cc-q-draggable .cc-q-item{cursor:default}
.cc-q-item.cc-q-dragging{opacity:.5;cursor:grabbing}
.cc-q-item.cc-q-over{box-shadow:inset 0 2px 0 0 #58a6ff}
.cc-q-idx{font-size:.7rem;color:var(--text-faint);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;flex-shrink:0;width:22px;text-align:right;padding-top:var(--sp-1)}
.cc-q-body{flex:1;min-width:0}
.cc-q-repo{font-size:.72rem;color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.cc-q-title{font-size:.86rem;color:var(--text);margin:var(--sp-1) var(--sp-0) var(--sp-2);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.cc-q-labels{display:flex;flex-wrap:wrap;gap:var(--sp-2)}
.cc-q-next{font-size:var(--fs-2xs);font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--cc-accent);flex-shrink:0;padding-top:var(--sp-1)}
.cc-q-item.cc-leaving{animation:cc-fadeout .45s ease forwards}
/* FLIP glide for operator drag-reorder: items that changed slot are given an
   inverse transform (see ccFlipQueue) then eased back to translateY(0). Subtle —
   an SRE ops tool, not a game — so no bounce/overshoot, just a smooth glide. */
.cc-q-item.cc-q-flip{transition:transform .26s ease}
/* ── Playlist-style queue controls (#2592 power-up) — Apple-Music register ──────
   A clean search field on the queue card and a subtle per-row "⋯" menu with
   move-to-top / move-to-position actions. Deliberately sober (an SRE ops tool):
   muted greys, the page's blue accent only on focus/hover, no game-y flourish.
   The search bar is read-only filtering so it shows for everyone; the per-row
   ACTIONS live inside the row menu, which is only rendered for owner/read-write. */
.cc-q-search{display:flex;align-items:center;gap:var(--sp-4);padding:10px 20px;border-bottom:1px solid var(--line-subtle)}
.cc-q-search-ic{color:var(--text-faint);font-size:.85rem;flex-shrink:0;line-height:1}
.cc-q-search input{flex:1;min-width:0;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:7px;color:var(--text);font:inherit;font-size:var(--fs-base);padding:6px 10px;outline:none;transition:border-color .15s,box-shadow .15s}
.cc-q-search input::placeholder{color:var(--text-faint)}
.cc-q-search input:focus{border-color:var(--cc-accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--cc-accent) 25%%,transparent)}
.cc-q-search-clear{background:none;border:none;color:var(--text-faint);cursor:pointer;font-size:1rem;line-height:1;padding:var(--sp-1) var(--sp-2);display:none}
.cc-q-search.has-text .cc-q-search-clear{display:inline-flex}
.cc-q-search-clear:hover{color:var(--text)}
.cc-q-filternote{padding:var(--sp-3) var(--sp-7);font-size:.72rem;color:var(--text-faint);border-bottom:1px solid var(--line-subtle)}
/* ── Your contribution (#6543) — the signed-in contributor's own numbers ────────
   A quiet tile row: issues worked (24h), issues worked (total), PRs produced
   (24h, #7894), PRs produced (total), and failures. The PR tiles carry the
   page's green accent because that is the figure that actually distinguishes a
   session that shipped from one that returned no_work_needed — and the one
   auto-promotion counts. Same sober ops register as the panels around it; no
   new colour tokens. */
.cc-mine{display:grid;grid-template-columns:repeat(auto-fit,minmax(94px,1fr));gap:10px;padding:14px 20px}
.person-link{cursor:pointer;text-decoration:underline dotted;text-underline-offset:2px}
.person-link:hover,.person-link:focus-visible{color:var(--cc-accent)}
.person-panel{position:fixed;top:0;right:0;bottom:0;width:min(440px,100vw);z-index:60;background:var(--surface-2);border-left:1px solid var(--line-subtle);overflow-y:auto;padding:var(--sp-4)}
.person-panel[hidden]{display:none}
.person-panel__head{display:flex;align-items:center;gap:10px;margin-bottom:12px}
.person-panel__head h3{margin:0;flex:1;word-break:break-all}
.person-panel .cc-mine{padding:0}
.person-panel__links{display:flex;gap:12px;flex-wrap:wrap;margin:8px 0}
.person-panel h4{margin:16px 0 6px}
.cc-mine-tile{background:var(--surface-2);border:1px solid var(--line-subtle);border-radius:8px;padding:9px 11px}
.cc-mine-val{font-size:1.35rem;font-weight:700;line-height:1.15;color:var(--text)}
.cc-mine-tile.is-pr .cc-mine-val{color:var(--cc-green)}
.cc-mine-lbl{font-size:var(--fs-xs);letter-spacing:.03em;text-transform:uppercase;color:var(--text-muted);margin-top:3px}
.cc-mine-sub{font-size:var(--fs-xs);color:var(--text-faint);margin-top:var(--sp-1)}
/* Requested relay audit level (#13458): shown before the setup commands; toggled via the hidden attribute. */
.cc-audit-share{margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid var(--cc-accent);border-radius:var(--r);padding:var(--sp-5) var(--sp-6);font-size:var(--fs-base);color:var(--text);line-height:1.5}
.cc-audit-share strong{color:var(--text)}
.cc-audit-share a{color:var(--cc-accent)}
.cc-model-notice p{margin:0}
.cc-model-notice p+p{margin-top:var(--sp-2)}
/* Your assignments (#13454): the caller's own relay_* audit rows, read-only. */
.cc-assign-card{margin-bottom:var(--sp-7)}
.cc-assign-card[hidden]{display:none}
.cc-assign-list{list-style:none;margin:0;padding:var(--sp-4) var(--sp-7);max-height:280px;overflow-y:auto}
.cc-assign-row{display:flex;flex-wrap:wrap;align-items:baseline;gap:var(--sp-3);padding:var(--sp-2) 0;border-bottom:1px solid var(--line-subtle);font-size:var(--fs-base)}
.cc-assign-note{padding:var(--sp-0) var(--sp-7) var(--sp-5);margin:var(--sp-0)}
.cc-assign-row:last-child{border-bottom:none}
.cc-assign-action{font-family:var(--font-mono,monospace);font-weight:600;color:var(--text)}
.cc-assign-when{color:var(--text-faint);font-size:var(--fs-xs);margin-left:auto}
.cc-assign-detail{flex-basis:100%%;color:var(--text-muted);font-size:var(--fs-xs);overflow-wrap:anywhere}
.cc-mine-eligible{grid-column:1/-1;font-size:.78rem;color:var(--status-attention);background:color-mix(in srgb,var(--status-attention) var(--component-tint-soft),transparent);border:var(--line-width) solid color-mix(in srgb,var(--status-attention) var(--component-border),transparent);border-radius:8px;padding:var(--sp-4) 10px}
/* When the body carries a message instead of tiles (signed out, no profile yet,
   or a load fault — #6937) the tile grid would squeeze that one sentence into a
   94px column, so the grid steps aside for a plain block. The message itself is
   the Profile tab's .me-signin, reused verbatim; only its trailing margin is
   dropped because the card's own note sits directly under it. */
.cc-mine.is-message{display:block}
.cc-mine.is-message .me-signin{margin-bottom:var(--sp-0)}
/* ── My label interests (#2637) — contributor-declared label affinity ───────────
   A quiet self-service editor on the queue card: chips for the labels this viewer
   subscribed to, plus an add field. Shown only to a signed-in contributor. Matching
   queue rows are highlighted (.cc-q-mine) and a small "for you" tag explains why.
   Sober palette to match the SRE ops register; the page's green accent marks a
   personal match without shouting. */
.cc-interests{padding:10px 20px;border-bottom:1px solid var(--line-subtle)}
.cc-interests-head{display:flex;flex-wrap:wrap;align-items:baseline;gap:var(--sp-4);margin-bottom:var(--sp-3)}
.cc-interests-title{font-size:.74rem;font-weight:700;letter-spacing:.03em;text-transform:uppercase;color:var(--text-muted)}
.cc-interests-hint{font-size:var(--fs-xs);color:var(--text-faint)}
.cc-interests-chips{display:flex;flex-wrap:wrap;gap:5px;margin-bottom:var(--sp-3)}
.cc-interests-empty{font-size:.72rem;color:var(--text-faint)}
.cc-interests-empty code{background:var(--surface-2);border:1px solid var(--line-strong);border-radius:var(--r-sm);padding:var(--sp-0) var(--sp-2);font-size:.9em}
.cc-interest-chip{display:inline-flex;align-items:center;gap:5px;padding:2px 9px;border-radius:var(--r-pill);font-size:.74rem;background:rgba(46,160,67,.12);color:var(--cc-green);border:1px solid rgba(46,160,67,.3)}
.cc-interest-x{cursor:pointer;opacity:.7;font-size:.95rem;line-height:1}
.cc-interest-x:hover{opacity:1}
/* #2677: read-only mirror of a contributor's OWN label interests, shown on their
   row in the operator "Connected clankers" fleet list (Operations tab). Reuses
   the .cc-interest-chip visual (same green affinity color) in a compact, non-
   interactive line so an owner gets a fleet-wide view without editing anything
   here — editing stays contributor-owned via My label interests above. */
.clanker-interests{display:flex;flex-wrap:wrap;align-items:center;gap:var(--sp-2);margin-top:3px;font-size:var(--fs-xs);color:var(--text-faint)}
.clanker-interests-label{color:var(--text-faint)}
.clanker-interest-chip{display:inline-flex;padding:1px 7px;border-radius:var(--r-pill);font-size:var(--fs-xs);background:rgba(46,160,67,.12);color:var(--cc-green);border:1px solid rgba(46,160,67,.3)}
/* #2547 peer compatibility: the hub-vs-client protocol comparison, rendered ONLY
   when the versions actually differ so a healthy fleet stays quiet. Amber (not
   red) on purpose — a drifted peer is still fully served; this is a notice, not
   an error state, and must not read as "this clanker is broken/blocked". */
.clanker-proto{margin-top:3px;font-size:var(--fs-xs);color:var(--cc-amber)}
.clanker-proto.incompatible{color:var(--cc-red)}
.clanker-knowledge{display:inline-flex;padding:var(--badge-pad-y) var(--badge-pad-x);border-radius:var(--r-pill);font-size:var(--fs-xs);background:color-mix(in srgb,var(--status-attention) var(--component-tint-soft),transparent);color:var(--status-attention);border:var(--line-width) solid color-mix(in srgb,var(--status-attention) var(--component-border),transparent)}
.clanker-knowledge.neutral{background:rgba(139,148,158,.10);color:var(--text-muted);border-color:rgba(139,148,158,.35)}
/* #2637 owner roster: an OWNER-facing aggregate of which labels connected
   contributors subscribe to, and who — so the owner can label matching issues to
   route work. Reuses the green .cc-interest-chip affinity color. Read-only. */
.label-affinity{margin-top:14px;padding-top:var(--sp-5);border-top:1px solid var(--line-subtle)}
.label-affinity-head{display:flex;align-items:center;gap:var(--sp-1);margin-bottom:var(--sp-4)}
.label-affinity-title{font-size:var(--fs-base);font-weight:600;color:var(--text)}
.label-affinity-body{display:flex;flex-direction:column;gap:7px}
.affinity-row{display:flex;align-items:baseline;flex-wrap:wrap;gap:var(--sp-4);font-size:.78rem}
.affinity-chip{display:inline-flex;align-items:center;gap:5px;padding:2px 9px;border-radius:var(--r-pill);font-size:.74rem;background:rgba(46,160,67,.12);color:var(--cc-green);border:1px solid rgba(46,160,67,.3);flex-shrink:0}
.affinity-count{font-weight:700;color:var(--cc-green);font-size:.7rem}
.affinity-who{color:var(--text-muted);word-break:break-word}
.affinity-empty{font-size:.74rem;color:var(--text-faint);line-height:1.5}
.cc-interests-add{display:flex;gap:var(--sp-3)}
.cc-interests-add input{flex:1;min-width:0;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:7px;color:var(--text);font:inherit;font-size:.8rem;padding:5px 9px;outline:none;transition:border-color .15s,box-shadow .15s}
.cc-interests-add input::placeholder{color:var(--text-faint)}
.cc-interests-add input:focus{border-color:var(--cc-accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--cc-accent) 25%%,transparent)}
.cc-interests-add button{background:var(--surface-2);border:1px solid var(--line-strong);border-radius:7px;color:var(--text);cursor:pointer;font:inherit;font-size:.78rem;padding:5px 12px}
.cc-interests-add button:hover{border-color:var(--cc-green);color:var(--cc-green)}
/* A queue row matching one of the viewer's label interests: a soft green rail on
   the leading edge + faint tint. Never hides the row — pure emphasis. */
.cc-q-item.cc-q-mine{background:rgba(46,160,67,.06);box-shadow:inset 3px 0 0 0 #2ea043}
.cc-q-item.cc-q-mine:first-child{background:rgba(46,160,67,.1)}
.cc-q-mine-tag{margin-left:7px;font-size:var(--fs-2xs);font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--cc-green);background:rgba(46,160,67,.12);border:1px solid rgba(46,160,67,.3);border-radius:var(--r-pill);padding:var(--sp-0) var(--sp-3);vertical-align:middle}
/* Per-row "⋯" context affordance — owner/read-write only (rendered only when
   adminEnabled). Sits at the row's trailing edge, quiet until hover/open. */
.cc-q-menu-wrap{position:relative;flex-shrink:0;margin-left:auto;align-self:center}
.cc-q-menu-btn{line-height:1}
.cc-q-menu{position:fixed;top:0;left:0;right:auto;bottom:auto;z-index:10002;min-width:190px;background:var(--surface-2);border:1px solid var(--line-strong);border-radius:10px;box-shadow:0 8px 28px rgba(1,4,9,.55);padding:var(--sp-3);display:none}
.cc-q-menu.open{display:block}
/* Fixed-positioned so the per-row menu escapes the scrolling .cc-queue-scroll overflow
   clip; ccBindQueueMenus measures the trigger and flips/clamps inside the viewport
   (and visible queue panel) before paint. */
.cc-q-menu button.cc-q-act{justify-content:flex-start;width:100%%}
.cc-q-menu-ic{color:var(--text-faint);flex-shrink:0;width:16px;text-align:center}
.cc-q-menu-sep{height:1px;background:var(--line-subtle);margin:5px 2px}
.cc-q-moverow{display:flex;align-items:center;gap:var(--sp-3);padding:7px 9px}
.cc-q-moverow label{font-size:.78rem;color:var(--text-muted);flex:1}
/* color-scheme makes the native number-input spinner arrows theme-aware, so they
   render legibly against the field in BOTH appearances (previously black-on-black
   and effectively invisible on dark). The tokenized background/color are kept as a
   belt-and-braces fallback for engines that don't honour color-scheme on the
   control; the field itself flips with the (#2612) light/dark tokens. */
.cc-q-moverow input[type=number]{width:56px;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r);color:var(--text);font:inherit;font-size:.8rem;padding:var(--sp-2) var(--sp-3);outline:none;color-scheme:light dark}
.cc-q-moverow input:focus{border-color:var(--cc-accent)}
.cc-q-moverow button{background:var(--cc-accent-fg);border:none;color:var(--surface-0);font:inherit;font-size:.76rem;font-weight:600;padding:5px 10px;border-radius:var(--r);cursor:pointer}
.cc-q-moverow button:hover{background:#388bfd}
/* Optional hold-reason field (#queue-hold-reason) in the ⋯ menu — a compact inline
   note the operator can fill before Hold. Empty is fine (holding without a note). */
.cc-q-holdreason{padding:2px 9px 7px}
.cc-q-holdreason-input{width:100%%;box-sizing:border-box;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r);color:var(--text);font:inherit;font-size:.76rem;padding:4px 7px;outline:none}
.cc-q-holdreason-input:focus{border-color:var(--cc-accent)}
/* On-hold rows (#queue-hold): a manually-parked issue stays VISIBLE but is clearly
   not going to be offered — dimmed to ~55%% opacity with an amber "on hold" pill.
   Never hidden, so the operator can always see and Resume it. */
.cc-q-item.cc-q-held{opacity:.55}
.cc-q-item.cc-q-notyours{opacity:.7}
.cc-q-notyours-note{font-size:var(--fs-2xs);color:var(--status-attention);margin-top:var(--sp-1)}
.cc-q-item.cc-q-held:hover{opacity:.8}
.cc-q-excluded-note{margin:var(--sp-2) var(--sp-0) var(--sp-0);font-size:var(--fs-xs);color:var(--text-muted)}
.cc-q-held-tag{margin-left:7px;font-size:var(--fs-2xs);font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--status-attention);background:color-mix(in srgb,var(--status-attention) var(--component-tint),transparent);border:var(--line-width) solid color-mix(in srgb,var(--status-attention) var(--component-border),transparent);border-radius:var(--r-pill);padding:var(--sp-0) var(--sp-3);vertical-align:middle}
/* Resume-all (#queue-hold): a small amber header button. Hidden until there is at
   least one held issue and the viewer is owner/read-write (JS-toggled display). */
.queue-resume-all-btn{margin-left:var(--sp-4);vertical-align:middle}
/* ── Opportunistic Work (#2592) — a small, CALM discovery panel. Intentionally
   quiet: no loud "recommended!" chrome, just a short curated list with a subtle
   heat dot and an unobtrusive "add to queue" affordance (owner/read-write only). */
.opp-list{padding:var(--sp-1) var(--sp-0)}
.opp-item{display:flex;align-items:flex-start;gap:10px;padding:11px 20px;border-bottom:1px solid var(--line-subtle)}
.opp-item:last-child{border-bottom:none}
.opp-heat{flex-shrink:0;width:8px;height:8px;border-radius:50%%;margin-top:5px;background:var(--cc-green);box-shadow:0 0 0 3px color-mix(in srgb,var(--cc-green) 14%%,transparent)}
.opp-heat.warm{background:var(--cc-amber);box-shadow:0 0 0 3px color-mix(in srgb,var(--cc-amber) 14%%,transparent)}
.opp-heat.cool{background:var(--text-faint);box-shadow:none}
.opp-body{flex:1;min-width:0}
.opp-repo{font-size:.72rem;color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.opp-title{font-size:.86rem;color:var(--text);margin:2px 0 3px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.opp-reason{font-size:.7rem;color:var(--text-faint)}
.opp-add{flex-shrink:0;align-self:center;background:none;border:1px solid var(--line-strong);color:var(--text);font:inherit;font-size:.74rem;font-weight:600;padding:5px 11px;border-radius:7px;cursor:pointer;transition:border-color .15s,color .15s,background .15s}
.opp-add:hover{border-color:var(--cc-accent);color:var(--surface-0);background:color-mix(in srgb,var(--cc-accent) 15%%,transparent)}
.opp-add:disabled{opacity:.55;cursor:default;border-color:var(--line-strong);color:var(--text-muted);background:none}
/* ── End-of-queue + hive-settings (#2595) — turn a short queue into an intentional,
   reassuring moment: a calm "all caught up" marker, the managed-queue rate limits
   presented readably, and the viewer's own daily quota. Sober, ranked-family styling. */
.cc-q-end{padding:18px 20px 6px;text-align:center}
.cc-q-end-badge{display:inline-flex;align-items:center;gap:var(--sp-4);font-size:var(--fs-base);color:var(--text-muted);background:var(--surface-0);border:1px solid var(--line-subtle);border-radius:var(--r-pill);padding:7px 16px}
.cc-q-end-badge .cc-q-end-ic{color:var(--cc-green);font-size:.95rem;line-height:1}
.hive-settings{margin:14px 20px 4px;background:var(--surface-0);border:1px solid var(--line-subtle);border-radius:10px;padding:14px 16px}
.hive-settings h4{margin:var(--sp-0) var(--sp-0) var(--sp-2);font-size:.78rem;font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--text-muted)}
.hive-settings p.hs-lead{margin:0 0 10px;font-size:var(--fs-base);color:var(--text);line-height:1.5}
.hs-tiers{display:flex;flex-wrap:wrap;gap:var(--sp-4)}
.hs-tier{flex:1 1 130px;min-width:120px;background:var(--surface-2);border:1px solid var(--line-strong);border-radius:8px;padding:9px 11px}
.hs-tier__name{font-size:.72rem;font-weight:600;text-transform:capitalize;color:var(--text);display:flex;align-items:center;gap:var(--sp-3)}
.hs-tier__lim{font-size:.74rem;color:var(--text-muted);margin-top:3px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.hs-tier.is-you{border-color:var(--cc-accent);box-shadow:0 0 0 2px color-mix(in srgb,var(--cc-accent) 18%%,transparent)}
.hs-tier__youtag{font-size:var(--fs-2xs);font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--cc-accent)}
/* Daily quota widget — a slim progress meter, calm. Used at end-of-queue AND on
   the Me card. Fill width is set inline from the REAL used/limit ratio. */
.quota{margin-top:var(--sp-5)}
.quota__head{display:flex;align-items:baseline;justify-content:space-between;gap:var(--sp-4);margin-bottom:var(--sp-3)}
.quota__lbl{font-size:.76rem;color:var(--text-muted)}
.quota__val{font-size:var(--fs-base);color:var(--text);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.quota__bar{height:7px;border-radius:var(--r-pill);background:var(--line-subtle);overflow:hidden}
.quota__fill{height:100%%;border-radius:var(--r-pill);background:linear-gradient(90deg,#1f6feb,#388bfd);transition:width .4s ease}
.quota__fill.near{background:linear-gradient(90deg,#d29922,#e3b341)}
.quota__fill.full{background:linear-gradient(90deg,#f85149,#ff7b72)}
.quota__sub{font-size:.7rem;color:var(--text-faint);margin-top:5px}
/* Me-card quota variant — sits inside a me-sec, so it inherits the card padding. */
.me-quota .quota__lbl{color:var(--text-muted)}
@media(prefers-reduced-motion:reduce){.quota__fill{transition:none!important}}
/* Sparklines (#persistent-history): tiny dependency-free inline-SVG trend charts
   fed by /api/contribute/metrics (7-day hourly history). Muted stroke to sit
   quietly in the dark theme; static — no animation, so nothing to gate behind
   prefers-reduced-motion. The SVG scales to its slot via width/height attrs. */
.spark{display:inline-block;vertical-align:middle;line-height:0}
.spark svg{display:block;overflow:visible}
.spark-inline{margin-left:var(--sp-4)}
/* Header-adjacent sparkline sits next to a panel title/count without shoving it. */
.ops-card-head .spark{margin-left:auto}
/* Leaderboard per-row sparkline: occupies its own narrow column, muted so the
   numerals stay the focus. */
.lb-spark{display:flex;align-items:center;justify-content:flex-end}
/* Hive-wide trend strip pinned above the standings. */
.lb-trend{display:flex;align-items:center;gap:10px;padding:var(--sp-4) var(--sp-7) var(--sp-5);color:var(--text-muted);font-size:.76rem;border-bottom:1px solid var(--line-subtle)}
.lb-trend .spark{margin-left:auto}
/* Battle Log + Hive of the Week (#8844): public, showpiece widgets next to the
   rankings. Data is hydrated from scrubbed public endpoints; rendering uses
   textContent-only DOM construction below. */
.lb-showcase-grid{display:grid;grid-template-columns:minmax(0,1fr) minmax(280px,.8fr);gap:var(--sp-6);margin-bottom:var(--sp-7)}
.battle-log-list{display:flex;flex-direction:column;padding:var(--sp-3) var(--sp-6) var(--sp-5)}
.battle-log-line{display:grid;grid-template-columns:minmax(120px,max-content) auto minmax(0,1fr) max-content;align-items:center;gap:var(--sp-4);border-bottom:1px solid var(--line-subtle);padding:var(--sp-3) var(--sp-4);font-size:var(--fs-base);border-radius:var(--r)}
.battle-log-line:last-child{border-bottom:none}
.battle-log-line.hive-row-alt{background:color-mix(in srgb,var(--text) 4%%,transparent)}
.battle-log-actor{font-weight:700;color:var(--text);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:220px}
.battle-log-icon{font-size:var(--fs-lg);filter:drop-shadow(0 0 6px color-mix(in srgb,var(--cc-amber) 35%%,transparent))}
.battle-log-target{color:var(--text-muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0}
.battle-log-target a{color:var(--cc-accent);text-decoration:none;font-weight:600}
.battle-log-target a:hover{text-decoration:underline}
.battle-log-time{font-size:var(--fs-xs);color:var(--text-faint);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;text-align:right;white-space:nowrap;min-width:5.5em}
.hotw-video{width:100%%;border-radius:var(--r-lg);border:1px solid var(--line-strong);background:var(--surface-terminal);display:block;margin-bottom:var(--sp-5)}
.hotw-body{padding:var(--sp-6)}
.hotw-project{font-size:var(--fs-lg);font-weight:800;color:var(--text);margin-bottom:var(--sp-2)}
.hotw-meta{font-size:var(--fs-sm);color:var(--text-muted);margin-bottom:var(--sp-5)}
.hotw-empty{border:1px dashed var(--line-strong);border-radius:var(--r-lg);padding:var(--sp-6);margin-bottom:var(--sp-5);color:var(--text-muted);font-size:var(--fs-sm);line-height:1.5;text-align:center}
.hotw-empty b{color:var(--text)}
.hotw-links{display:flex;flex-wrap:wrap;gap:8px}
.hotw-links a{font-size:var(--fs-sm);color:var(--cc-accent);text-decoration:none;border:1px solid var(--line-strong);border-radius:var(--r-pill);padding:var(--sp-2) var(--sp-5)}
.hotw-links a:hover{border-color:var(--cc-accent)}
@media(max-width:900px){.lb-showcase-grid{grid-template-columns:1fr}.battle-log-line{grid-template-columns:auto minmax(0,1fr) max-content}.battle-log-actor{max-width:none}.battle-log-target{grid-column:1/span 3;white-space:normal}}
/* "File an issue on this page" link (#2594) — a subtle footer affordance present
   on every tab. Quiet grey, matches the sober dashboard chrome; an outbound link. */
.cc-page-foot{padding:26px 48px 34px;border-top:1px solid var(--line-subtle);margin-top:28px;display:flex;justify-content:center}
.cc-report-link{display:inline-flex;align-items:center;gap:7px;color:var(--text-muted);font-size:.8rem;text-decoration:none;border:1px solid var(--line-strong);border-radius:8px;padding:7px 14px;transition:color .15s,border-color .15s,background .15s}
.cc-report-link:hover{color:var(--text);border-color:#484f58;background:var(--surface-2)}
.cc-report-link .cc-report-ic{font-size:.9rem;line-height:1}
/* The travelling token that flies from the queue to a clanker on task_assign */
.cc-token{position:fixed;z-index:1200;pointer-events:none;background:var(--cc-accent);color:var(--surface-0);font-size:.72rem;font-weight:600;padding:var(--sp-3) var(--sp-5);border-radius:var(--r-pill);box-shadow:0 6px 20px rgba(31,111,235,.5);white-space:nowrap;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;transition:transform .9s cubic-bezier(.5,0,.2,1),opacity .9s ease;will-change:transform,opacity}
/* Dev-log — a running chat log of the development */
.cc-log{max-height:360px;overflow-y:auto;padding:var(--sp-2) var(--sp-0)}
.cc-log-line{display:flex;align-items:flex-start;gap:10px;padding:var(--sp-4) var(--sp-7);font-size:.83rem;border-bottom:1px solid var(--line-subtle);animation:cc-logline .45s ease}
@keyframes cc-logline{from{opacity:0;transform:translateY(6px)}to{opacity:1;transform:none}}
.cc-log-line:last-child{border-bottom:none}
.cc-log-ic{flex-shrink:0}
.cc-log-body{flex:1;min-width:0;color:var(--text);line-height:1.45}
.cc-log-body b{color:var(--text)}
.cc-log-body .who{color:var(--cc-accent);font-weight:600}
.cc-log-body .ref{color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.78rem}
.cc-log-body a.ref.cc-issue-link{color:var(--cc-accent)}
.cc-log-body a.ref.cc-issue-link:hover,.cc-log-body a.ref.cc-issue-link:focus-visible{color:var(--cc-accent)}
.cc-log-body .cc-log-pr{display:block;color:var(--cc-green);font-weight:600}
.cc-log-body .cc-log-dur{display:block}
.cc-log-body .ref.cc-log-err{color:var(--cc-red)}
.cc-log-body .cc-loadout-model:not(:has(*)){display:inline-block;max-width:100%%;overflow-wrap:anywhere}
.cc-log-none{color:var(--acmm-level-5)}
.cc-log-pushed{color:var(--cc-green);font-weight:600}
.cc-log-refused{color:var(--cc-red)}
.cc-log-why>summary{cursor:pointer;list-style:none}
.cc-log-why>summary::-webkit-details-marker{display:none}
.cc-log-why-more,.cc-log-why-less{color:var(--cc-accent);text-decoration:underline;text-underline-offset:2px}
.cc-log-why[open] .cc-log-why-short,.cc-log-why[open] .cc-log-why-more,.cc-log-why:not([open]) .cc-log-why-less{display:none}
.cc-log-why-full{overflow-wrap:anywhere}
.cc-log-body .cc-log-pr a.ref.cc-issue-link,.cc-log-body .cc-log-pr a.ref.cc-issue-link:hover,.cc-log-body .cc-log-pr a.ref.cc-issue-link:focus-visible{color:var(--cc-green)}
.cc-log-time{flex-shrink:0;color:var(--text-faint);font-size:.72rem;white-space:nowrap;padding-top:1px}
/* Achievement pops — tasteful badge toast, top-right, debounced */
.cc-ach-wrap{position:fixed;top:16px;right:16px;z-index:1150;display:flex;flex-direction:column;gap:var(--sp-4);pointer-events:none}
.cc-ach{display:flex;align-items:center;gap:10px;background:linear-gradient(135deg,var(--surface-2),#1c2333);border:1px solid rgba(210,153,34,.4);border-radius:10px;padding:10px 14px;box-shadow:0 8px 28px rgba(1,4,9,.55);animation:cc-ach-in .4s ease;max-width:300px}
@keyframes cc-ach-in{from{opacity:0;transform:translateX(24px)}to{opacity:1;transform:none}}
.cc-ach.cc-ach-out{animation:cc-ach-out .4s ease forwards}
@keyframes cc-ach-out{to{opacity:0;transform:translateX(24px)}}
.cc-ach-ic{font-size:1.3rem;flex-shrink:0}
.cc-ach-txt{min-width:0}
.cc-ach-h{font-size:.7rem;font-weight:700;letter-spacing:.05em;text-transform:uppercase;color:var(--cc-amber)}
.cc-ach-s{font-size:var(--fs-base);color:var(--text);margin-top:1px}
/* ── Operations two-region shell: MAIN area + full-height DEV-LOG RAIL ──────────
   The main area flexes to fill remaining width; the rail is a fixed-width panel
   pinned to the tab's height. When the rail collapses it shrinks to a thin strip
   and the main area reflows to reclaim the freed width. The width change is driven
   by the rail's own flex-basis so main widening is automatic (no JS resize). */
.ops-shell{display:flex;gap:var(--sp-7);margin-top:var(--sp-8);align-items:stretch}
.ops-main{flex:1 1 auto;min-width:0}
.ops-main .ops-grid{margin-top:var(--sp-0)}
/* The rail: a self-contained chat/notifications panel that runs the tab's height.
   It sticks so the feed stays in view while the (taller) main area scrolls. */
.ops-rail{flex:0 0 min(var(--ops-rail-w,clamp(340px,34vw,420px)),50vw);position:sticky;top:0;align-self:flex-start;max-height:calc(100vh - 80px);
  background:var(--surface-2);border:1px solid var(--line-strong);border-radius:var(--r-lg);overflow:hidden;
  display:flex;flex-direction:column;transition:flex-basis .28s ease}
.ops-rail-inner{display:flex;flex-direction:column;min-height:0;flex:1 1 auto;opacity:1;transition:opacity .2s ease}
.ops-rail-head{padding:var(--sp-6) var(--sp-7);border-bottom:1px solid var(--line-strong);display:flex;align-items:center;gap:10px;flex-shrink:0}
.ops-rail-head h3{font-size:.95rem;color:var(--text);margin:var(--sp-0)}
.ops-rail .ops-grip.ops-rail-grip{display:none}
.ops-rail.ops-drag-source{opacity:.45}
.ops-rail .cc-log{flex:1 1 auto;max-height:none;min-height:0}
/* The collapse toggle sits on the rail's leading edge (a slim handle). */
.ops-rail-toggle{display:flex;align-items:center;gap:var(--sp-3);width:100%%;background:var(--surface-0);border:none;
  border-bottom:1px solid var(--line-strong);color:var(--text-muted);font-family:inherit;font-size:.74rem;font-weight:600;
  letter-spacing:.03em;text-transform:uppercase;padding:9px 14px;cursor:pointer;flex-shrink:0}
.ops-rail-toggle:hover{color:var(--text);background:var(--surface-2)}
.ops-rail-chevron{display:inline-block;font-size:1rem;line-height:1;transition:transform .28s ease}
/* Collapsed: rail narrows to a strip; the toggle label + inner feed hide; the
   chevron flips to point "open" (right) as a "show log" affordance. */
.ops-rail.collapsed{flex-basis:44px}
/* Drag handle on the rail's left edge; wide screens only, hidden while collapsed. */
.ops-rail-resize{position:absolute;left:0;top:0;bottom:0;width:10px;z-index:2;cursor:col-resize;touch-action:none}
.ops-rail-resize::before{content:"";position:absolute;left:3px;top:50%%;width:3px;height:44px;margin-top:-22px;border-radius:var(--r-sm);background:var(--text-faint)}
.ops-rail-resize:hover::before,.ops-rail-resize:focus-visible::before,.ops-rail.resizing .ops-rail-resize::before{top:0;height:100%%;margin-top:0;background:var(--cc-accent)}
.ops-rail-resize:focus{outline:none}
.ops-rail.resizing{transition:none;user-select:none}
.ops-rail.collapsed .ops-rail-resize{display:none}
.ops-rail.collapsed .ops-rail-inner{opacity:0;pointer-events:none;height:0;overflow:hidden}
.ops-rail.collapsed .ops-rail-toggle-label{display:none}
.ops-rail.collapsed .ops-rail-toggle{justify-content:center;padding:9px 0}
.ops-rail.collapsed .ops-rail-chevron{transform:rotate(180deg)}
/* Narrow viewports: stack the rail BELOW the main area (full width) so the page
   never scrolls horizontally. Collapse still works; it just hides the feed body. */
@media(max-width:900px){
  .ops-shell{flex-direction:column}
  .ops-rail{flex-basis:auto;width:100%%;position:static;max-height:none}
  .ops-rail .cc-log{max-height:360px}
  .ops-rail.collapsed{flex-basis:auto}
  .ops-rail .ops-grip.ops-rail-grip{display:inline-flex}
  .ops-region>.ops-rail{margin:var(--sp-7) 0}
  .ops-rail.ops-card-ghost{position:fixed}
  .ops-rail-resize{display:none}
}
@media(prefers-reduced-motion:reduce){
  .clanker-row.cc-enter,.clanker-row.cc-leave,.clanker-row.cc-landing,.cc-q-item,.cc-q-item.cc-q-enter,.cc-q-item.cc-leaving,.cc-q-item.cc-q-flip,.cc-log-line,.cc-ach,.cc-token{animation:none!important;transition:none!important}
  .ops-rail,.ops-rail-inner,.ops-rail-chevron,.ops-card-ghost{transition:none!important}
}
/* #2548 Branded client entry points — a find-by-SIGHT tile grid above the CLI
   selector. Each tile carries an inline SVG/glyph emblem so a contributor spots
   their tool visually; clicking a tile just drives the existing #cli-select so
   nothing about the copy-block logic changes. CSP-safe (inline assets only),
   theme-consistent with the dark palette, reduced-motion safe. */
.client-tiles{display:grid;grid-template-columns:repeat(auto-fill,minmax(132px,1fr));gap:var(--sp-4);margin:var(--sp-2) var(--sp-0) var(--sp-7)}
.client-tile{display:flex;align-items:flex-start;gap:9px;background:var(--surface-2);border:1px solid var(--line-strong);border-radius:10px;padding:9px 11px;cursor:pointer;text-align:left;font-family:inherit;color:var(--text);font-size:var(--fs-base);transition:border-color .15s,background .15s,transform .1s}
.client-tile:hover{border-color:var(--cc-accent);background:#1b2230}
.client-tile:active{transform:translateY(1px)}
.client-tile:focus-visible{outline:2px solid var(--cc-accent);outline-offset:2px}
.client-tile.sel{border-color:var(--cc-accent);background:rgba(88,166,255,.10);box-shadow:inset 0 0 0 1px rgba(88,166,255,.35)}
.client-tile .ct-emblem{width:24px;height:24px;flex:0 0 24px;display:flex;align-items:center;justify-content:center;border-radius:var(--r);background:var(--surface-0);overflow:hidden}
.client-tile .ct-emblem svg{width:18px;height:18px;display:block}
.client-tile .ct-name{font-weight:600;line-height:1.15;min-width:0}
.client-tile .ct-name small{display:block;font-weight:400;color:var(--text-muted);font-size:.7rem}
/* min-width:0 keeps the name ellipsising rather than overflowing the tile. */
.client-tile .ct-body{display:flex;flex-direction:column;align-items:flex-start;gap:3px;min-width:0}
/* "Open in <tool>" onboarding affordance — deliberately understated and clearly a
   SETUP helper, never a "contributing" surface. Only rendered for a client with a
   real, vendor-documented deep-link scheme. */
.openin-row{display:none;align-items:flex-start;gap:10px;background:var(--surface-0);border:1px solid var(--line-strong);border-left:3px solid #d29922;border-radius:8px;padding:11px 14px;margin:var(--sp-0) var(--sp-0) var(--sp-6)}
.openin-row.show{display:flex}
.openin-row .oi-body{min-width:0;font-size:.8rem;color:var(--text-muted);line-height:1.4}
.openin-row .oi-body strong{color:var(--text)}
.openin-link{flex:0 0 auto;display:inline-flex;align-items:center;gap:var(--sp-3);background:var(--surface-2);border:1px solid var(--line-strong);border-radius:var(--r);color:var(--cc-accent);text-decoration:none;font-size:.8rem;padding:var(--sp-3) var(--sp-5);font-family:inherit;cursor:pointer}
.openin-link:hover{border-color:var(--cc-accent)}
.openin-link svg{width:14px;height:14px}
.oi-note{color:var(--cc-amber);font-weight:600}
/* Customizable, copy-pasteable per-client PROMPT (kept in an editable block the
   contributor can read/tweak, NOT compressed into a URL). Additive to the shell
   command copy block above it. */
.prompt-block{margin:18px 0 8px;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;padding:14px 16px 16px;position:relative}
.prompt-block h4{margin:var(--sp-0) var(--sp-0) var(--sp-3);font-size:var(--fs-base);color:var(--text);font-weight:600}
.prompt-block p.pb-sub{margin:0 0 10px;color:var(--text-muted);font-size:.76rem;line-height:1.4}
.prompt-block textarea{width:100%%;min-height:118px;resize:vertical;background:var(--surface-1);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:10px 12px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.8rem;line-height:1.5}
.prompt-block textarea:focus{outline:none;border-color:var(--cc-accent)}
.announcement-banner{display:none;margin:var(--sp-0) var(--sp-0) var(--sp-6);border:1px solid var(--line-strong);border-left:4px solid #58a6ff;border-radius:10px;background:var(--surface-2);color:var(--text);padding:var(--sp-5) 42px 12px 14px;position:relative;line-height:1.45;font-size:.9rem}
.announcement-banner.warning{border-left-color:var(--cc-amber);background:rgba(210,153,34,.12)}
.announcement-banner .ann-level{font-weight:700;text-transform:uppercase;font-size:var(--fs-xs);letter-spacing:.08em;color:var(--text-muted);margin-right:var(--sp-4)}
.announcement-banner button{position:absolute;right:10px;top:8px;background:transparent;border:0;color:var(--text-muted);font-size:1.2rem;cursor:pointer}
.announcement-reverse{display:none;margin:12px 0 10px;padding:10px 12px;background:var(--text);color:var(--surface-0);border-radius:var(--r);font-weight:700;line-height:1.4}
.announcement-reverse.warning{background:var(--cc-amber);color:#0d1117}
.help-links{display:none;margin:var(--sp-5) var(--sp-0) var(--sp-6);background:var(--surface-2);border:1px solid var(--line-strong);border-radius:10px;padding:var(--sp-5) 14px;color:var(--text);font-size:.84rem;line-height:1.45}
.help-links h4{margin:var(--sp-0) var(--sp-0) var(--sp-4);color:var(--text);font-size:.86rem}
.help-links .links{display:flex;flex-wrap:wrap;gap:var(--sp-4)}
.help-links a{display:inline-flex;align-items:center;gap:5px;color:var(--cc-accent);text-decoration:none;border:1px solid var(--line-strong);border-radius:var(--r-pill);padding:4px 10px;background:var(--surface-0)}
.help-links a:hover{border-color:var(--cc-accent);text-decoration:none}
.pb-copy,.cc-copy-overlay{position:absolute;top:var(--sp-5);right:var(--sp-5)}
@media(prefers-reduced-motion:reduce){
  .client-tile{transition:none!important}
}
/* Trusted invite banner (issue #2598) — shown on onboarding when arriving via an
   attributed invite link. Subtle, informational; makes clear the invitee joins
   as a newcomer. */
.invite-banner{margin:var(--sp-0) var(--sp-0) var(--sp-7);padding:11px 15px;border:1px solid #388bfd55;border-radius:8px;background:#1c2f4a55;color:var(--text);font-size:.85rem;line-height:1.45}
.invite-banner b{color:var(--text)}
.invite-banner .invite-tier{color:var(--text-muted)}
/* Trusted "Invite someone" action inside the Me card (issue #2598). */
.me-invite{margin-top:var(--sp-5);padding-top:var(--sp-5);border-top:1px solid #ffffff14}
.me-invite__btn{white-space:nowrap}
.me-invite__row{display:none;margin-top:10px;gap:var(--sp-4);align-items:center;flex-wrap:wrap}
.me-invite__row.open{display:flex}
.me-invite__link{flex:1 1 220px;min-width:0;background:var(--surface-1);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:7px 10px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.76rem}
.me-invite__copy{background:#238636;color:var(--surface-0);border:none;border-radius:var(--r);padding:7px 12px;font-size:.78rem;font-family:inherit;cursor:pointer}
.me-invite__hint{width:100%%;margin-top:var(--sp-3);color:var(--text-muted);font-size:.74rem;line-height:1.4}
/* ── Triage ladder (#2612 part b) — a lifecycle view over contribute issues.
   Themed entirely with the (d) tokens so it flips light/dark with the rest of the
   page. The ladder is a row of level chips (count per rung); below it, per-level
   groups list the issues with an optional PR badge (part c). Sober SRE register:
   muted neutrals, the level accent only on the chip dot + count. */
.cc-triage-ladder{display:flex;flex-wrap:wrap;gap:var(--sp-4);padding:14px 20px;border-bottom:1px solid var(--line-subtle)}
.cc-triage-chip{display:inline-flex;align-items:center;gap:7px;padding:5px 12px;border-radius:var(--r-pill);font-size:.76rem;font-weight:600;color:var(--text);background:var(--surface-0);border:1px solid var(--line-strong)}
.cc-triage-chip .cc-tl-dot{width:8px;height:8px;border-radius:50%%;flex:none;background:var(--text-muted)}
.cc-triage-chip .cc-tl-n{font-variant-numeric:tabular-nums;color:var(--text);font-weight:700}
.cc-triage-chip .cc-tl-lbl{color:var(--text-muted);font-weight:600}
/* Per-level accent on the dot only — meaning without shouting. */
.cc-triage-chip.lv-triaging .cc-tl-dot{background:var(--text-muted)}
.cc-triage-chip.lv-ready .cc-tl-dot{background:var(--cc-accent)}
.cc-triage-chip.lv-implementing .cc-tl-dot{background:var(--cc-accent-fg)}
.cc-triage-chip.lv-reviewing .cc-tl-dot{background:var(--cc-amber)}
.cc-triage-chip.lv-rework .cc-tl-dot{background:var(--cc-red)}
.cc-triage-chip.lv-closed .cc-tl-dot{background:var(--cc-green)}
.cc-triage-groups{max-height:520px;overflow-y:auto}
.cc-tg{border-bottom:1px solid var(--line-subtle)}
.cc-tg:last-child{border-bottom:none}
.cc-tg-head{display:flex;align-items:center;gap:var(--sp-4);padding:10px 20px;font-size:.74rem;font-weight:700;letter-spacing:.03em;text-transform:uppercase;color:var(--text-muted);position:sticky;top:0;background:var(--surface-2);z-index:1}
.cc-tg-head .cc-tg-dot{width:8px;height:8px;border-radius:50%%;flex:none;background:var(--text-muted)}
.cc-tg.lv-ready .cc-tg-dot{background:var(--cc-accent)}
.cc-tg.lv-implementing .cc-tg-dot{background:var(--cc-accent-fg)}
.cc-tg.lv-reviewing .cc-tg-dot{background:var(--cc-amber)}
.cc-tg.lv-rework .cc-tg-dot{background:var(--cc-red)}
.cc-tg.lv-closed .cc-tg-dot{background:var(--cc-green)}
/* Rework queue (#23601): same group/row shapes as the lifecycle card; a facts
   line under the title, and the same reason pill on the right. */
.cc-tg.lv-rw-operator .cc-tg-dot{background:var(--cc-red)}
.cc-tg.lv-rw-waiting .cc-tg-dot{background:var(--cc-amber)}
.cc-tg.lv-rw-reworking .cc-tg-dot{background:var(--cc-accent-fg)}
.cc-tg.lv-rw-hive .cc-tg-dot{background:var(--cc-accent)}
.cc-rw-meta{display:flex;flex-wrap:wrap;gap:var(--sp-2) var(--sp-5);margin-top:var(--sp-2);font-size:var(--fs-xs);color:var(--text-muted)}
.cc-rw-meta b{color:var(--text);font-weight:600}
.cc-rw-none{color:var(--text-faint);font-style:italic}
.cc-rw-due{color:var(--cc-red);font-weight:600}
.cc-rw-blocked{color:var(--cc-amber);font-weight:600}
.cc-rw-act{align-self:center;flex-shrink:0}
.cc-tg-count{margin-left:auto;color:var(--text-faint);font-weight:600;font-variant-numeric:tabular-nums}
.cc-tg-item{display:flex;align-items:flex-start;gap:10px;padding:10px 20px;border-top:1px solid var(--line-subtle)}
.cc-tg-body{flex:1;min-width:0}
.cc-tg-repo{font-size:.72rem;color:var(--text-muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace}
.cc-tg-title{font-size:.86rem;color:var(--text);margin:var(--sp-1) var(--sp-0) var(--sp-0);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.cc-tg-empty{padding:var(--sp-4) var(--sp-7) var(--sp-5);font-size:.76rem;color:var(--text-faint)}
/* Held back reason tag: why the queue is not offering this issue. Neutral pill,
   same shape as the PR badge; the full reason is its hover title. */
.cc-tg-why{flex-shrink:0;display:inline-block;max-width:45%%;overflow:hidden;text-overflow:ellipsis;align-self:center;font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);color:var(--text-muted);background:var(--surface-0);border:1px solid var(--line-strong);white-space:nowrap;cursor:help}
/* PR→issue badge (#2612 part c) — a small link chip on a queue/triage row telling
   whether a fixing PR is open or merged. Reuses the status-pill palette so its
   meaning matches the rest of the page (open = review-amber, merged = done-green). */
.cc-pr-badge{flex-shrink:0;display:inline-flex;align-items:center;gap:var(--sp-2);align-self:center;font-size:var(--fs-xs);font-weight:600;padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);text-decoration:none;border:1px solid transparent;white-space:nowrap}
.cc-pr-badge.pr-open{background:color-mix(in srgb,var(--cc-amber) var(--component-tint),transparent);color:var(--cc-amber);border-color:color-mix(in srgb,var(--cc-amber) var(--component-border),transparent)}
.cc-pr-badge.pr-merged{background:color-mix(in srgb,var(--cc-green) var(--component-tint),transparent);color:var(--cc-green);border-color:color-mix(in srgb,var(--cc-green) var(--component-border),transparent)}
.cc-pr-badge:hover{filter:brightness(1.1);text-decoration:underline}
/* Inline PR badge riding on a ready-queue row (smaller, sits after the title). */
.cc-q-body .cc-pr-badge{margin-top:var(--sp-2)}
/* ── (#2612 part d) Light-mode fixups for the handful of DARK one-off surfaces
   that are not part of the tokenized neutral ramp (small gradient washes and a
   couple of hover fills baked as literal dark hex). On a light appearance those
   would read as near-black patches, so re-point them at the light tokens. Also a
   gentle contrast lift on the muted status-pill fills, whose ~12%% dark-tuned
   rgba washes go faint on white — a gentle solid tint keeps them legible without
   changing their hue/meaning. Applies under BOTH light signals. */
@media(prefers-color-scheme:light){:root:not([data-theme="dark"]) .ops-card.card-accent>.ops-card-head{background:linear-gradient(180deg,var(--line-subtle) 0%%,var(--surface-2) 100%%)}
:root:not([data-theme="dark"]) .cc-ach{background:var(--surface-2)}
:root:not([data-theme="dark"]) .client-tile:hover{background:var(--line-subtle)}
:root:not([data-theme="dark"]) .invite-banner{background:#ddf4ff;border-color:#b6e3ff}
:root:not([data-theme="dark"]) .cc-report-link:hover{border-color:var(--text-muted)}
:root:not([data-theme="dark"]) .pill-progress{background:color-mix(in srgb,var(--cc-accent) 10%%,transparent);color:var(--cc-accent-fg);border-color:color-mix(in srgb,var(--cc-accent-fg) 30%%,transparent)}
:root:not([data-theme="dark"]) .pill-review,:root:not([data-theme="dark"]) .clanker-status.reviewing{background:rgba(154,103,0,.12);color:var(--cc-amber);border-color:rgba(154,103,0,.30)}
:root:not([data-theme="dark"]) .pill-passed{background:rgba(26,127,55,.12);color:var(--cc-green);border-color:rgba(26,127,55,.30)}
:root:not([data-theme="dark"]) .pill-blocked{background:rgba(207,34,46,.10);color:var(--cc-red);border-color:rgba(207,34,46,.30)}
:root:not([data-theme="dark"]) .cc-live{background:rgba(26,127,55,.08);border-color:rgba(26,127,55,.30);color:#116329}
:root:not([data-theme="dark"]) .cc-live.stale{background:rgba(154,103,0,.08);border-color:rgba(154,103,0,.30);color:#7d4e00}
}
:root[data-theme="light"] .ops-card.card-accent>.ops-card-head{background:linear-gradient(180deg,var(--line-subtle) 0%%,var(--surface-2) 100%%)}
:root[data-theme="light"] .cc-ach{background:var(--surface-2)}
:root[data-theme="light"] .client-tile:hover{background:var(--line-subtle)}
:root[data-theme="light"] .invite-banner{background:#ddf4ff;border-color:#b6e3ff}
:root[data-theme="light"] .cc-report-link:hover{border-color:var(--text-muted)}
:root[data-theme="light"] .pill-progress{background:color-mix(in srgb,var(--cc-accent) 10%%,transparent);color:var(--cc-accent-fg);border-color:color-mix(in srgb,var(--cc-accent-fg) 30%%,transparent)}
:root[data-theme="light"] .pill-review,:root[data-theme="light"] .clanker-status.reviewing{background:rgba(154,103,0,.12);color:var(--cc-amber);border-color:rgba(154,103,0,.30)}
:root[data-theme="light"] .pill-passed{background:rgba(26,127,55,.12);color:var(--cc-green);border-color:rgba(26,127,55,.30)}
:root[data-theme="light"] .pill-blocked{background:rgba(207,34,46,.10);color:var(--cc-red);border-color:rgba(207,34,46,.30)}
:root[data-theme="light"] .cc-live{background:rgba(26,127,55,.08);border-color:rgba(26,127,55,.30);color:#116329}
:root[data-theme="light"] .cc-live.stale{background:rgba(154,103,0,.08);border-color:rgba(154,103,0,.30);color:#7d4e00}
/* ── (#2612 part d) Conservative de-crowd: small uniform breathing room on the
   densest grids (the onboarding stat row and the Operations cards). No card
   removed, no structural/layout change — just a touch more gap/padding so the
   packed panels read less cramped, identically in both themes. */
.stat-row{gap:var(--sp-5)}
.stat{padding:16px 10px}
.ops-grid{gap:var(--sp-8)}
.ops-card-head{padding:18px 20px}
.lb-custom-style-note{margin:var(--sp-0) var(--sp-0) var(--sp-6);padding:10px 12px;border:var(--line-width) solid color-mix(in srgb,var(--status-info) var(--component-border),transparent);border-radius:8px;background:color-mix(in srgb,var(--status-info) var(--component-tint-soft),transparent);color:var(--text);font-size:.86rem}
.lb-custom-style-note code{color:var(--cc-accent)}
.lb-custom-style-note--warn{border-color:color-mix(in srgb,var(--cc-amber) var(--component-border),transparent);background:color-mix(in srgb,var(--cc-amber) var(--component-tint),transparent)}
.lb-custom-style-note button{margin-left:var(--sp-4);background:transparent;border:1px solid var(--line-strong);border-radius:var(--r);color:var(--text);padding:var(--sp-1) var(--sp-4);cursor:pointer}
/* ── #4549 Theme control ─────────────────────────────────────────────────────
   The light ramp above has existed since #2612 but was reachable only if the
   visitor's OS already asked for it — there was no in-page selector and no
   stored preference, so a visitor on a dark-set device could not get light and
   a visitor on a light-set device could not pin dark. This is that selector.
   It writes :root[data-theme], the hook the ramp already keys on, so no palette
   work rides along.
   auto is the ABSENCE of the attribute, not a resolved value: a visitor who
   never touches the control keeps exactly today's behaviour, and one who
   returns to auto starts following their OS again live, including a change
   made while the page is open.
   The bar is now .page-chrome (tabs + control); .page-tabs keeps its class,
   role=tablist and its own children unchanged, and hands the surface/border it
   used to paint up to the wrapper so the two sit in one continuous bar. The
   control deliberately does NOT go inside the tablist — a non-tab child of a
   role=tablist is announced as a stray tab. */
.page-chrome{display:flex;align-items:stretch;background:var(--surface-2);border-bottom:1px solid var(--line-strong)}
.page-chrome>.page-tabs{flex:1 1 auto;min-width:0;background:none;border-bottom:none}
.theme-toggle{flex:0 0 auto;align-self:center;margin:var(--sp-0) var(--sp-9) var(--sp-0) var(--sp-5);line-height:1}
.theme-toggle__glyph{font-size:var(--fs-md);line-height:1}
/* The swap must not animate. The sheet puts transitions on tiles, buttons, the
   ops rail and the quota bar; letting every one of them run at once turns a
   theme change into a half-second wobble across the whole page. ccApplyTheme
   sets this for one frame around the attribute write. Independent of the
   prefers-reduced-motion blocks: this suppresses a transition nobody asked for
   on ANY setting, rather than honouring a stated preference. */
:root.cc-theme-switching *,:root.cc-theme-switching *::before,:root.cc-theme-switching *::after{transition:none!important;animation:none!important}
/* Rankings reflow (#20604, #20697). The ten desktop tracks are ~710px of
   fixed widths plus gaps and padding, so below 1100px the name column would
   starve and the row would push the card sideways. Instead the cells reflow
   onto four lines: rank + contributor, then tier + the three counts, then the
   sparkline + abandoned count, then MTTR + rework. Placement is by child
   position because .lb-head and the body rows emit the same ten children in
   the same order, so the header keeps sitting over the column it labels. The
   stat tracks stay fixed rem widths for exactly that reason: auto would size
   per row and the header would drift out of alignment with the numbers.
   Scoped to #leaderboard-list: the Team leagues rows share .lb-row with only
   four children and keep their own layout until the phone block below. */
@media(max-width:1100px){
  #leaderboard-list .lb-row{grid-template-columns:2.1rem minmax(0,1fr) 3.2rem 3.2rem 3.4rem;column-gap:var(--sp-3);row-gap:var(--sp-2)}
  #leaderboard-list .lb-row>:nth-child(1){grid-column:1;grid-row:1}
  #leaderboard-list .lb-row>:nth-child(2){grid-column:2/-1;grid-row:1}
  #leaderboard-list .lb-row>:nth-child(3){grid-column:1/3;grid-row:2}
  #leaderboard-list .lb-row>:nth-child(4){grid-column:3;grid-row:2}
  #leaderboard-list .lb-row>:nth-child(5){grid-column:4;grid-row:2}
  #leaderboard-list .lb-row>:nth-child(6){grid-column:5;grid-row:2}
  #leaderboard-list .lb-row>:nth-child(7){grid-column:1/3;grid-row:3;text-align:left}
  #leaderboard-list .lb-row>:nth-child(8){grid-column:3/-1;grid-row:3}
  #leaderboard-list .lb-row>:nth-child(9){grid-column:1/3;grid-row:4;text-align:left}
  #leaderboard-list .lb-row>:nth-child(10){grid-column:3/-1;grid-row:4}
  /* The uppercase, letter-spaced header labels are the widest thing in the
     stat tracks; drop them a notch so "Findings" fits 3.4rem. */
  #leaderboard-list .lb-head .lb-stat,#leaderboard-list .lb-head .lb-rank{font-size:var(--fs-2xs)}
  #leaderboard-list .lb-spark{justify-content:flex-start}
  /* The MTTR cell spans only the rank and name tracks: let "low sample" wrap
     under the value instead of running into the next cell on a 320px phone. */
  #leaderboard-list .lb-clanker{white-space:normal}
  #leaderboard-list .lb-low-sample{display:inline-block;margin-left:var(--sp-2)}
}
/* ── #4537 Phone portrait (~390 CSS px). The page had breakpoints at 900/860/768/
   560/520 and then nothing, so an iPhone in portrait fell off the right edge.
   Four compounding causes, fixed here plus two structural ones above
   (.clanker-row track sizing, .clanker-act-as shrinkability):

   1. .page-tabs could neither wrap nor scroll. Five tabs at 14px 20px come to
      roughly 600px, plus 96px of gutters — about 700px against 390px — so the
      bar overflowed the document and "Management" onward were unreachable.
   2. .ops / .main set only overflow-y:auto, which makes the computed
      overflow-x auto as well. That turns the panel into a scroll container
      clipping at its padding box, i.e. flush with the screen edge, which is why
      the cut looked like the display rather than a card border. Naming the
      horizontal axis makes that deliberate instead of inherited.
   3. padding:40px 48px at every width spends a quarter of the screen on
      gutters, leaving ~294px of content column.
   4. .lb-row's seven tracks were ~470px of fixed widths before gaps or padding
      (ten tracks and ~710px since #20604; the Rankings reflow above handles them).

   Kept as one block at the end of the sheet so the phone overrides win on
   source order without inflating specificity. It stays ahead of the %%s custom
   CSS slot below, so an operator's own stylesheet still has the last word. */
@media(max-width:600px){
  /* Wrap rather than scroll: a horizontal scroller with no visible scrollbar
     hides the trailing tabs just as effectively as the overflow did. Wrapping
     puts all five on screen and tappable. */
  .page-tabs{flex-wrap:wrap;padding:var(--sp-0) var(--sp-6)}
  .page-chrome{flex-wrap:wrap}
  .theme-toggle{margin:0 16px 6px auto}
  .page-tab{flex:0 0 auto;padding:var(--sp-5) var(--sp-5);font-size:.88rem}

  /* Gutters back to something a phone can spare, and the horizontal axis stated
     outright. The overflow sources are fixed above, so hidden is a backstop
     against a stray wide child, not the thing holding the layout together. */
  .main,.ops{padding:28px 16px;overflow-x:hidden}

  /* The army roster is a nowrap flex row of four labels; let it wrap. */
  .cc-army{flex-wrap:wrap;gap:6px 14px}

  /* Slightly tighter card-internal gutters on the densest rows. */
  .clanker-row,.lb-row,.cc-q-item,.cc-tg-item,.cc-tg-head{padding-left:14px;padding-right:14px}

  /* Leaderboard rows outside the Rankings (the four-child Team leagues rows)
     reflow onto lines by child position here, as before #20604; the Rankings
     use the scoped four-line reflow above, which also covers 600-1100px. */
  .lb-row{grid-template-columns:2.1rem minmax(0,1fr) 3.2rem 3.2rem 3.4rem;column-gap:var(--sp-3);row-gap:var(--sp-2)}
  .lb-row>:nth-child(1){grid-column:1;grid-row:1}
  .lb-row>:nth-child(2){grid-column:2/-1;grid-row:1}
  .lb-row>:nth-child(3){grid-column:1/3;grid-row:2}
  .lb-row>:nth-child(4){grid-column:3;grid-row:2}
  /* The uppercase, letter-spaced header labels are the widest thing in the stat
     tracks; drop them a notch so "Findings" fits 3.4rem. */
  .lb-head .lb-stat,.lb-head .lb-rank{font-size:var(--fs-2xs)}
  .lb-spark{justify-content:flex-start}
  .lb-trend{padding-left:14px;padding-right:14px}
}
</style>%s%s</head><body>
<div class="page-chrome">
<div class="page-tabs" role="tablist">
<button class="page-tab active" role="tab" id="ptab-onboarding" aria-selected="true" data-panel="tab-onboarding">Onboarding</button>
<button class="page-tab" role="tab" id="ptab-ops" aria-selected="false" data-panel="tab-ops">Operations</button>
<button class="page-tab" role="tab" id="ptab-manage" aria-selected="false" data-panel="tab-manage">Management</button>
<button class="page-tab" role="tab" id="ptab-leaderboard" aria-selected="false" data-panel="tab-leaderboard">Leaderboard</button>
<button class="page-tab" role="tab" id="ptab-profile" aria-selected="false" data-panel="tab-profile">Profile</button>
</div>
<button type="button" class="hv-btn btn-secondary btn-sm ops-layout-reset" id="ops-layout-reset" title="Reset Operations card layout">Reset layout</button>
<button type="button" class="theme-toggle" id="cc-theme-toggle" data-action="cycle-theme" data-theme-mode="auto" title="Theme: Auto &mdash; follows your system appearance" aria-label="Theme: Auto (follows your system appearance). Activate for Light."><span class="theme-toggle__glyph" aria-hidden="true">&#9680;</span><span class="theme-toggle__text">Auto</span></button>
</div>
<div class="tab-panel active" id="tab-onboarding" role="tabpanel" aria-labelledby="ptab-onboarding">
<div class="page">
<div class="main">
<h1>🐝 Contribute to %s</h1>
<div id="invite-banner" class="invite-banner" hidden role="status"></div>
<p class="subtitle">Donate your CLI + API tokens to help this project's AI agent swarm.</p>
<p class="subtitle" style="font-size:.95rem;margin-top:-24px;margin-bottom:var(--sp-4)">Powered by <strong style="color:var(--text)">ClankeR</strong>, the contributor relay &mdash; it hands tasks from this hive's backlog to the agent running on your machine. Your compute, their backlog. Bring your own inference &mdash; how you want to contribute is up to you.</p>
<p class="subtitle-discord">Questions? <a class="discord-link" href="https://hivecommons.dev/discord" target="_blank" rel="noopener">Join our Discord</a> and we'll help you get to your first PR. Or <a class="discord-link" href="https://www.twitch.tv/hivecommons" target="_blank" rel="noopener">watch the hive live on Twitch</a>.</p>
<div class="stat-row">
<div class="stat"><div class="stat-num" style="color:var(--cc-accent)">%d</div><div class="stat-label">Total</div></div>
%s
</div>
{{ACCEPTED_MODELS_ONBOARDING}}{{FORAGER_LAUNCH_SECTION}}
<div class="steps">
<h3>{{ONBOARDING_STEPS_HEADING}}</h3>
<!-- #2548 Branded client entry points: a find-by-SIGHT tile grid. Rendered by
     JS from the CLIENTS metadata (inline SVG emblems, all CSP-safe). Clicking a
     tile drives the existing #cli-select below, so the copy-block logic is
     unchanged. Falls back gracefully: the plain selector still works if JS is off. -->
<p style="color:var(--text-muted);margin:var(--sp-0) var(--sp-0) var(--sp-4);font-size:.9rem">Find your tool:</p>
<div id="client-tiles" class="client-tiles" role="listbox" aria-label="Choose your CLI tool"></div>
<!-- "Open in <tool>" ONBOARDING affordance. Only shown for a client with a real,
     vendor-documented deep-link scheme. It opens a chat in the vendor's own app to
     help you get set up — it does NOT connect that tool to this hive's contributor
     relay. Labeled unambiguously as setup help, never as a contribution path. -->
<div id="openin-row" class="openin-row">
<div class="oi-body"><strong id="openin-title">Open in your tool</strong><br><span id="openin-desc"></span> <span class="oi-note">This is onboarding help &mdash; it opens a chat in the vendor&rsquo;s app to walk you through setup. It does NOT connect your tool to this hive; you still contribute by running the commands below.</span></div>
<a id="openin-link" class="openin-link" href="#" target="_blank" rel="noopener"><svg viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M6.5 3.5H3.5A1.5 1.5 0 0 0 2 5v7.5A1.5 1.5 0 0 0 3.5 14H11a1.5 1.5 0 0 0 1.5-1.5v-3" stroke="currentColor" stroke-width="1.3" stroke-linecap="round"/><path d="M9.5 2.5H14v4.5M14 2.5 7.5 9" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/></svg><span id="openin-label">Open in tool</span></a>
</div>
<div style="margin-bottom:var(--sp-6);display:flex;align-items:center;gap:var(--sp-6);flex-wrap:wrap">
<span style="display:inline-flex;align-items:center;gap:var(--sp-4);white-space:nowrap">
<label style="font-size:.9rem;color:var(--text-muted)">OS:</label>
<select id="os-select" style="background:var(--surface-2);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-3) var(--sp-5);font-size:.9rem;cursor:pointer">
<option value="macos" selected>macOS</option>
<option value="linux">Linux</option>
<option value="windows">Windows</option>
</select>
</span>
<span style="display:inline-flex;align-items:center;gap:var(--sp-4);white-space:nowrap">
<label style="font-size:.9rem;color:var(--text-muted)">Choose your CLI / inference engine:</label>
<!-- Keep this curated contributor list cross-checked with config/backends.conf KNOWN_BACKENDS; not every registered backend is ready for this picker. -->
<select id="cli-select" style="background:var(--surface-2);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-3) var(--sp-5);font-size:.9rem;cursor:pointer">
<option value="cline" data-install="npm install -g cline@3.0.77" data-host-install="npm install -g cline@3.0.77\ncline auth # configure a dedicated API-key provider; current crux with cline-turn required" data-model-flag="--model" data-default-model="" data-env="# Explicit provider/model required; no implicit provider fallback\nexport AGENT_MODEL=openrouter/anthropic/claude-sonnet-4-6">Cline (bounded CLI worker)</option>
<option value="claude" data-install="npm i -g @anthropic-ai/claude-code" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="">Claude Code</option>
<option value="codex" data-install="npm i -g @openai/codex" data-host-install="npm i -g @openai/codex\ncodex login --device-auth   # or export CODEX_API_KEY / OPENAI_API_KEY for API-key mode" data-model-flag="--model" data-default-model="" data-env="# Optional: Codex reasoning effort — the relay passes it as -c model_reasoning_effort.\n# export AGENT_REASONING_EFFORT=high">OpenAI Codex</option>
<option value="copilot" data-install="" data-host-install="npm install -g @github/copilot # uses your existing gh auth" data-model-flag="--model" data-default-model="">GitHub Copilot</option>
<option value="pi" data-install="" data-host-install="curl -fsSL https://pi.dev/install.sh | sh" data-model-flag="--model" data-default-model="">Pi</option>
<option value="mlx" data-install="" data-host-install="npm install -g @earendil-works/pi-coding-agent@1.4.0" data-model-flag="--model" data-default-model="">Apple MLX (Pi + local MLX-LM, Apple Silicon)</option>
<option value="omp" data-install="curl -fsSL https://omp.sh/install.sh | sh" data-host-install="curl -fsSL https://omp.sh/install.sh | sh\nomp   # run once, finish provider setup with /login, then quit" data-model-flag="--model" data-default-model="">Oh My Pi</option>
<option value="goose" data-install="" data-host-install="# Install Goose: https://github.com/block/goose/releases\n# Install Ollama: https://ollama.com/download\nollama pull llama3.2:3b\nexport GOOSE_PROVIDER=ollama GOOSE_MODEL=llama3.2:3b" data-model-flag="" data-default-model="">Goose</option>
<option value="litellm" data-install="" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="" data-env="# Your own LiteLLM proxy — exported locally, never sent to the hive\nexport HIVE_LITELLM_ENDPOINT=https://your-litellm-host:4000\nexport ANTHROPIC_API_KEY=sk-your-inference-key  # if your proxy requires inference authentication\n# Optionally set a separate HIVE_LITELLM_API_KEY for the relay's /model/info lookup.">LiteLLM (Claude Code + your proxy)</option>
<option value="openrouter" data-install="" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="" data-env="# OpenRouter — Claude Code routed through OpenRouter (litellm backend)\nexport HIVE_LITELLM_ENDPOINT=https://openrouter.ai/api\nexport ANTHROPIC_API_KEY=sk-or-...  # your OpenRouter inference key\n# Pick a model with the Model field above — any OpenRouter model ID works,\n# e.g. anthropic/claude-sonnet-4 (exported as AGENT_MODEL)">OpenRouter (Claude Code + your key)</option>
<option value="vllm" data-install="" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="" data-env="# vLLM — self-hosted OpenAI-compatible server\nexport HIVE_LITELLM_ENDPOINT=http://your-vllm-host:8000\nexport ANTHROPIC_AUTH_TOKEN=your-vllm-key  # only if your server was started with --api-key">vLLM (self-hosted)</option>
<option value="llm-d" data-install="" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="" data-env="# llm-d — self-hosted OpenAI-compatible endpoint\nexport HIVE_LITELLM_ENDPOINT=http://your-llm-d-host:8000\nexport ANTHROPIC_API_KEY=sk-your-llm-d-key  # only if your endpoint needs one">llm-d (self-hosted)</option>
<option value="bob" data-install="" data-host-install="curl -fsSL https://bob.ibm.com/download/bobshell.sh | bash" data-model-flag="" data-default-model="" data-env="# Bob (IBM bobshell) — get a key at https://bob.ibm.com (Scope: Inference).\n# Exported locally, never sent to the hive.\nexport BOBSHELL_API_KEY=your-bob-api-key">Bob</option>
<option value="watsonx" data-install="" data-host-install="npm i -g @anthropic-ai/claude-code" data-model-flag="--model" data-default-model="" data-env="# IBM watsonx.ai — needs your own proxy (LiteLLM, for example) in front of it.\n# Claude Code cannot call the watsonx gateway directly: the gateway takes an\n# IAM-minted JWT, not a raw API key, and OpenAI-style requests, not Anthropic ones.\n# Do not use https://us-south.ml.cloud.ibm.com/ml/gateway/v1 as the endpoint here.\n# Your IBM Cloud API key and WATSONX_PROJECT_ID go in the proxy settings.\n# Give the proxy address without /v1: Claude Code adds it.\n# Exported locally, never sent to the hive.\nexport HIVE_LITELLM_ENDPOINT=http://your-watsonx-proxy:4000\nexport ANTHROPIC_API_KEY=sk-your-proxy-key  # only if your proxy needs one">watsonx.ai (IBM Granite + your key)</option>
<option value="agy" data-install="" data-host-install="# Antigravity CLI (Google): https://antigravity.google/product/antigravity-cli\nbrew install --cask antigravity-cli\nagy   # sign in once with your Google account, interactively, then exit" data-model-flag="--model" data-default-model="" data-env="# Optional: agy effort — REQUIRED alongside a model, or agy ignores the model.\n# export AGENT_REASONING_EFFORT=low   # low|medium|high\n# agy has no OS-level sandbox (see the confinement note below): local mode\n# refuses to launch unless you set the escape hatch below, and container mode\n# is the boundary that actually applies.\n# export HIVE_AGY_DANGEROUSLY_RUN_UNCONFINED=1   # local mode only; opts OUT of the container boundary">Antigravity (agy)</option>
<option value="openhands" data-install="" data-host-install="uv tool install openhands --python 3.12\n# Optional: run openhands once interactively to persist credentials under ~/.openhands/agent_settings.json" data-model-flag="--model" data-default-model="" data-env="# OpenHands CLI — new/experimental, headless-only.\n# API-key path (preferred for headless):\nexport LLM_API_KEY=your-provider-key\n# Optional OpenAI-compatible base URL:\n# export LLM_BASE_URL=https://your-gateway.example.com/v1\n# Pick any LiteLLM-style model id with the Model field above; Hive maps AGENT_MODEL to LLM_MODEL.\n# OpenHands has no Hive-wired sandbox on this path and the stock contributor image does not ship it.\n# Host mode refuses unless you intentionally opt in:\n# export HIVE_OPENHANDS_DANGEROUSLY_RUN_UNCONFINED=1">OpenHands (new experimental)</option>
<option value="other" data-install="" data-host-install="# Install your CLI tool" data-model-flag="" data-default-model="">Other (host only)</option>
</select>
</span>
<span style="display:inline-flex;align-items:center;gap:var(--sp-4);white-space:nowrap">
<label style="font-size:.9rem;color:var(--text-muted)">Mode:</label>
<select id="mode-select" style="background:var(--surface-2);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-3) var(--sp-5);font-size:.9rem;cursor:pointer">
<option value="containerized">Containerized (recommended)</option>
<option value="host">Host (non-containerized)</option>
<option value="kubernetes">Kubernetes (cluster)</option>
</select>
</span>
<span id="runtime-group" style="display:inline-flex;align-items:center;gap:var(--sp-4);white-space:nowrap">
<label style="font-size:.9rem;color:var(--text-muted)">Runtime:</label>
<select id="runtime-select" style="background:var(--surface-2);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-3) var(--sp-5);font-size:.9rem;cursor:pointer">
<option value="">Auto-detect</option>
<option value="docker">Docker</option>
<option value="podman">Podman</option>
</select>
</span>
</div>
<div id="model-row" style="margin-bottom:var(--sp-5);display:none;align-items:center;gap:var(--sp-4)">
<label style="font-size:.9rem;color:var(--text-muted)">Model (optional):</label>
<input id="model-input" type="text" placeholder="e.g. claude-sonnet-4-6, gpt-4o" style="background:var(--surface-2);color:var(--text);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-3) var(--sp-5);font-size:.85rem;flex:1;max-width:300px" data-input-action="updateCmds">
</div>
<!-- #2549 Kubernetes-mode note. Hidden except in Kubernetes mode. States the two
     honest constraints up front: only headless-capable backends run in a cluster
     (a headless pod has no TTY), and the credential stored in the cluster Secret
     is a long-lived personal token that is more exposed than a laptop file, with
     the per-task credential boundary tracked in #2537. -->
<div id="k8s-note" style="display:none;margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid #d29922;border-radius:var(--r);padding:var(--sp-5) 14px;font-size:.85rem;color:var(--text);line-height:1.5">
<strong style="color:var(--text)">Kubernetes is the advanced path.</strong> It needs a cluster, a kubeconfig and RBAC &mdash; not a first-timer&rsquo;s happy path. The workload runs the relay <strong>headless</strong> (no TTY), so only headless-capable backends with staged credentials work in a cluster: <strong>Claude Code, LiteLLM, Copilot, Codex, watsonx.ai, and Goose</strong>. Other backends will refuse work at pod startup.<br>
<span style="color:var(--text-muted)">Credential note (interim): the generated Secret stores a long-lived personal <code>GH_TOKEN</code> &mdash; base64, not encrypted, and readable by anyone with <code>get secrets</code> in that namespace or by cluster-scoped operators/backups. That is materially more exposed than a <code>0600</code> file on your laptop. Revoke any time with <code>gh auth logout</code>. Gating the credential on explicit task acceptance is tracked in <a href="https://github.com/hivecommons/hive/issues/2537" target="_blank" rel="noopener" style="color:var(--cc-accent)">#2537</a> and is not solved by this path.</span>
</div>
<!-- Host-only note. Shown for backends the containerized/Kubernetes paths cannot
     run at all: "other" has no image by definition. (agy used to force Host
     here too, on the claim that its image lacked the binary and its Google
     sign-in could not be inherited — #5048 found the first half wrong (the
     binary just needed adding) and the second half unverified, so agy now
     offers Container like every other backend; see #agy-confinement-note for
     its own, narrower caveat.) -->
<div id="hostonly-note" style="display:none;margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid #d29922;border-radius:var(--r);padding:var(--sp-5) 14px;font-size:.85rem;color:var(--text);line-height:1.5">
<strong style="color:var(--text)">This backend runs on your host, not in a container.</strong> The mode selector has been switched to <strong>Host</strong> for you.
</div>
<!-- agy confinement note. agy has no OS-level sandbox at all (see
     config/backends.conf's "no confinement mechanism" section): local mode
     refuses to launch it without an explicit per-backend escape hatch, so
     Container is the only mode with any host boundary. Shown only for agy,
     regardless of the selected mode, so the constraint is visible before a
     contributor picks Local and hits the refusal. -->
<div id="agy-confinement-note" style="display:none;margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid #d29922;border-radius:var(--r);padding:var(--sp-5) 14px;font-size:.85rem;color:var(--text);line-height:1.5">
<strong style="color:var(--text)">Antigravity (agy) has no OS-level sandbox of its own.</strong> <strong>Container</strong> mode (the default) is the only mode with any host boundary &mdash; it runs agy inside the contributor container, which now ships the <code>agy</code> binary. agy signs in through an interactive Google OAuth flow with no API-key mode: run <code>agy</code> once inside the container. The host&rsquo;s agy sign-in is never read or staged; a host login backed by the OS keyring (no credential file; agy logs &ldquo;authenticated via keyring&rdquo;) could not carry into the container anyway, and the host keyring is deliberately never mounted (#23921). Set <code>HIVE_AGY_PERSIST_AUTH=1</code> to save the in-container sign-in to a container-only store and reuse it across bounded runs; without it, an in-container sign-in lasts only for that container run. <strong>Local</strong> mode refuses to launch agy at all unless you explicitly set <code>HIVE_AGY_DANGEROUSLY_RUN_UNCONFINED=1</code>, which drops the container boundary and leaves agy running directly against your host filesystem &mdash; not recommended.
</div>
<div id="omp-confinement-note" style="display:none;margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid #d29922;border-radius:var(--r);padding:var(--sp-5) 14px;font-size:.85rem;color:var(--text);line-height:1.5">
<strong style="color:var(--text)">Oh My Pi (omp) has no verified local sandbox.</strong> <strong>Container</strong> mode (the default) is the supported boundary and runs the pinned <code>omp</code> binary from the contributor image. <strong>Host</strong> mode launches the CLI directly on your machine and refuses to run unless you intentionally opt out with <code>HIVE_OMP_DANGEROUSLY_RUN_UNCONFINED=1</code>; use it only if you understand that trade-off.
</div>
<div id="pi-mlx-note" class="mlx-note">
<h3 id="apple-mlx">Apple MLX local inference</h3>
Choose <strong>Apple MLX</strong> above for copy-pastable installation, model verification and <code>just contribute-mlx</code> commands. Enter the exact already-downloaded model ID or absolute path (without an <code>mlx/</code> prefix) in the Model field. Requires <strong>Apple Silicon</strong>, native arm64 Node ≥22.19 and Python ≥3.10, macOS ≥14, Pi ≥1.4.0, and a tool-capable model. Intel Macs and Rosetta are unsupported. MLX-LM runs on your Mac; Pi runs coding tools in the contributor container. Docker Desktop 4.34+ host networking must be enabled by you; Kubernetes and Podman machine cannot reach Mac loopback. Models consume shared host RAM outside the relay container's limit. No automatic weight downloads, public listener, cloud fallback or memory-setting changes. The explicit setup probe runs two bounded inference requests; coding quality and live Mac inference are not certified by that probe. <a href="https://github.com/hivecommons/hive/blob/{{HIVE_BRANCH}}/src/docs/contributor-relay.md#apple-mlx-local-inference" target="_blank" rel="noopener">Setup, RAM budgeting and troubleshooting</a>. Integration names identify compatibility, not Apple endorsement.
</div>
<div id="multi-hub-note" style="margin-bottom:var(--sp-5);background:var(--surface-2);border:1px solid var(--line-strong);border-left:3px solid #58a6ff;border-radius:var(--r);padding:var(--sp-5) 14px;font-size:.85rem;color:var(--text);line-height:1.5">
<strong style="color:var(--text)">Contribute to multiple hives:</strong> after registering with each hive, set <code>HIVE_HUB</code> to comma-separated WebSocket URLs and <code>HIVE_REGISTRATION_TOKEN</code> to the matching comma-separated tokens in the same order. One relay shares one CLI/tmux session, works on one task at a time, keeps each hub connected with its own heartbeat, and rotates only when the active hub says no task is available. Added by <a href="https://github.com/hanthor" target="_blank" rel="noopener" style="color:var(--cc-accent)">@hanthor</a> in <a href="https://github.com/hivecommons/hive/pull/2846" target="_blank" rel="noopener" style="color:var(--cc-accent)">#2846</a>.
</div>
<p style="color:var(--text-muted);margin-bottom:var(--sp-4)">Copy and paste these commands to get started:</p>
<div id="onboarding-announcement" class="announcement-reverse" role="status"></div>
<div id="onboarding-audit-share" class="cc-audit-share" role="note" hidden><strong>This hive requests relay audit level <code class="level"></code>.</strong> It is a request, not an admission condition: your relay keeps its audit record on your machine and uploads nothing unless you opt in for this hive with <code>hivectl hives set &lt;name&gt; --share-audit <span class="level"></span></code> (never above your <code>--audit-level</code>). The relay-side flag lands with the v6 follow-up to #13458; until then no relay sends an audit record and this hive is simply ready for it. See <a href="https://github.com/hivecommons/hive/blob/{{HIVE_BRANCH}}/src/docs/contributor-relay.md#sharing-your-audit-record-with-a-hive---share-audit" target="_blank" rel="noopener">sharing your audit record</a>.</div>
<div style="margin-top:var(--sp-6);background:var(--surface-0);border:1px solid var(--line-strong);border-radius:8px;padding:var(--sp-6);position:relative">
<button id="copy-btn" class="hv-btn btn-primary btn-sm cc-copy-overlay">Copy</button>
<pre id="copy-cmds" style="color:var(--text);font-size:.85rem;margin:var(--sp-0);overflow-x:auto;white-space:pre"># Default shown: macOS + Claude Code + containerized mode.
# Use the OS / CLI / Mode / Runtime selectors above to customize.
brew install just gh
git clone -b {{HIVE_BRANCH}} https://github.com/hivecommons/hive && cd hive
export HIVE_HUB=%s
# Optional: export HIVE_AGENT_ROLE=&lt;role&gt; to claim a spoke-agent lane; the hub refuses it unless your login holds a ClankeR grant for that role.
just contribute-setup claude
just contribute-hive</pre>
</div>
<!-- #2548 Full, copy-pasteable, CUSTOMIZABLE prompt. The exact text a contributor
     pastes into their own tool lives here in an editable block they can read and
     tweak — deliberately NOT compressed into a deep-link URL. Prefilled per selected
     client by the script below; edits are preserved until the client changes. -->
<div class="prompt-block">
<button type="button" id="prompt-copy" class="hv-btn btn-primary btn-sm pb-copy">Copy</button>
<h4>Prompt to paste into <span id="prompt-tool">your tool</span></h4>
<p class="pb-sub">Optional. Paste this into <span id="prompt-tool2">your tool</span> and it will walk you through joining this hive on your machine. Edit it freely &mdash; it is yours to customize.</p>
<textarea id="prompt-text" spellcheck="false" aria-label="Customizable onboarding prompt"></textarea>
</div>
<script>
(function(){
var osSel=document.getElementById('os-select');
var sel=document.getElementById('cli-select');
var modeSel=document.getElementById('mode-select');
var runtimeSel=document.getElementById('runtime-select');
var runtimeGroup=document.getElementById('runtime-group');
var cmds=document.getElementById('copy-cmds');
// SECURITY (#3315): both values are JSON-encoded at the sink (they arrive as
// complete JS string literals, quotes included) rather than being dropped raw
// into '...' quotes. hubURL derives from X-Forwarded-Host/r.Host and
// ccProjectName from operator config; both were previously kept safe only by
// sanitizers ~1200 lines away (a charset filter and html.EscapeString), so a
// change to either of those would silently have opened a script-literal
// break-out here. HTML escaping is NOT sufficient in a script data context.
var hubURL=%s;
var ccProjectName=%s;
// Whether this spoke's sign-in is the hub's (hosted) rather than its own device
// flow. Substituted server-side as a boolean literal; see ccSignInHref.
var ccHubProxied={{HIVE_HUB_PROXIED}};
window.ccHubProxied=ccHubProxied;
// Shared with the second script block's IIFE (the dossier renderer lives there
// and needs the project name for its masthead). Without this the bare reference
// in renderMeCard resolves to nothing and every dossier render throws.
window.ccProjectName=ccProjectName;
// Prerequisite line (just + gh) per OS, using each project's own documented
// install method. macOS stays brew install just gh — the historical default.
var prereqByOS={
macos:'brew install just gh',
linux:'curl --proto \'=https\' --tlsv1.2 -sSf https://just.systems/install.sh | bash -s -- --to ~/.local/bin\n(type -p wget >/dev/null || (sudo apt update && sudo apt install wget -y)) && sudo mkdir -p -m 755 /etc/apt/keyrings && out=$(mktemp) && wget -nv -O$out https://cli.github.com/packages/githubcli-archive-keyring.gpg && cat $out | sudo tee /etc/apt/keyrings/githubcli-archive-keyring.gpg > /dev/null && sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg && sudo mkdir -p -m 755 /etc/apt/sources.list.d && echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" | sudo tee /etc/apt/sources.list.d/github-cli.list > /dev/null && sudo apt update && sudo apt install gh -y',
windows:'winget install --id Casey.Just --exact\nwinget install --id GitHub.cli'
};
var roleHelp='# Optional: export HIVE_AGENT_ROLE=<role> to claim a spoke-agent lane; the hub refuses it unless your login holds a ClankeR grant for that role.\n';
var containerTpl='PREREQ\ngit clone -b {{HIVE_BRANCH}} https://github.com/hivecommons/hive && cd hive\nexport HIVE_HUB='+hubURL+'\nROLEHELPjust contribute-setup CLI\njust contribute-hive CLI';
var hostTpl='PREREQ\nINSTALL\ngit clone -b {{HIVE_BRANCH}} https://github.com/hivecommons/hive && cd hive\nexport HIVE_HUB='+hubURL+'\nROLEHELPjust contribute-setup CLI\njust contribute-hive CLI local';
// Kubernetes (#2549): register locally, then generate + apply a headless
// contributor workload (Deployment, #2660) into a cluster you already have.
// just contribute-k8s prints the manifest; it never touches your cluster on
// its own, so you can read it before piping to kubectl. Only the headless-
// capable backends run this way (see K8S_HEADLESS_BACKENDS).
var k8sTpl='PREREQ\ngit clone -b {{HIVE_BRANCH}} https://github.com/hivecommons/hive && cd hive\nexport HIVE_HUB='+hubURL+'\nROLEHELPjust contribute-setup CLI\n# Review the manifest, then apply into your current kube-context:\njust contribute-k8s hive-contributor | kubectl apply -f -\nkubectl -n hive-contributor rollout status deploy/hive-contributor';
// Backends whose credentials and model configuration this generator can stage
// safely. Pi's relay supports headless execution, but this generator does not
// yet stage its provider-specific credentials or canonical model. A pod has no
// TTY, so anything outside this list refuses work at startup.
var K8S_HEADLESS_BACKENDS={claude:1,litellm:1,copilot:1,codex:1,watsonx:1,goose:1,cline:1};
// Backends that can only run on the contributor's own host. "other" has no
// image by definition; OpenHands needs Python 3.12 and is not in the stock
// contributor image. Selecting one flips Mode to Host
// rather than generating commands that cannot work.
//
// agy USED TO be in this list too, on the claim that the contributor image
// did not ship the binary and that its Google sign-in could not be inherited
// by a container. #5048 found the first half simply wrong (the binary was
// never added; src/Dockerfile.contributor now installs it). agy is therefore
// no longer forced to Host. #23818 then settled the credential half: the
// host's agy state is never staged into a container, and with
// HIVE_AGY_PERSIST_AUTH=1 a sign-in minted inside the container is saved to a
// container-only store and reused across bounded runs (see the Justfile's agy
// staging case). See #agy-confinement-note for the constraint that actually
// still applies to it: agy has no OS sandbox of its own, so Container is its
// only mode with any host boundary at all, a narrower and more accurate
// statement than "must run on the host."
//
// agy IS headless-capable on a host (agy -p, see HEADLESS_BACKENDS in
// bin/contributor-relay.js); it stays out of K8S_HEADLESS_BACKENDS
// regardless, because a pod has no way to complete its interactive sign-in
// even once.
var HOST_ONLY_BACKENDS=['other','openhands'];
function isHostOnly(c){return HOST_ONLY_BACKENDS.indexOf(c)>=0;}
// openrouter/vllm/llm-d/watsonx are UI flavors of the litellm backend: the
// Justfile only accepts 'litellm' (#6821), so every generated command must
// say litellm while the option keeps its flavor-specific env exports.
// MLX is likewise an inference-engine flavor, backed by the Pi coding CLI.
var SETUP_BACKEND={openrouter:'litellm',vllm:'litellm','llm-d':'litellm',watsonx:'litellm',mlx:'pi'};
function setupBackend(v){return SETUP_BACKEND[v]||v;}
// MLX onboarding generator: pure so CI can execute the actual page logic.
function mlxShellQuote(value){return "'"+String(value).replace(/'/g,"'\\''")+"'";}
function mlxCommands(os,mode,runtime,model,hub,branch,prereq){
  if(os!=='macos')return '# Apple MLX requires Apple Silicon and macOS 14+; Intel, Rosetta, Linux and Windows hosts are unsupported.\n# Select macOS only on a compatible Mac.';
  if(mode!=='containerized')return '# Apple MLX onboarding uses Containerized mode with Docker Desktop 4.34+ host networking.\n# Kubernetes cannot reach Mac loopback. Native Pi has no sandbox; see the MLX docs for its separate explicit opt-in.';
  if(runtime==='podman')return '# Podman machine localhost is its Linux VM, not the Mac.\n# Select Docker Desktop 4.34+ and enable host networking yourself; never expose MLX-LM on 0.0.0.0.';
  var text=prereq+'\n# Apple Silicon, macOS 14+, native Python >=3.10 and Node >=22.19 required.\n'+
    '# Install/enable Docker Desktop 4.34+ host networking yourself.\n'+
    'git clone -b '+mlxShellQuote(branch)+' https://github.com/hivecommons/hive && cd hive\n'+
    'npm install -g @earendil-works/pi-coding-agent@1.4.0\n'+
    'python3 -m venv .venv-mlx\n'+
    '.venv-mlx/bin/python -m pip install mlx-lm==0.32.2\n'+
    'export HIVE_MLX_PYTHON="$PWD/.venv-mlx/bin/python"\n'+
    'export HIVE_MLX_ENDPOINT=http://127.0.0.1:8080/v1\n';
  if(!model)return text+'# Download a tool-capable model yourself within your shared-RAM budget.\n# Enter its exact ID or absolute path in the Model field above to show the serve/setup/run commands.';
  if(!/^(?:[A-Za-z0-9]|\/)[A-Za-z0-9._/+:@~-]*$/.test(model)||model==='default_model'||model.indexOf('mlx/')===0)return text+'# Enter an explicit MLX model ID or absolute path without whitespace or an mlx/ prefix, not default_model.';
  return text+'# No model weights are downloaded by these recipes.\n'+
    '# In ANOTHER terminal, from this checkout, start your already-downloaded model:\n'+
    '# HIVE_MLX_PYTHON="$PWD/.venv-mlx/bin/python" just contribute-mlx-serve '+mlxShellQuote(model)+'\n'+
    '# Wait for the loopback server, then explicitly opt in to two bounded tool-check requests:\n'+
    'just contribute-mlx-setup '+mlxShellQuote(model)+' --verify-tools\n'+
    'export AGENT_MODEL='+mlxShellQuote('mlx/'+model)+'\n'+
    'export HIVE_HUB='+mlxShellQuote(hub)+'\n'+
    'export HIVE_CONTAINER_RUNTIME=docker\n'+
    'just contribute-check pi\njust contribute-setup pi\njust contribute-mlx\n'+
    '# To persist: add the AGENT_MODEL line to your existing private contributor.env after registration.\n';
}
// End MLX onboarding generator.
var modelRow=document.getElementById('model-row');
var modelInput=document.getElementById('model-input');
function updateCmds(){update();}
// Event delegation (#3848): replaces the former inline oninput= attribute so
// CSP script-src-attr can be 'none'.
if(modelInput){modelInput.addEventListener('input',updateCmds);}
function update(){
var os=osSel.value;
var prereq=prereqByOS[os]||prereqByOS.macos;
var cli=sel.value;
var backend=setupBackend(cli);
var opt=sel.options[sel.selectedIndex];
var mode=modeSel.value;
var modelFlag=opt.getAttribute('data-model-flag')||'';
var model=(modelInput.value||'').trim();
if(isHostOnly(cli)&&mode!=='host'){modeSel.value='host';mode='host';}
var k8sNote=document.getElementById('k8s-note');
if(k8sNote)k8sNote.style.display=(mode==='kubernetes')?'block':'none';
var hostOnlyNote=document.getElementById('hostonly-note');
if(hostOnlyNote)hostOnlyNote.style.display=isHostOnly(cli)?'block':'none';
var agyNote=document.getElementById('agy-confinement-note');
if(agyNote)agyNote.style.display=(cli==='agy')?'block':'none';
var ompNote=document.getElementById('omp-confinement-note');
if(ompNote)ompNote.style.display=(cli==='omp')?'block':'none';
var mlxNote=document.getElementById('pi-mlx-note');
if(mlxNote)mlxNote.style.display=(cli==='pi'||cli==='mlx')?'block':'none';
modelRow.style.display=(modelFlag||cli==='goose')?'flex':'none';
modelInput.placeholder=cli==='mlx'?'/Users/YOU/models/tool-coder or mlx-community/model':'e.g. claude-sonnet-4-6, gpt-4o';
if(cli==='mlx'){
  runtimeGroup.style.display=mode==='containerized'?'inline-flex':'none';
  cmds.textContent=mlxCommands(os,mode,runtimeSel.value,model,hubURL,'{{HIVE_BRANCH}}',prereq);
  if(typeof syncBranded==='function')syncBranded();
  return;
}
var modelLine='';
if(model){
if(cli==='goose'){modelLine='export GOOSE_MODEL='+model+'\n';}
else if(modelFlag){modelLine='export AGENT_MODEL='+model+'\n';}
}
var envLines=(opt.getAttribute('data-env')||'').replace(/\\n/g,'\n');
if(envLines)envLines+='\n';
// Runtime selector only applies to containerized mode; the export line is
// injected into the copy-paste commands so the choice is explicit.
var showRuntime=(mode==='containerized');
runtimeGroup.style.display=showRuntime?'inline-flex':'none';
var runtimeLine=(showRuntime&&runtimeSel.value)?'export HIVE_CONTAINER_RUNTIME='+runtimeSel.value+'\n':'';
var preLines=envLines+modelLine+runtimeLine;
var tpl,install;
if(mode==='kubernetes'){
// A cluster pod exports its config via envFrom, so no HIVE_CONTAINER_RUNTIME
// line — but model/env exports still belong before contribute-setup so the
// generated ConfigMap picks them up. If the chosen backend has no headless
// mode, prepend a visible warning comment (the Justfile also warns on stderr).
var warn=K8S_HEADLESS_BACKENDS[backend]?'':'# WARNING: '+cli+' has no headless mode; it will refuse work in a cluster.\n# Pick Claude Code, LiteLLM, Copilot, Codex, watsonx.ai or Goose for Kubernetes.\n';
var k8sPre=envLines+modelLine;
cmds.textContent=warn+k8sTpl.replace('PREREQ',prereq).replace('ROLEHELP',roleHelp).replace(/CLI/g,backend).replace('just contribute-setup',k8sPre+'just contribute-setup');
}else if(mode==='host'){
tpl=hostTpl;
install=opt.getAttribute('data-host-install');
if(!install)install='# '+cli+' uses your existing gh auth';
cmds.textContent=tpl.replace('PREREQ',prereq).replace('INSTALL',install.replace(/\\n/g,'\n')).replace('ROLEHELP',roleHelp).replace(/CLI/g,backend).replace('just contribute-setup',preLines+'just contribute-setup');
}else{
cmds.textContent=containerTpl.replace('PREREQ',prereq).replace('ROLEHELP',roleHelp).replace(/CLI/g,backend).replace('just contribute-setup',preLines+'just contribute-setup');
}
if(typeof syncBranded==='function')syncBranded();
}
osSel.addEventListener('change',update);
sel.addEventListener('change',function(){modelInput.value='';update();});
modeSel.addEventListener('change',update);
runtimeSel.addEventListener('change',update);
document.getElementById('copy-btn').addEventListener('click',function(){
var el=document.getElementById('copy-cmds');
var btn=document.getElementById('copy-btn');
var range=document.createRange();
range.selectNodeContents(el);
var sel=window.getSelection();
sel.removeAllRanges();
sel.addRange(range);
var ok=false;
try{ok=document.execCommand('copy')}catch(e){}
if(!ok&&navigator.clipboard){navigator.clipboard.writeText(el.textContent.trim()).catch(function(){});ok=true}
btn.textContent=ok?'Copied!':'Select + Cmd+C';
btn.style.background='#16a34a';
setTimeout(function(){btn.textContent='Copy';btn.style.background='#238636'},2000);
});

// ── #2548 Branded client entry points ──────────────────────────────────────
// Per-client identity (inline SVG emblems, CSP-safe), first-class parity for
// Claude / Codex / Copilot / Pi / Goose, a documented-only "Open in" deep-link, and a
// customizable copy-paste prompt. All additive: the source of truth stays
// #cli-select, and everything degrades gracefully if this block never runs.
//
// deeplink is populated ONLY where the vendor officially documents a scheme.
// Today that is Claude alone (the claude:// desktop deep link, per Anthropic's
// Help Center). We do NOT invent schemes for tools that don't document one.
// A deep link opens a chat in the vendor's app to help with SETUP — it does
// NOT connect the tool to this hive's relay, which is why the affordance is
// labeled onboarding-not-contribution in the UI.
//
// #28672: a tile shows the tool's real logo, copied from Lobe Icons (MIT,
// lobehub/lobe-icons@c71762f85b, packages/static-svg/icons) for Claude Code,
// Codex, GitHub Copilot, Cline, Pi, Goose, OpenRouter, vLLM, Antigravity and
// OpenHands. Each is inlined (nothing is fetched), with only width, height,
// style, xmlns and the <title> taken off. The one-colour ones draw in
// currentColor, so they follow the skin's text colour in light and dark.
// Tools Lobe Icons has no logo for (Apple MLX, LiteLLM, llm-d, Bob, watsonx.ai,
// Oh My Pi) keep the hive's own symbol. src/docs/assets/logos/SOURCES.md lists
// the source of every copied logo.
var EMB={
claude:'<svg viewBox="0 0 24 24" aria-hidden="true"><path clip-rule="evenodd" d="M20.998 10.949H24v3.102h-3v3.028h-1.487V20H18v-2.921h-1.487V20H15v-2.921H9V20H7.488v-2.921H6V20H4.487v-2.921H3V14.05H0V10.95h3V5h17.998v5.949zM6 10.949h1.488V8.102H6v2.847zm10.51 0H18V8.102h-1.49v2.847z" fill="#D97757" fill-rule="evenodd"></path></svg>',
codex:'<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M9.064 3.344a4.578 4.578 0 012.285-.312c1 .115 1.891.54 2.673 1.275.01.01.024.017.037.021a.09.09 0 00.043 0 4.55 4.55 0 013.046.275l.047.022.116.057a4.581 4.581 0 012.188 2.399c.209.51.313 1.041.315 1.595a4.24 4.24 0 01-.134 1.223.123.123 0 00.03.115c.594.607.988 1.33 1.183 2.17.289 1.425-.007 2.71-.887 3.854l-.136.166a4.548 4.548 0 01-2.201 1.388.123.123 0 00-.081.076c-.191.551-.383 1.023-.74 1.494-.9 1.187-2.222 1.846-3.711 1.838-1.187-.006-2.239-.44-3.157-1.302a.107.107 0 00-.105-.024c-.388.125-.78.143-1.204.138a4.441 4.441 0 01-1.945-.466 4.544 4.544 0 01-1.61-1.335c-.152-.202-.303-.392-.414-.617a5.81 5.81 0 01-.37-.961 4.582 4.582 0 01-.014-2.298.124.124 0 00.006-.056.085.085 0 00-.027-.048 4.467 4.467 0 01-1.034-1.651 3.896 3.896 0 01-.251-1.192 5.189 5.189 0 01.141-1.6c.337-1.112.982-1.985 1.933-2.618.212-.141.413-.251.601-.33.215-.089.43-.164.646-.227a.098.098 0 00.065-.066 4.51 4.51 0 01.829-1.615 4.535 4.535 0 011.837-1.388zm3.482 10.565a.637.637 0 000 1.272h3.636a.637.637 0 100-1.272h-3.636zM8.462 9.23a.637.637 0 00-1.106.631l1.272 2.224-1.266 2.136a.636.636 0 101.095.649l1.454-2.455a.636.636 0 00.005-.64L8.462 9.23z" fill="url(#lobe-icons-codex-_R_0_)"></path><defs><linearGradient gradientUnits="userSpaceOnUse" id="lobe-icons-codex-_R_0_" x1="12" x2="12" y1="3" y2="21"><stop stop-color="#B1A7FF"></stop><stop offset=".5" stop-color="#7A9DFF"></stop><stop offset="1" stop-color="#3941FF"></stop></linearGradient></defs></svg>',
copilot:'<svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor" fill-rule="evenodd"><path d="M19.245 5.364c1.322 1.36 1.877 3.216 2.11 5.817.622 0 1.2.135 1.592.654l.73.964c.21.278.323.61.323.955v2.62c0 .339-.173.669-.453.868C20.239 19.602 16.157 21.5 12 21.5c-4.6 0-9.205-2.583-11.547-4.258-.28-.2-.452-.53-.453-.868v-2.62c0-.345.113-.679.321-.956l.73-.963c.392-.517.974-.654 1.593-.654l.029-.297c.25-2.446.81-4.213 2.082-5.52 2.461-2.54 5.71-2.851 7.146-2.864h.198c1.436.013 4.685.323 7.146 2.864zm-7.244 4.328c-.284 0-.613.016-.962.05-.123.447-.305.85-.57 1.108-1.05 1.023-2.316 1.18-2.994 1.18-.638 0-1.306-.13-1.851-.464-.516.165-1.012.403-1.044.996a65.882 65.882 0 00-.063 2.884l-.002.48c-.002.563-.005 1.126-.013 1.69.002.326.204.63.51.765 2.482 1.102 4.83 1.657 6.99 1.657 2.156 0 4.504-.555 6.985-1.657a.854.854 0 00.51-.766c.03-1.682.006-3.372-.076-5.053-.031-.596-.528-.83-1.046-.996-.546.333-1.212.464-1.85.464-.677 0-1.942-.157-2.993-1.18-.266-.258-.447-.661-.57-1.108-.32-.032-.64-.049-.96-.05zm-2.525 4.013c.539 0 .976.426.976.95v1.753c0 .525-.437.95-.976.95a.964.964 0 01-.976-.95v-1.752c0-.525.437-.951.976-.951zm5 0c.539 0 .976.426.976.95v1.753c0 .525-.437.95-.976.95a.964.964 0 01-.976-.95v-1.752c0-.525.437-.951.976-.951zM7.635 5.087c-1.05.102-1.935.438-2.385.906-.975 1.037-.765 3.668-.21 4.224.405.394 1.17.657 1.995.657h.09c.649-.013 1.785-.176 2.73-1.11.435-.41.705-1.433.675-2.47-.03-.834-.27-1.52-.63-1.813-.39-.336-1.275-.482-2.265-.394zm6.465.394c-.36.292-.6.98-.63 1.813-.03 1.037.24 2.06.675 2.47.968.957 2.136 1.104 2.776 1.11h.044c.825 0 1.59-.263 1.995-.657.555-.556.765-3.187-.21-4.224-.45-.468-1.335-.804-2.385-.906-.99-.088-1.875.058-2.265.394zM12 7.615c-.24 0-.525.015-.84.044.03.16.045.336.06.526l-.001.159a2.94 2.94 0 01-.014.25c.225-.022.425-.027.612-.028h.366c.187 0 .387.006.612.028-.015-.146-.015-.277-.015-.409.015-.19.03-.365.06-.526a9.29 9.29 0 00-.84-.044z"></path></svg>',
cline:'<svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor" fill-rule="evenodd"><path d="M17.035 3.991c2.75 0 4.98 2.24 4.98 5.003v1.667l1.45 2.896a1.01 1.01 0 01-.002.909l-1.448 2.864v1.668c0 2.762-2.23 5.002-4.98 5.002H7.074c-2.751 0-4.98-2.24-4.98-5.002V17.33l-1.48-2.855a1.01 1.01 0 01-.003-.927l1.482-2.887V8.994c0-2.763 2.23-5.003 4.98-5.003h9.962zM8.265 9.6a2.274 2.274 0 00-2.274 2.274v4.042a2.274 2.274 0 004.547 0v-4.042A2.274 2.274 0 008.265 9.6zm7.326 0a2.274 2.274 0 00-2.274 2.274v4.042a2.274 2.274 0 104.548 0v-4.042A2.274 2.274 0 0015.59 9.6z"></path><path d="M12.054 5.558a2.779 2.779 0 100-5.558 2.779 2.779 0 000 5.558z"></path></svg>',
pi:'<svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor" fill-rule="evenodd"><path clip-rule="evenodd" d="M1 1h16.5v11H12v5.5H6.5V23H1V1zm5.5 5.5V12H12V6.5H6.5z"></path><path d="M17.5 12H23v11h-5.5V12z"></path></svg>',
mlx:'<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="5" y="5" width="14" height="14" rx="3" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M9 9h6v6H9zM8 2v3M16 2v3M8 19v3M16 19v3M2 8h3M2 16h3M19 8h3M19 16h3" fill="none" stroke="currentColor" stroke-width="1.4"/></svg>',
goose:'<svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor" fill-rule="evenodd"><path d="M21.595 23.61c1.167-.254 2.405-.944 2.405-.944l-2.167-1.784a12.124 12.124 0 01-2.695-3.131 12.127 12.127 0 00-3.97-4.049l-.794-.462a1.115 1.115 0 01-.488-.815.844.844 0 01.154-.575c.413-.582 2.548-3.115 2.94-3.44.503-.416 1.065-.762 1.586-1.159.074-.056.148-.112.221-.17.003-.002.007-.004.009-.007.167-.131.325-.272.45-.438.453-.524.563-.988.59-1.193-.061-.197-.244-.639-.753-1.148.319.02.705.272 1.056.569.235-.376.481-.773.727-1.171.165-.266-.08-.465-.086-.471h-.001V3.22c-.007-.007-.206-.25-.471-.086-.567.35-1.134.702-1.639 1.021 0 0-.597-.012-1.305.599a2.464 2.464 0 00-.438.45l-.007.009c-.058.072-.114.147-.17.221-.397.521-.743 1.083-1.16 1.587-.323.391-2.857 2.526-3.44 2.94a.842.842 0 01-.574.153 1.115 1.115 0 01-.815-.488l-.462-.794a12.123 12.123 0 00-4.049-3.97 12.133 12.133 0 01-3.13-2.695L1.332 0S.643 1.238.39 2.405c.352.428 1.27 1.49 2.34 2.302C1.58 4.167.73 3.75.06 3.4c-.103.765-.063 1.92.043 2.816.726.317 1.961.806 3.219 1.066-1.006.236-2.11.278-2.961.262.15.554.358 1.119.64 1.688.119.263.25.52.39.77.452.125 2.222.383 3.164.171l-2.51.897a27.776 27.776 0 002.544 2.726c2.031-1.092 2.494-1.241 4.018-2.238-2.467 2.008-3.108 2.828-3.8 3.67l-.483.678c-.25.351-.469.725-.65 1.117-.61 1.31-1.47 4.1-1.47 4.1-.154.486.202.842.674.674 0 0 2.79-.861 4.1-1.47.392-.182.766-.4 1.118-.65l.677-.483c.227-.187.453-.37.701-.586 0 0 1.705 2.02 3.458 3.349l.896-2.511c-.211.942.046 2.712.17 3.163.252.142.509.272.772.392.569.28 1.134.49 1.688.64-.016-.853.026-1.956.261-2.962.26 1.258.75 2.493 1.067 3.219.895.106 2.051.146 2.816.043a73.87 73.87 0 01-1.308-2.67c.811 1.07 1.874 1.988 2.302 2.34h-.001z"></path></svg>',
litellm:'<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="6" width="16" height="12" rx="2" fill="none" stroke="var(--status-info)" stroke-width="1.5"/><path d="M8 10l2 2-2 2M12.5 14h3.5" stroke="var(--status-info)" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>',
openrouter:'<svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor" fill-rule="evenodd"><path d="M18.654 3.87a5.087 5.087 0 110 10.174L23.7 19.09c.64.641.187 1.737-.72 1.737H8.48a8.479 8.479 0 010-16.958h10.175zM8.479 7.26a5.087 5.087 0 100 10.176 5.087 5.087 0 000-10.175z"></path></svg>',
vllm:'<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M0 4.973h9.324V23L0 4.973z" fill="#FDB515"></path><path d="M13.986 4.351L22.378 0l-6.216 23H9.324l4.662-18.649z" fill="#30A2FF"></path></svg>',
'llm-d':'<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="5" width="16" height="14" rx="2" fill="none" stroke="#4d9375" stroke-width="1.5"/><path d="M8 9h4a3 3 0 0 1 0 6H8V9Z" fill="none" stroke="#4d9375" stroke-width="1.5" stroke-linejoin="round"/></svg>',
bob:'<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="5" y="4" width="14" height="16" rx="2" fill="none" stroke="#1f70c1" stroke-width="1.5"/><path d="M9 8h3.5a2 2 0 0 1 0 4H9V8ZM9 12h4a2 2 0 0 1 0 4H9v-4Z" fill="none" stroke="#1f70c1" stroke-width="1.3" stroke-linejoin="round"/></svg>',
watsonx:'<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="8" fill="none" stroke="#1f70c1" stroke-width="1.5"/><path d="M12 7v10M8.5 9.5l7 5M15.5 9.5l-7 5" stroke="#1f70c1" stroke-width="1.4" stroke-linecap="round"/></svg>',
omp:'<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="7" fill="none" stroke="#6b7fe8" stroke-width="1.5"/><path d="M8 9h8M10 9v8M14 9v5a2 2 0 0 0 2 2" stroke="#6b7fe8" stroke-width="1.6" stroke-linecap="round"/></svg>',
agy:'<svg viewBox="0 0 24 24" aria-hidden="true"><mask height="23" id="lobe-icons-antigravity-0-_R_0_" maskUnits="userSpaceOnUse" width="24" x="0" y="1"><path d="M21.751 22.607c1.34 1.005 3.35.335 1.508-1.508C17.73 15.74 18.904 1 12.037 1 5.17 1 6.342 15.74.815 21.1c-2.01 2.009.167 2.511 1.507 1.506 5.192-3.517 4.857-9.714 9.715-9.714 4.857 0 4.522 6.197 9.714 9.715z" fill="#fff"></path></mask><g mask="url(#lobe-icons-antigravity-0-_R_0_)"><g filter="url(#lobe-icons-antigravity-1-_R_0_)"><path d="M-1.018-3.992c-.408 3.591 2.686 6.89 6.91 7.37 4.225.48 7.98-2.043 8.387-5.633.408-3.59-2.686-6.89-6.91-7.37-4.225-.479-7.98 2.043-8.387 5.633z" fill="#FFE432"></path></g><g filter="url(#lobe-icons-antigravity-2-_R_0_)"><path d="M15.269 7.747c1.058 4.557 5.691 7.374 10.348 6.293 4.657-1.082 7.575-5.653 6.516-10.21-1.058-4.556-5.691-7.374-10.348-6.292-4.657 1.082-7.575 5.653-6.516 10.21z" fill="#FC413D"></path></g><g filter="url(#lobe-icons-antigravity-3-_R_0_)"><path d="M-12.443 10.804c1.338 4.703 7.36 7.11 13.453 5.378 6.092-1.733 9.947-6.95 8.61-11.652C8.282-.173 2.26-2.58-3.833-.848-9.925.884-13.78 6.1-12.443 10.804z" fill="#00B95C"></path></g><g filter="url(#lobe-icons-antigravity-4-_R_0_)"><path d="M-12.443 10.804c1.338 4.703 7.36 7.11 13.453 5.378 6.092-1.733 9.947-6.95 8.61-11.652C8.282-.173 2.26-2.58-3.833-.848-9.925.884-13.78 6.1-12.443 10.804z" fill="#00B95C"></path></g><g filter="url(#lobe-icons-antigravity-5-_R_0_)"><path d="M-7.608 14.703c3.352 3.424 9.126 3.208 12.896-.483 3.77-3.69 4.108-9.459.756-12.883C2.69-2.087-3.083-1.871-6.853 1.82c-3.77 3.69-4.108 9.458-.755 12.883z" fill="#00B95C"></path></g><g filter="url(#lobe-icons-antigravity-6-_R_0_)"><path d="M9.932 27.617c1.04 4.482 5.384 7.303 9.7 6.3 4.316-1.002 6.971-5.448 5.93-9.93-1.04-4.483-5.384-7.304-9.7-6.301-4.316 1.002-6.971 5.448-5.93 9.93z" fill="#3186FF"></path></g><g filter="url(#lobe-icons-antigravity-7-_R_0_)"><path d="M2.572-8.185C.392-3.329 2.778 2.472 7.9 4.771c5.122 2.3 11.042.227 13.222-4.63 2.18-4.855-.205-10.656-5.327-12.955-5.122-2.3-11.042-.227-13.222 4.63z" fill="#FBBC04"></path></g><g filter="url(#lobe-icons-antigravity-8-_R_0_)"><path d="M-3.267 38.686c-5.277-2.072 3.742-19.117 5.984-24.83 2.243-5.712 8.34-8.664 13.616-6.592 5.278 2.071 11.533 13.482 9.29 19.195-2.242 5.713-23.613 14.298-28.89 12.227z" fill="#3186FF"></path></g><g filter="url(#lobe-icons-antigravity-9-_R_0_)"><path d="M28.71 17.471c-1.413 1.649-5.1.808-8.236-1.878-3.135-2.687-4.531-6.201-3.118-7.85 1.412-1.649 5.1-.808 8.235 1.878s4.532 6.2 3.119 7.85z" fill="#749BFF"></path></g><g filter="url(#lobe-icons-antigravity-10-_R_0_)"><path d="M18.163 9.077c5.81 3.93 12.502 4.19 14.946.577 2.443-3.612-.287-9.727-6.098-13.658-5.81-3.931-12.502-4.19-14.946-.577-2.443 3.612.287 9.727 6.098 13.658z" fill="#FC413D"></path></g><g filter="url(#lobe-icons-antigravity-11-_R_0_)"><path d="M-.915 2.684c-1.44 3.473-.97 6.967 1.05 7.804 2.02.837 4.824-1.3 6.264-4.772 1.44-3.473.97-6.967-1.05-7.804-2.02-.837-4.824 1.3-6.264 4.772z" fill="#FFEE48"></path></g></g><defs><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="17.587" id="lobe-icons-antigravity-1-_R_0_" width="19.838" x="-3.288" y="-11.917"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="1.117"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="38.565" id="lobe-icons-antigravity-2-_R_0_" width="38.9" x="4.251" y="-13.493"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="5.4"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="36.517" id="lobe-icons-antigravity-3-_R_0_" width="40.955" x="-21.889" y="-10.592"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="4.591"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="36.517" id="lobe-icons-antigravity-4-_R_0_" width="40.955" x="-21.889" y="-10.592"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="4.591"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="36.595" id="lobe-icons-antigravity-5-_R_0_" width="36.632" x="-19.099" y="-10.278"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="4.591"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="34.087" id="lobe-icons-antigravity-6-_R_0_" width="33.533" x=".981" y="8.758"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="4.363"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="35.276" id="lobe-icons-antigravity-7-_R_0_" width="35.978" x="-6.143" y="-21.659"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="3.954"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="46.523" id="lobe-icons-antigravity-8-_R_0_" width="45.114" x="-11.96" y="-.46"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="3.531"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="24.054" id="lobe-icons-antigravity-9-_R_0_" width="25.094" x="10.485" y=".58"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="3.159"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="30.007" id="lobe-icons-antigravity-10-_R_0_" width="33.508" x="5.833" y="-12.467"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="2.669"></feGaussianBlur></filter><filter color-interpolation-filters="sRGB" filterUnits="userSpaceOnUse" height="26.151" id="lobe-icons-antigravity-11-_R_0_" width="22.194" x="-8.355" y="-8.876"><feFlood flood-opacity="0" result="BackgroundImageFix"></feFlood><feBlend in="SourceGraphic" in2="BackgroundImageFix" result="shape"></feBlend><feGaussianBlur result="effect1_foregroundBlur_977_115" stdDeviation="3.303"></feGaussianBlur></filter></defs></svg>',
openhands:'<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4.75 6.313c.743 0 1.083.357 1.083 1.94 0-1.374.449-1.551.993-1.552.544 0 .9.455.84 1.803-.074 1.719-.235 2.57-.297 3.755-.195 3.751.477 2.62.552 2.432.185-.467.756-1.56 1.559-2.193 1.003-.792 1.504.2 1.348.475-.178.308-.978 1.533-1.348 2.775-.296.994-1.003 2.004-1.56 2.457-1.136.925-3.832 1.004-5.364.317C1.023 17.835.722 16.321.6 15.748c-.211-.99 0-2.07 0-2.59 0-.58-.158-2.335-.21-2.936-.073-.84.166-1.214.694-1.25.406-.026.943.225.943 1.086V8.267c0-.714.614-.98.92-.98.307 0 .903.083.904.98V7.37c0-.528.278-1.056.898-1.057zM19.25 6.313c.62 0 .899.53.899 1.057v.897c0-.896.596-.98.903-.98.306 0 .92.266.92.98v1.791c0-.861.539-1.112.944-1.085.529.035.768.41.695 1.25-.052.6-.212 2.355-.212 2.935 0 .52.212 1.6 0 2.59-.122.573-.423 2.087-1.955 2.774-1.533.687-4.227.608-5.364-.317-.557-.453-1.263-1.463-1.56-2.457-.37-1.242-1.17-2.467-1.347-2.775-.157-.275.344-1.268 1.348-.475.803.634 1.374 1.726 1.559 2.193.075.189.745 1.32.55-2.432-.062-1.186-.221-2.036-.296-3.755-.06-1.348.296-1.802.84-1.803.544 0 .994.177.994 1.553 0-1.583.338-1.94 1.082-1.94z" fill="#FFFF8B"></path><path clip-rule="evenodd" d="M4.75 5.937c.212 0 .43.025.63.11.21.09.382.238.51.445.022.035.04.073.059.112.274-.243.611-.28.877-.28.19 0 .382.04.56.144.177.104.317.26.42.453.196.372.267.905.237 1.6-.038.869-.098 1.519-.155 2.098-.058.58-.112 1.078-.143 1.66-.047.908-.041 1.513-.009 1.907.282-.572.807-1.428 1.51-1.983.29-.23.58-.358.862-.379.287-.022.532.07.716.217.178.141.296.33.357.51.054.158.093.403-.027.61-.193.336-.96 1.507-1.314 2.695-.316 1.06-1.062 2.137-1.682 2.641-.66.538-1.715.797-2.753.848-1.048.051-2.168-.105-3.003-.48C.68 18.095.352 16.39.232 15.828c-.116-.544-.114-1.102-.087-1.573.014-.236.035-.457.05-.644.018-.193.029-.34.029-.452 0-.558-.156-2.288-.21-2.902-.038-.446-.004-.845.17-1.148.193-.336.515-.487.875-.51.184-.013.393.016.592.104v-.435c0-.48.213-.83.485-1.05A1.352 1.352 0 013.51 7.01a1.48 1.48 0 01.255-.591c.216-.291.552-.483.985-.483zm2.076 1.141c-.24 0-.342.041-.412.125-.091.11-.205.383-.205 1.05l-.001.017v.001l-.002.059c-.006.28-.037.91-.073 1.613l-.006.093-.117 2.555-.313.041-1.796.24-.002-.002-2.064.329-.024-.415-.16-2.704V10.06c0-.35-.106-.516-.195-.597a.473.473 0 00-.347-.114c-.168.012-.23.065-.271.136-.06.102-.108.312-.074.707.051.585.213 2.366.213 2.967 0 .15-.015.331-.03.517-.018.192-.037.4-.05.623-.025.445-.023.924.072 1.371.124.582.4 1.908 1.742 2.51.697.312 1.692.46 2.658.413.976-.048 1.837-.291 2.314-.679.494-.402 1.16-1.347 1.436-2.273.37-1.24 1.147-2.462 1.356-2.813-.002-.008-.002-.02-.007-.034a.364.364 0 00-.113-.163.26.26 0 00-.19-.056c-.09.007-.241.053-.452.219-.728.575-1.268 1.597-1.442 2.037-.032.079-.111.23-.223.348a.62.62 0 01-.297.181.493.493 0 01-.481-.15.903.903 0 01-.194-.383 3.145 3.145 0 01-.088-.545c-.039-.444-.043-1.096.006-2.041.032-.604.088-1.124.145-1.696.056-.572.114-1.207.151-2.056.029-.654-.049-1.023-.15-1.215a.369.369 0 00-.134-.155.348.348 0 00-.18-.04zm-3.878.585a.61.61 0 00-.337.139.562.562 0 00-.207.465v1.791l.133 2.267.937-.15V8.268c0-.356-.112-.472-.177-.52-.09-.063-.219-.084-.349-.084zM4.75 6.69a.437.437 0 00-.38.179.856.856 0 00-.142.501v4.698l1.057-.14c.023-.561.055-1.231.087-1.848l.085-1.843c-.002-.778-.09-1.161-.207-1.349a.345.345 0 00-.165-.147.866.866 0 00-.335-.05zM19.252 5.937c.431 0 .767.192.983.483.131.177.213.382.255.591a1.354 1.354 0 011.376.205c.271.222.483.571.483 1.051v.435c.199-.088.408-.117.593-.105.36.024.68.175.874.511.174.303.209.702.17 1.147-.053.615-.21 2.345-.21 2.903 0 .111.012.26.028.452.017.187.037.408.05.644.028.471.03 1.029-.086 1.573-.12.562-.448 2.267-2.17 3.039-.835.374-1.955.53-3.003.479-1.038-.051-2.093-.31-2.753-.848-.62-.504-1.366-1.58-1.682-2.641-.354-1.187-1.119-2.358-1.313-2.695-.12-.207-.081-.452-.027-.61.06-.18.179-.369.357-.51.184-.146.428-.239.716-.217.28.021.57.149.861.379.703.554 1.227 1.41 1.509 1.982.032-.394.039-.999-.008-1.906-.03-.582-.085-1.08-.143-1.66a35.962 35.962 0 01-.154-2.098c-.03-.695.04-1.228.237-1.6.102-.193.242-.349.42-.453.177-.103.37-.143.56-.143.265 0 .6.036.875.279.02-.039.038-.077.06-.112.129-.207.3-.355.51-.445.201-.085.42-.11.631-.11zm-2.078 1.141a.35.35 0 00-.18.04.37.37 0 00-.134.155c-.101.192-.179.561-.15 1.215.037.85.095 1.484.151 2.056.057.572.114 1.092.145 1.696.05.945.045 1.597.006 2.041a3.15 3.15 0 01-.088.545.905.905 0 01-.192.384.494.494 0 01-.481.15.621.621 0 01-.299-.182 1.195 1.195 0 01-.223-.348c-.174-.44-.713-1.462-1.441-2.037-.21-.166-.362-.212-.452-.219a.26.26 0 00-.191.056.365.365 0 00-.112.163c-.005.014-.007.026-.009.034.21.35.988 1.573 1.357 2.813.276.926.942 1.871 1.437 2.273.476.388 1.338.631 2.314.68.967.047 1.961-.102 2.659-.414 1.342-.602 1.616-1.928 1.74-2.51.096-.447.097-.926.072-1.371-.013-.223-.032-.43-.049-.623a6.384 6.384 0 01-.03-.517c0-.601.161-2.382.212-2.967.034-.395-.015-.605-.073-.707-.04-.07-.104-.124-.272-.136a.473.473 0 00-.347.114c-.078.07-.168.207-.19.474l-.005.122v.022l-.159 2.704-.024.415-2.066-.329-2.11-.28-.117-2.554-.005-.093a74.933 74.933 0 01-.075-1.613l-.002-.059v-.017c0-.668-.113-.94-.205-1.05-.07-.085-.172-.126-.412-.126zm3.878.585c-.13 0-.258.021-.349.085-.065.047-.177.163-.177.519v3.909l.936.149.134-2.267V8.267a.563.563 0 00-.205-.465.614.614 0 00-.339-.139zM19.25 6.69c-.159 0-.264.02-.335.05a.346.346 0 00-.165.148c-.116.188-.205.571-.206 1.349l.078 1.699c.034.655.068 1.387.092 1.991l1.059.14V7.37a.857.857 0 00-.143-.501.438.438 0 00-.38-.179z" fill="#000" fill-rule="evenodd"></path><path d="M8.912 3.873a.377.377 0 01.513.138l1.151 1.993a.377.377 0 01-.652.376l-1.15-1.993a.377.377 0 01.138-.514zM14.555 4.011a.376.376 0 01.652.376l-1.15 1.993a.377.377 0 01-.652-.376l1.15-1.993zM11.989 3c.208 0 .376.169.376.377v2.3a.377.377 0 01-.753 0v-2.3c0-.208.169-.377.377-.377z" fill="#000"></path></svg>',
other:'<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="6" width="16" height="12" rx="2" fill="none" stroke="#7a8591" stroke-width="1.5"/><path d="M8 12h.01M12 12h.01M16 12h.01" stroke="#7a8591" stroke-width="2.2" stroke-linecap="round"/></svg>'
};
var CLIENTS={
claude:{name:'Claude Code',tag:'Anthropic',peer:true,
  deeplink:{label:'Open in Claude',
    // claude:// desktop deep link (documented: support.claude.com "Open Claude
    // Desktop with a link"). q= prefills the prompt for the user to review/send.
    href:function(p){return 'claude://claude.ai/new?q='+encodeURIComponent(p);},
    desc:'Opens Claude Desktop with a setup prompt prefilled.'}},
codex:{name:'Codex',tag:'OpenAI',peer:true},
copilot:{name:'GitHub Copilot',tag:'GitHub',peer:true},
cline:{name:'Cline',tag:'bounded CLI worker',peer:true},
pi:{name:'Pi',tag:'pi.dev',peer:true},
mlx:{name:'Apple MLX',tag:'local · Apple Silicon · Pi',peer:true},
goose:{name:'Goose',tag:'Block (Ollama)',peer:true},
litellm:{name:'LiteLLM',tag:'your proxy',peer:true},
openrouter:{name:'OpenRouter',tag:'your key',peer:true},
vllm:{name:'vLLM',tag:'self-hosted'},
'llm-d':{name:'llm-d',tag:'self-hosted'},
bob:{name:'Bob',tag:'IBM'},
watsonx:{name:'watsonx.ai',tag:'IBM'},
omp:{name:'Oh My Pi',tag:'omp'},
agy:{name:'Antigravity',tag:'Google (unconfined)'},
openhands:{name:'OpenHands',tag:'new experimental'},
other:{name:'Other',tag:'host only'}
};
var tilesEl=document.getElementById('client-tiles');
var oiRow=document.getElementById('openin-row');
var oiLink=document.getElementById('openin-link');
var oiLabel=document.getElementById('openin-label');
var oiTitle=document.getElementById('openin-title');
var oiDesc=document.getElementById('openin-desc');
var promptText=document.getElementById('prompt-text');
var promptTool=document.getElementById('prompt-tool');
var promptTool2=document.getElementById('prompt-tool2');
var promptEdited=false;   // once the user edits, don't clobber on same client
var promptForClient='';   // which client the current prompt text was generated for
function tileOrder(){
  // Peers (Claude/Codex/Copilot/Pi/Goose/LiteLLM/OpenRouter) first, in select order, then
  // the rest — so these tools lead the grid rather than being afterthoughts. This
  // is an ORDERING signal only; peer status is no longer shown as a visible badge.
  var peers=[],rest=[];
  for(var i=0;i<sel.options.length;i++){
    var v=sel.options[i].value;var c=CLIENTS[v]||{name:v,tag:''};
    (c.peer?peers:rest).push(v);
  }
  return peers.concat(rest);
}
function buildTiles(){
  if(!tilesEl)return;
  tilesEl.innerHTML=tileOrder().map(function(v){
    var c=CLIENTS[v]||{name:v,tag:''};
    var emb=EMB[v]||EMB.other;
    return '<button type="button" class="client-tile" role="option" data-cli="'+v+'" aria-selected="false" title="'+c.name+'">'+
      '<span class="ct-emblem">'+emb+'</span>'+
      '<span class="ct-body"><span class="ct-name">'+c.name+(c.tag?'<small>'+c.tag+'</small>':'')+'</span></span></button>';
  }).join('');
}
function defaultPromptFor(v){
  var c=CLIENTS[v]||{name:v};
  if(v==='mlx')return 'Help me set up LOCAL ClankeR inference with Apple MLX-LM and the Pi coding runner. Use the Apple MLX section on /contribute and its exact just recipes: contribute-mlx-serve, contribute-mlx-setup <model> --verify-tools, contribute-setup pi, contribute-mlx. Verify Apple Silicon, native Python >=3.10, macOS >=14, Pi >=1.4.0 and Docker Desktop host networking. Do not install packages, download weights, start inference, change memory settings or run the explicit tool probe without my consent. Never invent an mlx coding CLI or a hosted fallback. Hub: '+hubURL;
  return 'Help me contribute to this hive using '+c.name+' on my machine.\n'+
    'The hive hub is: '+hubURL+'\n\n'+
    'Please walk me through, step by step, using the official setup:\n'+
    '  1. Install the prerequisites (just, gh) for my OS.\n'+
    '  2. git clone -b {{HIVE_BRANCH}} https://github.com/hivecommons/hive && cd hive\n'+
    '  3. export HIVE_HUB='+hubURL+'\n'+
    '     For multiple hives, HIVE_HUB can be comma-separated when HIVE_REGISTRATION_TOKEN has matching tokens in the same order.\n'+
    '  4. just contribute-setup '+setupBackend(v)+'\n'+
    '  5. just contribute-hive '+setupBackend(v)+'\n\n'+
    'Explain what each step does before I run it, and stop if anything looks wrong.';
}
function syncBranded(){
  var v=sel.value;
  // Reflect selection on the tiles.
  if(tilesEl){
    var btns=tilesEl.querySelectorAll('.client-tile');
    for(var i=0;i<btns.length;i++){
      var on=btns[i].getAttribute('data-cli')===v;
      btns[i].classList.toggle('sel',on);
      btns[i].setAttribute('aria-selected',on?'true':'false');
    }
  }
  var c=CLIENTS[v]||{name:v};
  // Prompt block: (re)generate for a new client, preserve manual edits within one.
  if(promptText){
    if(promptForClient!==v||!promptEdited){
      promptText.value=defaultPromptFor(v);
      promptForClient=v;promptEdited=false;
    }
    if(promptTool)promptTool.textContent=c.name;
    if(promptTool2)promptTool2.textContent=c.name;
  }
  // "Open in" affordance — only for a client that documents a deep-link scheme.
  if(oiRow){
    if(c.deeplink){
      oiRow.classList.add('show');
      oiTitle.textContent=c.deeplink.label;
      oiLabel.textContent=c.deeplink.label;
      oiDesc.textContent=c.deeplink.desc||'';
      // Handoff carries the SAME editable prompt so the vendor chat opens on the
      // exact setup text shown here — kept in sync, never a stale URL blob.
      oiLink.setAttribute('href',c.deeplink.href((promptText&&promptText.value)||defaultPromptFor(v)));
    }else{
      oiRow.classList.remove('show');
      oiLink.setAttribute('href','#');
    }
  }
}
if(tilesEl){
  tilesEl.addEventListener('click',function(e){
    var t=e.target.closest?e.target.closest('.client-tile'):null;
    if(!t)return;
    var v=t.getAttribute('data-cli');
    if(v&&v!==sel.value){sel.value=v;modelInput.value='';}
    update();  // drives the copy block + syncBranded()
  });
}
if(promptText){
  promptText.addEventListener('input',function(){promptEdited=true;
    // keep the deep-link handoff in step with live edits
    var c=CLIENTS[sel.value];if(c&&c.deeplink&&oiLink)oiLink.setAttribute('href',c.deeplink.href(promptText.value));
  });
}
var pbCopy=document.getElementById('prompt-copy');
if(pbCopy&&promptText){
  pbCopy.addEventListener('click',function(){
    promptText.focus();promptText.select();
    var ok=false;try{ok=document.execCommand('copy')}catch(e){}
    if(!ok&&navigator.clipboard){navigator.clipboard.writeText(promptText.value).catch(function(){});ok=true;}
    pbCopy.textContent=ok?'Copied!':'Cmd+C';pbCopy.style.background='#16a34a';
    setTimeout(function(){pbCopy.textContent='Copy';pbCopy.style.background='#238636'},2000);
  });
}
buildTiles();
if(window.location.hash==='#apple-mlx'){sel.value='mlx';}
update();  // initial paint: copy block + branded UI in sync from first load
// ── end #2548 ───────────────────────────────────────────────────────────────
})();
</script>
</div>
<p style="color:var(--text-faint);font-size:.78rem;margin-top:var(--sp-4)">Containerized mode auto-detects docker, then podman &mdash; when both are present, Docker wins. Docker's daemon runs rootful (docker-group membership is effectively root on the host); Podman here runs rootless (user namespace via <code>--userns=keep-id</code>, SELinux labels). Force either explicitly with <code>export HIVE_CONTAINER_RUNTIME=podman</code> (or <code>docker</code>). Rootless Podman handling is best-effort today, not yet covered by CI &mdash; see <a href="https://github.com/hivecommons/hive/blob/HEAD/src/docs/podman-rootless-ci.md" target="_blank" style="color:var(--cc-accent)">docs/podman-rootless-ci.md</a>.</p>
<p style="color:var(--text-faint);font-size:.78rem;margin-top:var(--sp-4)">Don't see your CLI? <a href="https://github.com/hivecommons/hive/issues/new?title=CLI+request:+&labels=enhancement" target="_blank" style="color:var(--cc-accent)">Open an issue</a> and we'll add support for it.</p>
<div id="onboarding-help-links" class="help-links" aria-label="Help and community links"><h4>Help &amp; community</h4><div class="links"></div></div>
<div style="margin-top:var(--sp-7);display:flex;gap:var(--sp-5);flex-wrap:wrap">
<button type="button" id="goto-leaderboard-tab" class="hv-btn btn-secondary">🏆 View Leaderboard</button>
</div>
<div class="how">
<h3>What you bring vs. what the hive provides</h3>
<p><strong>You bring:</strong> Your GitHub account + CLI API tokens. With LiteLLM you bring your own proxy instead — Claude Code on your machine talks directly to your endpoint, and the hive never sees your endpoint or key. Issues and PRs are created under YOUR name.</p>
<p><strong>The hive provides:</strong> Work queue, task assignment, and coordination &mdash; ClankeR carries each task to your agent over a secure WebSocket. Your credentials never leave your machine.</p>
</div>
<div class="how">
<h3>Trust tiers</h3>
<table class="tier-table">
<tr><th>Tier</th><th>Unlocked at</th><th>Can do</th></tr>
<tr><td>Newcomer</td><td>Registration</td><td>Comment on issues</td></tr>
%s
<tr><td>Advisor</td><td>Registration</td><td>Review agent PRs</td></tr>
</table>
</div>
</div>
<div class="sidebar">
<div class="feed-header">
<span class="feed-dot"></span>
<h3>Live Activity</h3>
<span class="feed-count" id="feed-count"></span>
</div>
<div class="feed-scroll" id="activity-feed">
<div class="feed-empty">Watching for contributors...</div>
</div>
</div>
</div>
</div>
<!-- Management tab — operator admin CONTROLS only. Split out of the former
     single "Management & Operations" tab so controls (this panel) and monitoring
     (the Operations panel below) live apart. The admin block below is moved here
     verbatim; nothing about its gating, IDs, or endpoints changed. -->
<div class="tab-panel" id="tab-manage" role="tabpanel" aria-labelledby="ptab-manage">
<div class="ops">
<h1>Management</h1>
<p class="subtitle">Operator admin controls for the Contributor agent (ClankeR) fleet, mirrored from the Governor Hub configuration. Owner &amp; read-write only &mdash; a read viewer sees no controls here. Live monitoring of the fleet lives under the <strong>Operations</strong> tab.</p>

<!-- #2534 Operator admin controls. Hidden by default; shown only after /api/role
     reports owner or read-write. These mirror the Governor Hub config section
     (Suspend Contributions + the admission filters) and write through the SAME
     endpoint the Governor dialog uses (PUT /api/config/governor/hub), plus the
     existing per-contributor endpoints. The Governor Hub tab stays the canonical
     editor — this is a mirror for the clanker-ops context. -->
<div class="ops-card ops-admin" id="ops-admin">
<div class="ops-card-head"><span class="feed-dot"></span><h3>Operator admin controls</h3><span class="admin-badge" id="admin-role-badge"></span></div>
<div class="admin-body">
<p class="ops-note m-0">Mirrored from the Governor Hub configuration. Changes here write the same <code>Config.HubView().*</code> fields the Governor config dialog edits. Owner &amp; read-write only.</p>

<div class="admin-section-grid">
<section class="admin-section" aria-labelledby="admin-section-tokens">
<div class="admin-section-head"><h3 id="admin-section-tokens">Registration tokens</h3><p>Rotate tokens before expiry. Revocation disconnects relays but preserves trust; contributors recover with <code>hivectl contribute login</code>.</p></div>
<div id="admin-token-status" role="status"></div>
<div id="admin-token-list"></div>
<div class="admin-action-row"><button type="button" class="hv-btn btn-secondary" id="admin-token-refresh">Refresh token ages</button><button type="button" class="hv-btn btn-danger" id="admin-token-revoke-all">Revoke all registration tokens</button></div>
</section>
<section class="admin-section" aria-labelledby="admin-section-announcement">
<div class="admin-section-head"><h3 id="admin-section-announcement">Announcement</h3><p>Broadcast a short contributor announcement on Operations, Onboarding, profile, and relays. Empty text clears it.</p></div>
<div class="admin-form-stack announcement-admin">
<label for="admin-announcement-text">Contributor announcement</label>
<textarea class="admin-textarea admin-textarea--announcement" id="admin-announcement-text" maxlength="500" placeholder="e.g. Hive upgrade at 18:00 UTC; relays may reconnect automatically."></textarea>
<div class="admin-control-note">Stored as <code>hub.contribute_announcement</code>. The server rotates the announcement id when the text changes.</div>
<div class="admin-action-row"><select id="admin-announcement-level"><option value="info">Info</option><option value="warning">Warning</option></select><input type="datetime-local" id="admin-announcement-expires"><button type="button" class="hv-btn btn-primary admin-save" id="admin-announcement-save">Save announcement</button></div>
</div>
</section>

<section class="admin-section" aria-labelledby="admin-section-help-links">
<div class="admin-section-head"><h3 id="admin-section-help-links">Help &amp; community links</h3><p>Publish quick links for contributors, one per line as <code>Label | https://example</code>.</p></div>
<div class="admin-form-stack help-links-admin">
<label for="admin-help-links-text">Help &amp; community links</label>
<textarea class="admin-textarea admin-textarea--links" id="admin-help-links-text" maxlength="1200" placeholder="Chat with other contributors | https://hivecommons.dev/discord&#10;Contributor docs | https://github.com/hivecommons/hive/blob/v5/src/docs/contributor-relay.md"></textarea>
<div class="admin-control-note">Stored as <code>contribute.help_links</code>. Use <code>https://hivecommons.dev/discord</code> for contributors; <code>https://discord.com/channels/server/channel</code> only opens for people already in that server.</div>
<div class="admin-action-row"><button type="button" class="hv-btn btn-primary admin-save" id="admin-help-links-save">Save help links</button></div>
</div>
</section>

<section class="admin-section" aria-labelledby="admin-section-fleet">
<div class="admin-section-head"><h3 id="admin-section-fleet">Fleet controls</h3><p>Immediate operational switches for contribution assignment, wall visibility, assignment policy, and cooldown gating.</p></div>
<div class="admin-toggle-grid">
<div class="admin-toggle">
<div class="admin-switch" id="admin-suspend-switch" data-key="contribute_suspended"></div>
<div><div class="admin-toggle-label">Suspend contributions</div><div class="admin-toggle-sub">Stop assigning tasks. Connected contributor agents stay online but idle.</div></div>
</div>
<div class="admin-toggle">
<div class="admin-switch" id="admin-wall-switch" data-key="contribute_wall_enabled"></div>
<div><div class="admin-toggle-label">Contributor wall</div><div class="admin-toggle-sub">Opt in to the public Operations wall. Off by default; posts are retained for the configured window.</div></div>
</div>
<div class="admin-toggle">
<div class="admin-switch" id="admin-skip-switch" data-key="contribute_skip_assigned_to_others"></div>
<div><div class="admin-toggle-label">Skip issues assigned to others</div><div class="admin-toggle-sub">Never serve an issue already assigned to a different GitHub user.</div></div>
</div>
<div class="admin-toggle">
<div class="admin-switch" id="admin-cooldown-switch" data-key="contribute_cooldown_enabled"></div>
<div><div class="admin-toggle-label">Task cooldown</div><div class="admin-toggle-sub">After a task completes with a verified PR, keep that issue out of the queue for the period below. Off = no cooldown gating. Failure quarantine is separate and always on.</div></div>
</div>
<div class="admin-field admin-nested-field" id="admin-cooldown-hours-wrap">
<label for="admin-cooldown-hours">Cooldown period (hours) <span style="color:var(--text-faint)">— 168 = one week (default). Range 1&ndash;8760.</span></label>
<div class="admin-inline-input"><input type="number" id="admin-cooldown-hours" min="1" max="8760"><span class="admin-unit">hours</span></div>
<!-- Live tally of issues currently within their cooldown window (#2649 companion),
     hydrated by ccRenderCooldownCount from the fleet payload. Hidden when 0. -->
<div id="admin-cooldown-count" class="admin-toggle-sub" style="margin-top:var(--sp-2);display:none"></div>
</div>
</div>
</section>

<section class="admin-section" aria-labelledby="admin-section-admission">
<div class="admin-section-head"><h3 id="admin-section-admission">Admission filters</h3><p>The queue-shaping levers. Deny (default) skips matches; Allow serves only matches.</p></div>
<div class="admin-filter-grid">
<div class="admin-field" id="admin-filter-titles"></div>
<div class="admin-field" id="admin-filter-authors"></div>
<div class="admin-field" id="admin-filter-labels"></div>
<div class="admin-field">
<label for="admin-needs-decision-label">Maintainer-decision label <span style="color:var(--text-faint)">&mdash; applied when a relay reports <code>no_work_needed — decision:</code>. Empty disables relay labelling.</span></label>
<input type="text" id="admin-needs-decision-label" placeholder="needs-decision">
<div class="admin-toggle-sub">Stored as <code>hub.contribute_needs_decision_label</code>; matching labels are skipped by the contribute queue until a human removes them.</div>
</div>

<div class="admin-field">
<label>Allowed models <span style="color:var(--text-faint)">— wildcards (*) and /regex/. Empty = allow all.</span></label>
<div class="admin-chips" id="admin-allow-models"></div>
<div class="admin-addrow"><input type="text" id="admin-allow-model-input" placeholder="e.g. claude-opus*, /gemini-\d/"><button class="hv-btn btn-primary" type="button" id="admin-add-model">Add</button></div>
<div class="admin-toggle" style="padding-top:var(--sp-4)"><div class="admin-switch" id="admin-reject-switch" data-key="contribute_reject_unknown_models"></div><div class="admin-toggle-sub">Reject unknown models at connect time (only when the allowlist is non-empty).</div></div>
</div>
</div>
</section>

<section class="admin-section admin-section--wide" aria-labelledby="admin-section-repos">
<div class="admin-section-head"><h3 id="admin-section-repos">Repos for Contribute</h3><p>Which repos feed the contribute queue. A repo is enabled unless toggled off. Mirrors the Governor Hub repo list; persists as <code>disabled_repos</code>.</p></div>
<div id="admin-repos"></div>
</section>

<section class="admin-section admin-section--wide" aria-labelledby="admin-section-tiers">
<div class="admin-section-head"><h3 id="admin-section-tiers">Tier access &amp; rate limits</h3><p>Per-tier managed-queue limits. Enable/disable a tier and set tasks per hour / per day / concurrent. 0 means unlimited. Persists as <code>tier_limits</code> + <code>disabled_tiers</code>.</p></div>
<div id="admin-tiers"></div>
</section>

<section class="admin-section" aria-labelledby="admin-section-save">
<div class="admin-section-head"><h3 id="admin-section-save">Save configuration</h3><p>Persist queued filter, repo, and tier edits after immediate fleet toggles have already applied.</p></div>
<button type="button" class="hv-btn btn-primary admin-save" id="admin-save-btn" disabled>Save filters</button>
<p class="admin-note" id="admin-save-hint">Suspend / skip toggles apply immediately. Filter edits apply on Save. Both persist through <code>PUT /api/config/governor/hub</code>.</p>
</section>

<section class="admin-section" aria-labelledby="admin-section-wall">
<div class="admin-section-head"><h3 id="admin-section-wall">Wall moderation</h3><p>Review flagged Operations wall posts and contributor mutes.</p></div>
<div id="admin-wall-flags"><div class="ops-empty">Enable the wall to review flagged posts and mutes.</div></div>
</section>
</div>
</div>
</div>
</div>
</div>
<!-- Operations tab — MONITORING. The connected contributor agents list (with its per-row
     trust / Revoke / Remove controls, still owner/read-write gated), Fleet work
     queue, and the read-only Pipeline & policy panel. Split out of the former
     "Management & Operations" tab; the admin CONTROLS moved to the Management
     panel above, everything here stayed put. -->
<div class="tab-panel" id="tab-ops" role="tabpanel" aria-labelledby="ptab-ops">
<div class="ops">
<h1>Operations</h1>
<div class="ops-layout-live" id="ops-layout-live" aria-live="polite" aria-atomic="true"></div>
<div id="operator-message-banner-ops"></div>
<p class="subtitle" style="font-size:.95rem">A live view over the Contributor agent (ClankeR) fleet and its in-flight work. The panels below surface what this hive already knows; the per-contributor trust / revoke / remove controls are owner &amp; read-write only. Admin controls (suspend, admission filters) live under the <strong style="color:var(--text)">Management</strong> tab.</p>
<div id="ops-announcement" class="announcement-banner" role="status"><span class="ann-level"></span><span class="ann-text"></span><button class="hv-btn btn-secondary" type="button" data-action="dismiss-announcement" aria-label="Dismiss announcement">&times;</button></div>
<div id="ops-help-links" class="help-links" aria-label="Help and community links"><h4>Help &amp; community</h4><div class="links"></div></div>

<!-- Two-region shell: a MAIN area (fleet / pipeline / queue / my-work) beside a
     dedicated full-height DEV-LOG RAIL (chat/notifications-panel style). The rail is
     collapsible; collapsing widens the main area to reclaim the space. Open by
     default; the collapse state persists in localStorage (hive.ops.devlog.collapsed)
     and is honoured on load. On narrow viewports the rail drops below the main area
     (see the .ops-shell media query) so the page never scrolls horizontally. -->
<div class="ops-shell" id="ops-shell">
<div class="ops-main">
<div class="ops-grid" id="ops-grid">
<div class="ops-region" data-ops-region="left" id="ops-left-column">
<div class="ops-card card-accent" data-ops-card="clankers">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Connected contributor agents (ClankeR) card" aria-pressed="false">⠿</button><span class="feed-dot"></span><h3>Connected contributor agents (ClankeR)</h3><span class="ops-card-count count-strong" id="clanker-count"></span><!-- 7-day fleet-size trend (#persistent-history) --><span class="spark spark-inline" id="spark-fleet" title="Connected contributor agents (ClankeR), last 7 days (hourly)"></span></div>
<!-- Army roster header: live count + at-a-glance status split, fed by the fleet snapshot. -->
<div class="cc-who" id="cc-who" hidden></div>
<div class="cc-army" id="cc-army" role="group" aria-label="Your army: show only relays with this status">
  <button type="button" class="cc-army-stat working" data-status="working" aria-pressed="false"><span class="dot"></span><b id="cc-army-working">0</b>&nbsp;working</button>
  <button type="button" class="cc-army-stat reviewing" data-status="reviewing" aria-pressed="false"><span class="dot"></span><b id="cc-army-reviewing">0</b>&nbsp;reviewing</button>
  <button type="button" class="cc-army-stat idle" data-status="idle" aria-pressed="false"><span class="dot"></span><b id="cc-army-idle">0</b>&nbsp;idle</button>
</div>
<div class="cc-q-search" id="clanker-search-wrap">
  <span class="cc-q-search-ic" aria-hidden="true">&#x1F50D;</span>
  <input type="text" id="clanker-search" placeholder="Name, role, model, repo or #number" aria-label="Filter contributor agents" autocomplete="off" spellcheck="false">
  <button type="button" class="hv-btn btn-icon btn-sm cc-q-search-clear" id="clanker-search-clear" aria-label="Clear filter" title="Clear filter">&times;</button>
</div>
<label class="clanker-sort">Sort <select class="hv-btn btn-secondary btn-sm" id="clanker-sort"><option value="oldest">Longest connected</option><option value="newest">Newest connected</option><option value="status">Working first</option><option value="name">Name</option></select></label>
<div class="clanker-shown" id="clanker-shown" hidden><span id="clanker-shown-text"></span><button type="button" class="clanker-link" id="clanker-show-all">Show all</button></div>
<div id="clanker-list"><div class="ops-empty">Loading fleet&hellip;</div></div>
</div>
<div class="ops-card mt-7" data-ops-card="pipeline">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Pipeline and policy card" aria-pressed="false">⠿</button><h3>Pipeline &amp; policy</h3><!-- Tasks-completed/hour throughput trend (#persistent-history) --><span class="spark spark-inline" id="spark-throughput" title="Tasks completed per hour, last 7 days"></span></div>
<div style="padding:var(--sp-6) var(--sp-7)">
<div class="pipeline">
<span class="pipe-node">opened</span><span class="pipe-arrow">&rarr;</span>
<span class="pipe-node">review <span class="lgtm">[lgtm]</span></span><span class="pipe-arrow">&rarr;</span>
<span class="pipe-node">approved</span><span class="pipe-arrow">&rarr;</span>
<span class="pipe-node">merged</span>
</div>
{{ACCEPTED_MODELS_OPERATIONS}}
<div id="policy-body"><div class="ops-empty">Loading policy&hellip;</div></div>
<!-- Owner-facing Label interests roster (#2637). The contributor editor (#cc-interests)
     and the per-clanker "prefers:" mirror only surface interests to the contributor
     themselves / on a connected row; this gives the OWNER an actionable aggregate:
     which labels the connected contributors subscribe to, and who — so the owner can
     label matching issues to route work ("I have nvidia contributors, so I'll label
     nvidia issues"). Always shows the explainer (even with an empty roster) so the
     owner knows the feature exists; the aggregate is hydrated each poll by
     ccRenderInterestRoster() from the fleet payload's per-clanker label_interests. -->
<div class="label-affinity" id="label-affinity">
<div class="label-affinity-head">
<span class="label-affinity-title">Contributor label interests</span>
<span class="info-affordance">
<button type="button" class="info-btn" id="affinity-info-btn" aria-haspopup="true" aria-expanded="false" aria-controls="affinity-info-pop" aria-label="What are label interests?" title="What are label interests?">&#9432;</button>
<div class="info-pop" id="affinity-info-pop" role="tooltip" hidden>
<h4>What are label interests?</h4>
Contributors subscribe to labels (e.g. <code>nvidia</code>) so matching issues are highlighted and routed to them &mdash; a soft hint, nothing is hidden. Label an issue to steer it toward the contributors who asked for that kind of work.
</div>
</span>
</div>
<div class="label-affinity-body" id="label-affinity-body"><div class="ops-empty">Loading interests&hellip;</div></div>
</div>
<p class="ops-note">Merge automation advances a PR when CI is green and a maintainer signals <code>/approve</code> or <code>lgtm</code>; a <code>do-not-merge</code> label blocks it. This panel displays the configured admission posture &mdash; it does not change it.</p>
</div>
</div>
</div>
<div class="ops-left-resize" id="ops-left-resize" role="separator" aria-orientation="vertical" aria-controls="ops-left-column" aria-label="Resize left column" tabindex="0" title="Drag to resize, double-click to reset"></div>
<div class="ops-region" data-ops-region="main" id="ops-main-column">
<!-- Command center: FLEET WORK (in-flight items across the hive, filterable down
     to the viewer's own) stacked above the READY-WORK QUEUE (issues waiting to be
     picked off, top = next up), and the live DEV-LOG (a running chat log of the
     development, now in the rail). Both panels are fed by REAL events — the queue
     from ActionableIssues (the same set selectTask offers from), Fleet work from
     the fleet snapshot. All read-only except the queue's owner/read-write
     drag-reorder. Panel order: Fleet work first, then Ready-work queue — a pure
     vertical swap, no id/behavior change. -->
<!-- Your contribution (#6543): the signed-in contributor's OWN numbers — issues
     worked in the last 24h and all-time, how many of those produced a pull
     request (24h and all-time, #7894), and how many failed. "Tasks completed" alone cannot tell a session
     that shipped fourteen pull requests from one that returned no_work_needed
     fourteen times, and the PR count is also what auto-promotion actually reads,
     so showing it tells a contributor what they are being measured on instead of
     leaving them to count their own PRs on GitHub. Every field already existed on
     ContributorProfile; nothing here is a new measurement. Starts hidden and is
     revealed by ccLoadMine() once the server has answered — with the tiles for a
     registered contributor, and otherwise with a .me-signin line saying WHY there
     are no numbers (#6937). It used to stay hidden for an anonymous viewer, which
     made an identity-dependent panel indistinguishable from a page that simply
     had nothing more to say. -->
<div class="ops-card" id="cc-mine-card" data-ops-card="mine" style="display:none;margin-bottom:var(--sp-7)">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Your contribution card" aria-pressed="false">⠿</button><h3>Your contribution</h3><span class="ops-card-count" id="cc-mine-tier"></span><!-- Your own completions/hour, last 7 days. Same series as the quota trend;
     hydrated by ccMetricsPoll once metrics and identity have both loaded. --><span class="spark spark-inline" id="spark-mine" title="Your completions per hour, last 7 days"></span></div>
<div class="cc-mine" id="cc-mine-body"><div class="ops-empty">Loading your stats&hellip;</div></div>
<p class="ops-note" id="cc-mine-note" style="padding:0 20px 14px;margin:var(--sp-0)"></p>
</div>
<!-- Your assignments (#13454): the hub's own record of the signed-in contributor's
     relay work — the relay_* audit rows (assigned, accepted, token minted, completed,
     revoked, ...) whose user is the caller's GitHub login, read through
     GET /api/audit?contributor=<login>. Read-only, and role-gated by that endpoint:
     the card stays hidden for an anonymous viewer or a role the audit log refuses. -->
<div class="ops-card cc-assign-card" id="cc-assign-card" data-ops-card="assignments" hidden>
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Your assignments card" aria-pressed="false">⠿</button><h3>Your assignments</h3><span class="ops-card-count" id="cc-assign-count"></span></div>
<ul class="cc-assign-list" id="cc-assign-body"><li class="ops-empty">Loading your assignments&hellip;</li></ul>
<p class="ops-note cc-assign-note">The hub's audit trail of your relay sessions and tasks, newest first. Read-only.</p>
</div>
<div class="ops-card" id="cc-wall-card" data-ops-card="wall" style="display:none;margin-bottom:var(--sp-7)">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Contributor wall card" aria-pressed="false">⠿</button><h3>Contributor wall</h3><span class="ops-card-count" id="cc-wall-count"></span></div>
<form class="runs-lookup" id="cc-wall-form" autocomplete="off" style="display:none;padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-strong)">
<input type="text" id="cc-wall-text" maxlength="500" placeholder="Share a model/setup note (plain text, 500 chars)" aria-label="Wall post">
<input type="text" id="cc-wall-model" placeholder="model tag (optional)" aria-label="Model tag" style="max-width:180px">
<button type="submit" class="hv-btn btn-secondary btn-sm admin-act">Post</button>
</form>
<div class="runs-list" id="cc-wall-list"><div class="ops-empty">Loading wall&hellip;</div></div>
</div>
<!-- Most effective models (#8488): public-safe aggregate ranking built from the
     Governor PR rework data (#8487) plus the contributor task-run log. It shows
     only model/CLI aggregates — no contributor names or tokens — and splits
     small samples into "Not enough data yet" so a one-lucky-PR model does not
     lead the ranked list. -->
<div class="ops-card mb-7" id="effective-models-card" data-ops-card="models">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Most effective models card" aria-pressed="false">⠿</button><span class="feed-dot"></span><button type="button" class="ops-card-collapse-toggle section-header-toggle" id="effective-models-toggle" aria-expanded="false" aria-controls="effective-models-body" data-ops-section="effective-models-card" data-ops-default-collapsed title="Expand panel"><span class="section-chevron collapsed" aria-hidden="true">▼</span><span class="ops-card-title">Most effective models</span></button><span class="ops-card-count" id="effective-models-count"></span></div>
<div class="section-body collapsed" id="effective-models-body">
<div class="effective-controls" role="group" aria-label="Effective model filters">
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-eff-window="7d">7d</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-window="30d">30d</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-window="all">All</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-halflife="off" title="No recency weighting: every PR and run counts equally">Half-life off</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-halflife="7d" title="Each PR and run contributes 0.5^(age/7d) to the counts behind the score, so old records weigh less">7d half-life</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-halflife="14d" title="Each PR and run contributes 0.5^(age/14d) to the counts behind the score, so old records weigh less">14d half-life</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-halflife="30d" title="Each PR and run contributes 0.5^(age/30d) to the counts behind the score, so old records weigh less">30d half-life</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-eff-filter="all">All work</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-filter="contributor" title="Only pull requests that came from a contributor relay's run">Contributor relays</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-filter="hive" title="Only pull requests this hive's own agents opened">Hive agents</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-eff-sort="raw" title="Rank by the raw score">Raw</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-sort="adjusted" title="Rank by the score adjusted for how hard each model's tasks were">Difficulty-adjusted</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-eff-failures="model" title="Charge the score only with failures the model caused (task failures); setup failures move to the setup reliability column">Model-attributable only</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-failures="all" title="Charge every recorded failure to the model, as this card did before failure attribution">Count all failures</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-eff-rank="success" title="Rank by today's composite: the Wilson lower bound of first-pass merges times one minus the upper bounds of the failure and nothing-to-ship rates">Rank: success</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-rank="quality" title="Success times one minus the Wilson upper bounds of the maintainer-edit and 14-day revert rates">Rank: quality</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-rank="cost" title="Success divided by tokens per merged PR; rows with unknown usage stay under Not enough data">Rank: cost</button>
</div>
<div class="effective-controls" role="group" aria-label="Minimum sample and grouping">
  <label class="effective-sample-label">Min sample <select class="hv-btn btn-secondary btn-sm" id="effective-min-sample" aria-label="Minimum sample"><option value="5">5</option><option value="25">25</option><option value="50">50</option><option value="100">100</option><option value="200">200</option><option value="custom">custom&hellip;</option></select></label>
  <input type="number" class="hv-btn btn-secondary btn-sm effective-sample-custom" id="effective-min-sample-custom" min="1" max="1000" step="1" aria-label="Custom minimum sample" hidden>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-basis="merged_prs" title="Count the minimum sample in merged PRs">merged PRs</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-basis="runs" title="Count the minimum sample in recorded runs">runs</button>
  <span class="ops-filters__sep" aria-hidden="true"></span>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-group="model" title="One row per model: every effort and run configuration rolled up">Collapse</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-eff-group="model_effort_config" title="One row per model, reasoning effort and run configuration">Split</button>
</div>
<div class="ops-note effective-sample-note" id="effective-models-sample-note" role="status" hidden></div>
<!-- Verdict summary (#22628): the same verdicts, reasons and numbers as
     Governor > PRs by model and MCP pr_models_read, from one server builder
     keyed on the window only. -->
<div id="effective-models-verdicts" class="effective-verdicts"></div>
<div id="effective-models-ranked"><div class="ops-empty">Loading effective models&hellip;</div></div>
<p class="ops-note" style="padding:10px 20px 14px;margin:var(--sp-0)">Ranked by the Wilson lower bound of first-pass merge rate, times one minus the upper bounds of the failure and nothing-to-ship rates, so a few clean runs count for less than many. Rows below the sample threshold are listed under <b>Not enough data yet</b>; every number is an aggregate for model + CLI. Run columns come from the contributor task-run log only; &mdash; means no runs were recorded, not a measured 0%%. Runs the contributor's own AI account refused (quota, login) are left out of the run columns and the failure rate. By default only failures the model caused (task failures) enter the failure rate and the score; environment and unclassified failures are shown as <b>setup reliability</b> instead, and the toggle restores the old count-everything view. <b>By run configuration</b> counts each run and PR once under its executor, prewalk planner and advisor; records without that metadata are shown as legacy / unknown, and runs whose relay does not report prewalk/advisor (every backend but Oh My Pi) as <b>roles not reported</b>; neither is ever counted as solo. Ranked rows are grouped into <b>tiers</b>: rows whose score intervals overlap the tier leader's share a tier, and differences within a tier are not significant. <b>Evidence</b> counts the distinct contributors, repos and run configurations behind a row; <b>single setup</b> marks a row where one contributor or configuration produced most of it. <b>Difficulty</b> is the row's merged PRs as easy / medium / hard / unknown. <b>Token columns</b> (e / p / a under each value: executor, prewalk, advisor; the per-PR split also names the roles) come only from runs whose relay reported usage; a dash or unknown means no run reported usage, not a measured 0, and <b>cost per merged PR</b> is derived from the hub's list-price tables only when every role's model is priced. A row marked <b>%% of turns on other models</b> spent at least a fifth of its recorded turns (and at least ten) on models other than the row&rsquo;s — subagents and mid-run switches, from the relay&rsquo;s own session records; the score still credits the row&rsquo;s model alone. <a class="effective-link" href="https://github.com/hivecommons/hive/blob/{{HIVE_BRANCH}}/docs/model-rankings.md" target="_blank" rel="noopener">How rankings work</a>. <span id="effective-models-coverage"></span></p>
</div>
</div>
<!-- Head-to-head (eval) (#22316): injected by the EVAL_HEAD_TO_HEAD_CARD
     pre-pass below (braces omitted here so the substitution leaves this
     comment alone) — the card ships only while evaluation mode is switched
     on (hub.contribute_eval_enabled, #28741); with it off the replacement
     is empty, so neither the card nor its results request reaches the page. -->
{{EVAL_HEAD_TO_HEAD_CARD}}
<!-- Contributor PR outcomes (#24054): per-contributor PR totals, 14-day
     revert rate, and outside-the-queue share over the same PR history and
     window as Most effective models. Collapsed by default; fetched on expand. -->
<div class="ops-card mb-7" id="contributor-outcomes-card" data-ops-card="contributor-outcomes">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Contributor PR outcomes card" aria-pressed="false">⠿</button><span class="feed-dot"></span><button type="button" class="ops-card-collapse-toggle section-header-toggle" id="contributor-outcomes-toggle" aria-expanded="false" aria-controls="contributor-outcomes-body" data-ops-section="contributor-outcomes-card" data-ops-default-collapsed title="Expand panel"><span class="section-chevron collapsed" aria-hidden="true">▼</span><span class="ops-card-title">Contributor PR outcomes</span></button><span class="ops-card-count" id="contributor-outcomes-count"></span></div>
<div class="section-body collapsed" id="contributor-outcomes-body">
<div class="effective-controls" role="group" aria-label="Contributor outcome window">
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip active" data-contrib-out-window="7d">7d</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-contrib-out-window="30d">30d</button>
  <button type="button" class="hv-btn btn-secondary btn-sm effective-chip" data-contrib-out-window="all">All</button>
</div>
<div id="contributor-outcomes-rows"><div class="ops-empty">Loading contributor PR outcomes&hellip;</div></div>
<p class="ops-note ops-note-inset">Counts every PR in the attributed history per contributor, including PRs registered contributors opened <b>outside the queue</b> (no claim, no run, no model attribution). <b>Reverted 14d</b> uses the same 14-day window and revert detection as Most effective models: merged PRs younger than 14 days stay out of the denominator. <span id="contributor-outcomes-coverage"></span></p>
</div>
</div>
<!-- Fleet work (#6945): this panel was titled "My work" while rendering the work
     of EVERY connected clanker to every visitor, anonymous ones included — the
     data comes from the public /api/contribute/fleet snapshot and renderWork
     never consulted an identity. Nothing about the data was wrong (a fleet-wide
     view is the operator's view of their hive), but the possessive title claimed
     a scope the contents did not honour, directly above "Your contribution",
     which genuinely IS per-viewer. So the title now names what the panel holds,
     and the scope the old title promised became a real, selectable filter:
     All / Mine, alongside the existing status filters, on the same row. -->
<div class="ops-card" data-ops-card="work">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Fleet work card" aria-pressed="false">⠿</button><h3>Fleet work</h3><span class="ops-card-count" id="work-count"></span></div>
<!-- Search (#28672): a VIEW filter over the rows the buttons below select, the
     same box and look as the Ready-work queue's. It sits between the card's
     title and the filter buttons, as the approved look in the issue shows, and
     outside .ops-filters and outside #work-list, so the 4-second repaint never
     touches its text or cursor. -->
<div class="cc-q-search" id="work-search-wrap">
  <span class="cc-q-search-ic" aria-hidden="true">&#x1F50D;</span>
  <input type="text" id="work-search" placeholder="Filter by repo, number, title, or who works on it&hellip;" aria-label="Filter Fleet work" autocomplete="off" spellcheck="false">
  <button type="button" class="hv-btn btn-icon btn-sm cc-q-search-clear" id="work-search-clear" aria-label="Clear filter" title="Clear filter">&times;</button>
</div>
<div class="ops-filters" role="tablist">
<button class="hv-btn btn-secondary btn-sm ops-filter active" data-filter="all">All <span class="ops-chip-count"></span></button>
<button class="hv-btn btn-secondary btn-sm ops-filter" data-filter="active">Active <span class="ops-chip-count"></span></button>
<button class="hv-btn btn-secondary btn-sm ops-filter" data-filter="new" title="Fresh work running now: an issue a contributor agent or hive agent is working on, not a PR repair or a review">New work <span class="ops-chip-count"></span></button>
<button class="hv-btn btn-secondary btn-sm ops-filter" data-filter="rework" title="PR repairs running now: a contributor agent's dispatched fix-pr or rework of its own PR, or a hive agent fixing a PR at stage/070-fixing or stage/074-adopted-by-hive">Reworking PRs <span class="ops-chip-count"></span></button>
<button class="hv-btn btn-secondary btn-sm ops-filter" data-filter="review" title="Review requests, including PRs a hive reviewer is reviewing now">Review requests <span class="ops-chip-count"></span></button>
<button class="hv-btn btn-secondary btn-sm ops-filter" data-filter="done">Done <span class="ops-chip-count"></span></button>
<!-- Scope chips. A SEPARATE class from .ops-filter (they share styling, not
     wiring): the status handler deactivates every .ops-filter it finds, so
     folding these in would make picking "Mine" silently clear the status
     filter. data-scope=mine stays clickable while anonymous on purpose — the
     empty state is what tells a signed-out viewer that signing in fills it. -->
<span class="ops-filters__sep" aria-hidden="true"></span>
<button class="ops-scope active" data-scope="all" title="Work from every connected contributor agent and every hive agent holding an issue or PR">Everyone <span class="ops-chip-count"></span></button>
<button class="ops-scope" data-scope="hive" title="Only the hive's own agents, while each holds an issue or PR">Hive <span class="ops-chip-count"></span></button>
<button class="ops-scope" data-scope="contributor" title="Only contributors doing ordinary contributor work. A relay acting as one of the hive's agent roles is under Acting as agent">Contributor <span class="ops-chip-count"></span></button>
<button class="ops-scope" data-scope="acting" title="Only contributor relays acting as one of the hive's agent roles, such as scanner or reviewer">Acting as agent <span class="ops-chip-count"></span></button>
<button class="ops-scope" data-scope="mine" title="Only the work running under your GitHub account">Mine <span class="ops-chip-count"></span></button>
</div>
<div class="work-list" id="work-list"><div class="ops-empty">Loading work&hellip;</div></div>
</div>
<!-- Contributor run history (#7317). The per-run records behind run-stats,
     looked up BY LOGIN rather than hung off a fleet row, because the operator
     who needs this is usually looking at a contributor that has already
     dropped off: the fleet row is gone, the activity rail has scrolled, and
     the run log is the only thing left that says why. The "history" link on a
     fleet row just fills this box. Reasons are public; pane output is served
     only to owner/read-write viewers (the server strips it, this only says so). -->
<div class="ops-card mt-7" id="runs-card" data-ops-card="runs">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Contributor run history card" aria-pressed="false">⠿</button><h3>Contributor run history</h3><span class="ops-card-count" id="runs-count"></span></div>
<form class="runs-lookup" id="runs-lookup" autocomplete="off">
<input type="text" id="runs-user" name="username" placeholder="GitHub login, e.g. from the log rail" aria-label="Contributor GitHub login" spellcheck="false">
<button type="submit" class="hv-btn btn-secondary btn-sm admin-act" id="runs-go">Look up</button>
</form>
<div id="runs-message-actions"></div>
<div class="runs-list" id="runs-list"><div class="ops-empty">Enter a contributor&rsquo;s login to see their recent runs: outcome, duration, the failure reason, and &mdash; for owners &mdash; what was on the agent&rsquo;s terminal when it stopped.</div></div>
</div>
<!-- Hub decisions (#7330, item 4 of #7317). The other half of the conversation:
     the moments the hub REFUSED, FENCED or IGNORED something the relay sent.
     Until now those were slog lines on the hub's stdout and nowhere else, so a
     contributor whose reports were being silently dropped looked exactly like
     one whose relay never sent any. Filled by the SAME login lookup as the run
     history above — the operator asks one question, not two.
     Owner/read-write only (the entries carry generation numbers, lease identity
     and configured rate limits); a 403 renders as a gate notice, not an error.
     In-memory only: an empty list means "nothing since the hub started", which
     the card says out loud so a post-restart blank is not read as innocence. -->
<div class="ops-card mt-7" id="decisions-card" data-ops-card="decisions">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Hub decisions card" aria-pressed="false">⠿</button><h3>Hub decisions</h3><span class="ops-card-count" id="decisions-count"></span></div>
<div class="dec-list" id="decisions-list"><div class="ops-empty">Look up a contributor above to see what the hub decided about them: reports it fenced as stale, tasks it took back, and times it declined to hand out work.</div></div>
</div>
<div class="ops-card card-accent mt-7" data-ops-card="queue">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Ready-work queue card" aria-pressed="false">⠿</button><span class="feed-dot"></span><h3>Ready-work queue</h3><span class="ops-card-count" id="queue-count"></span><!-- Resume-all (#queue-hold): bulk-clears the operator hold set. Hidden by default;
     ccRenderResumeAll() reveals it only for an owner/read-write viewer when at least
     one issue is on hold. Themed confirmation via adminConfirm; never browser-native. --><button type="button" class="hv-btn btn-secondary btn-sm queue-resume-all-btn" id="queue-resume-all-btn" style="display:none" title="Resume every held issue">&#x25B6; Resume all</button><!-- Cooldown explainer (#2649 companion): a circled-i affordance whose popover
     explains what "in cooldown" in the count means and how an issue lands there.
     Numbers here are the REAL server constants (168h with-PR, ~4h no-PR, ~6h
     quarantine after 3 consecutive failures) — keep them in sync with
     completedTaskCooldownHours / completedNoPRCooldownHours / quarantineCooldownHours
     / consecutiveFailureQuarantineThreshold in contribute_ws.go. -->
<span class="info-affordance">
<button type="button" class="info-btn" id="cooldown-info-btn" aria-haspopup="true" aria-expanded="false" aria-controls="cooldown-info-pop" aria-label="What is cooldown?" title="What is cooldown?">&#9432;</button>
<div class="info-pop" id="cooldown-info-pop" role="tooltip" hidden>
<h4>What is cooldown?</h4>
Cooldown briefly holds a just-worked issue out of the ready queue so it isn&rsquo;t instantly re-offered while a PR settles. An issue enters cooldown when it is:
<ul>
<li>completed <b>with a verified PR</b> &mdash; held for the full cooldown period (default <code>168h</code> / 7 days, configurable in Management &rarr; Task cooldown).</li>
<li>completed with <b>no PR</b> &mdash; held ~<code>4h</code>.</li>
<li><b>failed</b> &mdash; a short cooldown; after <code>3</code> consecutive failures the issue is quarantined for ~<code>6h</code>.</li>
</ul>
It clears automatically when the period elapses. An operator can shorten or disable the with-PR period in the Management tab.
</div>
</span><!-- 7-day queue-depth trend (#persistent-history), hydrated by ccMetricsPoll --><span class="spark spark-inline" id="spark-queue" title="Ready-work queue depth, last 7 days (hourly)"></span>
<!-- #queue-suspend-btn is the SAME logical control as the Management "Suspend
     contributions" switch (#admin-suspend-switch) — not a related toggle, the
     identical Config.HubView().ContributeSuspended state surfaced a second place. Both
     read/write through setContributeSuspended(), which is the single source of
     truth for the PUT + both render updates (see below). Hidden until initAdmin()
     resolves owner/read-write; a read viewer still sees the status pill next to it
     (#queue-suspend-pill), which is read-only info. -->
<span id="queue-suspend-wrap">
<span class="pill pill-passed" id="queue-suspend-pill" style="display:none">active</span>
<button type="button" class="hv-btn btn-icon btn-sm queue-suspend-btn btn-secondary" id="queue-suspend-btn" title="Pause contributions" aria-label="Pause contributions" style="display:none"><span id="queue-suspend-icon"><svg viewBox="0 0 12 12" aria-hidden="true"><rect x="2.5" y="2" width="2.4" height="8" rx="0.6"/><rect x="7.1" y="2" width="2.4" height="8" rx="0.6"/></svg></span></button>
</span>
<span class="cc-live stale" id="cc-live"><span class="cc-live-dot"></span><span id="cc-live-label">connecting</span></span></div>
<div class="cc-q-excluded-note" id="queue-excluded-note" hidden></div>
<!-- Playlist-style SEARCH (#2592). A pure VIEW filter over the loaded queue
     (repo / number / title / label, case-insensitive, live) — it never changes
     the persisted order, only what is shown. Read-only, so visible to everyone. -->
<div class="cc-q-search" id="cc-q-search-wrap">
  <span class="cc-q-search-ic" aria-hidden="true">&#x1F50D;</span>
  <input type="text" id="cc-q-search" placeholder="Filter queue by repo, number, title, or label&hellip;" aria-label="Filter the ready-work queue" autocomplete="off" spellcheck="false">
  <button type="button" class="hv-btn btn-icon btn-sm cc-q-search-clear" id="cc-q-search-clear" aria-label="Clear filter" title="Clear filter">&times;</button>
</div>
<div class="cc-q-filternote" id="cc-q-filternote" style="display:none"></div>
<!-- My label interests (#2637): a signed-in contributor's OPT-IN set of labels they
     can help with. Matching issues are highlighted and floated to the top of THIS
     viewer's queue. Soft signal — nothing is filtered out, so leaving it empty just
     shows the shared queue. Hidden until the viewer is known to have a contributor
     profile (populated by ccApplyInterests from the /api/contribute/queue response). -->
<div class="cc-interests" id="cc-interests" style="display:none">
  <div class="cc-interests-head">
    <span class="cc-interests-title">My label interests</span>
    <span class="cc-interests-hint">Issues with these labels are highlighted and shown first for you. Soft signal &mdash; nothing else is hidden.</span>
  </div>
  <div class="cc-interests-chips" id="cc-interests-chips"></div>
  <div class="cc-interests-add">
    <input type="text" id="cc-interests-input" placeholder="e.g. nvidia" aria-label="Add a label interest" autocomplete="off" spellcheck="false">
    <button class="hv-btn btn-primary" type="button" id="cc-interests-add-btn">Add</button>
  </div>
</div>
<div class="cc-queue-scroll">
<div class="cc-queue" id="cc-queue"><div class="ops-empty">Loading queue&hellip;</div></div>
<!-- End-of-queue block (#2595): a calm "all caught up" marker + the hive's managed
     rate-limit settings + the viewer's daily quota. Rendered by ccRenderQueueEnd()
     only when the FULL queue is shown (no active filter). Hidden until hydrated. -->
<div id="cc-q-end" style="display:none"></div>
</div>
<!-- Withheld (#6902): the candidates Hive knows about and is NOT offering, with
     the reason the admission ladder recorded when it refused them. Collapsed by
     default and fetched only on first expand (?withheld=1), so the normal ready
     queue stays uncluttered and nobody pays for an explanation they did not ask
     for. Read-only: these rows carry no grip and no reorder menu, because they
     are not in the offer order — displaying one must never make it assignable. -->
<div id="cc-withheld-wrap" style="display:none;border-top:1px solid var(--line-subtle)">
  <button type="button" id="cc-withheld-toggle" class="cc-withheld-toggle" aria-expanded="false" aria-controls="cc-withheld">
    <span class="cc-withheld-caret">&#x25B8;</span> <span id="cc-withheld-label">Withheld</span>
  </button>
  <div class="cc-withheld" id="cc-withheld" style="display:none"></div>
</div>
<p class="ops-note" style="padding:10px 20px 14px;margin:var(--sp-0)">The stack of admissible issues waiting to be picked off &mdash; top is next up. When a contributor agent grabs one you&rsquo;ll see it fly from here to that agent. Derived from this hive&rsquo;s actionable backlog; read-only.</p>
</div>
<!-- Rework queue (#23601): every open PR sent back for a fix (stage 071
     needs-author / 072 returned-to-contributor) or being fixed by the hive
     (070 fixing / 074 adopted-by-hive), grouped Waiting on operator / Waiting on
     author / Reworking / Hive fixing, with who owes the fix, who is running it
     now, why it came back, the wait, nudges and the hive's take-over time. Fed
     by /api/contribute/rework, a projection of the stage tracker plus the fleet
     snapshot. Its All/Mine chips are the same scope as Fleet work's: the
     .ops-scope handler keeps every chip set on the chosen scope. Read-only
     except the owner/read-write Adopt now the tracker already offers. -->
<div class="ops-card mt-7" id="cc-rework-card" data-ops-card="rework">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Rework queue card" aria-pressed="false">⠿</button><span class="feed-dot"></span><h3>Rework queue</h3><span class="ops-card-count" id="cc-rework-count"></span></div>
<div class="ops-filters" role="group" aria-label="Rework queue scope">
<button class="ops-scope active" data-scope="all" title="Every open PR waiting for a fix">All contributors</button>
<button class="ops-scope" data-scope="mine" title="Only your own PRs that need fixing">Mine</button>
</div>
<div class="cc-triage-groups" id="cc-rework-groups"><div class="ops-empty">Loading rework queue&hellip;</div></div>
<p class="ops-note ops-note-inset">Open pull requests sent back for a fix (CI failed, conflicts, a rebase, requested changes) or being fixed by the hive. Waiting on operator lists PRs where automatic adoption is blocked and the tracker is waiting on an operator decision (for example the author is a person, a maintainer-policy ask, or the hive cannot push to a fork); Waiting on author lists PRs nobody has picked up yet; Reworking, PRs with a new commit since the return or a fix session running; Hive fixing, hive PRs and PRs the hive adopted. Read from the stage tracker and the fleet; read-only.</p>
</div>
<!-- Opportunistic Work (#2592): a small, CALM discovery panel of admissible
     issues NOT already at the top of the queue, ranked by a light recency heat
     proxy. Read-only for everyone; the per-item "add to queue" pins it into the
     operator order (owner/read-write only, rendered only when adminEnabled). -->
<div class="ops-card mt-7" id="opp-card" data-ops-card="opp">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Opportunistic work card" aria-pressed="false">⠿</button><h3>Opportunistic work</h3><span class="ops-card-count" id="opp-count"></span></div>
<div class="opp-list" id="opp-list"><div class="ops-empty">Looking for fresh work&hellip;</div></div>
<p class="ops-note" style="padding:10px 20px 14px;margin:var(--sp-0)">A light, calm read of fresh, actionable issues beyond what&rsquo;s already lined up &mdash; surfaced by recency, not a heavy recommender. Owner/read-write operators can add one to the queue; it becomes offer-priority only and still obeys every admission filter.</p>
</div>
<!-- ── Triage ladder (#2612 part b) — a Warp-style lifecycle view over the hive's
     contribute issues, grouped Held back (key "triaging") → Ready → Implementing →
     Reviewing → Closed. Each level is DERIVED LIVE from the raw candidate pool + ready queue
     + fleet snapshot + the PR→issue link (part c); there is no persistent per-issue lifecycle store
     (a future enhancement, out of scope). A SECTION within Operations — NOT a new
     page/tab. Fetched from /api/contribute/triage after load so a slow GitHub
     PR-link lookup never delays the page. Full-width card below the ops grid. -->
<div class="ops-card cc-triage-card mt-7" id="cc-triage-card" data-ops-card="triage">
<div class="ops-card-head"><button type="button" class="ops-grip" data-ops-grip aria-label="Move Issue lifecycle card" aria-pressed="false">⠿</button><span class="feed-dot"></span><h3>Issue lifecycle</h3><span class="ops-card-count count-strong" id="cc-triage-total"></span></div>
<!-- Compact ladder summary: one chip per level with its live count. -->
<div class="cc-triage-ladder" id="cc-triage-ladder"><div class="ops-empty">Loading triage&hellip;</div></div>
<!-- Grouped per-level issue lists (each collapsible-ish section, capped). -->
<div class="cc-triage-groups" id="cc-triage-groups"></div>
<p class="ops-note" style="padding:10px 20px 14px;margin:var(--sp-0)">A live lifecycle view of this hive&rsquo;s contribute issues. Held back lists the issues the queue is not offering to agents right now, each tagged with its reason (hover a tag for the full reason). Ready work, the fleet&rsquo;s in-flight work and fixing PRs move issues along the later columns. Read-only and recomputed on each load; there is no stored per-issue state.</p>
</div>
</div>
</div>
<div class="ops-wide ops-region" data-ops-region="wide" id="ops-wide-region"></div>
</div>
<!-- Dedicated full-height LIVE ACTIVITY RAIL. Holds ONLY the live activity feed
     (moved here out of the former right column). Named "Live Activity" to match
     the identically-sourced feed on the Onboarding tab (#2591 — was "Development
     log", now consistent). The rail edge carries a collapse toggle; when
     collapsed the rail shrinks to a thin strip with a "show log" affordance and the
     main area reflows to fill the reclaimed width. The SSE feed, narrated lines,
     fade/slide-in animation, scrollback cap, empty state and the live status pill
     are unchanged — they were only relocated. aria-expanded on the toggle tracks
     the open/collapsed state for assistive tech. -->
<aside class="ops-rail" id="ops-rail" data-ops-card="log" aria-label="Live Activity">
<div class="ops-rail-resize" id="ops-rail-resize" role="separator" aria-orientation="vertical" aria-controls="ops-rail" aria-label="Resize Live Activity log" tabindex="0" title="Drag to resize, double-click to reset"></div>
<button type="button" class="ops-rail-toggle" id="ops-rail-toggle" aria-expanded="true" aria-controls="ops-rail" title="Collapse log">
  <span class="ops-rail-chevron" aria-hidden="true">&rsaquo;</span>
  <span class="ops-rail-toggle-label">Log</span>
</button>
<div class="ops-rail-inner">
<div class="ops-rail-head">
  <button type="button" class="ops-grip ops-rail-grip" data-ops-grip aria-label="Move Live Activity card" aria-pressed="false">⠿</button>
  <span class="feed-dot"></span>
  <h3>Live Activity</h3>
  <span class="ops-card-count" id="cc-log-count"></span>
  <span class="cc-live stale" id="cc-live-rail" title="Live feed status"><span class="cc-live-dot"></span><span id="cc-live-rail-label">connecting</span></span>
</div>
<div class="cc-log" id="cc-log"><div class="ops-empty">Watching the hive&hellip;</div></div>
</div>
</aside>
</div>
</div>
</div>
<!-- Leaderboard tab — inline, read-only view of the contributor + agent
     leaderboard. Reuses GET /api/leaderboard (the SAME endpoint the standalone
     /leaderboard page renders from); hydrated client-side on first tab open,
     matching how the Operations tab hydrates via /api/contribute/fleet. No
     controls, no role gating — everyone (including read viewers) sees it. The
     standalone /leaderboard page is preserved for external/bookmarked use. -->
<div class="tab-panel" id="tab-leaderboard" role="tabpanel" aria-labelledby="ptab-leaderboard">
<div class="ops">
<h1>Leaderboard</h1>
<p class="subtitle" style="font-size:.95rem">Ranked by tasks completed. Human contributors and donated-compute contributors appear here; the hive&rsquo;s own internal agents and revoked contributors are excluded.</p>
%s
<!-- Standing strip. The full dossier now lives on its OWN tab (/contribute/profile)
     so the standings are the primary content here again; all that remains is a
     one-line "where you stand" cue that links across. Anonymous viewers get the
     same one-line footprint, not a card. -->
<div id="me-standing-mount"></div>
<div class="lb-showcase-grid">
<div class="ops-card card-accent">
<div class="ops-card-head"><span class="feed-dot"></span><h3>Battle Log</h3><span class="ops-card-count count-strong" id="battle-log-count"></span></div>
<div class="battle-log-list" id="battle-log-list"><div class="ops-empty">Loading hive battle log&hellip;</div></div>
<p class="ops-note">Public, scrubbed contributor activity rendered as a Counter-Strike-style record: actor &rarr; action &rarr; target.</p>
</div>
<div class="ops-card card-accent">
<div class="ops-card-head"><span class="feed-dot"></span><h3>Hive of the Week</h3><span class="ops-card-count count-strong" id="hotw-count"></span></div>
<div class="hotw-body" id="hotw-card"><div class="ops-empty">Loading weekly swarm render&hellip;</div></div>
</div>
</div>
<div class="ops-card card-accent">
<div class="ops-card-head"><span class="feed-dot"></span><h3>Team leagues</h3><span class="ops-card-count count-strong" id="teams-count"></span></div>
<div id="team-leagues"><div class="ops-empty">Loading team leagues&hellip;</div></div>
<p class="ops-note">Team metadata is contributor opt-in and privacy-bounded: distro/OS family, kernel release, and agent backend only.</p>
</div>
<div class="ops-card card-accent">
<div class="ops-card-head"><span class="feed-dot"></span><h3>Rankings</h3><span class="ops-card-count count-strong" id="leaderboard-count"></span></div>
<div id="leaderboard-list"><div class="ops-empty">Loading leaderboard&hellip;</div></div>
</div>
</div>
</div>
<div class="tab-panel" id="tab-profile" role="tabpanel" aria-labelledby="ptab-profile">
<div class="ops">
<!-- The contributor dossier. Hydrated from the HUB profile endpoint
     (/api/leaderboard/contributor/{username}) once the logged-in username is
     known (from /api/gh-user-auth/status). Anonymous / unknown viewers get a
     subtle sign-in prompt rather than an error. The SAME renderer serves the
     public route /contribute/dossier/{username}; owner-only controls are gated
     server-side there and by ME_IS_OWNER here. -->
<div id="profile-announcement" class="announcement-banner" role="status"><span class="ann-level"></span><span class="ann-text"></span><button class="hv-btn btn-secondary" type="button" data-action="dismiss-announcement" aria-label="Dismiss announcement">&times;</button></div>
<div id="operator-message-banner-profile"></div>
<div id="me-card-mount"></div>
<div class="ops-card" id="dossier-wall-card" style="display:none;margin-top:var(--sp-7)">
<div class="ops-card-head"><h3>Recent wall posts</h3><span class="ops-card-count" id="dossier-wall-count"></span></div>
<div class="runs-list" id="dossier-wall-list"><div class="ops-empty">Loading posts&hellip;</div></div>
</div>
</div>
</div>
<!-- "File an issue on this page" (#2594). A subtle footer present on EVERY tab.
     Just an outbound link (CSP-safe, no fetch) to GitHub's new-issue form, pre-
     filled TAB-AWARE with which /contribute surface and the current URL so the
     maintainer knows exactly where the report is about. href is (re)built in JS on
     load + tab change; a static fallback href points at the bare new-issue form so
     the link works even if JS never runs. Public — everyone can file an issue. -->
<footer class="cc-page-foot">
  <a id="cc-report-link" class="cc-report-link" target="_blank" rel="noopener noreferrer"
     href="https://github.com/hivecommons/hive/issues/new?labels=enhancement">
    <span class="cc-report-ic" aria-hidden="true">&#x1F41B;</span>
    <span>Report an issue with this page</span>
  </a>
</footer>
<script>
(function(){
// ── Event delegation (#3848) ─────────────────────────────────────────────────
// Replaces former inline on*= handler attributes so CSP script-src-attr can be
// 'none'. Behaviors are keyed off data-* attributes:
//   data-action="dismiss-parent"  → remove the button's parent element
//   data-action="cycle-theme"     → advance the theme selector (#4549)
//   data-hide-on-error="1"        → hide <img> whose load failed
//   data-select-on-click="1"      → select input contents on click
//   data-stop-prop="1"            → stop click/mousedown propagating to parents

// ── Theme selector (#4549) ───────────────────────────────────────────────────
// Three states cycled in this order. "auto" means the persisted dashboard layout
// key is ABSENT and the body class follows prefers-color-scheme live. Resolving
// auto to a stored concrete value would freeze the page against an OS change made
// while it is open, which is the one thing the default must not do.
// The <head> guard already applied the stored value before first paint; this
// block owns the label, the persistence and the cycle, none of which the first
// paint needs. Use the same hive-layout-mode key and body.light-mode hook as the
// main dashboard so the proxied operations page does not carry a second theme
// mechanism. The data-theme attribute remains only as a compatibility shim for
// contributor-specific accent fixups and legacy stored values.
var CC_THEME_KEY='hive-layout-mode';
var CC_THEME_ORDER=['auto','light','dark'];
var CC_THEME_UI={
  auto:{glyph:'\u25D0',text:'Auto',hint:'follows your system appearance'},
  light:{glyph:'\u2600',text:'Light',hint:'forced light'},
  dark:{glyph:'\u263E',text:'Dark',hint:'forced dark'}
};
// Any value that is not a pinned theme reads as auto, so a corrupt or foreign
// entry degrades to the default rather than to a broken attribute. Private-mode
// Safari throws on localStorage access, hence the try around every touch.
var CC_THEME_MQL=window.matchMedia?window.matchMedia('(prefers-color-scheme: light)'):null;
function ccReadTheme(){try{var v=localStorage.getItem(CC_THEME_KEY);if(v==='openclaw')v='light';if(v==='classic')v='dark';if(v==='light'||v==='dark'||v==='auto')return v;v=localStorage.getItem('hive.contribute.theme');return(v==='light'||v==='dark')?v:'auto';}catch(e){return 'auto';}}
function ccThemeIsLight(mode){return mode==='light'||(mode==='auto'&&CC_THEME_MQL&&CC_THEME_MQL.matches);}
function ccApplyTheme(mode,persist){
  var r=document.documentElement;
  r.classList.add('cc-theme-switching');
  var light=ccThemeIsLight(mode);
  r.classList.toggle('light-mode',!!light);
  if(document.body)document.body.classList.toggle('light-mode',!!light);
  if(mode==='auto')r.removeAttribute('data-theme');else r.setAttribute('data-theme',mode);
  if(persist){try{if(mode==='auto')localStorage.removeItem(CC_THEME_KEY);else localStorage.setItem(CC_THEME_KEY,mode);}catch(e){}}
  var btn=document.getElementById('cc-theme-toggle');
  if(btn){
    var ui=CC_THEME_UI[mode]||CC_THEME_UI.auto;
    var next=CC_THEME_UI[CC_THEME_ORDER[(CC_THEME_ORDER.indexOf(mode)+1)%%CC_THEME_ORDER.length]]||CC_THEME_UI.auto;
    var g=btn.querySelector('.theme-toggle__glyph');if(g)g.textContent=ui.glyph;
    var t=btn.querySelector('.theme-toggle__text');if(t)t.textContent=ui.text;
    btn.setAttribute('data-theme-mode',mode);
    btn.setAttribute('title','Theme: '+ui.text+' \u2014 '+ui.hint);
    // Name the CURRENT state and what activating does, since the control is a
    // cycle rather than a two-way switch — aria-pressed cannot express three.
    btn.setAttribute('aria-label','Theme: '+ui.text+' ('+ui.hint+'). Activate for '+next.text+'.');
  }
  // Drop the no-transition guard once the swapped frame is painted. rAF does not
  // fire in a background tab, so the timeout is the floor that guarantees the
  // class can never stick and freeze every transition on the page.
  var clear=function(){r.classList.remove('cc-theme-switching');};
  if(window.requestAnimationFrame)requestAnimationFrame(function(){requestAnimationFrame(clear);});
  setTimeout(clear,150);
}
function ccCycleTheme(){ccApplyTheme(CC_THEME_ORDER[(CC_THEME_ORDER.indexOf(ccReadTheme())+1)%%CC_THEME_ORDER.length],true);}
function ccSyncAutoTheme(){if(ccReadTheme()==='auto')ccApplyTheme('auto',false);}
if(CC_THEME_MQL){
  if(CC_THEME_MQL.addEventListener)CC_THEME_MQL.addEventListener('change',ccSyncAutoTheme);
  else if(CC_THEME_MQL.addListener)CC_THEME_MQL.addListener(ccSyncAutoTheme);
}
// Sync the button's label with whatever the head guard already applied. Runs
// with persist=false so merely loading the page never writes storage.
ccApplyTheme(ccReadTheme(),false);

document.addEventListener('click',function(e){
  if(!e.target.closest)return;
  var d=e.target.closest('[data-action="dismiss-parent"]');
  if(d&&d.parentElement){d.parentElement.remove();return;}
  var th=e.target.closest('[data-action="cycle-theme"]');
  if(th){ccCycleTheme();return;}
  var s=e.target.closest('[data-select-on-click]');
  if(s&&s.select){s.select();}
});
document.addEventListener('error',function(e){
  var t=e.target;
  if(t&&t.getAttribute&&t.getAttribute('data-hide-on-error')){t.style.visibility='hidden';}
},true);
['click','mousedown'].forEach(function(type){
  document.addEventListener(type,function(e){
    if(e.target.closest&&e.target.closest('[data-stop-prop]')){e.stopPropagation();}
  },true);
});
})();
</script>
<script>
(function(){
// ── Init-order hoist (fixes the #2603/#2604/#2606 merge-interleaving regression) ──
// These were declared FAR below their first use. var hoists the name but not the
// value, so ADMIN_TIER_ORDER.map / ccActivitySeen[k] / ccActivity.length ran against
// undefined and threw. Declaring+initializing them here — before any function that
// uses them can run — makes the ordering explicit and regression-proof.
var ADMIN_TIER_ORDER=['newcomer','contributor','trusted','merger','advisor'];
// ccProjectName is declared in the ONBOARDING script block's IIFE, so it is not
// in scope here. It is republished on window there; mirror it into this closure
// as part of the same init-order discipline. renderMeCard's masthead reads it,
// and a bare cross-IIFE reference threw ReferenceError on every dossier render.
var ccProjectName=(typeof window!=='undefined'&&window.ccProjectName)||"Hive";
// ADMIN_COOLDOWN_DEFAULT_HOURS mirrors the server default (contributeCooldownDefaultHours,
// 168h = one week) so the period input shows the effective default when unset.
// ADMIN_COOLDOWN_MIN/MAX_HOURS mirror the server clamp bounds.
var ADMIN_COOLDOWN_DEFAULT_HOURS=168;
var ADMIN_COOLDOWN_MIN_HOURS=1;
var ADMIN_COOLDOWN_MAX_HOURS=8760;
var ccActivity=[];       // chronological (oldest→newest) activity backlog for the rail
var ccActivitySeen={};   // dedupe set keyed by ccActivityKey(); shared by poll + SSE
var ccOpenReasons={};    // Live activity reasons the viewer opened, keyed by ccActivityKey()
// Operations card layout (#23648): a direct /contribute/operations load runs
// initOpsCardLayout from the deep-link activateTab call during script eval, so the
// template and drag state must be assigned here, not beside the layout functions.
var OPS_LAYOUT_KEY='hive.ops.layout';
var OPS_LAYOUT_VERSION=1;
var OPS_LAYOUT_REGIONS=['left','main','wide'];
var OPS_LAYOUT_TEMPLATE={left:['clankers','pipeline'],main:['mine','assignments','wall','models','work','runs','decisions','queue','rework','opp','triage'],wide:[]};
var OPS_LAYOUT_ALLOWED_REGION={triage:'main'};
var OPS_LAYOUT_GRIP_SELECTOR='[data-ops-grip]';
var OPS_LAYOUT_CARD_SELECTOR='[data-ops-card]';
var OPS_FOLD_KEY='hive.ops.folded';
var opsCardFoldingInit=false;
var OPS_RAIL_SLOT_KEY='hive.ops.rail-slot';
var OPS_RAIL_WIDTH_KEY='hive.ops.rail-width';
var OPS_RAIL_WIDTH_MIN=300;
var OPS_RAIL_WIDTH_STEP=20;
var opsRailDrag=null;
var OPS_LEFT_WIDTH_KEY='hive.ops.left-width';
var OPS_LEFT_WIDTH_MIN=280;
var OPS_LEFT_WIDTH_STEP=20;
var OPS_LEFT_MIDDLE_MIN=360;
var opsLeftDrag=null;
var opsLayoutInit=false;
var opsDragState=null;
var opsKeyboardSnapshot=null;
var OPS_RAIL_KEY='hive.ops.devlog.collapsed';
var opsRailInit=false;
var OPS_SECTION_LS_PREFIX='hive-section-collapsed-';
var opsCollapsiblePanelsInit=false;
// Null-guarded addEventListener: a missing element (not yet parsed, or a markup
// change) must never throw at script-eval time — an uncaught throw here aborts the
// rest of this inline block and un-initializes everything below it (the exact crash
// this file is fixing). Returns silently if the id is absent.
function onEl(id,ev,fn,opts){var el=document.getElementById(id);if(el)el.addEventListener(ev,fn,opts);}

var ccAnnouncement=null;
var ccAnnouncementDismissedID='';
var CC_ANN_LS_KEY='hive.contribute.announcement.dismissed_id';
var ccAnnouncementExpiryTimer=null;
function ccAnnouncementDismissedLocal(){try{return localStorage.getItem(CC_ANN_LS_KEY)||'';}catch(e){return '';}}
function ccSetAnnouncement(ann){
  ccAnnouncement=(ann&&ann.id&&ann.text)?ann:null;
  if(ccAnnouncementExpiryTimer){clearTimeout(ccAnnouncementExpiryTimer);ccAnnouncementExpiryTimer=null;}
  if(ccAnnouncement&&ccAnnouncement.expires_at){
    var ms=(new Date(ccAnnouncement.expires_at).getTime())-Date.now();
    if(ms<=0)ccAnnouncement=null;
    else ccAnnouncementExpiryTimer=setTimeout(function(){ccSetAnnouncement(null);},Math.min(ms,2147483647));
  }
  ccRenderAnnouncement();
}
function ccAnnouncementHidden(){var id=ccAnnouncement&&ccAnnouncement.id;if(!id)return true;return ccAnnouncementDismissedLocal()===id||ccAnnouncementDismissedID===id;}
function ccPaintAnnouncement(el,dismissible){
  if(!el)return;
  var ann=ccAnnouncement;
  if(!ann||!ann.text||(dismissible&&ccAnnouncementHidden())){el.style.display='none';return;}
  el.classList.toggle('warning',ann.level==='warning');
  var text=ann.text+(ann.set_by?' — @'+ann.set_by:'');
  if(el.classList.contains('announcement-reverse')){el.textContent=text;}
  else{var lvl=el.querySelector('.ann-level'),txt=el.querySelector('.ann-text');if(lvl)lvl.textContent=ann.level==='warning'?'Warning':'Info';if(txt)txt.textContent=text;}
  el.style.display='';
}
function ccRenderAnnouncement(){
  ccPaintAnnouncement(document.getElementById('onboarding-announcement'),false);
  ccPaintAnnouncement(document.getElementById('ops-announcement'),true);
  ccPaintAnnouncement(document.getElementById('profile-announcement'),true);
  if(adminHub&&adminHub.contribute_announcement){adminHub.contribute_announcement=ccAnnouncement||{};}
}
function ccDismissAnnouncement(){
  if(!ccAnnouncement||!ccAnnouncement.id)return;
  var id=ccAnnouncement.id;
  try{localStorage.setItem(CC_ANN_LS_KEY,id);}catch(e){}
  ccAnnouncementDismissedID=id;ccRenderAnnouncement();
  fetch('/api/contribute/announcement/dismiss',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id:id})}).catch(function(){});
}
function ccLoadAnnouncement(){
  fetch('/api/contribute/status').then(function(r){return r.json();}).then(function(d){if(d)ccSetAnnouncement(d.announcement||null);}).catch(function(){});
  fetch('/api/contribute/me').then(function(r){return r.ok?r.json():null;}).then(function(d){if(d&&d.announcement_dismissed_id){ccAnnouncementDismissedID=d.announcement_dismissed_id;ccRenderAnnouncement();}}).catch(function(){});
}
var ccHelpLinks=[];
function ccSetHelpLinks(links){ccHelpLinks=Array.isArray(links)?links.filter(function(l){return l&&l.label&&l.url;}):[];ccRenderHelpLinks();}
function ccRenderHelpLinks(){
  ['onboarding-help-links','ops-help-links'].forEach(function(id){
    var box=document.getElementById(id);if(!box)return;
    var links=box.querySelector('.links');if(!links)return;
    links.textContent='';
    if(!ccHelpLinks.length){box.style.display='none';return;}
    ccHelpLinks.forEach(function(l){
      var a=document.createElement('a');a.href=l.url;a.target='_blank';a.rel='noopener noreferrer';a.textContent=l.label;links.appendChild(a);
    });
    box.style.display='';
  });
}
function ccLoadHelpLinks(){
  fetch('/api/contribute/status').then(function(r){return r.json();}).then(function(d){if(d){ccSetHelpLinks(d.help_links||[]);ccSetAuditShareRequest(d.audit_share_requested||'');}}).catch(function(){});
}
// #13458: show the relay audit level this hive requests BEFORE setup, so a
// contributor sees it before deciding whether to opt in with --share-audit.
function ccSetAuditShareRequest(level){
  var box=document.getElementById('onboarding-audit-share');if(!box)return;
  level=String(level||'');
  if(['lifecycle','commands','reasoning'].indexOf(level)<0){box.hidden=true;return;}
  box.querySelectorAll('.level').forEach(function(el){el.textContent=level;});
  box.hidden=false;
}
// Tab switching for the /contribute page. Additive: leaves onboarding intact.
var tabs=document.querySelectorAll('.page-tab');
var panels=document.querySelectorAll('.tab-panel');
var opsStarted=false;   // Operations fleet polling started
var adminStarted=false; // /api/role gate resolved (adminEnabled set)
var lbStarted=false;    // Leaderboard hydrated (fetches /api/leaderboard once)
var profileStarted=false; // Profile tab hydrated (fetches the dossier once)
// Tab switching for the /contribute page. Additive: leaves onboarding intact.
var tabs=document.querySelectorAll('.page-tab');
var panels=document.querySelectorAll('.tab-panel');
var opsStarted=false;   // Operations fleet polling started
var adminStarted=false; // /api/role gate resolved (adminEnabled set)
var lbStarted=false;    // Leaderboard hydrated (fetches /api/leaderboard once)
var profileStarted=false; // Profile tab hydrated (fetches the dossier once)
// The role gate now backs controls in BOTH tabs: the admin block under Management
// AND the per-clanker trust/revoke/remove buttons under Operations. So initAdmin()
// must run when EITHER tab is first opened — otherwise a viewer who lands straight
// on Operations would never resolve their role and would lose the per-row controls.
// It is idempotent (fetches /api/role once) and independent of opsPoll().
// activateTab drives both a user click and the deep-link path (/leaderboard →
// /contribute?tab=leaderboard) through the SAME show/hide + hydration logic.
// Canonical URL scheme: each tab is a real, shareable path under /contribute.
//   Onboarding  -> /contribute            (bare; the default landing)
//   Management  -> /contribute/management
//   Operations  -> /contribute/operations
//   Leaderboard -> /contribute/leaderboard
// PANEL_SLUG maps each panel id to its clean path slug; SLUG_PANEL maps every
// accepted friendly name / short id BACK to a panel id, so both the clean name
// (management/operations) and the legacy short id (manage/ops) deep-link, and
// the pre-existing ?tab=leaderboard query form keeps working. Onboarding has no
// slug: it lives at the bare /contribute.
var PANEL_SLUG={'tab-manage':'management','tab-ops':'operations','tab-leaderboard':'leaderboard','tab-profile':'profile'};
var SLUG_PANEL={
  'onboarding':'tab-onboarding',
  'management':'tab-manage','manage':'tab-manage',
  'operations':'tab-ops','ops':'tab-ops',
  'leaderboard':'tab-leaderboard',
  'profile':'tab-profile','dossier':'tab-profile','me':'tab-profile'
};
// Resolve a friendly name / short id to the tab BUTTON element (id ptab-*), or
// null if it names no real tab. panelToButtonId turns a data-panel value back
// into its button id (tab-manage -> ptab-manage) — the buttons keep the short
// suffix, so we strip the leading "tab-".
function panelToButtonId(dp){return 'ptab-'+dp.replace(/^tab-/,'');}
function buttonForName(name){
  if(!name)return null;
  var dp=SLUG_PANEL[name.toLowerCase()];
  if(!dp)return null;
  return document.getElementById(panelToButtonId(dp));
}
// activateTab shows/hides panels, fires lazy hydration, and (unless push===false)
// reflects the active tab in the address bar via history.pushState — no reload.
// popstate-driven activations pass push===false so Back/Forward do NOT push a new
// history entry (which would create a loop / trap the user).
function activateTab(t,push){
  if(!t)return;
  tabs.forEach(function(x){x.classList.remove('active');x.setAttribute('aria-selected','false');});
  panels.forEach(function(p){p.classList.remove('active');});
  t.classList.add('active');t.setAttribute('aria-selected','true');
  var dp=t.getAttribute('data-panel');
  var layoutReset=document.getElementById('ops-layout-reset');
  if(layoutReset)layoutReset.style.display=dp==='tab-ops'?'':'none';
  var panel=document.getElementById(dp);
  if(panel)panel.classList.add('active');
  if((dp==='tab-ops'||dp==='tab-manage')&&!adminStarted){adminStarted=true;initAdmin();}
  // opsPoll() (fleet/policy/work hydration) and ccStart() (the SSE command center)
  // are INDEPENDENT: a throw in one must never prevent the other from running. The
  // fleet panels predate the command center, so a command-center start failure must
  // not leave Connected clankers / Pipeline & policy / Fleet work stuck on "Loading…"
  // (regression #2574). Each is guarded on its own.
  if(dp==='tab-ops'&&!opsStarted){opsStarted=true;
    try{initOpsCardLayout();}catch(e){console.error('initOpsCardLayout failed',e);}
    try{opsPoll();}catch(e){console.error('opsPoll start failed',e);}
    try{ccStart();}catch(e){console.error('ccStart failed',e);}
    // The dev-log rail collapse/persist wiring is independent too: a throw here must
    // not abort fleet hydration or the SSE feed.
    try{initOpsRail();}catch(e){console.error('initOpsRail failed',e);}
    try{initOpsRailResize();}catch(e){console.error('initOpsRailResize failed',e);}
    try{initOpsLeftResize();}catch(e){console.error('initOpsLeftResize failed',e);}
    try{initOpsCollapsiblePanels();}catch(e){console.error('initOpsCollapsiblePanels failed',e);}
    try{initOpsCardFolding();}catch(e){console.error('initOpsCardFolding failed',e);}
    // Triage ladder (#2612 part b): fetched after the tab opens so a slow GitHub
    // PR-link lookup never delays the page. A throw must not abort the panels above.
    try{ccTriagePoll();}catch(e){console.error('ccTriagePoll failed',e);}
    // Rework queue (#23601): its own poll, independent of the panels above.
    try{ccReworkPoll();}catch(e){console.error('ccReworkPoll failed',e);}
    // Who is looking (#6945) — needed by Fleet work's "Mine" scope, and resolved
    // nowhere else on this tab. Guarded on its own like every sibling above: an
    // identity lookup that throws must not leave the fleet panels on "Loading…".
    try{ccResolveViewer();}catch(e){console.error('ccResolveViewer failed',e);}
    try{ccLoadWall();ccInitWallForm();}catch(e){console.error('ccLoadWall failed',e);}
    // Collapsed by default (#10919): fetch only once the panel is open, so a
    // viewer who never expands it does not pay for the request on every load.
    // Deferred by one microtask: on a direct /contribute/operations load this
    // block runs from the deep-link activateTab while the script is still
    // evaluating (#27159), before the vars these loaders read a few thousand
    // lines below get their values. Called at that point, effSampleQuery threw
    // on the unassigned effectiveModelsSample and the outcomes fetch ran with
    // window=undefined and a NaN seq that the later contributorOutcomesSeq=0
    // assignment discarded, so both panels stuck on their Loading placeholder.
    // A microtask runs only once the script has finished evaluating and every
    // var holds its value; a click can never reach here mid-eval, so nothing
    // else changes timing.
    Promise.resolve().then(function(){
      try{loadEffectiveModelsIfOpen();}catch(e){console.error('loadEffectiveModels failed',e);}
      try{loadEvalHeadToHeadIfOpen();}catch(e){console.error('loadEvalHeadToHead failed',e);}
      try{loadContributorOutcomesIfOpen();}catch(e){console.error('loadContributorOutcomes failed',e);}
    });
  }
  // Leaderboard hydrates client-side on first open — read-only, no role gate.
  // The standings and the standing strip are independent: a throw in one must
  // never block the other.
  if(dp==='tab-leaderboard'&&!lbStarted){lbStarted=true;
    try{loadLeaderboard();}catch(e){console.error('loadLeaderboard failed',e);}
    try{loadMeStanding();}catch(e){console.error('loadMeStanding failed',e);}
  }
  // Profile hydrates the full dossier on first open, on its own tab.
  if(dp==='tab-ops'||dp==='tab-profile'){try{ccLoadOperatorMessages();}catch(e){}}
  if(dp==='tab-profile'&&!profileStarted){profileStarted=true;
    try{loadMeCard();}catch(e){console.error('loadMeCard failed',e);}
    try{ccLoadDossierWall();}catch(e){console.error('ccLoadDossierWall failed',e);}
  }
  // Reflect the visible tab in the URL. pushState only — never a reload. Skipped
  // when push===false (popstate replay) so we don't stack duplicate history entries.
  if(push!==false&&window.history&&window.history.pushState){
    var slug=PANEL_SLUG[dp];
    var url=slug?('/contribute/'+slug):'/contribute';
    if(url!==window.location.pathname){
      try{window.history.pushState({tab:dp},'',url);}catch(e){/* pushState may throw on file:// etc. */}
    }
  }
  // Keep the "file an issue" link TAB-AWARE: refresh its prefill so the report names
  // the surface the user is now on. Guarded — a missing link never blocks tab logic.
  try{ccUpdateReportLink(dp);}catch(e){}
}
// ── "File an issue on this page" (#2594) ───────────────────────────────────────
// Build a github.com/hivecommons/hive/issues/new URL pre-filled with WHICH tab the
// report is about + the current page URL, so the maintainer knows the exact
// surface. Uses ONLY the existing enhancement label (never a non-existent
// "contribute" label — the #2536/#2540 regression). Rebuilt on load + every tab
// change. Pure link building; no fetch, CSP-safe.
var REPORT_TAB_NAME={'tab-onboarding':'onboarding','tab-ops':'operations','tab-manage':'management','tab-leaderboard':'leaderboard','tab-profile':'profile'};
function ccUpdateReportLink(dp){
  var a=document.getElementById('cc-report-link');if(!a)return;
  var tabName=REPORT_TAB_NAME[dp]||'onboarding';
  var title='contribute: '+tabName+' — ';
  var href='';try{href=window.location.href;}catch(e){href='';}
  var body='Reporting an issue with the /contribute page.\n\nPage/tab: '+tabName+'\nURL: '+href+'\n\n---\n\nWhat happened / what would you like to see?\n';
  var url='https://github.com/hivecommons/hive/issues/new?labels=enhancement'+
    '&title='+encodeURIComponent(title)+
    '&body='+encodeURIComponent(body);
  a.setAttribute('href',url);
}
// Click never needs to be told to push (default push===true).
tabs.forEach(function(t){t.addEventListener('click',function(){activateTab(t);});});
document.addEventListener('click',function(e){var b=e.target&&e.target.closest&&e.target.closest('[data-action="dismiss-announcement"]');if(b){e.preventDefault();ccDismissAnnouncement();}});
// Onboarding CTA opens the Leaderboard tab in place (no navigate-away).
var gotoLb=document.getElementById('goto-leaderboard-tab');
if(gotoLb)gotoLb.addEventListener('click',function(){activateTab(document.getElementById('ptab-leaderboard'));});
// Deep link on load: prefer the path form (/contribute/<tab>), fall back to the
// legacy ?tab=<name> query form (kept for back-compat with old bookmarks and the
// /leaderboard shim). tabFromLocation returns the matching button or null.
// Because we activate WITHOUT pushing here (the URL already IS the target), the
// address bar is left exactly as the user arrived — no history churn on load.
function tabFromLocation(){
  var seg=/^\/contribute\/([^\/?#]+)/.exec(window.location.pathname);
  if(seg){var b=buttonForName(decodeURIComponent(seg[1]));if(b)return b;}
  var m=/[?&]tab=([^&]+)/.exec(window.location.search);
  if(m){var b2=buttonForName(decodeURIComponent(m[1]));if(b2)return b2;}
  return null;
}
(function(){
  var target=tabFromLocation();
  // Absent/unknown tab -> default (Onboarding) stays active. Activate without
  // pushing so we never add a spurious history entry for the initial page.
  if(target)activateTab(target,false);
  // Surface the trusted-invite banner if we arrived via ?invite=<token> (#2598).
  try{loadContributorThemes();}catch(e){console.error('loadContributorThemes failed',e);}
  try{initInviteBanner();}catch(e){console.error('initInviteBanner failed',e);}
  try{initGoodFirstIssueBanner();}catch(e){console.error('initGoodFirstIssueBanner failed',e);}
  // Build the tab-aware "file an issue" link on load even when we DON'T activate
  // (bare /contribute = onboarding, no activateTab call). Guarded.
  try{ccUpdateReportLink((target&&target.getAttribute('data-panel'))||'tab-onboarding');}catch(e){}
  try{ccLoadAnnouncement();}catch(e){}
  try{ccLoadHelpLinks();}catch(e){}
})();
// Back/Forward: re-derive the tab from the (now-updated) location and activate it
// WITHOUT pushing — popstate already moved history, a push here would loop. When
// the path/param names no tab (e.g. Back to bare /contribute), fall to Onboarding.
window.addEventListener('popstate',function(){
  var target=tabFromLocation()||document.getElementById('ptab-onboarding');
  activateTab(target,false);
});

// loadLeaderboard hydrates the Leaderboard tab from GET /api/leaderboard — the
// SAME endpoint the (now-folded) standalone page used. Response shape:
// {leaderboard:[...contributors], agents:[...]}. Agents rank first (as the old
// standalone page did), then contributors; both sorted by tasks completed.
function loadLeaderboard(){
  fetch('/api/leaderboard').then(function(r){return r.json();}).then(function(d){
    // #2601: the Rankings show CONTRIBUTORS only — the hive's own internal agents
    // (scanner/supervisor/quality/… returned in d.agents) are filtered OUT so real
    // human + donated-compute contributors are not buried under the bots.
    var contribs=(d&&d.leaderboard)||[];
    renderLeaderboard(contribs);
    loadTeamLeagues();
    loadBattleLog();
    loadHiveOfWeek();
    // Ensure the per-row + hive-wide sparklines have data even when the Ops tab
    // was never opened (opsPoll never ran). Reuses this hive's metrics endpoint;
    // Ops-only spark slots simply no-op when absent. See #persistent-history.
    ccMetricsPoll();
  }).catch(function(){
    var el=document.getElementById('leaderboard-list');
    if(el)el.innerHTML='<div class="ops-empty">Could not load leaderboard.</div>';
  });
}
function loadTeamLeagues(){
  var el=document.getElementById('team-leagues');if(!el)return;
  fetch('/api/leaderboard/teams').then(function(r){return r.json();}).then(function(d){renderTeamLeagues(d||{});}).catch(function(){
    el.innerHTML='<div class="ops-empty">Could not load team leagues.</div>';
  });
}
function loadBattleLog(){
  var el=document.getElementById('battle-log-list');if(!el)return;
  fetch('/api/leaderboard/battle-log?limit=12').then(function(r){return r.json();}).then(function(d){renderBattleLog((d&&d.events)||[]);}).catch(function(){
    el.textContent='';var div=document.createElement('div');div.className='ops-empty';div.textContent='Could not load battle log.';el.appendChild(div);
  });
}
function renderBattleLog(events){
  var el=document.getElementById('battle-log-list'),cnt=document.getElementById('battle-log-count');if(!el)return;
  el.textContent='';
  if(cnt)cnt.textContent=events.length+(events.length===1?' event':' events');
  if(!events.length){var empty=document.createElement('div');empty.className='ops-empty';empty.textContent='No public activity yet.';el.appendChild(empty);return;}
  events.forEach(function(e,i){
    var row=document.createElement('div');row.className='battle-log-line'+(i%%2===1?' hive-row-alt':'');
    var actor=document.createElement('span');actor.className='battle-log-actor';actor.textContent=e.actor||'contributor';actor.title=e.actor||'';row.appendChild(actor);
    var icon=document.createElement('span');icon.className='battle-log-icon';icon.setAttribute('aria-label',e.action||'acted');icon.textContent=e.icon||'⚡';row.appendChild(icon);
    var target=document.createElement('span');target.className='battle-log-target';
    var verb=e.action?e.action+' ':'';
    if(e.ref){
      target.appendChild(document.createTextNode(verb));
      var refNode;
      if(e.url&&/^https:\/\/github\.com\//.test(e.url)){refNode=document.createElement('a');refNode.href=e.url;refNode.target='_blank';refNode.rel='noopener noreferrer';}
      else{refNode=document.createElement('b');}
      refNode.textContent=e.ref;target.appendChild(refNode);
      if(e.title)target.appendChild(document.createTextNode(' · '+e.title));
      target.title=(verb+e.ref+(e.title?': '+e.title:'')).trim();
    }else{
      var text=verb+(e.target||'the hive');target.textContent=text;target.title=text;
    }
    row.appendChild(target);
    var time=document.createElement('span');time.className='battle-log-time';var d=e.timestamp?new Date(e.timestamp):null;
    if(d&&!isNaN(d.getTime())){time.textContent=d.toLocaleTimeString([],{hour:'numeric',minute:'2-digit'});time.title=d.toLocaleString();}
    row.appendChild(time);
    el.appendChild(row);
  });
}
function loadHiveOfWeek(){
  var el=document.getElementById('hotw-card');if(!el)return;
  fetch('/api/leaderboard/hive-of-week').then(function(r){return r.json();}).then(renderHiveOfWeek).catch(function(){
    el.textContent='';var div=document.createElement('div');div.className='ops-empty';div.textContent='Could not load Hive of the Week.';el.appendChild(div);
  });
}
// renderHiveOfWeek shows the weekly Gource "bee swarm" render of the busiest
// public project when the hub has one configured (video_url). Nothing on the
// hub serves a default render, so without a URL the player is replaced by an
// explanatory empty state instead of a black box (#12109).
function renderHiveOfWeek(d){
  var el=document.getElementById('hotw-card'),cnt=document.getElementById('hotw-count');if(!el)return;
  d=d||{};el.textContent='';
  if(cnt)cnt.textContent=d.week||'weekly';
  var count=Number(d.activity_count||0),featured=count>0&&d.project&&d.project!=='hive';
  var project=document.createElement('div');project.className='hotw-project';project.textContent=featured?d.project:'No featured project yet';el.appendChild(project);
  var meta=document.createElement('div');meta.className='hotw-meta';
  meta.textContent=featured?(count+(count===1?' public event':' public events')+' this week'):'Only activity on repositories the hub lists as public counts toward the weekly feature.';el.appendChild(meta);
  if(d.video_url){
    var video=document.createElement('video');video.className='hotw-video';video.controls=true;video.preload='metadata';if(d.poster_url)video.poster=d.poster_url;
    var source=document.createElement('source');source.type='video/mp4';source.src=d.video_url;video.appendChild(source);el.appendChild(video);
  }else{
    var empty=document.createElement('div');empty.className='hotw-empty';
    var b=document.createElement('b');b.textContent='No weekly render yet.';empty.appendChild(b);
    empty.appendChild(document.createTextNode(' Hive of the Week is a Gource bee-swarm replay of the featured project\u2019s public activity, rendered by the weekly workflow once a project is featured.'));
    el.appendChild(empty);
  }
  var links=document.createElement('div');links.className='hotw-links';
  [['Source log',d.gource_log_url],['Leaderboard',d.leaderboard_url],['Video',d.video_url]].forEach(function(pair){
    if(!pair[1])return;var a=document.createElement('a');a.href=pair[1];a.textContent=pair[0];links.appendChild(a);
  });
  if(links.childNodes.length)el.appendChild(links);
}
function teamRows(rows){
  rows=(rows||[]).slice(0,5);
  if(!rows.length)return '<div class="ops-empty">No opt-in team members yet.</div>';
  return '<div class="team-league-rows">'+rows.map(function(x){
    var top=(x.top_contributors||[]).slice(0,3).map(esc).join(', ');
    return '<div class="lb-row"><div class="lb-rank">#'+Number(x.rank||0)+'</div><div class="lb-name">'+esc(x.team||'Wildcard')+(top?'<div class="effective-sub">'+top+'</div>':'')+'</div><div class="lb-stat lb-primary">'+Number(x.tasks_completed||0)+'</div><div class="lb-stat">'+Number(x.members||0)+' members</div></div>';
  }).join('')+'</div>';
}
function renderTeamLeagues(data){
  var el=document.getElementById('team-leagues'),cnt=document.getElementById('teams-count');if(!el)return;
  // A league is a non-empty group; headings are only rendered for those so the
  // count and the body agree (#12109).
  var groups=[['Distros',data.by_distro||[]],['OS families',data.by_os_family||[]],['Agents',data.by_agent||[]]].filter(function(g){return g[1].length;});
  if(cnt)cnt.textContent=groups.length+(groups.length===1?' league':' leagues');
  var rare=data.rarest_setup;
  var rareHTML=rare?'<div class="ops-empty"><b>Rarest setup:</b> '+esc(rare.team||'Wildcard')+(rare.member?' · '+esc(rare.member):'')+(rare.kernel?' · kernel '+esc(rare.kernel):'')+'</div>':'';
  if(!groups.length){el.innerHTML=rareHTML+'<div class="ops-empty">No opt-in team members yet.</div>';return;}
  el.innerHTML=rareHTML+groups.map(function(g){return '<div class="effective-section-title">'+g[0]+'</div>'+teamRows(g[1]);}).join('');
}

var OPS_SORT_KEY='hive.ops.tableSort';
function opsSortReadAll(){try{return JSON.parse(localStorage.getItem(OPS_SORT_KEY)||'{}')||{};}catch(e){return {};}}
function opsSortRead(tableId){var all=opsSortReadAll(),s=all[tableId]||{};return(s.col&&s.dir)?{col:String(s.col),dir:s.dir==='desc'?'desc':'asc'}:{};}
function opsSortWrite(tableId,state){try{var all=opsSortReadAll();if(state&&state.col&&state.dir)all[tableId]=state;else delete all[tableId];localStorage.setItem(OPS_SORT_KEY,JSON.stringify(all));}catch(e){}}
function opsSortEmpty(v){return v==null||String(v).trim()==='';}
function opsSortNumeric(v){if(typeof v==='number')return isFinite(v)?v:null;var n=parseFloat(String(v||'').replace(/[^0-9+.-]/g,''));return isFinite(n)?n:null;}
function opsSortRows(rows,col,dir,type,valueOf){
  var list=(rows||[]).map(function(row,i){return{row:row,i:i};});
  if(!col||!dir)return list.map(function(x){return x.row;});
  var numeric=type==='number'||type==='percent';
  list.sort(function(a,b){
    var av=valueOf?valueOf(a.row,col):a.row&&a.row[col],bv=valueOf?valueOf(b.row,col):b.row&&b.row[col];
    var ae=opsSortEmpty(av),be=opsSortEmpty(bv);
    if(ae||be){if(ae&&be)return a.i-b.i;return ae?1:-1;}
    var cmp;
    if(numeric){var an=opsSortNumeric(av),bn=opsSortNumeric(bv);if(an==null||bn==null){if(an==null&&bn==null)cmp=0;else return an==null?1:-1;}else cmp=an===bn?0:(an<bn?-1:1);}else{cmp=String(av).toLowerCase().localeCompare(String(bv).toLowerCase(),undefined,{numeric:true,sensitivity:'base'});}
    if(cmp===0)return a.i-b.i;
    return dir==='desc'?-cmp:cmp;
  });
  return list.map(function(x){return x.row;});
}
function opsSortNextState(cur,col,type){
  var first=(type==='number'||type==='percent')?'desc':'asc',second=first==='asc'?'desc':'asc';
  if(!cur||cur.col!==col)return{col:col,dir:first};
  if(cur.dir===first)return{col:col,dir:second};
  return{};
}
function opsSortableTable(tableId,opts){
  opts=opts||{};
  var cols={},columns=opts.columns||[];
  columns.forEach(function(c){cols[c.key]=c;});
  var state=opsSortRead(tableId);
  if(!cols[state.col])state={};
  var active=cols[state.col]||{};
  var rows=opsSortRows(opts.rows||[],state.col,state.dir,active.type||'text',function(row,col){var c=cols[col]||{};return c.value?c.value(row):row&&row[col];});
  return{rows:rows,state:state,ariaSort:function(col){return state.col===col?(state.dir==='asc'?'ascending':'descending'):'none';},header:function(col,label,cls){
    var c=cols[col]||{},activeCol=state.col===col,arrow=activeCol?(state.dir==='asc'?'↑':'↓'):'';
    return '<span class="ops-sort-heading '+(cls||'')+'" role="columnheader" aria-sort="'+(activeCol?(state.dir==='asc'?'ascending':'descending'):'none')+'"><button type="button" class="ops-sort-btn" data-ops-sort-table="'+esc(tableId)+'" data-ops-sort-col="'+esc(col)+'" data-ops-sort-type="'+esc(c.type||'text')+'" aria-label="Sort by '+esc(label)+'">'+esc(label)+'<span class="ops-sort-arrow" aria-hidden="true">'+arrow+'</span></button></span>';
  }};
}
document.addEventListener('click',function(e){
  var b=e.target&&e.target.closest&&e.target.closest('[data-ops-sort-table]');
  if(!b)return;
  e.preventDefault();
  var tableId=b.getAttribute('data-ops-sort-table')||'',col=b.getAttribute('data-ops-sort-col')||'',type=b.getAttribute('data-ops-sort-type')||'text';
  opsSortWrite(tableId,opsSortNextState(opsSortRead(tableId),col,type));
  if(tableId==='effective-models'&&effectiveModelsLastData){renderEffectiveModels(effectiveModelsLastData);}
  else if(tableId==='leaderboard'&&lbLastData){renderLeaderboard(lbLastData.contribs);}
  else if(tableId==='admin-tier-limits'){renderAdminTierLimits();}
});
var effectiveModelsWindow='7d';
var effectiveModelsFilter='all';
// effectiveModelsSort is the ranking order (?eff_sort=raw|adjusted), kept in
// the page URL so a shared link opens on the same order (#22314).
var effectiveModelsSort=(function(){try{return new URLSearchParams(window.location.search).get('eff_sort')==='adjusted'?'adjusted':'raw';}catch(e){return 'raw';}})();
function effectiveModelsSortSave(){try{var u=new URL(window.location.href);if(effectiveModelsSort==='adjusted')u.searchParams.set('eff_sort','adjusted');else u.searchParams.delete('eff_sort');history.replaceState(null,'',u.pathname+(u.searchParams.toString()?('?'+u.searchParams.toString()):'')+u.hash);}catch(e){}}
function effectiveBreadthCell(x){
  if(x.distinct_contributors==null&&x.distinct_repos==null&&x.distinct_configurations==null&&!x.difficulty_mix)return '—';
  var badge=x.concentrated?'<span class="effective-badge" title="One contributor ('+effectivePct(x.top_contributor_share)+') or one configuration ('+effectivePct(x.top_configuration_share)+') produced most of this row">single setup</span>':'';
  return Number(x.distinct_contributors||0)+' contrib'+badge+'<div class="effective-sub">'+Number(x.distinct_repos||0)+' repos · '+Number(x.distinct_configurations||0)+' configs</div>';
}
function effectiveDifficultyCell(x){
  var m=x.difficulty_mix;if(!m)return '—';
  return Number(m.easy||0)+' / '+Number(m.medium||0)+' / '+Number(m.hard||0)+'<div class="effective-sub">'+Number(m.unknown||0)+' unknown</div>';
}
function effectiveIssueQualityCell(x){
  var m=x.issue_quality_mix;if(!m)return '—';
  var given=Number(m.code_given||0);
  return Number(m.specified||0)+' / '+Number(m.partial||0)+' / '+Number(m.bare||0)+'<div class="effective-sub">'+(given?given+' gave the code · ':'')+Number(m.unknown||0)+' unknown</div>';
}
function effectiveScoreCell(x){
  var adj=effectiveModelsSort==='adjusted';
  var v=Number((adj?x.adjusted_score:x.score)||0).toFixed(3);
  var iv=Array.isArray(x.score_interval)&&x.score_interval.length===2?Number(x.score_interval[0]).toFixed(2)+'–'+Number(x.score_interval[1]).toFixed(2):'';
  var sub=adj?('raw '+Number(x.score||0).toFixed(3)+(x.adjusted_fallback?' · no known difficulty':' · ×'+Number(x.difficulty_factor||1).toFixed(2))):(x.adjusted_score!=null?'adjusted '+Number(x.adjusted_score||0).toFixed(3):'');
  return v+(iv?'<div class="effective-sub">'+iv+'</div>':'')+(sub?'<div class="effective-sub">'+sub+'</div>':'');
}
// Failure attribution (#22313): 'model' charges only task failures to the
// score, 'all' restores the old count-everything view. The choice is kept in
// the page URL's query string (?failures=), so a shared link shows the same
// table.
var effectiveModelsFailures='model';
try{(function(){var p=new URLSearchParams(location.search).get('failures');if(p==='all'||p==='model')effectiveModelsFailures=p;})();}catch(e){}
try{(function(){var on=document.querySelector('[data-eff-failures="'+effectiveModelsFailures+'"]');if(on){document.querySelectorAll('[data-eff-failures]').forEach(function(b){b.classList.toggle('active',b===on);});}})();}catch(e){}
// Composite formula (#22335) and recency half-life (#22346): both kept in the
// page URL under the API's own names (?rank_by=, ?half_life=), so a shared
// link opens the same view. An empty half-life sends nothing and follows the
// hive's saved default; 'off' asks for no weighting explicitly.
var effectiveModelsRankBy='success';
try{(function(){var p=new URLSearchParams(location.search).get('rank_by');if(p==='quality'||p==='cost')effectiveModelsRankBy=p;})();}catch(e){}
var effectiveModelsHalfLife='';
try{(function(){var p=new URLSearchParams(location.search).get('half_life');if(p==='7d'||p==='14d'||p==='30d')effectiveModelsHalfLife=p;else if(p==='0'||p==='0d'||p==='off')effectiveModelsHalfLife='off';})();}catch(e){}
function effectiveModelsViewQuery(){
  var q='';
  if(effectiveModelsRankBy!=='success')q+='&rank_by='+encodeURIComponent(effectiveModelsRankBy);
  if(effectiveModelsHalfLife==='off')q+='&half_life=0';
  else if(effectiveModelsHalfLife)q+='&half_life='+encodeURIComponent(effectiveModelsHalfLife);
  return q;
}
function effectiveModelsViewSave(){
  try{
    var u=new URL(location.href);
    if(effectiveModelsRankBy!=='success')u.searchParams.set('rank_by',effectiveModelsRankBy);else u.searchParams.delete('rank_by');
    if(effectiveModelsHalfLife==='off')u.searchParams.set('half_life','0');
    else if(effectiveModelsHalfLife)u.searchParams.set('half_life',effectiveModelsHalfLife);
    else u.searchParams.delete('half_life');
    history.replaceState(null,'',u);
  }catch(e){}
}
function effectiveModelsViewSync(){
  document.querySelectorAll('[data-eff-rank]').forEach(function(b){var on=b.getAttribute('data-eff-rank')===effectiveModelsRankBy;b.classList.toggle('active',on);b.setAttribute('aria-pressed',on?'true':'false');});
  document.querySelectorAll('[data-eff-halflife]').forEach(function(b){var on=b.getAttribute('data-eff-halflife')===effectiveModelsHalfLife;b.classList.toggle('active',on);b.setAttribute('aria-pressed',on?'true':'false');});
}
var effectiveModelsLastData=null;
var effectiveModelsLoadSeq=0;
var effectiveModelsRequested=false;
// Minimum sample and grouping (#22320): the same controls, with the same
// semantics, as Governor -> PRs by model (static-src/js/governor-pr-models-sample.js).
// Kept in the page URL under the API's own names (?min_sample=,
// ?sample_basis=runs|merged_prs, ?group_by=, #22317/#22318) so a reload keeps
// them; nothing set means the server's saved default.
var EFF_SAMPLE_PRESETS=[5,25,50,100,200],EFF_SAMPLE_MAX=1000;
var effectiveModelsSample=effSampleFromURL();
var effectiveModelsSampleCustom=effectiveModelsSample.min>0&&EFF_SAMPLE_PRESETS.indexOf(effectiveModelsSample.min)<0;
function effSampleFromURL(){
  var q;try{q=new URLSearchParams(location.search);}catch(e){q=new URLSearchParams('');}
  var n=parseInt(q.get('min_sample')||'',10),b=q.get('sample_basis');
  return{min:(n>=1&&n<=EFF_SAMPLE_MAX)?n:0,basis:(b==='runs'||b==='merged_prs')?b:'',group:q.get('group_by')==='model_effort_config'?'model_effort_config':'model'};
}
function effSampleToURL(){
  try{
    var u=new URL(location.href),s=effectiveModelsSample;
    if(s.min)u.searchParams.set('min_sample',String(s.min));else u.searchParams.delete('min_sample');
    if(s.basis)u.searchParams.set('sample_basis',s.basis);else u.searchParams.delete('sample_basis');
    if(s.group!=='model')u.searchParams.set('group_by',s.group);else u.searchParams.delete('group_by');
    history.replaceState(history.state,'',u.toString());
  }catch(e){}
}
function effSampleQuery(){var s=effectiveModelsSample;return (s.min?'&min_sample='+s.min:'')+(s.basis?'&sample_basis='+s.basis:'')+(s.group!=='model'?'&group_by='+s.group:'');}
function effSampleBasisLabel(b){return b==='runs'?'runs':'merged PRs';}
// effSampleApplied is the threshold and basis the server applied; older
// servers only report min_merged_prs.
function effSampleApplied(data){
  var basis=data&&data.sample_basis==='runs'?'runs':'merged_prs';
  var min=Number(data&&data.min_sample||0)||(basis==='runs'?effectiveModelsSample.min:Number(data&&data.min_merged_prs||0))||5;
  return{min:min,basis:basis};
}
function effSampleSet(next){
  for(var k in next)effectiveModelsSample[k]=next[k];
  effSampleToURL();effSampleSyncControls(effectiveModelsLastData);loadEffectiveModels();
}
function effSampleSyncControls(data){
  var s=effectiveModelsSample,shown=s.min||effSampleApplied(data||{}).min;
  var custom=effectiveModelsSampleCustom||EFF_SAMPLE_PRESETS.indexOf(shown)<0;
  var sel=document.getElementById('effective-min-sample'),inp=document.getElementById('effective-min-sample-custom');
  if(sel)sel.value=custom?'custom':String(shown);
  if(inp){inp.hidden=!custom;if(document.activeElement!==inp)inp.value=String(shown);}
  var basis=s.basis||(data&&data.sample_fallback?'runs':(data&&data.sample_basis==='runs'?'runs':'merged_prs'));
  document.querySelectorAll('[data-eff-basis]').forEach(function(b){var on=b.getAttribute('data-eff-basis')===basis;b.classList.toggle('active',on);b.setAttribute('aria-pressed',on?'true':'false');});
  document.querySelectorAll('[data-eff-group]').forEach(function(b){var on=b.getAttribute('data-eff-group')===s.group;b.classList.toggle('active',on);b.setAttribute('aria-pressed',on?'true':'false');});
}
// effSampleNote says when the runs basis fell back to merged PRs, so zero
// runs never reads as zero effectiveness, and how many rows the threshold kept
// out of the rank, with a way to the Not enough data yet section.
function effSampleNote(data){
  var el=document.getElementById('effective-models-sample-note');if(!el)return;
  var html='';
  if(data&&data.sample_fallback)html+='No runs are recorded for this view (hive agents never record contributor runs), so the minimum counts merged PRs instead. No runs means unmeasured, not ineffective. ';
  var hidden=Number(data&&data.hidden_rows||0);
  if(hidden>0){var a=effSampleApplied(data);html+=hidden+' combination'+(hidden===1?'':'s')+' hidden below '+a.min+' '+esc(effSampleBasisLabel(a.basis))+' &middot; <a href="#effective-models-insufficient" class="effective-link" data-eff-show-insufficient>show them</a>';}
  el.innerHTML=html;el.hidden=!html;
}
if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',function(){effSampleSyncControls(null);});else effSampleSyncControls(null);
document.addEventListener('change',function(e){
  var t=e.target;if(!t)return;
  if(t.id==='effective-min-sample'){
    if(t.value==='custom'){effectiveModelsSampleCustom=true;effSampleSyncControls(effectiveModelsLastData);var inp=document.getElementById('effective-min-sample-custom');if(inp)inp.focus();return;}
    var n=parseInt(t.value,10);effectiveModelsSampleCustom=false;effSampleSet({min:(n>=1&&n<=EFF_SAMPLE_MAX)?n:0});return;
  }
  if(t.id==='effective-min-sample-custom'){
    var v=Math.round(Number(t.value));
    if(v>=1&&v<=EFF_SAMPLE_MAX){effectiveModelsSampleCustom=true;effSampleSet({min:v});}else effSampleSyncControls(effectiveModelsLastData);
  }
});
function effectivePct(v){return ((Number(v)||0)*100).toFixed(0)+'%%';}
function effectiveRunPct(x,v){return Number(x&&x.runs||0)>0?effectivePct(v):'—';}
// effectiveRateCI shows a rate's sample size and compact Wilson 95%% interval
// inline, with the full interval on hover (#22319). key names the rate
// (first_pass_merge_rate, verified_pr_run_rate, ...); its key_n and key_ci
// fields come from the API. Without an interval (n = 0) the cell is unchanged.
function effectiveRateCI(x,key,cell){
  var r=x&&x[key+'_ci'];
  if(!r||r.length!==2)return cell;
  var n=Number(x[key+'_n']||0),lo=Math.round((Number(r[0])||0)*100),hi=Math.round((Number(r[1])||0)*100);
  return '<div class="effective-rate" title="95%% Wilson interval '+lo+'%% to '+hi+'%% over n='+n+'">'+cell+'<div class="effective-sub effective-ci">n='+n+' · '+lo+'-'+hi+'%%</div></div>';
}
// Setup reliability (#22313): the share of attempted runs (runs plus
// environment and unspecified failures) that did not fail for setup reasons,
// with the failed count beside it. '—' when nothing was attempted.
function effectiveSetupPct(x){
  var runs=Number(x&&x.runs||0),setup=Number(x&&x.setup_failed_runs||0);
  var attempted=runs+setup;
  if(attempted<=0)return '—';
  return effectivePct((attempted-setup)/attempted)+' ('+setup+' setup)';
}
function effectiveCoverageText(c){
  if(!c)return '';
  var days=Number(c.closed_pr_lookback_days||0);
  var prs='Closed PRs: last '+days+' days scanned'+(c.closed_prs_partial?' (partial for this window)':'');
  var runs='Runs: '+(c.runs_since?'since '+String(c.runs_since).slice(0,10):'none retained')+(c.runs_partial?' (older runs rotated out)':'');
  var clamp='';
  if(Number(c.runs_excluded_before_pr_history||0)>0&&c.scored_runs_since){
    clamp=' Scoring starts '+String(c.scored_runs_since).slice(0,10)+': '+Number(c.runs_excluded_before_pr_history||0)+' older run(s) are excluded because the closed-PR history does not reach back that far.';
  }
  return 'Coverage — '+prs+' · '+runs+'.'+clamp;
}
function effectiveFixed(v){return (Number(v)||0).toFixed(1);}
// effectiveSampledPct / effectiveSampledMinutes render a column that rests on
// its own sample (#22347): a dash when nothing was measured, never 0%%.
function effectiveSampledPct(v,n){return Number(n||0)>0?effectivePct(v):'—';}
function effectiveSampledMinutes(m,n){
  if(!(Number(n||0)>0))return '—';
  m=Number(m||0);if(m<=0)return '&lt;1m';
  if(m>=1440){var d=Math.floor(m/1440),h=Math.floor((m%%1440)/60);return h>0?d+'d '+h+'h':d+'d';}
  if(m>=60){var hh=Math.floor(m/60),mm=Math.round(m%%60);return mm>0?hh+'h '+mm+'m':hh+'h';}
  return Math.round(m)+'m';
}
function effectiveSampledValue(v,n){return Number(n||0)>0?Number(v||0):null;}
// effectiveFmtTokens renders a token count compactly (#22331 family).
function effectiveFmtTokens(n){
  n=Number(n||0);
  if(n>=1000000)return (n/1000000).toFixed(1)+'M';
  if(n>=1000)return (n/1000).toFixed(1)+'k';
  return String(Math.round(n));
}
// effectiveUsageTokens / effectiveUsageCost render one role-split token or
// cost column (#22331 family): the total with the executor / prewalk /
// advisor split beneath it. '—' when no run reported usage - unknown, never
// a measured 0.
function effectiveUsageTokens(split){
  if(!split)return '—';
  return effectiveFmtTokens(split.total)+'<div class="effective-sub">e '+effectiveFmtTokens(split.executor)+' · p '+effectiveFmtTokens(split.prewalk)+' · a '+effectiveFmtTokens(split.advisor)+'</div>';
}
function effectiveUsageCost(split){
  if(!split)return '—';
  var f=function(v){return '$'+(Number(v)||0).toFixed(2);};
  return f(split.total)+'<div class="effective-sub">e '+f(split.executor)+' · p '+f(split.prewalk)+' · a '+f(split.advisor)+'</div>';
}
function effectiveCloseReasons(x){
  var r=x.closed_unmerged_reasons||{};
  return Number(x.closed_unmerged||0)+' closed: '+Number(r.superseded||0)+' superseded · '+Number(r.duplicate||0)+' duplicate · '+Number(r.other||0)+' other'+(Number(r.moved||0)>0?' · '+Number(r.moved)+' moved into a replacement PR':'');
}
function loadEffectiveModelsIfOpen(){
  if(effectiveModelsRequested||ccOpsSectionRead('effective-models-card'))return;
  loadEffectiveModels();
}
// Verdict summary (#22628): Good / Mixed / Poor / Not enough data per model
// and setup, the window only, served by the same builder as Governor > PRs
// by model, so the two pages and MCP pr_models_read always agree. Each row
// shows its run configuration (backend, executor effort, prewalk and advisor)
// so two configurations of one model and setup never read the same (#22804).
var effectiveVerdictLabels=[['good','Good'],['mixed','Mixed'],['poor','Poor'],['not_enough_data','Not enough data']];
var effectiveVerdictColumns={merged_prs:'merged PRs',merge_rate:'merge rate',first_pass_rate:'first pass',time_to_merge:'time to merge',cost_per_merged_pr:'cost / merged PR'};
function effectiveVerdictValue(r,c){
  var pct=function(v){return v==null?'—':Math.round(Number(v)*100)+'%%';};
  if(c==='merged_prs')return String(Number(r.merged_prs||0));
  if(c==='merge_rate')return pct(r.merge_rate);
  if(c==='first_pass_rate')return pct(r.first_pass_rate);
  if(c==='time_to_merge'){var m=r.median_time_to_merge_minutes;if(m==null)return '—';return m>=60?Math.round(m/60)+'h':Math.round(m)+'m';}
  if(c==='cost_per_merged_pr')return r.cost_per_merged_pr_usd==null?'—':'$'+Number(r.cost_per_merged_pr_usd).toFixed(2);
  return '—';
}
// One row per model (#24297): its harnesses, efforts and setups are listed
// under it, unranked and without a verdict of their own.
function effectiveVerdictBreakdown(r){
  var parts=(r&&r.breakdown)||[];
  if(parts.length<2)return '';
  var pct=function(v){return v==null?'—':Math.round(Number(v)*100)+'%%';};
  return '<details class="effective-sub"><summary>Setups &middot; '+parts.length+'</summary>'+parts.map(function(b){return '<div title="'+esc(b.configuration||'')+'">'+esc(b.heading||'unknown')+' &middot; '+esc(b.setup||'unknown')+' &mdash; '+Number(b.prs||0)+' PRs, merged '+Number(b.merged_prs||0)+' of '+Number(b.decided_prs||0)+' ('+pct(b.merge_rate)+')</div>';}).join('')+'</details>';
}
function renderEffectiveVerdicts(d){
  var mount=document.getElementById('effective-models-verdicts');if(!mount)return;
  var rows=(d&&d.rows)||[];
  if(!rows.length){mount.innerHTML='';return;}
  var cols=((d.columns&&d.columns.length)?d.columns:['merged_prs']).filter(function(c){return effectiveVerdictColumns[c];});
  var html='';
  effectiveVerdictLabels.forEach(function(v){
    var group=rows.filter(function(r){return r.verdict===v[0];});
    if(!group.length)return;
    html+='<div class="effective-verdict-group verdict-'+v[0]+'"><div class="effective-verdict-head">'+esc(v[1])+' &middot; '+group.length+'</div>'+group.map(function(r){
      // #23154/#23109: the server folds spelling variants and puts the effort
      // label and CLI in the heading, so two rows of one model never read
      // alike; merged spellings stay in the hover text.
      var heading=r.heading||((r.model||'unknown')+' ('+(r.effort_label||r.effort||'unknown')+')');
      var seen=(r.model_spellings&&r.model_spellings.length>1)?('seen as: '+r.model_spellings.join(', ')):'';
      var tip=(r.configuration||'configuration unknown')+(seen?'\n'+seen:'');
      // The short reason in the verdict color, the same line as Governor > PRs
      // by model; the full sentence and its numbers stay in the hover text.
      var why=r.verdict_why||{};
      if(why.text)tip+='\n'+why.text+(why.data?'\n'+why.data:'');
      var whyHtml=why.short?'<div class="effective-sub effective-verdict-why"><b>'+esc(v[1])+':</b> '+esc(why.short)+'</div>':'';
      // The score the verdict compares, and what it must beat, as on Governor.
      var scoreHtml=why.score_text?'<div class="effective-sub effective-verdict-score"><b>'+esc(why.score_text)+'</b>'+(why.good_needs?' &middot; '+esc(why.good_needs):'')+'</div>':'';
      var numbers=why.short?(r.numbers||''):(r.reason||'');
      return '<div class="effective-verdict-row" title="'+esc(tip)+'"><div><b>'+esc(heading)+'</b> <span class="effective-sub">'+esc(r.setup||'unknown')+'</span>'+whyHtml+scoreHtml+'<div class="effective-sub effective-verdict-config">'+esc(r.configuration||'configuration unknown')+'</div>'+(numbers?'<div class="effective-sub">'+esc(numbers)+'</div>':'')+effectiveVerdictBreakdown(r)+'</div><div class="effective-verdict-nums">'+cols.map(function(c){return '<span>'+esc(effectiveVerdictValue(r,c))+' '+esc(effectiveVerdictColumns[c])+'</span>';}).join('')+'</div></div>';
    }).join('')+'</div>';
  });
  mount.innerHTML='<p class="ops-note effective-verdicts-note">Verdicts against this hive&rsquo;s baseline, the same as Governor &rsaquo; PRs by model: <b>Good</b> and <b>Poor</b> are clearly above or below it, <b>Mixed</b> is not clearly different, and a model under '+Number(d.min_merged_prs||5)+' merged PRs is <b>Not enough data</b>. The table below keeps every column and control.</p>'+html;
}
var effectiveVerdictSeq=0;
function loadEffectiveVerdicts(){
  var seq=++effectiveVerdictSeq;
  fetch('/api/contribute/effective-models?window='+encodeURIComponent(effectiveModelsWindow)+'&filter='+encodeURIComponent(effectiveModelsFilter)+'&view=summary').then(function(r){return r.json();}).then(function(d){if(seq===effectiveVerdictSeq)renderEffectiveVerdicts(d||{});}).catch(function(){if(seq===effectiveVerdictSeq)renderEffectiveVerdicts({});});
}
function loadEffectiveModels(){
  effectiveModelsRequested=true;
  loadEffectiveVerdicts();
  var mount=document.getElementById('effective-models-ranked');if(!mount)return;
  mount.innerHTML='<div class="ops-empty">Loading effective models&hellip;</div>';
  document.querySelectorAll('[data-eff-sort]').forEach(function(b){b.classList.toggle('active',b.getAttribute('data-eff-sort')===effectiveModelsSort);});
  effectiveModelsViewSync();
  var url='/api/contribute/effective-models?window='+encodeURIComponent(effectiveModelsWindow)+'&filter='+encodeURIComponent(effectiveModelsFilter)+'&failures='+encodeURIComponent(effectiveModelsFailures)+effSampleQuery()+'&sort='+encodeURIComponent(effectiveModelsSort)+effectiveModelsViewQuery();
  effectiveModelsLoadSeq=(effectiveModelsLoadSeq||0)+1;var seq=effectiveModelsLoadSeq;
  fetch(url).then(function(r){return r.json();}).then(function(d){if(seq!==effectiveModelsLoadSeq)return;renderEffectiveModels(d||{});}).catch(function(){
    if(seq!==effectiveModelsLoadSeq)return;
    mount.innerHTML='<div class="ops-empty">Could not load effective models.</div>';
  });
}
function renderEffectiveModels(data){
  var mount=document.getElementById('effective-models-ranked');if(!mount)return;
  effectiveModelsLastData=data||{};
  var ranked=data.ranked||[], insufficient=data.insufficient||[];
  var count=document.getElementById('effective-models-count');
  var applied=effSampleApplied(data);
  if(count)count.textContent=ranked.length+' ranked · min '+applied.min+' '+effSampleBasisLabel(applied.basis)+(applied.basis!=='runs'&&data.min_runs?' and '+data.min_runs+' runs':'')+(data.sample_fallback?' (no runs recorded)':'');
  effSampleSyncControls(data);effSampleNote(data);
  var cov=document.getElementById('effective-models-coverage');
  if(cov)cov.textContent=effectiveCoverageText(data.coverage);
  var effColumns=[
    {key:'model',type:'text',value:function(x){return (x.model||'')+' '+(x.backend||'')+' '+(x.runtime||'');}},
    {key:'score',type:'number',value:function(x){return effectiveModelsSort==='adjusted'?x.adjusted_score:x.score;}},
    {key:'evidence',type:'number',value:function(x){return x.distinct_contributors;}},
    {key:'difficulty',type:'number',value:function(x){var m=x.difficulty_mix||{};return Number(m.hard||0);}},
    {key:'issue_quality',type:'number',value:function(x){var m=x.issue_quality_mix||{};return Number(m.specified||0);}},
    {key:'merged_prs',type:'number',value:function(x){return x.merged_prs;}},
    {key:'first_pass_merge_rate',type:'percent',value:function(x){return x.first_pass_merge_rate;}},
    {key:'avg_review_rounds',type:'number',value:function(x){return x.avg_review_rounds;}},
    {key:'avg_fix_attempts',type:'number',value:function(x){return x.avg_fix_attempts;}},
    {key:'runs',type:'number',value:function(x){return x.runs;}},
    {key:'verified_pr_run_rate',type:'percent',value:function(x){return x.verified_pr_run_rate;}},
    {key:'failure_rate',type:'percent',value:function(x){return x.failure_rate;}},
    {key:'task_failed_runs',type:'number',value:function(x){return x.task_failed_runs;}},
    {key:'setup_reliability',type:'percent',value:function(x){return Number(x&&x.runs||0)+Number(x&&x.setup_failed_runs||0)>0?Number(x.setup_reliability||0):0;}},
    {key:'unspecified_failed_runs',type:'number',value:function(x){return x.unspecified_failed_runs;}},
    {key:'nothing_to_ship_rate',type:'percent',value:function(x){return x.nothing_to_ship_rate;}},
    {key:'first_push_ci_pass_rate',type:'percent',value:function(x){return effectiveSampledValue(x.first_push_ci_pass_rate,x.first_push_ci_samples);}},
    {key:'maintainer_edit_rate',type:'percent',value:function(x){return effectiveSampledValue(x.maintainer_edit_rate,x.maintainer_edit_samples);}},
    {key:'hive_fixer_share',type:'percent',value:function(x){return effectiveSampledValue(x.hive_fixer_share,x.hive_fixer_samples);}},
    {key:'revert_rate_14d',type:'percent',value:function(x){return effectiveSampledValue(x.revert_rate_14d,x.revert_eligible_14d);}},
    {key:'outside_queue_share',type:'percent',value:function(x){return effectiveSampledValue(x.outside_queue_share,x.prs);}},
    {key:'closed_unmerged_rate',type:'percent',value:function(x){return effectiveSampledValue(x.closed_unmerged_rate,Number(x.merged_prs||0)+Number(x.closed_unmerged||0));}},
    {key:'median_claim_to_pr_minutes',type:'number',value:function(x){return effectiveSampledValue(x.median_claim_to_pr_minutes,x.claim_to_pr_samples);}},
    {key:'median_pr_to_merge_minutes',type:'number',value:function(x){return effectiveSampledValue(x.median_pr_to_merge_minutes,x.pr_to_merge_samples);}},
    {key:'median_tokens_per_run',type:'number',value:function(x){return x.median_tokens_per_run?x.median_tokens_per_run.total:null;}},
    {key:'tokens_per_merged_pr',type:'number',value:function(x){return x.tokens_per_merged_pr!=null?Number(x.tokens_per_merged_pr):null;}},
    {key:'cost_per_merged_pr_usd',type:'number',value:function(x){return x.cost_per_merged_pr_usd?x.cost_per_merged_pr_usd.total:null;}},
    {key:'worst_prs',type:'text',value:function(x){return (x.most_reworked||[]).map(function(pr){return (pr.repo||'')+'#'+(pr.number||'');}).join(' ');}}
  ];
  function rows(list, empty, tiered){
    if(!list.length)return '<div class="ops-empty">'+empty+'</div>';
    var sortable=opsSortableTable('effective-models',{rows:list,columns:effColumns});
    // Tier headers only while the rows are in rank order: a column sort
    // would scatter a tier's rows.
    var showTiers=tiered&&!sortable.state.col,lastTier=0;
    return '<table class="effective-table"><thead><tr>'+
      '<th aria-sort="'+sortable.ariaSort('model')+'">'+sortable.header('model','Model / CLI')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('score')+'">'+sortable.header('score',effectiveModelsSort==='adjusted'?'Adjusted score':'Score')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('evidence')+'">'+sortable.header('evidence','Evidence')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('difficulty')+'">'+sortable.header('difficulty','Easy / med / hard')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('issue_quality')+'">'+sortable.header('issue_quality','Spec / part / bare')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('merged_prs')+'">'+sortable.header('merged_prs','Merged PRs')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('first_pass_merge_rate')+'">'+sortable.header('first_pass_merge_rate','First-pass')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('avg_review_rounds')+'">'+sortable.header('avg_review_rounds','Review rounds')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('avg_fix_attempts')+'">'+sortable.header('avg_fix_attempts','Fix attempts')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('runs')+'">'+sortable.header('runs','Runs')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('verified_pr_run_rate')+'">'+sortable.header('verified_pr_run_rate','PR run rate')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('failure_rate')+'">'+sortable.header('failure_rate','Failure')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('task_failed_runs')+'">'+sortable.header('task_failed_runs','Task fails')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('setup_reliability')+'">'+sortable.header('setup_reliability','Setup reliability')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('unspecified_failed_runs')+'">'+sortable.header('unspecified_failed_runs','Unspecified')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('nothing_to_ship_rate')+'">'+sortable.header('nothing_to_ship_rate','Nothing to ship')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('first_push_ci_pass_rate')+'">'+sortable.header('first_push_ci_pass_rate','CI 1st push')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('maintainer_edit_rate')+'">'+sortable.header('maintainer_edit_rate','Maintainer edit')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('hive_fixer_share')+'">'+sortable.header('hive_fixer_share','Hive fixer')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('revert_rate_14d')+'">'+sortable.header('revert_rate_14d','Reverted 14d')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('outside_queue_share')+'">'+sortable.header('outside_queue_share','Outside queue')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('closed_unmerged_rate')+'">'+sortable.header('closed_unmerged_rate','Closed unmerged')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('median_claim_to_pr_minutes')+'">'+sortable.header('median_claim_to_pr_minutes','Claim→PR')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('median_pr_to_merge_minutes')+'">'+sortable.header('median_pr_to_merge_minutes','PR→merge')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('median_tokens_per_run')+'">'+sortable.header('median_tokens_per_run','Tokens/run')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('tokens_per_merged_pr')+'">'+sortable.header('tokens_per_merged_pr','Tokens / merged PR')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('cost_per_merged_pr_usd')+'">'+sortable.header('cost_per_merged_pr_usd','Cost/PR')+'</th>'+
      '<th aria-sort="'+sortable.ariaSort('worst_prs')+'">'+sortable.header('worst_prs','Worst PRs')+'</th></tr></thead><tbody>'+
      sortable.rows.map(function(x){
        var worst=(x.most_reworked||[]).slice(0,3).map(function(pr){
          var label=(pr.repo||'')+'#'+(pr.number||'');
          return pr.url?'<a class="effective-link" href="'+esc(pr.url)+'" target="_blank" rel="noopener">'+esc(label)+'</a>':esc(label);
        }).join('<br>');
        var splitLabel=x.configuration?(' · '+esc(x.configuration)):(x.effort?(' · effort '+esc(x.effort)):'');
        var seenSpellings=(x.model_spellings&&x.model_spellings.length>1)?(' · seen as '+esc(x.model_spellings.join(', '))):'';
        var modelLabel=x.model==='router-alias-unresolved'?'router alias (model not resolved)':(x.model||'unknown');
        var heading=x.heading||(modelLabel+(x.config_id||x.effort?' ('+(x.effort_label||x.effort||'unknown')+')':''));
        var versionLabel=(x.model_versions&&x.model_versions.length)?(' · v '+esc(x.model_versions.join(', '))):'';
        // #25038: mixed-model note. A row whose runs spent a large share of
        // their recorded turns on other models (subagents, mid-run switches)
        // says so, so the reader knows the score is not one model alone; the
        // score itself keeps crediting the row's model.
        var mixedLabel=(Number(x.turn_count||0)>0&&Number(x.other_model_turns||0)>=10&&Number(x.other_model_turn_share||0)>=0.2)
          ?(' · <span title="'+esc(Number(x.other_model_turns||0)+' of '+Number(x.turn_count||0)+' recorded turns ran on other models (subagents, mid-run switches); the score still credits this model alone')+'">'+Math.round(Number(x.other_model_turn_share||0)*100)+'%% of turns on other models</span>')
          :'';
        var tierRow='';
        if(showTiers&&x.tier&&x.tier!==lastTier){lastTier=x.tier;tierRow='<tr class="effective-tier-row"><td colspan="13">Tier '+Number(x.tier)+' · differences within a tier are not significant</td></tr>';}
        return tierRow+'<tr><td><div class="effective-model"><b>'+(x.effectiveness_rank?'#'+Number(x.effectiveness_rank)+' ':'')+esc(heading)+'</b></div><div class="effective-sub">'+esc(x.backend||'unknown')+' · '+esc(x.runtime||'unknown')+splitLabel+seenSpellings+versionLabel+mixedLabel+(x.tier?' · tier '+Number(x.tier):'')+'</div></td>'+
          '<td>'+effectiveScoreCell(x)+'</td>'+
          '<td>'+effectiveBreadthCell(x)+'</td>'+
          '<td>'+effectiveDifficultyCell(x)+'</td>'+
          '<td>'+effectiveIssueQualityCell(x)+'</td>'+
          '<td>'+Number(x.merged_prs||0)+'<div class="effective-sub">'+Number(x.prs||0)+' PRs</div></td>'+
          '<td>'+effectiveRateCI(x,'first_pass_merge_rate',effectivePct(x.first_pass_merge_rate))+'</td>'+
          '<td>'+effectiveFixed(x.avg_review_rounds)+'</td>'+
          '<td>'+effectiveFixed(x.avg_fix_attempts)+'</td>'+
          '<td>'+Number(x.runs||0)+'</td>'+
          '<td>'+effectiveRateCI(x,'verified_pr_run_rate',effectiveRunPct(x,x.verified_pr_run_rate))+'<div class="effective-sub">'+Number(x.verified_pr_runs||0)+' PR runs</div></td>'+
          '<td>'+effectiveRateCI(x,'failure_rate',effectiveRunPct(x,x.failure_rate))+'</td>'+
          '<td>'+Number(x.task_failed_runs||0)+'</td>'+
          '<td>'+effectiveSetupPct(x)+'</td>'+
          '<td>'+Number(x.unspecified_failed_runs||0)+'</td>'+
          '<td>'+effectiveRateCI(x,'nothing_to_ship_rate',effectiveRunPct(x,x.nothing_to_ship_rate))+'</td>'+
          '<td>'+effectiveSampledPct(x.first_push_ci_pass_rate,x.first_push_ci_samples)+'<div class="effective-sub">'+Number(x.first_push_ci_samples||0)+' measured</div></td>'+
          '<td>'+effectiveSampledPct(x.maintainer_edit_rate,x.maintainer_edit_samples)+'<div class="effective-sub">'+Number(x.maintainer_edit_samples||0)+' measured</div></td>'+
          '<td>'+effectiveSampledPct(x.hive_fixer_share,x.hive_fixer_samples)+'<div class="effective-sub">'+Number(x.hive_fixer_samples||0)+' measured</div></td>'+
          '<td>'+effectiveSampledPct(x.revert_rate_14d,x.revert_eligible_14d)+'<div class="effective-sub">'+Number(x.reverted_14d||0)+' of '+Number(x.revert_eligible_14d||0)+' old enough</div></td>'+
          '<td>'+effectiveSampledPct(x.outside_queue_share,x.prs)+'<div class="effective-sub">'+Number(x.outside_queue_prs||0)+' of '+Number(x.prs||0)+' PRs</div></td>'+
          '<td title="'+esc(effectiveCloseReasons(x))+'">'+effectiveSampledPct(x.closed_unmerged_rate,Number(x.merged_prs||0)+Number(x.closed_unmerged||0))+'<div class="effective-sub">'+Number(x.closed_unmerged||0)+' closed</div></td>'+
          '<td>'+effectiveSampledMinutes(x.median_claim_to_pr_minutes,x.claim_to_pr_samples)+'<div class="effective-sub">'+Number(x.claim_to_pr_samples||0)+' runs</div></td>'+
          '<td>'+effectiveSampledMinutes(x.median_pr_to_merge_minutes,x.pr_to_merge_samples)+'<div class="effective-sub">'+Number(x.pr_to_merge_samples||0)+' PRs</div></td>'+
          '<td>'+effectiveUsageTokens(x.median_tokens_per_run)+'<div class="effective-sub">'+Number(x.usage_known_runs||0)+' of '+Number(x.runs||0)+' runs</div></td>'+
          '<td>'+effectiveTokensCell(x)+'</td>'+
          '<td>'+effectiveUsageCost(x.cost_per_merged_pr_usd)+'</td>'+
          '<td class="effective-muted">'+(worst||'—')+'</td></tr>';
      }).join('')+'</tbody></table>';
  }
  var cfg=data.configurations||{};
  var split=effectiveModelsSample.group==='model_effort_config';
  mount.innerHTML='<div class="effective-section-title">By run configuration</div>'+effectiveConfigRows((cfg.ranked||[]).concat(cfg.insufficient||[]))+
    effectiveComparisonSections(data.executor_comparison||data.config_comparison)+
    (split?'<div class="effective-section-title">Ranked (split by model, effort and run configuration)</div>':'<div class="effective-section-title">Ranked (model-only rollup: mixes solo, prewalk and advisor runs)</div>')+rows(ranked,'No models meet the sample threshold yet.',true)+
    '<div class="effective-section-title" id="effective-models-insufficient" tabindex="-1">Not enough data yet ('+(split?'split by model, effort and run configuration':'model-only rollup')+')</div>'+rows(insufficient,'Every model in this view meets the sample threshold.');
}
// effectiveTokensCell renders tokens per merged PR (#22335): 'unknown' when
// no relay reported usage, never 0, with the per-role split underneath.
function effectiveTokensCell(x){
  if(x.tokens_per_merged_pr==null)return 'unknown';
  var u=x.token_usage||{},parts=[];
  if(Number(u.executor||0)>0)parts.push('exec '+Number(u.executor).toLocaleString());
  if(Number(u.prewalk||0)>0)parts.push('prewalk '+Number(u.prewalk).toLocaleString());
  if(Number(u.advisor||0)>0)parts.push('advisor '+Number(u.advisor).toLocaleString());
  return Number(x.tokens_per_merged_pr).toLocaleString()+'<div class="effective-sub">'+(parts.length?parts.join(' · '):'no role split')+'</div>';
}
// effectiveComparisonSections renders the per-executor configuration
// comparison (#22356): each executor's configurations side by side, solo /
// +prewalk / +advisor / both, with the delta against its solo configuration.
// 'not enough data' marks a delta whose sides do not both meet the sample
// threshold; a legacy row is never the baseline.
function effectiveComparisonSections(list){
  if(!list||!list.length)return '';
  return '<div class="effective-section-title">Prewalk and advisor by executor</div>'+
    list.map(function(g){
      return '<details class="effective-compare"><summary>'+esc(g.model)+(g.effort?(' · effort '+esc(g.effort)):'')+'</summary>'+effectiveComparisonTable(g)+'</details>';
    }).join('');
}
function effectiveComparisonTable(g){
  var list=g.rows||[];
  if(!list.length)return '<div class="ops-empty">No run configurations recorded for this executor.</div>';
  return '<table class="effective-table"><thead><tr><th>Configuration</th><th>PRs</th><th>Merged</th><th>Merge rate</th><th>Review rounds</th><th>Runs</th><th>Tokens / merged PR</th><th>vs solo</th></tr></thead><tbody>'+
    list.map(function(r){
      var vsSolo;
      if(g.solo&&r.config_id===g.solo.config_id)vsSolo='baseline';
      else if(!g.solo)vsSolo='no solo baseline';
      else if(!r.delta)vsSolo='not enough data';
      else vsSolo=effectivePct(r.delta.merge_rate)+' merge · '+effectiveFixed(r.delta.avg_review_rounds)+' rounds'+(Number(r.delta.tokens_per_merged_pr_ratio||0)>0?(' · x'+Number(r.delta.tokens_per_merged_pr_ratio).toFixed(1)+' tokens'):'');
      var cmpHeading=r.heading||r.model||r.configuration||'unknown';
      var cmpSeen=(r.model_spellings&&r.model_spellings.length>1)?(' · seen as '+esc(r.model_spellings.join(', '))):'';
      return '<tr><td><div class="effective-model"><b>'+esc(cmpHeading)+'</b></div><div class="effective-sub">'+esc(r.configuration||'unknown')+cmpSeen+'</div><div class="effective-sub">'+esc(r.mode||'unknown')+'</div></td>'+
        '<td>'+Number(r.prs||0)+'</td>'+
        '<td>'+Number(r.merged_prs||0)+'</td>'+
        '<td>'+effectivePct(r.merge_rate)+(Array.isArray(r.merge_rate_ci)&&r.merge_rate_ci.length===2?'<div class="effective-sub">'+Number(r.merge_rate_ci[0]).toFixed(2)+'-'+Number(r.merge_rate_ci[1]).toFixed(2)+'</div>':'')+'</td>'+
        '<td>'+effectiveFixed(r.avg_review_rounds)+'</td>'+
        '<td>'+Number(r.runs||0)+'</td>'+
        '<td>'+(r.tokens_per_merged_pr!=null?Number(r.tokens_per_merged_pr).toLocaleString():'unknown')+'</td>'+
        '<td>'+esc(vsSolo)+'</td></tr>';
    }).join('')+'</tbody></table>';
}
// effectiveConfigRows lists run configurations (#21933): one row per
// executor + prewalk + advisor configuration, read from its configuration
// line, so an assisted run never reads as the bare model. The failure
// attribution columns match the model rows (#22313), so the two tables
// reconcile.
function effectiveConfigRows(list){
  if(!list.length)return '<div class="ops-empty">No run configurations recorded in this view.</div>';
  return '<table class="effective-table"><thead><tr><th>Rank</th><th>Configuration</th><th>Merged PRs</th><th>First-pass</th><th>Runs</th><th>PR run rate</th><th>Failure</th><th>Task fails</th><th>Setup reliability</th><th>Unspecified</th><th>Nothing to ship</th><th>Tokens/run</th><th>Tokens/PR</th><th>Cost/PR</th></tr></thead><tbody>'+
    list.map(function(x){
      var mode=x.legacy?'legacy / unknown':(x.mode==='unreported'?'roles not reported':(x.mode||'unknown'));
      // #23154: the heading names the canonical model, effort and CLI; the
      // configuration line and merged spellings stay underneath.
      var heading=x.heading||x.model||x.configuration||'unknown';
      var seen=(x.model_spellings&&x.model_spellings.length>1)?(' · seen as '+esc(x.model_spellings.join(', '))):'';
      return '<tr><td>'+(x.effectiveness_rank?('#'+Number(x.effectiveness_rank)):'-')+'</td>'+
        '<td><div class="effective-model"><b>'+esc(heading)+'</b></div><div class="effective-sub">'+esc(x.configuration||'unknown')+seen+'</div><div class="effective-sub">'+esc(mode)+' · '+esc(x.runtime||'unknown')+'</div></td>'+
        '<td>'+Number(x.merged_prs||0)+'<div class="effective-sub">'+Number(x.prs||0)+' PRs</div></td>'+
        '<td>'+effectiveRateCI(x,'first_pass_merge_rate',effectivePct(x.first_pass_merge_rate))+'</td>'+
        '<td>'+Number(x.runs||0)+'</td>'+
        '<td>'+effectiveRateCI(x,'verified_pr_run_rate',effectiveRunPct(x,x.verified_pr_run_rate))+'</td>'+
        '<td>'+effectiveRateCI(x,'failure_rate',effectiveRunPct(x,x.failure_rate))+'</td>'+
        '<td>'+Number(x.task_failed_runs||0)+'</td>'+
        '<td>'+effectiveSetupPct(x)+'</td>'+
        '<td>'+Number(x.unspecified_failed_runs||0)+'</td>'+
        '<td>'+effectiveRateCI(x,'nothing_to_ship_rate',effectiveRunPct(x,x.nothing_to_ship_rate))+'</td>'+
        '<td>'+effectiveUsageTokens(x.median_tokens_per_run)+'</td>'+
        '<td>'+effectiveUsageTokens(x.tokens_per_merged_pr)+'</td>'+
        '<td>'+effectiveUsageCost(x.cost_per_merged_pr_usd)+'</td></tr>';
    }).join('')+'</tbody></table>';
}
document.addEventListener('click',function(e){
  var win=e.target&&e.target.closest&&e.target.closest('[data-eff-window]');
  if(win){effectiveModelsWindow=win.getAttribute('data-eff-window')||'7d';document.querySelectorAll('[data-eff-window]').forEach(function(b){b.classList.toggle('active',b===win);});loadEffectiveModels();return;}
  var basis=e.target&&e.target.closest&&e.target.closest('[data-eff-basis]');
  if(basis){effSampleSet({basis:basis.getAttribute('data-eff-basis')==='runs'?'runs':'merged_prs'});return;}
  var group=e.target&&e.target.closest&&e.target.closest('[data-eff-group]');
  if(group){effSampleSet({group:group.getAttribute('data-eff-group')==='model_effort_config'?'model_effort_config':'model'});return;}
  var show=e.target&&e.target.closest&&e.target.closest('[data-eff-show-insufficient]');
  if(show){e.preventDefault();var sec=document.getElementById('effective-models-insufficient');if(sec){sec.scrollIntoView({block:'start'});sec.focus({preventScroll:true});}return;}
  var sortBtn=e.target&&e.target.closest&&e.target.closest('[data-eff-sort]');
  if(sortBtn){effectiveModelsSort=sortBtn.getAttribute('data-eff-sort')==='adjusted'?'adjusted':'raw';effectiveModelsSortSave();document.querySelectorAll('[data-eff-sort]').forEach(function(b){b.classList.toggle('active',b===sortBtn);});loadEffectiveModels();return;}
  var filter=e.target&&e.target.closest&&e.target.closest('[data-eff-filter]');
  if(filter){effectiveModelsFilter=filter.getAttribute('data-eff-filter')||'all';document.querySelectorAll('[data-eff-filter]').forEach(function(b){b.classList.toggle('active',b===filter);});loadEffectiveModels();return;}
  // Failure attribution toggle (#22313): re-query with failures=model|all and
  // keep the choice in the page URL, so the link shares the view.
  var fail=e.target&&e.target.closest&&e.target.closest('[data-eff-failures]');
  if(fail){
    effectiveModelsFailures=fail.getAttribute('data-eff-failures')==='all'?'all':'model';
    document.querySelectorAll('[data-eff-failures]').forEach(function(b){b.classList.toggle('active',b===fail);});
    try{var u=new URL(location.href);u.searchParams.set('failures',effectiveModelsFailures);history.replaceState(null,'',u);}catch(err){}
    loadEffectiveModels();
    return;
  }
  // Composite formula (#22335): re-query with rank_by=success|quality|cost.
  var rank=e.target&&e.target.closest&&e.target.closest('[data-eff-rank]');
  if(rank){
    var rv=rank.getAttribute('data-eff-rank');
    effectiveModelsRankBy=(rv==='quality'||rv==='cost')?rv:'success';
    effectiveModelsViewSave();loadEffectiveModels();
    return;
  }
  // Recency half-life (#22346): re-query with half_life= and keep the choice
  // in the page URL.
  var hl=e.target&&e.target.closest&&e.target.closest('[data-eff-halflife]');
  if(hl){
    effectiveModelsHalfLife=hl.getAttribute('data-eff-halflife')||'';
    effectiveModelsViewSave();loadEffectiveModels();
  }
});
// Head-to-head (eval) card (#22316): loads the Bradley-Terry table from the
// eval-only endpoint. Same aggregation path as the dashboard governor panel
// (one endpoint, both surfaces), so the two cannot drift. Judge columns are
// displayed separately and never folded into the rating. The card markup is
// server-gated on hub.contribute_eval_enabled (#28741): while evaluation
// mode is off the mount below does not exist, so no request is made either.
var evalHeadToHeadRequested=false;
function loadEvalHeadToHeadIfOpen(){
  if(evalHeadToHeadRequested||ccOpsSectionRead('eval-head-to-head-card'))return;
  loadEvalHeadToHead();
}
function loadEvalHeadToHead(){
  evalHeadToHeadRequested=true;
  var mount=document.getElementById('eval-head-to-head-rows');if(!mount)return;
  mount.innerHTML='<div class="ops-empty">Loading head-to-head evaluation results&hellip;</div>';
  fetch('/api/contribute/eval-head-to-head?window=30d').then(function(r){return r.json();}).then(function(d){renderEvalHeadToHead(d||{});}).catch(function(){
    mount.innerHTML='<div class="ops-empty">Could not load head-to-head evaluation results.</div>';
  });
}
function evalH2HRating(x){
  if(x.rating==null)return '<span class="effective-muted">unrated</span>';
  var ci=(x.interval_lo!=null&&x.interval_hi!=null)?' <span class="effective-sub">95%% CI '+Math.round(x.interval_lo)+'-'+Math.round(x.interval_hi)+'</span>':'';
  return '<div class="effective-model">'+Math.round(x.rating)+'</div>'+ci;
}
function renderEvalHeadToHead(data){
  var mount=document.getElementById('eval-head-to-head-rows');if(!mount)return;
  var rows=data.rows||[];
  var count=document.getElementById('eval-head-to-head-count');
  if(count)count.textContent=rows.length+' configuration'+(rows.length===1?'':'s')+' · eval';
  if(!rows.length){mount.innerHTML='<div class="ops-empty">No evaluation results recorded yet.</div>';return;}
  var judge=data.judge_enabled;
  mount.innerHTML='<table class="effective-table"><thead><tr><th>Configuration</th><th>Rating</th><th>W / T / L</th><th>Evals</th><th>Pairs</th>'+(judge?'<th>Judge score (W / T / L)</th>':'')+'</tr></thead><tbody>'+
    rows.map(function(x){
      return '<tr><td><div class="effective-model">'+esc(x.label||'unknown')+'</div><div class="effective-sub">'+esc(x.model||'unknown')+(x.effort?' · '+esc(x.effort):'')+'</div></td>'+
        '<td>'+evalH2HRating(x)+'</td>'+
        '<td>'+Number(x.wins||0)+' / '+Number(x.ties||0)+' / '+Number(x.losses||0)+'</td>'+
        '<td>'+Number(x.evals||0)+'</td>'+
        '<td>'+Number(x.pairs||0)+'</td>'+
        (judge?'<td>'+Number(x.judge_wins||0)+' / '+Number(x.judge_ties||0)+' / '+Number(x.judge_losses||0)+'</td>':'')+
        '</tr>';
    }).join('')+'</tbody></table>';
}
// Contributor PR outcomes (#24054): per-contributor PR totals, 14-day revert
// rate and outside-the-queue share over the same PR history and window as Most
// effective models.
var contributorOutcomesRequested=false,contributorOutcomesWindow='7d',contributorOutcomesSeq=0;
function loadContributorOutcomesIfOpen(){
  if(contributorOutcomesRequested||ccOpsSectionRead('contributor-outcomes-card'))return;
  loadContributorOutcomes();
}
function loadContributorOutcomes(){
  contributorOutcomesRequested=true;
  var mount=document.getElementById('contributor-outcomes-rows');if(!mount)return;
  var seq=++contributorOutcomesSeq;
  mount.innerHTML='<div class="ops-empty">Loading contributor PR outcomes&hellip;</div>';
  fetch('/api/contribute/contributor-outcomes?window='+encodeURIComponent(contributorOutcomesWindow)).then(function(r){return r.json();}).then(function(d){
    if(seq!==contributorOutcomesSeq)return;
    renderContributorOutcomes(d||{});
  }).catch(function(){
    if(seq!==contributorOutcomesSeq)return;
    mount.innerHTML='<div class="ops-empty">Could not load contributor PR outcomes.</div>';
  });
}
function renderContributorOutcomes(data){
  var mount=document.getElementById('contributor-outcomes-rows');if(!mount)return;
  var rows=data.contributors||[];
  var count=document.getElementById('contributor-outcomes-count');
  if(count)count.textContent=rows.length+' contributor'+(rows.length===1?'':'s')+(Number(data.outside_queue_prs||0)>0?' · '+effectivePct(data.outside_queue_share)+' outside the queue':'');
  var cov=document.getElementById('contributor-outcomes-coverage');
  if(cov)cov.textContent=effectiveCoverageText(data.coverage);
  if(!rows.length){mount.innerHTML='<div class="ops-empty">No contributor PRs in this window.</div>';return;}
  mount.innerHTML='<table class="effective-table"><thead><tr><th>Contributor</th><th>Setup</th><th>PRs</th><th>Merged</th><th>Closed unmerged</th><th>Outside queue</th><th>Reverted 14d</th></tr></thead><tbody>'+
    rows.map(function(x){
      var setups=(x.setups&&x.setups.length)?x.setups.join(', '):'in queue';
      return '<tr><td><div class="effective-model"><b>'+esc(x.contributor||'unknown')+'</b></div></td>'+
        '<td>'+esc(setups)+'</td>'+
        '<td>'+Number(x.prs||0)+'</td>'+
        '<td>'+Number(x.merged||0)+'</td>'+
        '<td>'+Number(x.closed_unmerged||0)+'</td>'+
        '<td>'+effectiveSampledPct(x.outside_queue_share,x.prs)+'<div class="effective-sub">'+Number(x.outside_queue_prs||0)+' of '+Number(x.prs||0)+' PRs</div></td>'+
        '<td>'+effectiveSampledPct(x.revert_rate_14d,x.revert_eligible_14d)+'<div class="effective-sub">'+Number(x.reverted_14d||0)+' of '+Number(x.revert_eligible_14d||0)+' old enough</div></td>'+
        '</tr>';
    }).join('')+'</tbody></table>';
}
document.querySelectorAll('[data-contrib-out-window]').forEach(function(btn){
  btn.addEventListener('click',function(){
    contributorOutcomesWindow=btn.getAttribute('data-contrib-out-window')||'7d';
    document.querySelectorAll('[data-contrib-out-window]').forEach(function(b){b.classList.toggle('active',b===btn);});
    loadContributorOutcomes();
  });
});
// tierBadge renders a small tier medallion / rank badge from a REAL trust tier.
// The five known tiers each get a muted metal-ish accent class; an unknown/blank
// tier is treated as newcomer (neutral). extraCls lets callers request the compact
// leaderboard/inline variants. Nothing here is fabricated — it is a pure visual
// wrap around the tier string the leaderboard/fleet snapshot already carries.
function tierBadge(tier,extraCls){
  var known={newcomer:1,contributor:1,trusted:1,merger:1,advisor:1};
  var t=String(tier||'').toLowerCase();
  if(!known[t])t='newcomer';
  return '<span class="tier-badge tier-'+t+(extraCls?(' '+extraCls):'')+'">'+esc(t)+'</span>';
}
// ccMeUsername is the logged-in viewer's GitHub username (resolved once from
// /api/gh-user-auth/status, the SAME source the Me card uses). Empty when anonymous.
// Used to SUBTLY highlight the viewer's own row in the Rankings list, and to scope
// the Fleet work panel's "Mine" filter (#6945).
var ccMeUsername='';
// Every signed-out prompt on this page used to render "Sign in with GitHub" as
// bare <b> text, so the one thing a signed-out visitor was being told to do was
// the one thing the page gave them no way to do (#7195). The dashboard root is
// the device-flow sign-in page, and it is already what the auth-error page links
// to, so the prompt points there rather than inventing a second entry point.
//
// This matters most on a spoke: a session on the hub is not a session on the
// spoke's own origin, so a visitor who is signed in at hive.hivecommons.dev
// still arrives here anonymous and needs a way to sign in to THIS origin.
//
// On a hub-proxied spoke the link goes through /auth/return?to=<this tab>
// (#7453): "/" is the dashboard, and a visitor who signed in landed there
// instead of back on the tab they were reading. /auth/return asks the hub who
// is calling, accepts grant-less public identity, sends anonymous visitors to
// hub login, and then bounces back to "to" (same-origin paths only). Linking
// to this
// tab directly would not sign anyone in: /contribute is public, so the
// ingress never asks. A self-hosted spoke keeps "/" — its device-flow sign-in
// page is the dashboard root itself.
function ccSignInHref(){
  var hubProxied=(typeof window!=='undefined'&&window.ccHubProxied)||(typeof ccHubProxied!=='undefined'&&ccHubProxied);
  if(!hubProxied)return '/';
  var here=location.pathname+location.search+location.hash;
  return '/auth/return?to='+encodeURIComponent(here);
}
function ccSignInCTA(label){
  return '<a class="cc-signin-cta" href="'+esc(ccSignInHref())+'">'+esc(label||'Sign in with GitHub')+'</a>';
}
// ccResolveViewer fills ccMeUsername on a tab that has no other reason to ask who
// is looking. Every existing setter hangs off a DIFFERENT tab — loadMeStanding and
// loadMeCard (Rankings, Profile) and ccLoadMine, which only assigns on a 2xx — so a
// visitor who opens Operations directly and never leaves it had no resolved
// identity at all, and "Mine" would have filtered everything away for a signed-in
// contributor. Fires once per page; a failure leaves the viewer anonymous, which
// is the safe reading (it hides nobody's work from the default All scope).
var ccViewerResolved=false;
function ccResolveViewer(){
  if(ccViewerResolved)return;
  ccViewerResolved=true;
  if(ccMeUsername)return;
  fetch('/api/gh-user-auth/status').then(function(r){return r.json();}).then(function(auth){
    var who=(auth&&auth.logged_in&&auth.username)?auth.username:'';
    if(!who||ccMeUsername===who)return;
    ccMeUsername=who;
    // Repaint anything already on screen that keys off identity: the work list
    // (which may be sitting on an empty "Mine") and, if the standings happen to
    // have rendered first, their self-highlight.
    try{if(typeof renderWork==='function')renderWork(lastWork);}catch(e){console.error('work re-render after identity failed',e);}
    try{ccRenderRework();}catch(e){console.error('rework re-render after identity failed',e);}
    if(typeof lbLastData!=='undefined'&&lbLastData){try{renderLeaderboard(lbLastData.contribs);}catch(e){}}
  }).catch(function(e){console.error('viewer identity lookup failed',e);});
}
// ── Clanker MTTR and rework on the Rankings (#20604) ─────────────────────────
// The cells read ONLY the clanker_stats aggregates GET /api/leaderboard already
// publishes (medians, means, totals, sample sizes, rework_since). The per-PR
// rows stay on the authenticated contributors API and never reach this page.
// The cell shows the last-30-days value; the all-time value and both sample
// sizes go in the tooltip. Rules match the dashboard Leaderboard: under
// LB_CLANKER_LOW_SAMPLE_N the value stays with a "low sample" hint, no data is
// a dash, and a window with no tracked rework says since when it is counted.
var LB_CLANKER_LOW_SAMPLE_N=5;   // spoke.ClankerLowSampleN
var LB_SECONDS_PER_MINUTE=60;
var LB_MINUTES_PER_HOUR=60;
var LB_HOURS_PER_DAY=24;
var LB_DAYS_FROM_HOURS=48;       // durations of 48h or more read as days
var LB_ISO_DATE_LEN=10;          // "YYYY-MM-DD" prefix of an RFC3339 stamp
var LB_DASH='—';
function lbClankerDuration(sec){
  var m=Math.round((Number(sec)||0)/LB_SECONDS_PER_MINUTE);
  if(m<LB_MINUTES_PER_HOUR)return m+'m';
  var h=Math.floor(m/LB_MINUTES_PER_HOUR),rem=m%%LB_MINUTES_PER_HOUR;
  if(h<LB_DAYS_FROM_HOURS)return rem?(h+'h '+rem+'m'):(h+'h');
  return (Math.round(m/LB_MINUTES_PER_HOUR/LB_HOURS_PER_DAY*10)/10)+'d';
}
function lbClankerFixed(v){return String(Math.round((Number(v)||0)*10)/10);}
function lbClankerSince(st){return (st&&st.rework_since)?String(st.rework_since).slice(0,LB_ISO_DATE_LEN):'';}
// lbClankerWindowText is one window's value for the tooltip, or '' when the
// window has no sample for that stat.
function lbClankerWindowText(w,kind){
  if(!w)return '';
  if(kind==='mttr'){
    var n=Number(w.n)||0;
    if(!n)return '';
    return lbClankerDuration(w.mttr_median_s)+' (n='+n+(n<LB_CLANKER_LOW_SAMPLE_N?', low sample':'')+')';
  }
  var rn=Number(w.rework_n)||0;
  if(!rn)return '';
  return 'mean '+lbClankerFixed(w.rework_mean)+', median '+lbClankerFixed(w.rework_median)
    +' (CI '+(Number(w.rework_ci)||0)+', review '+(Number(w.rework_review)||0)
    +'; n='+rn+(rn<LB_CLANKER_LOW_SAMPLE_N?', low sample':'')+')';
}
// lbClankerSortValue is the 30-day value a column sorts by; '' (sorted last)
// when the window has no sample.
function lbClankerSortValue(st,kind){
  var w=st&&st.last_30d;
  if(!w)return '';
  if(kind==='mttr')return (Number(w.n)||0)?(Number(w.mttr_median_s)||0):'';
  return (Number(w.rework_n)||0)?(Number(w.rework_mean)||0):'';
}
function lbClankerCell(st,kind){
  var label=kind==='mttr'?'MTTR':'Rework';
  var recent=st&&st.last_30d, all=st&&st.all_time;
  var recentText=lbClankerWindowText(recent,kind), allText=lbClankerWindowText(all,kind);
  var since=lbClankerSince(st);
  var sinceLine=(kind==='rework'&&since)?('Rework counted since '+since):'';
  if(!recentText){
    // Merged PRs whose pushes were never tracked (they predate rework_since)
    // read as "counted since"; anything else with no sample is "no data".
    var untracked=!!sinceLine&&!!recent&&(Number(recent.n)||0)>0;
    var why=untracked?sinceLine:('No '+label+' data in the last 30 days');
    var tipNone=why+(allText?('\nAll-time: '+allText):'')+((sinceLine&&!untracked)?('\n'+sinceLine):'');
    return '<span class="lb-clanker-none" title="'+esc(tipNone)+'">'+LB_DASH+'</span>';
  }
  var n=kind==='mttr'?(Number(recent.n)||0):(Number(recent.rework_n)||0);
  var value=kind==='mttr'?lbClankerDuration(recent.mttr_median_s):lbClankerFixed(recent.rework_mean);
  var head=kind==='mttr'?'Median time to merge':'Reworks per merged PR';
  var tip=head+', last 30 days: '+recentText+'\nAll-time: '+(allText||'no data')+(sinceLine?('\n'+sinceLine):'');
  var low=n<LB_CLANKER_LOW_SAMPLE_N?'<span class="lb-low-sample">low sample</span>':'';
  return '<span class="lb-clanker-val" title="'+esc(tip)+'">'+esc(value)+low+'</span>';
}
function lbRow(e,rank){
  var uname=e.github_username||'';
  var name=esc(uname);
  var badge=e.is_agent?(esc(e.emoji||'\u{1F916}')+' '):'';
  // Tier medallion driven by the REAL trust_tier the /api/leaderboard entry carries.
  var tier=tierBadge(e.trust_tier,'tier-lb');
  var done=(e.tasks_completed||0);
  var failed=(e.tasks_failed||0);
  var abandoned=(e.abandoned||0);
  var findings=(e.findings||0);
  // Subtle self-highlight: the viewer's OWN row (username match, case-insensitive,
  // humans only — never an agent) gets .lb-row--me + a small "you" chip. Anonymous
  // viewers match nothing, so no row is highlighted.
  var isMe=(!e.is_agent&&ccMeUsername&&uname&&uname.toLowerCase()===ccMeUsername.toLowerCase());
  var youChip=isMe?' <span class="lb-you">you</span>':'';
  // Self-chosen dossier title (equipped_title) — a small quoted accent after the
  // name. Optional; absent for contributors who set none (never a placeholder).
  var title=(!e.is_agent&&e.equipped_title)?(' <span class="lb-title">“'+esc(e.equipped_title)+'”</span>'):'';
  var a2=e.achievement_2||{};
  var a2line='';
  if(a2.top_tier||a2.local||a2.mastery){
    a2line='<div class="effective-sub">achievements 2.0 · '+esc(a2.top_tier||'solo')
      +' · local '+Number(a2.local||0)+' · mastery '+Number(a2.mastery||0)+'</div>';
  }
  // Human contributors link to their public dossier — the standings become a way
  // INTO the records. Agents have no dossier, so they stay plain text.
  var nameCell=(!e.is_agent&&uname)
    ?('<a class="lb-name__link" data-person="'+esc(uname)+'" href="/contribute/dossier/'+encodeURIComponent(uname)+'">'+name+'</a>')
    :name;
  nameCell+=a2line;
  if(!e.is_agent&&uname)nameCell+=socialShareControls('/share/player/'+encodeURIComponent(uname),'Hive contributor '+uname);
  // "Done" (tasks_completed) is the hero numeral — real count, just emphasised.
  return '<div class="lb-row'+(isMe?' lb-row--me':'')+'">'
    +'<div class="lb-rank">#'+rank+'</div>'
    +'<div class="lb-name">'+badge+nameCell+title+youChip+'</div>'
    +'<div class="lb-tier">'+tier+'</div>'
    +'<div class="lb-stat lb-primary">'+done+'</div>'
    +'<div class="lb-stat">'+failed+'</div>'
    +'<div class="lb-stat">'+findings+'</div>'
    // Per-contributor completion sparkline (#persistent-history). Filled in by
    // ccRenderLeaderboardSparklines from this hive's /api/contribute/metrics
    // per_user_done, matched on github_username via data-user. Empty until metrics
    // load (renders a flat baseline), never fabricated.
    +'<div class="lb-spark" data-user="'+esc(uname)+'"></div>'
    +'<div class="lb-stat">'+abandoned+'</div>'
    +'<div class="lb-stat lb-clanker">'+lbClankerCell(e.clanker_stats,'mttr')+'</div>'
    +'<div class="lb-stat lb-clanker">'+lbClankerCell(e.clanker_stats,'rework')+'</div>'
    +'</div>';
}
function opsLeaderboardTrendValue(username){
  var pud=ccMetrics&&ccMetrics.per_user_done,series=username&&pud&&pud[username];
  if(!series||!series.length)return '';
  return series.reduce(function(sum,v){return sum+(Number(v)||0);},0);
}
var lbLastData=null; // cache the last standings so a late username resolve can re-mark the me-row
// renderLeaderboard renders the Rankings from CONTRIBUTORS ONLY (#2601). The hive's
// own internal agents are excluded so real human + donated-compute contributors are
// not buried under the bots. Defensive: any is_agent entry that somehow reaches here
// is filtered out, so ranks are computed among contributors alone (the Me-card rank,
// which comes from the SAME contributor-only buildLeaderboard(), stays consistent).
function renderLeaderboard(contribs){
  contribs=(contribs||[]).filter(function(e){return !e.is_agent;});
  lbLastData={contribs:contribs};
  var el=document.getElementById('leaderboard-list');
  var cnt=document.getElementById('leaderboard-count');
  var total=contribs.length;
  if(cnt)cnt.textContent=total+(total===1?' contributor':' contributors');
  if(!el)return;
  if(total===0){el.innerHTML='<div class="ops-empty">No contributors yet — be the first to contribute!</div>';return;}
  // Hive-wide total-tasks trend (#persistent-history) pinned above the standings —
  // the sum of tasks_done per hour over the last 7 days. Hydrated by
  // ccRenderLeaderboardSparklines; empty (flat) until metrics load.
  var trend='<div class="lb-trend"><span>Hive throughput &middot; last 7 days</span>'+socialShareControls('/share/leaderboard/contributors','Hive contributor leaderboard')+'<span class="spark" id="spark-lb-trend" title="Total tasks completed per hour, last 7 days"></span></div>';
  var lbColumns=[
    {key:'rank',type:'number',value:function(r){return r.rank;}},
    {key:'contributor',type:'text',value:function(r){return r.entry.github_username||'';}},
    {key:'tier',type:'text',value:function(r){return r.entry.trust_tier||'';}},
    {key:'done',type:'number',value:function(r){return r.entry.tasks_completed;}},
    {key:'failed',type:'number',value:function(r){return r.entry.tasks_failed;}},
    {key:'findings',type:'number',value:function(r){return r.entry.findings;}},
    {key:'trend',type:'number',value:function(r){return opsLeaderboardTrendValue(r.entry.github_username);}},
    {key:'abandoned',type:'number',value:function(r){return r.entry.abandoned||0;}},
    {key:'mttr',type:'number',value:function(r){return lbClankerSortValue(r.entry.clanker_stats,'mttr');}},
    {key:'rework',type:'number',value:function(r){return lbClankerSortValue(r.entry.clanker_stats,'rework');}}
  ];
  var rankedRows=contribs.map(function(e,i){return{entry:e,rank:Number(e.rank||0)||i+1};});
  var sortable=opsSortableTable('leaderboard',{rows:rankedRows,columns:lbColumns});
  var html=trend+'<div class="lb-head lb-row" role="row">'+
    '<div class="lb-rank" aria-sort="'+sortable.ariaSort('rank')+'">'+sortable.header('rank','#')+'</div>'+
    '<div class="lb-name" aria-sort="'+sortable.ariaSort('contributor')+'">'+sortable.header('contributor','Contributor')+'</div>'+
    '<div class="lb-tier" aria-sort="'+sortable.ariaSort('tier')+'">'+sortable.header('tier','Tier')+'</div>'+
    '<div class="lb-stat lb-primary" aria-sort="'+sortable.ariaSort('done')+'">'+sortable.header('done','Done')+'</div>'+
    '<div class="lb-stat" aria-sort="'+sortable.ariaSort('failed')+'">'+sortable.header('failed','Failed')+'</div>'+
    '<div class="lb-stat" aria-sort="'+sortable.ariaSort('findings')+'">'+sortable.header('findings','Findings')+'</div>'+
    '<div class="lb-stat" aria-sort="'+sortable.ariaSort('trend')+'">'+sortable.header('trend','Trend')+'</div>'+
    '<div class="lb-stat" aria-sort="'+sortable.ariaSort('abandoned')+'">'+sortable.header('abandoned','Abandoned')+'</div>'+
    '<div class="lb-stat lb-clanker" aria-sort="'+sortable.ariaSort('mttr')+'" title="Median time from grabbing an issue to the merge of its PR, last 30 days">'+sortable.header('mttr','MTTR')+'</div>'+
    '<div class="lb-stat lb-clanker" aria-sort="'+sortable.ariaSort('rework')+'" title="Mean reworks (pushes after a CI failure or a review kickback) per merged PR, last 30 days">'+sortable.header('rework','Rework')+'</div></div>';
  var i;
  for(i=0;i<sortable.rows.length;i++){html+=lbRow(sortable.rows[i].entry,sortable.rows[i].rank);}
  el.innerHTML=html;
  // Paint sparklines now that the rows exist (metrics may already be cached from a
  // prior opsPoll tick; if not, the next tick fills them in).
  ccRenderLeaderboardSparklines();
}

// ── Personal "Me" card ───────────────────────────────────────────────────────
// Resolve the logged-in username from the SAME identity source the page already
// uses (/api/gh-user-auth/status), then fetch the CENTRAL hub profile endpoint
// and render a pride-forward personal card pinned above the standings. Anonymous
// or unknown viewers get a subtle sign-in prompt — never an error. All data is
// real (tier / stats / milestones / hives / rank come straight from the hub).
var ME_STYLE_KEY='hive.me.cardStyle';   // legacy localStorage key; values may be old 1..7 skin ids or new theme ids
var ME_STYLE_COUNT=7;                    // number of legacy profile-style skins offered
var ME_STYLE_NAMES=['Rank metal','Verdant','Amber rank','Violet advisor','Minimal','Rose','Roomy ranked'];
var ME_LEGACY_THEME_IDS=['contributor-rank-metal','contributor-verdant','contributor-amber-rank','contributor-violet-advisor','contributor-minimal','contributor-rose','contributor-roomy-ranked'];
var ME_CONTRIBUTOR_THEMES=ME_LEGACY_THEME_IDS.map(function(id,i){return {id:id,name:ME_STYLE_NAMES[i]||id,description:'Contributor profile style',dark:true,scopes:['dashboard','contributor']};});
// Ceremony rank metals: trust tier → [designation, metal accent, soft wash].
// The metal drives style1 ("Rank metal", the default skin) via --me-metal;
// picking any other skin overrides --me-accent and beats the metal.
var ME_RANK_META={
  newcomer:['RECRUIT','#9aa3ae','rgba(154,163,174,.12)'],
  contributor:['OPERATOR','var(--status-info)','color-mix(in srgb,var(--status-info) var(--component-tint),transparent)'],
  trusted:['SPECIALIST','#4db8a0','rgba(77,184,160,.14)'],
  merger:['SPECIALIST','#4db8a0','rgba(77,184,160,.14)'],
  advisor:['WARDEN','#8a97f7','rgba(138,151,247,.14)']
};
// The ladder shows every rung a real trust tier can stand on, plus the two that
// are explicitly aspirational. MERGER is a capability grant (it confers merge
// rights), not a ceremony step, so it shares SPECIALIST's rung rather than
// inventing a designation for it — the ladder measures standing, not permissions.
//
// VANGUARD and PARAGON are deliberately UNCLAIMED. Gold (#e8c15a) is VANGUARD's
// metal and no trust tier grants it: per the design spec it takes sustained
// presence plus maintainer recognition, and the first one should be an event,
// not a side effect of reaching the top trust tier. Ceremony stays decoupled
// from the security model — that is the whole point of a separate ladder.
var ME_LADDER=['RECRUIT','OPERATOR','SPECIALIST','WARDEN','VANGUARD','PARAGON'];
// Ladder index the viewer currently stands on. Every real tier maps to a rung;
// an unknown tier falls back to 0 rather than rendering nothing.
var ME_LADDER_AT={newcomer:0,contributor:1,trusted:2,merger:2,advisor:3};
// Rungs at or beyond this index are aspirational: no trust tier grants them yet,
// and the ladder marks them as such rather than implying they are next.
var ME_LADDER_ASPIRATIONAL_AT=4;
// Per-hive flavor strings (a hive can later configure these; the defaults ship
// on generic hives). EPIGRAPH sits under the dossier masthead; FOOTER_QUOTE
// closes the record.
var EPIGRAPH={text:'Be the one who moves, not the one who is moved.',attr:'Zavala'};
var FOOTER_QUOTE='Every record here began with one PR.';

// meEmblemProps deterministically derives the generative emblem-field custom
// props (--a1/--a2/--p1/--p2) from a seed string (emblem_seed or the GitHub
// username) via a djb2 hash — same seed, same emblem, forever.
function meEmblemProps(seed){
  var h=5381;
  for(var i=0;i<seed.length;i++){h=(((h<<5)+h)+seed.charCodeAt(i))>>>0;}
  return {
    a1:(h%%360)+'deg',
    a2:(Math.floor(h/7)%%360)+'deg',
    p1:(20+(h%%51))+'%%',
    p2:(20+(Math.floor(h/13)%%61))+'%%'
  };
}

function meThemeID(){
  var raw='';
  try{raw=localStorage.getItem(ME_STYLE_KEY)||'';}catch(e){raw='';}
  var n=parseInt(raw||'1',10);
  if(String(n)===String(raw||'1')&&n>=1&&n<=ME_LEGACY_THEME_IDS.length)return ME_LEGACY_THEME_IDS[n-1];
  return raw||ME_LEGACY_THEME_IDS[0];
}
function applyContributorTheme(id){
  id=id||ME_LEGACY_THEME_IDS[0];
  var link=document.getElementById('contributor-theme-css');
  // The head already requested this theme for the first paint (#9847); only
  // touch the link when the viewer actually picks a different theme. No
  // cache-buster: the server sets an ETag and must-revalidate for this URL.
  var href='/api/theme.css?scope=contributor&theme='+encodeURIComponent(id);
  if(link&&link.getAttribute('href')!==href)link.href=href;
  var card=document.getElementById('me-card');
  if(card)card.setAttribute('data-theme-id',id);
}
function loadContributorThemes(){
  return fetch('/api/themes?scope=contributor').then(function(r){return r.ok?r.json():null;}).then(function(d){
    if(d&&Array.isArray(d.themes)&&d.themes.length)ME_CONTRIBUTOR_THEMES=d.themes;
    applyContributorTheme(meThemeID());
    var sel=document.getElementById('me-style-select');
    if(sel)renderContributorThemeOptions(sel);
  }).catch(function(){applyContributorTheme(meThemeID());});
}
function renderContributorThemeOptions(sel){
  var current=meThemeID();
  sel.innerHTML=ME_CONTRIBUTOR_THEMES.map(function(t){return '<option value="'+esc(t.id)+'"'+(t.id===current?' selected':'')+'>'+esc(t.name||t.id)+'</option>';}).join('');
}
function leaderboardCustomStyleLabel(src){
  var base=String(src||'').split('@')[0].split('/');
  return base.length>=2?(base[0]+'/'+base[1]):'custom';
}
function clearLeaderboardCustomStyleParam(){
  try{
    var u=new URL(window.location.href);
    if(!u.searchParams.has('style'))return;
    u.searchParams.delete('style');
    history.replaceState(null,'',u.pathname+(u.searchParams.toString()?('?'+u.searchParams.toString()):'')+u.hash);
  }catch(e){}
  window.HIVE_LEADERBOARD_CUSTOM_STYLE_SRC='';
  var link=document.getElementById('leaderboard-custom-style-link');
  if(link)link.remove();
  var note=document.getElementById('leaderboard-custom-style-note');
  if(note)note.remove();
}

// loadMeStanding fills the Leaderboard tab's one-line standing strip: where the
// viewer places, and a link across to their full dossier. Deliberately tiny —
// the standings are the content of that tab, not the dossier.
// ME_VIEW_USERNAME is set when the page was opened as a PUBLIC dossier
// permalink (/contribute/dossier/<username>) — the record being read then
// belongs to someone who may not be the viewer. Empty on the Profile tab, which
// always shows the signed-in viewer's own record.
var ME_VIEW_USERNAME=(function(){
  try{
    var m=window.location.pathname.match(/^\/contribute\/dossier\/([A-Za-z0-9-]{1,39})\/?$/);
    return m?m[1]:'';
  }catch(e){return '';}
})();
// ME_IS_OWNER gates the owner-only CONTROLS (edit form, invite, style picker,
// quota). UX only: every endpoint behind those controls independently resolves
// the caller server-side and refuses to act for anyone but its owner.
var ME_IS_OWNER=true;

function loadMeStanding(){
  var mount=document.getElementById('me-standing-mount');
  if(!mount)return;
  fetch('/api/gh-user-auth/status').then(function(r){return r.json();}).then(function(auth){
    if(!auth||!auth.logged_in||!auth.username){
      mount.innerHTML='<div class="me-standing"><span>'+ccSignInCTA('Sign in with GitHub')+' to see where you stand.</span></div>';
      return;
    }
    var u=auth.username;
    if(ccMeUsername!==u){ccMeUsername=u;if(typeof lbLastData!=='undefined'&&lbLastData){try{renderLeaderboard(lbLastData.contribs);}catch(e){}}}
    fetch('/api/leaderboard/contributor/'+encodeURIComponent(u)).then(function(r){return r.json();}).then(function(p){
      if(!p||!p.found){
        // Standings count tasks shipped through the contributor relay, so a
        // hub owner who merges PRs by hand is not "missing" work (#12109).
        mount.innerHTML='<div class="me-standing"><span><b>'+esc(u)+'</b> — not on the board yet. Standings count tasks shipped through the contributor relay (<code>hive contribute</code>).</span>'
          +'<a class="me-standing__link" href="/contribute" id="me-standing-join">How to join &#9656;</a></div>';
        var join=document.getElementById('me-standing-join');
        if(join)join.addEventListener('click',function(ev){var t=document.getElementById('ptab-onboarding');if(t&&typeof activateTab==='function'){ev.preventDefault();activateTab(t);}});
        return;
      }
      var place=(p.rank&&p.total)?('You stand <b>#'+p.rank+'</b> of '+p.total):'You are on the board';
      mount.innerHTML='<div class="me-standing"><span>'+place+'</span>'
        +'<a class="me-standing__link" href="/contribute/profile" id="me-standing-link">View your dossier &#9656;</a></div>'
        +renderFixFirst(p.fix_queue);
      var lnk=document.getElementById('me-standing-link');
      if(lnk)lnk.addEventListener('click',function(ev){
        ev.preventDefault();
        activateTab(document.getElementById('ptab-profile'));
      });
    }).catch(function(e){console.error('standing load failed',e);});
  }).catch(function(e){console.error('auth status failed',e);});
}

// renderFixFirst is the "clean up your mess before taking on new stuff" strip
// (hivecommons/hive#12436): the relay serves these red PRs before any new issue,
// so the page says so and lists them ahead of the issue board.
function renderFixFirst(fq){
  if(!fq||(!fq.queued&&!fq.in_flight))return '';
  var n=(fq.queued||0)+(fq.in_flight||0);
  var h='<div class="me-standing me-fix-first"><span><b>You have '+n+' PR'+(n===1?'':'s')+' to fix first</b>'
    +(fq.in_flight?(' &middot; '+fq.in_flight+' in flight'):'')
    +(fq.queued?(' &middot; '+fq.queued+' queued'):'')
    +' &mdash; your relay hands these out before new work.</span></div>';
  var prs=fq.prs||[];
  if(prs.length){
    h+='<ul class="me-fix-first__list">';
    for(var i=0;i<prs.length;i++){
      var pr=prs[i];
      var label=esc(pr.repo)+'#'+pr.number+(pr.title?(' '+esc(pr.title)):'');
      h+='<li>'+(pr.url?('<a href="'+esc(pr.url)+'" target="_blank" rel="noopener">'+label+'</a>'):label)
        +(pr.cause?(' <span class="me-fix-first__cause">'+esc(pr.cause)+'</span>'):'')+'</li>';
    }
    h+='</ul>';
  }
  return h;
}

function loadMeCard(){
  var mount=document.getElementById('me-card-mount');
  if(!mount)return;
  // Render the dossier for one username, marking whether the viewer owns it.
  function show(who,isOwner){
    ME_IS_OWNER=isOwner;
    fetch('/api/leaderboard/contributor/'+encodeURIComponent(who)).then(function(r){return r.json();}).then(function(p){
      if(!p||!p.found){
        if(isOwner){renderMeSignIn(mount,who);}
        else{mount.innerHTML='<div class="me-signin">No contributor record for <b>'+esc(who)+'</b> on this hive.</div>';}
        return;
      }
      // A throw inside renderMeCard is a BUG, not a missing profile. Reporting it
      // as "you have no profile" is what hid the ccProjectName ReferenceError for
      // a whole commit cycle — so render failures now say so, and log the stack.
      try{renderMeCard(mount,p);}
      catch(e){console.error('renderMeCard failed',e);renderMeError(mount,e);}
    }).catch(function(e){console.error('profile load failed',e);
      mount.innerHTML='<div class="me-signin">Could not load this dossier.</div>';});
  }
  fetch('/api/gh-user-auth/status').then(function(r){return r.json();}).then(function(auth){
    var viewer=(auth&&auth.logged_in&&auth.username)?auth.username:'';
    // Remember the viewer's username so the Rankings list can highlight their own
    // row. If the standings already rendered (race), re-render to apply the mark.
    if(viewer&&ccMeUsername!==viewer){ccMeUsername=viewer;if(typeof lbLastData!=='undefined'&&lbLastData){try{renderLeaderboard(lbLastData.contribs);}catch(e){}}}
    // A public permalink shows THAT contributor, signed in or not.
    if(ME_VIEW_USERNAME){
      show(ME_VIEW_USERNAME,viewer.toLowerCase()===ME_VIEW_USERNAME.toLowerCase());
      return;
    }
    if(!viewer){renderMeSignIn(mount);return;}
    show(viewer,true);
  }).catch(function(e){console.error('auth status failed',e);
    if(ME_VIEW_USERNAME){show(ME_VIEW_USERNAME,false);}
    else{renderMeSignIn(mount);}});
}

// A render failure is shown as a failure — never disguised as a missing profile.
function renderMeError(mount,e){
  mount.innerHTML='<div class="me-signin">Your dossier could not be rendered. '
    +'This is a bug, not a problem with your account — the details are in the browser console.</div>';
}

// Anonymous / not-yet-a-contributor: a subtle prompt, not an error.
function renderMeSignIn(mount,username){
  var msg=username
    ?('<b>'+esc(username)+'</b>, you don’t have a contributor profile on this hive yet. Ship a task to start your card.')
    :ccSignInCTA('Sign in with GitHub')+' to see your personal contributor profile — your rank, milestones, and hives.';
  mount.innerHTML='<div class="me-signin">'+msg+'</div>';
}

// Build the pre-filled, no-OAuth LinkedIn share URL from REAL achievement data.
// It opens LinkedIn's share dialog pre-populated; no LinkedIn API, no credentials.
function meLinkedInURL(p){
  var tier=p.trust_tier?(p.trust_tier.charAt(0).toUpperCase()+p.trust_tier.slice(1)):'';
  var prs=p.tasks_with_pr||0;
  var org=(p.hives&&p.hives[0]&&p.hives[0].org)||'';
  var text='I’ve shipped '+prs+' merged PR'+(prs===1?'':'s')
    +(tier?(' as a '+tier+' contributor'):' as a contributor')
    +(org?(' on '+org):'')+' via the Hive contributor program.';
  return 'https://www.linkedin.com/sharing/share-offsite/?url='
    +encodeURIComponent(window.location.origin+'/contribute/dossier/'+encodeURIComponent(p.github_username))
    +'&summary='+encodeURIComponent(text);
}

// meSeals renders the Triumphs zone: milestone SEALS (mockup .seal blocks).
// Attained milestones are solid seals; the nearest not-yet-attained milestone
// renders once as a dashed "next" seal with the honest "X to go" cue.
function meSeals(p){
  var out=[];
  var ms=(p.milestones||[]);
  for(var i=0;i<ms.length;i++){
    if(ms[i].attained){
      out.push('<div class="dz-seal"><div class="glyph"></div><div class="t-name">'
        +(ms[i].icon?esc(ms[i].icon)+' ':'')+esc(ms[i].label)+'</div>'
        +'<div class="t-sub">'+esc(ms[i].detail||'')+'</div></div>');
    }
  }
  if(p.next_milestone){
    var nm=p.next_milestone;
    var toGo='';
    // "X to go" progression cue, computed from the real threshold vs real count.
    if(nm.id&&nm.id.indexOf('tasks-')===0){var gap=nm.value-(p.tasks_completed||0);if(gap>0)toGo=' — '+gap+' to go';}
    else if(nm.id==='tier-contributor'){var g2=nm.value-(p.tasks_with_pr||0);if(g2>0)toGo=' — '+g2+' PR-tasks to go';}
    else if(nm.id==='tier-trusted'){var g3=nm.value-(p.tasks_with_pr||0);if(g3>0)toGo=' — '+g3+' PR-tasks to go';}
    else if(nm.id==='tier-merger'){toGo=' — maintainer grant required';}
    out.push('<div class="dz-seal dz-seal--next"><div class="glyph"></div><div class="t-name">'+esc(nm.label)+'</div>'
      +'<div class="t-sub">'+esc(nm.detail||'')+esc(toGo)+'</div></div>');
  }
  if(!out.length)return '<p class="dz-collab-empty">The record awaits its first entry.</p>';
  return '<div class="dz-seals">'+out.join('')+'</div>';
}

function meAchievements2(p){
  var ach=(p.achievements_2||[]).filter(function(a){return a&&a.attained;});
  var notes=((p.achievement_2&&p.achievement_2.annotations)||[]).map(function(n){
    return '<div class="ops-note m-0">'+esc(n.detail||n.kind||'achievement guardrail note')+'</div>';
  }).join('');
  if(!ach.length)return '<p class="dz-collab-empty">Teamwork tiers unlock from normal GitHub, Spek, and Hive collaboration.</p>'+notes;
  return '<div class="dz-seals">'+ach.map(function(a){
    var sub=(a.tier||'solo')+' · '+(a.track||'teamwork');
    var path='/share/achievement/'+encodeURIComponent(p.github_username)+'/'+encodeURIComponent(a.id||'achievement');
    return '<div class="dz-seal"><div class="glyph"></div><div class="t-name">'+esc(a.label||a.id||'Achievement')+'</div>'
      +'<div class="t-sub">'+esc(sub)+' — '+esc(a.detail||'')+'</div>'
      +socialShareControls(path,(a.label||a.id||'Hive achievement')+' by '+p.github_username)+'</div>';
  }).join('')+'</div>'+notes;
}

// meDeedsGrid renders the DEEDS OF RECORD stat blocks: tasks shipped, PRs
// landed, standing (#rank / total), plus — when the server's cached public
// GitHub fetch succeeded — service years and renown (followers). The GitHub
// blocks are simply absent when the fields are; nothing is fabricated.
//
// The failure count is deliberately NOT here. This is a public honour grid, and
// broadcasting a contributor's failures contradicts the dossier's own rule that
// nothing decays and nothing nags. The number remains visible in the Rankings
// table, which is the operational view.
function meDeedsGrid(p){
  var deeds=[
    [String(p.tasks_completed||0),'tasks shipped',''],
    [String(p.tasks_with_pr||0),'PRs landed',''],
    [(p.stages_completed==null)?'unknown':String(p.stages_completed),'stages completed',''],
    [(p.rank&&p.total)?('#'+p.rank+' <small>/ '+p.total+'</small>'):'—','standing',' dz-deed--standing']
  ];
  if(p.service_years!=null)deeds.push([String(p.service_years)+' <small>yrs</small>','github service','']);
  if(p.renown!=null)deeds.push([String(p.renown),'renown · followers','']);
  var out='';
  for(var i=0;i<deeds.length;i++){
    out+='<div class="dz-deed'+deeds[i][2]+'"><div class="num">'+deeds[i][0]+'</div><div class="cap">'+deeds[i][1]+'</div></div>';
  }
  return out;
}

// meLadder renders the ceremony ladder with the viewer's current rung
// highlighted (▸ prefix); earlier rungs read as attained in the rank metal.
// Rungs no tier can grant yet are marked aspirational rather than implied next.
function meLadder(p){
  var at=ME_LADDER_AT[p.trust_tier||'newcomer']||0;
  var out='<div class="me-ladder">';
  for(var i=0;i<ME_LADDER.length;i++){
    var cls=i<at?' attained':(i===at?' current':'');
    if(i>=ME_LADDER_ASPIRATIONAL_AT&&i!==at)cls+=' aspirational';
    out+='<span class="rung'+cls+'">'+(i===at?'▸ ':'')+ME_LADDER[i]+'</span>';
  }
  return out+'</div>';
}

// meCollaborators renders the people this contributor has worked alongside —
// a collection that GROWS and never decays. Each entry carries how they met and
// how many occasions there have been, both straight from the server record;
// nothing here is inferred client-side. The empty state is an honest invitation
// rather than a permanent placeholder.
var ME_COLLAB_HOW={invite:'invited',issue:'worked an issue together',presence:'served at the same time'};
function meCollaborators(p){
  var cs=(p.collaborators||[]);
  if(!cs.length){
    return '<p class="dz-collab-empty">No joint operations recorded yet.<br>'
      +'Invite someone, or take up an issue another contributor has worked.</p>';
  }
  var out='<div class="dz-collabs">';
  for(var i=0;i<cs.length;i++){
    var c=cs[i];
    var how=ME_COLLAB_HOW[c.how]||'worked together';
    var occ=(c.occasions>1)?(' · '+c.occasions+' occasions'):'';
    out+='<a class="dz-collab" href="/contribute/dossier/'+encodeURIComponent(c.username)+'">'
      +'<img class="dz-collab__av" src="https://avatars.githubusercontent.com/'+encodeURIComponent(c.username)+'" alt="" '
        +'data-hide-on-error="1">'
      +'<span class="dz-collab__body"><span class="dz-collab__name">'+esc(c.username)+'</span>'
      +'<span class="dz-collab__how">'+esc(how)+esc(occ)+'</span></span></a>';
  }
  return out+'</div>';
}

function meHivesRows(p){
  var hs=(p.hives||[]);
  if(!hs.length)return '<div class="me-hive"><span style="color:var(--text-muted);font-size:.8rem">No federated hives registered yet.</span></div>';
  var out=[];
  for(var i=0;i<hs.length;i++){
    var rel=hs[i].relationship||'contributor';
    var relCls=(rel==='owner')?'me-hive__rel me-hive__rel--owner':'me-hive__rel';
    var label=esc(hs[i].project_name||hs[i].org||hs[i].id||'hive');
    out.push('<div class="me-hive"><span class="me-hive__name">'+label
      +(hs[i].org?(' <span style="color:var(--text-muted);font-weight:400;text-transform:none">('+esc(hs[i].org)+')</span>'):'')+'</span>'
      +'<span class="'+relCls+'">'+esc(rel)+'</span></div>');
  }
  return out.join('');
}

// ── Trusted invite (issue #2598) ─────────────────────────────────────────────
// Trust tiers permitted to invite. Kept in sync with the server's
// inviteTrustTiers gate; the UI hiding here is UX only — the /api/contribute/
// invite endpoint independently verifies the caller's tier and 403s otherwise.
var INVITE_TIERS={trusted:true,merger:true,advisor:true};

// meInviteSection renders the "Invite someone to contribute" affordance ONLY for
// a viewer whose real trust tier is trusted/merger/advisor. Any other tier (newcomer /
// contributor) — and anonymous viewers never reach renderMeCard — get nothing.
function meInviteSection(p){
  if(!ME_IS_OWNER)return ''; // minting invites is never offered on someone else's record
  if(!p||!INVITE_TIERS[p.trust_tier])return '';
  return '<div class="me-invite">'
    +'<button type="button" class="hv-btn btn-primary me-invite__btn" id="me-invite-btn">✉️ Invite someone to contribute</button>'
    +'<div class="me-invite__row" id="me-invite-row">'
      +'<input type="text" class="me-invite__link" id="me-invite-link" readonly aria-label="Invite link" value="">'
      +'<button type="button" class="me-invite__copy" id="me-invite-copy">Copy</button>'
      +'<div class="me-invite__hint">Anyone who signs up through this link joins as a <b>newcomer</b>, credited to you. The link is trusted-only and expires.</div>'
    +'</div>'
  +'</div>';
}

// wireMeInvite hooks up the invite button: it asks the server to MINT a link
// (which re-checks the caller's tier server-side), shows it, and offers copy.
function wireMeInvite(){
  var btn=document.getElementById('me-invite-btn');
  if(!btn)return;
  var row=document.getElementById('me-invite-row');
  var input=document.getElementById('me-invite-link');
  var copy=document.getElementById('me-invite-copy');
  btn.addEventListener('click',function(){
    btn.disabled=true;
    fetch('/api/contribute/invite',{method:'POST',headers:{'Content-Type':'application/json'},body:'{}'})
      .then(function(r){return r.json().then(function(j){return {ok:r.ok,j:j};});})
      .then(function(res){
        btn.disabled=false;
        if(!res.ok||!res.j||!res.j.invite_url){toast((res.j&&res.j.error)||'Could not create invite link',false);return;}
        input.value=res.j.invite_url;
        row.classList.add('open');
        input.focus();input.select();
      }).catch(function(){btn.disabled=false;toast('Could not create invite link',false);});
  });
  if(copy)copy.addEventListener('click',function(){
    if(!input.value)return;
    input.select();
    var done=function(){toast('Invite link copied',true);};
    if(navigator.clipboard&&navigator.clipboard.writeText){navigator.clipboard.writeText(input.value).then(done,function(){try{document.execCommand('copy');done();}catch(e){}});}
    else{try{document.execCommand('copy');done();}catch(e){}}
  });
}

// initInviteBanner shows a subtle banner on the onboarding tab when the visitor
// arrived via an attributed invite link (?invite=<token>). It is informational
// only — the actual attribution is recorded server-side at registration. It
// stashes the token so an in-page register flow can forward it; it makes clear
// the invitee joins as a newcomer. No token is decoded client-side (opaque).
function initInviteBanner(){
  var banner=document.getElementById('invite-banner');
  if(!banner)return;
  var token='';
  try{token=new URLSearchParams(window.location.search).get('invite')||'';}catch(e){token='';}
  if(!token)return;
  try{window.sessionStorage.setItem('hive.invite',token);}catch(e){}
  banner.innerHTML='<b>You were invited to contribute.</b> Follow the setup below to join &mdash; '
    +'you’ll come in as a <b>newcomer</b>, credited to whoever invited you. '
    +'<span class="invite-tier">The invite records attribution only; it does not change your tier.</span>';
  banner.hidden=false;
}

// initGoodFirstIssueBanner greets a visitor who followed a hive-curated
// good-first-issue welcome comment (?issue=<owner/repo>#<n>). Informational:
// it names the issue they came from and says the relay will offer them work
// once they are set up. The parameter is only displayed, never fetched or
// trusted; it is stashed so a later queue view can surface the same issue.
function initGoodFirstIssueBanner(){
  var banner=document.getElementById('invite-banner');
  if(!banner||!banner.hidden)return;
  var ref='';
  try{ref=new URLSearchParams(window.location.search).get('issue')||'';}catch(e){ref='';}
  var m=/^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#(\d{1,9})$/.exec(ref.trim());
  if(!m)return;
  try{window.sessionStorage.setItem('hive.gfi_issue',m[1]+'#'+m[2]);}catch(e){}
  var url='https://github.com/'+m[1]+'/issues/'+m[2];
  banner.innerHTML='<b>Welcome from a good first issue.</b> You followed hive’s invitation on '
    +'<a href="'+esc(url)+'" target="_blank" rel="noopener">'+esc(m[1]+'#'+m[2])+'</a>. '
    +'Finish the setup below and sign in with GitHub; claiming through this relay stamps the issue so hive leaves it to you. '
    +'<span class="invite-tier">Bring your own coding agent — a PR that says <b>Fixes #'+esc(m[2])+'</b>, DCO-signed, merges on green CI without waiting on a human.</span>';
  banner.hidden=false;
}

// meFieldLogSeed renders the honest server-known entries for the Field Log:
// the most recent completed task and the record opening. Nothing synthetic —
// if the live activity feed has richer per-contributor entries, meLoadFieldLog
// replaces these after fetch.
function meFieldLogSeed(p){
  var rows=[];
  if(p.last_completed_task){
    var lt=p.last_completed_task;
    var ref=(lt.repo?esc(lt.repo):'')+(lt.number?('#'+lt.number):'');
    var when=p.last_active?meTimeAgo(p.last_active):'—';
    rows.push('<div class="dz-frow"><span class="f-when">'+esc(when)+'</span><span class="f-what">shipped '
      +(ref?('<b>'+ref+'</b> '):'')+(lt.title?('<span>· '+esc(lt.title)+'</span>'):'')+'</span></div>');
  }
  var est=meYearMonth(p.registered_at);
  rows.push('<div class="dz-frow"><span class="f-when">'+esc(est||'—')+'</span><span class="f-what">record opened <span>· enlisted on this hive</span></span></div>');
  return rows.join('');
}

// meLoadFieldLog hydrates the Field Log from the hive's REAL recent activity
// feed (/api/contribute/activity), filtered to the viewer's own entries. When
// the feed holds nothing for them the honest server-known seed rows stay.
function meLoadFieldLog(username){
  var slot=document.getElementById('me-flog-slot');
  if(!slot)return;
  fetch('/api/contribute/activity').then(function(r){return r.json();}).then(function(d){
    var acts=(d&&d.activity||[]).filter(function(e){
      return e.username&&e.username.toLowerCase()===username.toLowerCase();
    });
    if(!acts.length)return;
    var verbs={'picked up':'picked up',completed:'shipped',failed:'failed'};
    var rows=acts.slice(-6).reverse().map(function(e){
      var what=(ccPresenceVerb(e)||verbs[e.action]||esc(e.action))+(e.task?(' <b>'+esc(e.task)+'</b>'):'')
        +(e.cli?(' <span>via '+esc(e.cli)+(ccPrewalkLabel(e)?(' · '+ccPrewalkLabel(e)):(e.model?(' · '+esc(e.model)):''))+(ccAdvisorLabel(e)?(' + '+ccAdvisorLabel(e)):'')+'</span>'):'');
      return '<div class="dz-frow"><span class="f-when">'+esc(meTimeAgo(e.timestamp)||'')+'</span><span class="f-what">'+what+'</span></div>';
    });
    slot.innerHTML=rows.join('');
  }).catch(function(){});
}

function renderMeCard(mount,p){
  var tier=p.trust_tier||'newcomer';
  var avatar=p.avatar_url||('https://avatars.githubusercontent.com/'+encodeURIComponent(p.github_username));
  var themeID=meThemeID();
  var rankMeta=ME_RANK_META[tier]||ME_RANK_META.newcomer;
  var em=meEmblemProps(p.emblem_seed||p.github_username||'');

  var styleOpts='';
  var customStyleSrc=window.HIVE_LEADERBOARD_CUSTOM_STYLE_SRC||'';
  ME_CONTRIBUTOR_THEMES.forEach(function(t){
    styleOpts+='<option value="'+esc(t.id)+'"'+(!customStyleSrc&&t.id===themeID?' selected':'')+'>'+esc(t.name||t.id)+'</option>';
  });
  if(customStyleSrc){
    var dropped=parseInt(window.HIVE_LEADERBOARD_CUSTOM_STYLE_DROPPED||'0',10)||0;
    var customLabel=dropped>0?('Custom ('+dropped+' rules removed by sanitizer)'):('Custom ('+leaderboardCustomStyleLabel(customStyleSrc)+')');
    styleOpts+='<option value="custom" selected title="'+esc(dropped>0?'Some CSS was removed by the sanitizer; see Custom CSS help.':leaderboardCustomStyleLabel(customStyleSrc))+'">'+esc(customLabel)+'</option>';
  }

  // Identity plate extras: the equipped title (self-chosen, quoted, in the
  // accent) above the name, and a designation line (archetype · est. date).
  var callsign=p.equipped_title?('<div class="me-callsign">“'+esc(p.equipped_title)+'”</div>'):'';
  var desigBits=[];
  if(p.archetype)desigBits.push('<b>'+esc(p.archetype)+'</b>');
  var estYM=meYearMonth(p.registered_at);
  if(estYM)desigBits.push('est. '+esc(estYM));
  var desig=desigBits.length?('<div class="me-desig">'+desigBits.join(' · ')+'</div>'):'';
  // Founding mark: only when the server established a REAL registration order
  // within the founding cohort — otherwise absent, never faked.
  var founding=(p.founding_position&&p.founding_position>=1&&p.founding_position<=20)
    ?'<div><span class="me-founding">Founding cohort · first twenty</span></div>':'';
  var trustedEligible=p.eligible_for_trusted?'<div class="rank-sub">eligible for trusted — awaiting maintainer grant</div>':'';

  // Livebar: rendered ONLY when a task is genuinely live on the hub.
  var livebar='';
  if(p.current_task){
    var loadoutBits=[p.cli_backend,p.model].filter(function(x){return !!x;}).map(esc);
    if(ccAdvisorLabel(p))loadoutBits.push(ccAdvisorLabel(p));
    if(p.sessions)loadoutBits.push(p.sessions+' session'+(p.sessions===1?'':'s'));
    livebar='<div class="dz-livebar"><span class="dot"></span><span class="live-tag">ON OPERATION</span>'
      +'<span>'+(p.current_task.number?('#'+p.current_task.number+' · '):'')+esc(p.current_task.title||'')+'</span>'
      +(loadoutBits.length?('<span class="live-dim">'+loadoutBits.join(' · ')+'</span>'):'')
      +'</div>';
  }

  // Next-designation ladder rung for the Golden Path header. A rung at or beyond
  // the aspirational cut is NOT announced as "next": nothing a contributor can
  // count toward grants it, and pairing that word with the progress bars below
  // would invent a gate. Per the design spec those designations are conferred
  // (sustained presence plus maintainer recognition), so the header says so.
  var ladderAt=ME_LADDER_AT[tier]||0;
  var nextIdx=ladderAt+1;
  var nextRung=nextIdx<ME_LADDER.length?ME_LADDER[nextIdx]:'';
  var nextIsConferred=nextIdx>=ME_LADDER_ASPIRATIONAL_AT;

  var footId=(p.hives&&p.hives[0]&&p.hives[0].id)?p.hives[0].id:ccProjectName;

  var html=''
  +'<div class="me-card" id="me-card" data-theme-id="'+esc(themeID)+'" style="--me-metal:'+rankMeta[1]+';--me-metal-soft:'+rankMeta[2]+'">'
  // Masthead + epigraph (per-hive flavor; defaults ship on generic hives).
  +'<header class="dz-masthead"><span class="brand">'+ccProjectName+' · contributor record</span>'
    +'<span class="id">DOSSIER '+esc(p.github_username)+'</span></header>'
  +(EPIGRAPH&&EPIGRAPH.text?('<p class="dz-epigraph"><em>“'+esc(EPIGRAPH.text)+'”</em>'+(EPIGRAPH.attr?(' — '+esc(EPIGRAPH.attr)):'')+'</p>'):'')
  // ZONE A — identity plate.
  +'<section class="dz-identity" aria-label="Identity">'
  +'<div class="me-emblem" style="--a1:'+em.a1+';--a2:'+em.a2+';--p1:'+em.p1+';--p2:'+em.p2+'"></div>'
  +'<div class="dz-identity-inner">'
  +'<div class="dz-medallion"><img src="'+esc(avatar)+'" alt="" data-hide-on-error="1"></div>'
  +'<div class="dz-namebloc">'+callsign+'<h1 class="dz-heroname">'+esc(p.github_username)+'</h1>'+desig+founding+'</div>'
  +'<div class="dz-rankpill"><div class="rank-name">'+esc(rankMeta[0])+'</div><div class="rank-sub">trust · '+esc(tier)+'</div>'+trustedEligible+'</div>'
  +'</div>'+livebar+'</section>'
  // ZONE B | ZONE C — Deeds of Record | Operator Profile.
  +'<div class="dz-grid">'
  +'<section class="dz-zcard" aria-label="Deeds of record"><div class="dz-zone-head">Deeds of Record</div>'
    +'<div class="dz-deeds">'+meDeedsGrid(p)+'</div></section>'
  +'<section class="dz-zcard" aria-label="Profile"><div class="dz-zone-head">Operator Profile</div>'
    +meProfileRows(p)+meTestimonySection(p)+meDossierForm(p)+'</section>'
  +'</div>'
  // Full-width — The Golden Path.
  +'<section class="dz-zcard mb-6" aria-label="The Golden Path">'
  +'<div class="dz-path-head"><div class="dz-zone-head">The Golden Path</div>'
    +(nextRung?('<div class="dz-path-next">'+(nextIsConferred?'<b>'+nextRung+'</b> is conferred, not counted toward':'next designation <b>'+nextRung+'</b>')+'</div>'):'')+'</div>'
  +mePathProgress(p)+meLadder(p)
  +'<div class="me-path-note">The path does not expire. Nothing here is lost by stepping away.</div></section>'
  // ZONE D | ZONE E — Triumphs (+ Heraldry) | Collaborators.
  +'<div class="dz-grid">'
  +'<section class="dz-zcard" aria-label="Triumphs"><div class="dz-zone-head">Triumphs</div>'
    +meSeals(p)
    +'<div class="dz-heraldry-head"><span>Achievement System 2.0 · teamwork tiers</span></div>'
    +meAchievements2(p)
    +'<div class="dz-heraldry-head"><span>Heraldry · verified via Credly</span></div>'
    +'<div id="me-heraldry-slot"><div class="ops-note m-0">Loading heraldry&hellip;</div></div></section>'
  +'<section class="dz-zcard" aria-label="Collaborators"><div class="dz-zone-head">Collaborators</div>'
    +meCollaborators(p)+'</section>'
  +'</div>'
  // ZONE F | ZONE G — Field Log | Theaters of Operation.
  +'<div class="dz-grid">'
  +'<section class="dz-zcard" aria-label="Field log"><div class="dz-zone-head">Field Log</div>'
    +'<div class="dz-flog" id="me-flog-slot">'+meFieldLogSeed(p)+'</div></section>'
  +'<section class="dz-zcard" aria-label="Theaters of operation"><div class="dz-zone-head">Theaters of Operation</div>'
    +'<div class="me-hives">'+meHivesRows(p)+'</div></section>'
  +'</div>'
  // Record footer.
  +'<footer class="dz-footer"><span>HIVE // '+esc(footId)+'</span><span class="quote">'+esc(FOOTER_QUOTE)+'</span></footer>'
  // Below the dossier: the OWNER's own controls — quota, share, style, invite.
  // A visitor reading someone else's record gets none of them: they are personal
  // affordances, not part of the record itself.
  +(ME_IS_OWNER?(
     '<section class="dz-zcard mt-6" aria-label="Daily quota"><div class="dz-zone-head">Daily quota</div>'
    +'<div class="me-quota-wrap" id="me-quota-slot"><div class="ops-note m-0">Loading your quota&hellip;</div></div>'
    +'<div class="me-actions">'
      +'<a class="me-share" href="'+esc(meLinkedInURL(p))+'" target="_blank" rel="noopener noreferrer">\u{1F4E3} Share achievement on LinkedIn</a>'
      +socialShareControls('/share/player/'+encodeURIComponent(p.github_username),'Hive contributor '+p.github_username)
      +'<span class="me-stylepick">Profile style <select id="me-style-select" aria-label="Profile style">'+styleOpts+'</select></span>'
      +'<span class="info-affordance custom-css-help"><button type="button" class="hv-btn btn-icon btn-sm info-btn" id="custom-css-info-btn" aria-haspopup="true" aria-expanded="false" aria-controls="custom-css-info-pop" aria-label="Custom CSS stylesheet help" title="Custom CSS">Custom CSS</button>'
      +'<div class="info-pop custom-css-pop" id="custom-css-info-pop" role="tooltip" hidden><h4>Custom CSS</h4>'
      +'Use <code>?style=owner/repo/path/theme.css@ref</code> to load a theme. Example:'
      +'<input class="custom-css-example" readonly aria-label="Custom CSS example" value="?style=castrojo/themes/lb/bluefin.css@main" data-select-on-click="1">'
      +'Omit <code>@ref</code> to use the repo&rsquo;s <code>HEAD</code>. Public GitHub repos only; CSS is sanitized server-side and capped at <code>128 KiB</code>. Allowed: custom properties, attribute and pseudo selectors, <code>calc()</code>/<code>clamp()</code>/gradients, and <code>@media</code>, <code>@supports</code>, <code>@container</code>, <code>@keyframes</code>. <code>@font-face</code> is kept only with same-origin or <code>data:</code> sources. Removed: <code>@import</code>, external <code>url()</code> fetches, CSS escapes, and legacy executable CSS. Add <code>&amp;report=1</code> to the style API URL for sanitizer details. The same param works on <code>/</code> and <code>/snapshot</code>.</div></span>'
    +'</div>'
    +meInviteSection(p)
    +'</section>'):'')
  +'</div>';
  mount.innerHTML=html;

  wireMeInvite();
  _wireCustomCSSInfo();
  wireMeDossier(p);
  loadMeHeraldry(p.github_username);
  meLoadFieldLog(p.github_username);
  // #2595 daily-quota widget: the viewer's OWN remaining quota, so it is loaded
  // only on their own record — a visitor has no quota to show here.
  if(ME_IS_OWNER){
    if(typeof ccLimits!=='undefined'&&ccLimits!==null){try{ccRenderMeQuota();}catch(e){}}
    else if(typeof ccLoadLimits==='function'){try{ccLoadLimits();}catch(e){}}
  }

  applyContributorTheme(themeID);
  var sel=document.getElementById('me-style-select');
  if(sel)sel.addEventListener('change',function(){
    if(sel.value==='custom')return;
    var v=sel.value||ME_LEGACY_THEME_IDS[0];
    localStorage.setItem(ME_STYLE_KEY,v);
    clearLeaderboardCustomStyleParam();
    var customOpt=sel.querySelector('option[value="custom"]');
    if(customOpt)customOpt.remove();
    applyContributorTheme(v);
  });
}

// ── Contributor dossier (me-card v2) ─────────────────────────────────────────
// meYearMonth extracts "YYYY-MM" from an RFC3339 timestamp for the "est." line.
function meYearMonth(iso){
  if(!iso||iso.length<7)return '';
  var m=/^(\d{4})-(\d{2})/.exec(iso);
  return m?(m[1]+'-'+m[2]):'';
}

// meTimeAgo renders a coarse relative time ("2h ago") from an RFC3339 string.
// Only ever called with a server-vetted RECENT timestamp (last_active is
// omitted server-side beyond 14 days — absence is never rendered).
function meTimeAgo(iso){
  var t=Date.parse(iso);
  if(isNaN(t))return '';
  var s=Math.max(0,Math.floor((Date.now()-t)/1000));
  if(s<60)return 'just now';
  if(s<3600)return Math.floor(s/60)+'m ago';
  if(s<86400)return Math.floor(s/3600)+'h ago';
  return Math.floor(s/86400)+'d ago';
}

// meProfileRows renders the dossier operator-profile rows. Unset fields render
// as a quiet em-dash — never a nag, never a completion meter.
function meProfileRows(p){
  var unset='<span class="unset">—</span>';
  var rows=[];
  rows.push(['Archetype',p.archetype?esc(p.archetype):unset,'']);
  var specs=(p.specializations||[]);
  rows.push(['Specializations',specs.length?('<span class="me-specs">'+specs.map(function(s){return '<span class="me-spec">'+esc(s)+'</span>';}).join('')+'</span>'):unset,'']);
  var loadout=p.cli_backend?esc(p.cli_backend):'';
  rows.push(['Loadout',loadout||unset,loadout?' mono':'']);
  var clanker=(p.model?esc(p.model):'')+(ccAdvisorLabel(p)?((p.model?' + ':'')+ccAdvisorLabel(p)):'');
  rows.push(['Contributor agent',clanker||unset,clanker?' mono':'']);
  rows.push(['Sponsor',p.invited_by?esc(p.invited_by):unset,'']);
  var active='since '+esc(meYearMonth(p.registered_at)||'—');
  if(p.last_active){var ago=meTimeAgo(p.last_active);if(ago)active+=' · last op '+esc(ago);}
  rows.push(['Active',active,'']);
  var html='<div class="me-prows">';
  for(var i=0;i<rows.length;i++){
    html+='<div class="me-prow"><span class="k">'+rows[i][0]+'</span><span class="v'+rows[i][2]+'">'+rows[i][1]+'</span></div>';
  }
  return html+'</div>';
}

// meTestimonySection: the contributor's own words as a blockquote, or (when
// unset) a quiet single-link invite to the inline dossier form. Optional
// forever — no completion meter, no badge for filling it in.
function meTestimonySection(p){
  // A visitor sees the testimony as part of the record, but never the invitation
  // to edit it — that belongs to its owner alone.
  if(p.testimony){
    return '<div class="me-testimony">'+esc(p.testimony)+'<span class="attr">Testimony · in their own words</span></div>'
      +(ME_IS_OWNER?'<div class="me-dossier-invite"><a id="me-dossier-open">▸ Edit your dossier</a></div>':'');
  }
  if(!ME_IS_OWNER)return '';
  return '<div class="me-dossier-invite"><a id="me-dossier-open">▸ Complete your dossier</a></div>';
}

// meDossierForm: the small inline self-service editor. Every field optional,
// saved via POST /api/contribute/dossier (identity resolved server-side).
function meDossierForm(p){
  if(!ME_IS_OWNER)return ''; // the editor is the owner's alone
  var specs=(p.specializations||[]).join(', ');
  return '<div class="me-dossier-form" id="me-dossier-form">'
    +'<label>Equipped title <input id="me-df-title" maxlength="40" placeholder="e.g. WOLFHERDER" value="'+esc(p.equipped_title||'')+'"><span class="hint">Shown quoted above your name and on the rankings.</span></label>'
    +'<label>Archetype <input id="me-df-archetype" maxlength="40" placeholder="e.g. Community Steward" value="'+esc(p.archetype||'')+'"></label>'
    +'<label>Specializations <input id="me-df-specs" placeholder="docs, triage, ci (comma-separated, up to 8)" value="'+esc(specs)+'"></label>'
    +'<label>Testimony <textarea id="me-df-testimony" rows="2" maxlength="200" placeholder="Your own words — why you’re here (200 chars)">'+esc(p.testimony||'')+'</textarea></label>'
    +'<label>Credly name <input id="me-df-credly" maxlength="60" placeholder="your-credly-vanity-name" value="'+esc(p.credly_name||'')+'"><span class="hint">Links your public Credly badges as heraldry. Optional — your record stands either way.</span></label>'
    +'<div class="actions"><button type="button" class="me-dossier-save" id="me-df-save">Save dossier</button>'
    +'<button type="button" class="me-dossier-cancel" id="me-df-cancel">Cancel</button>'
    +'<span class="hint">Every field is optional.</span></div>'
  +'</div>';
}

// meWireCredlyLink wires the "Link it" invite to the dossier form. Both the
// form and the heraldry slot render this affordance, and the slot re-renders
// asynchronously, so the lookup happens at call time rather than being closed
// over by either caller.
function meWireCredlyLink(){
  var link=document.getElementById('me-heraldry-link');
  var form=document.getElementById('me-dossier-form');
  if(!link||!form)return;
  link.addEventListener('click',function(){
    form.classList.add('open');
    var f=document.getElementById('me-df-credly');
    if(f)f.focus();
  });
}

// wireMeDossier hooks up the open/cancel/save affordances of the inline form.
function wireMeDossier(p){
  var open=document.getElementById('me-dossier-open');
  var form=document.getElementById('me-dossier-form');
  if(open&&form)open.addEventListener('click',function(){form.classList.toggle('open');});
  var link2=document.getElementById('me-heraldry-link');
  if(link2)meWireCredlyLink();
  var cancel=document.getElementById('me-df-cancel');
  if(cancel&&form)cancel.addEventListener('click',function(){form.classList.remove('open');});
  var save=document.getElementById('me-df-save');
  if(!save)return;
  save.addEventListener('click',function(){
    save.disabled=true;
    var val=function(id){var el=document.getElementById(id);return el?el.value:'';};
    var specs=val('me-df-specs').split(',').map(function(s){return s.trim();}).filter(function(s){return !!s;});
    var body={
      equipped_title:val('me-df-title'),
      archetype:val('me-df-archetype'),
      specializations:specs,
      testimony:val('me-df-testimony'),
      credly_name:val('me-df-credly')
    };
    fetch('/api/contribute/dossier',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
      .then(function(r){return r.json().then(function(j){return {ok:r.ok,j:j};});})
      .then(function(res){
        save.disabled=false;
        if(!res.ok){toast((res.j&&res.j.error)||'Could not save dossier',false);return;}
        toast('Dossier saved',true);
        loadMeCard();
      }).catch(function(){save.disabled=false;toast('Could not save dossier',false);});
  });
}

// mePathProgress renders the req progress bars toward the nearest
// not-yet-attained NUMERIC milestones (real thresholds vs real counts —
// nothing fabricated): the next tasks-shipped landmark and, if still pending,
// the next PR-task tier threshold. Requirements only fill, never drain; there
// is nothing here that decays. Maintainer-granted milestones (no number) get
// no bar — there is nothing honest to fill.
function mePathProgress(p){
  var reqs=[];
  var ms=p.milestones||[];
  for(var i=0;i<ms.length;i++){
    var m=ms[i];
    if(m.attained||!m.value)continue;
    if(m.id&&m.id.indexOf('tasks-')===0){reqs.push([m.label,(p.tasks_completed||0),m.value]);break;}
  }
  for(var j=0;j<ms.length;j++){
    var t=ms[j];
    if(t.attained||!t.value)continue;
    if(t.id==='tier-contributor'||t.id==='tier-trusted'){reqs.push([t.label,(p.tasks_with_pr||0),t.value]);break;}
  }
  if(!reqs.length)return '';
  var out='<div class="me-path-reqs">';
  for(var k=0;k<reqs.length;k++){
    var have=reqs[k][1],need=reqs[k][2];
    var pct=Math.min(100,Math.round(have/need*100));
    out+='<div class="me-path-req"><div class="req-top"><span class="req-name">'+esc(reqs[k][0])+'</span>'
      +'<span class="req-num">'+have+' / '+need+'</span></div>'
      +'<div class="bar"><i style="width:'+pct+'%%"></i></div></div>';
  }
  return out+'</div>';
}

// loadMeHeraldry lazily fetches + mounts the viewer's public Credly badges.
// The unlinked state is a quiet invite, never a nag; badges float free with a
// soft halo + plinth shadow (heraldic, not corporate — no boxes).
function loadMeHeraldry(username){
  var slot=document.getElementById('me-heraldry-slot');
  if(!slot)return;
  var unlinked='<div class="me-heraldry-note">Have a Credly profile? <a id="me-heraldry-link">Link it</a> to mount your heraldry here. Optional — your record stands either way.</div>';
  var wireLink=meWireCredlyLink;
  fetch('/api/leaderboard/contributor/'+encodeURIComponent(username)+'/heraldry')
    .then(function(r){return r.json();})
    .then(function(h){
      if(!h||!h.linked){slot.innerHTML=unlinked;wireLink();return;}
      var badges=h.badges||[];
      if(!badges.length){slot.innerHTML='<div class="me-heraldry-note">No public badges on the linked profile yet.</div>';return;}
      // Cap the hall at 8 so it reads curated, not exhaustive; the profile link
      // carries the rest.
      var cap=8,total=badges.length;
      var shown=badges.slice(0,cap);
      var out='<div class="me-heraldry">';
      for(var i=0;i<shown.length;i++){
        var b=shown[i];
        var yr=(b.issued_at||'').slice(0,4);
        var sub=[b.issuer_summary,yr].filter(function(x){return !!x;}).map(esc).join(' · ');
        var inner='<span class="shield"><img src="'+esc(b.image_url||'')+'" alt="" loading="lazy"></span>'
          +'<span class="plinth"></span>'
          +'<span class="ribbon">'+esc(b.name||'')+'</span>'
          +(sub?('<span class="a-sub">'+sub+'</span>'):'');
        out+=b.public_url
          ?('<a class="me-arms" href="'+esc(b.public_url)+'" target="_blank" rel="noopener noreferrer" title="Verify on Credly">'+inner+'</a>')
          :('<span class="me-arms">'+inner+'</span>');
      }
      out+='</div>';
      if(total>cap){
        var prof='https://www.credly.com/users/'+encodeURIComponent(h.credly_name||'');
        out+='<div class="me-heraldry-note" style="margin-top:10px">+'+(total-cap)+' more on <a href="'+esc(prof)+'" target="_blank" rel="noopener noreferrer">Credly</a></div>';
      }
      slot.innerHTML=out;
    }).catch(function(){slot.innerHTML=unlinked;wireLink();});
}

var currentFilter='all';
var lastWork=[];
document.querySelectorAll('.ops-filter').forEach(function(f){f.addEventListener('click',function(){
  document.querySelectorAll('.ops-filter').forEach(function(x){x.classList.remove('active');});
  f.classList.add('active');
  currentFilter=f.getAttribute('data-filter');
  renderWork(lastWork);
});});
// Fleet work scope (#6945): 'all' (every connected clanker, the long-standing
// behaviour and still the default) or 'mine' (the viewer's own rows). A SECOND,
// independent axis from currentFilter — selecting "Mine" must not disturb the
// Active/Review/Done choice, which is why the two use different classes and two
// handlers instead of one shared .ops-filter sweep.
var currentScope='all';
// The Rework queue card (#23601) carries the same All/Mine chips: one scope for
// both cards, so every chip set follows the choice and both lists repaint.
document.querySelectorAll('.ops-scope').forEach(function(f){f.addEventListener('click',function(){
  currentScope=f.getAttribute('data-scope');
  document.querySelectorAll('.ops-scope').forEach(function(x){x.classList.toggle('active',x.getAttribute('data-scope')===currentScope);});
  try{ccRenderRework();}catch(e){console.error('rework re-render failed',e);}
  renderWork(lastWork);
});});
// Fleet work search (#28672): a third, independent axis next to the status and
// scope buttons. workSearch is the lower-cased text workMatchesSearch compares;
// workSearchText is the text as typed, for the empty message. The box lives
// outside #work-list, so the repaint every 4 seconds keeps its text and cursor.
var workSearch='',workSearchText='';
function workSearchSet(q){
  var input=document.getElementById('work-search');
  if(input&&input.value!==q)input.value=q;
  workSearchText=String(q||'').trim();
  workSearch=workSearchText.toLowerCase();
  var wrap=document.getElementById('work-search-wrap');
  if(wrap)wrap.classList.toggle('has-text',!!q);
  renderWork(lastWork);
}
(function(){
  var input=document.getElementById('work-search');
  var clear=document.getElementById('work-search-clear');
  if(!input)return;
  input.addEventListener('input',function(){workSearchSet(input.value);});
  input.addEventListener('keydown',function(e){if(e.key==='Escape'&&input.value){e.preventDefault();workSearchSet('');}});
  if(clear)clear.addEventListener('click',function(){workSearchSet('');input.focus();});
})();

// esc HTML-escapes a value for interpolation into markup. It escapes QUOTES as
// well as &<>, because the dossier and admin renderers interpolate values into
// attribute context (value="..." / href="..." / title="...") as often as into
// text. The previous textContent→innerHTML round-trip escaped only &<>, so a
// stored or upstream-fetched value containing a double quote could close the
// attribute and inject markup — reachable on the PUBLIC dossier permalink via a
// crafted Credly image/badge URL. Escaping quotes is safe in text context too:
// &quot; and &#39; render as " and ' there.
function esc(s){return (s==null?'':String(s))
  .replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')
  .replace(/"/g,'&quot;').replace(/'/g,'&#39;');}
function socialShareAbsolute(path){return window.location.origin+path;}
function socialShareControls(path,label){
  var url=socialShareAbsolute(path);
  var text=label||'Hive social card';
  var md='['+text+']('+url+')';
  var htmlLink='<a href="'+url+'">'+text+'</a>';
  return '<span class="social-share">'
    +'<button type="button" data-share-copy="'+esc(url)+'" title="Copy public share link">Copy link</button>'
    +'<button type="button" data-share-copy="'+esc(md)+'" title="Copy Markdown embed">Markdown</button>'
    +'<button type="button" data-share-copy="'+esc(htmlLink)+'" title="Copy HTML embed">HTML</button>'
    +'</span>';
}
function copySocialShareText(text){
  function done(ok){if(typeof toast==='function')toast(ok?'Share snippet copied':'Could not copy share snippet',ok);}
  if(navigator.clipboard&&navigator.clipboard.writeText){
    navigator.clipboard.writeText(text).then(function(){done(true);}).catch(function(){done(false);});
    return;
  }
  var ta=document.createElement('textarea');
  ta.value=text;ta.setAttribute('readonly','');ta.style.position='fixed';ta.style.left='-9999px';
  document.body.appendChild(ta);ta.select();
  var ok=false;try{ok=document.execCommand('copy');}catch(e){ok=false;}
  document.body.removeChild(ta);done(ok);
}
document.addEventListener('click',function(e){
  var btn=e.target&&e.target.closest&&e.target.closest('[data-share-copy]');
  if(!btn)return;
  e.preventDefault();
  copySocialShareText(btn.getAttribute('data-share-copy')||'');
});
// ccAdvisorLabel names the SECOND model that reviewed a contributor's work
// (hivecommons/hive#7760: omp's --advisor), as "advisor <model> (<effort>)",
// or '' when the record carries none. Every view that shows a contributor's
// model appends this so two models doing the work read as two, and a
// single-model backend renders exactly as before. Accepts the fleet/activity
// /runs/profile records alike: they all spell the pair advisor_model /
// advisor_effort. Escaped here, so callers concatenate it into HTML directly.
// #21934: a relay that explicitly reported the advisor off reads "advisor
// off", so a configured but disabled advisor is never shown as active; an
// unknown state with no model still renders nothing.
// #21979: an advisor that answered earlier in the run but is off now
// (advisor_state 'used_earlier') keeps its model and reads "used earlier, off now".
function ccAdvisorLabel(o){
  if(o&&!o.advisor_model&&o.advisor_state==='disabled')return 'advisor off';
  if(!o||!o.advisor_model)return '';
  var label='advisor '+esc(o.advisor_model)+(o.advisor_effort?(' ('+esc(o.advisor_effort)+')'):'');
  if(o.advisor_state==='used_earlier')label+=', used earlier, off now';
  return label;
}
// ccPrewalkLabel names omp prewalk's two models (hivecommons/hive#21253): the
// one that reads and plans, then the one omp switches to at the first edit, as
// "<planner> (<effort>) &rarr; prewalk &rarr; <executor> (<effort>)", or ''
// when the record does not carry both. Views that show a contributor's model
// show this in its place, so the army card and Live Activity tell the same
// story. Escaped here, like ccAdvisorLabel.
function ccPrewalkLabel(o){
  if(!o||!o.prewalk_planner_model||!o.prewalk_executor_model)return '';
  var one=function(m,e){return esc(m)+(e?(' ('+esc(e)+')'):'');};
  return one(o.prewalk_planner_model,o.prewalk_planner_effort)+' &rarr; prewalk &rarr; '+one(o.prewalk_executor_model,o.prewalk_executor_effort);
}
// ccPrewalkActiveLabel names the model running NOW for a contributor whose
// prewalk pair is known (hivecommons/hive#21934), with its own effort and the
// task's prewalk phase: "planning on <planner> (<effort>)" before the
// handoff, "executing on <executor> (<effort>)" after it, and "selected
// <model>" with no task in hand, where the model is a selection, not work.
// The Operations card shows it beside ccPrewalkLabel, so the handoff moves
// the running model without hiding the planner. Accepts the fleet record
// (reasoning_effort) and the activity record (effort) alike.
function ccPrewalkActiveLabel(o){
  if(!ccPrewalkLabel(o)||!o.model)return '';
  var ef=o.reasoning_effort||o.effort;
  var lead=o.prewalk_phase==='executing'?'executing on ':(o.prewalk_phase==='planning'?'planning on ':'selected ');
  return lead+esc(o.model)+(ef?(' ('+esc(ef)+')'):'');
}

// ── Sparklines (#persistent-history) ───────────────────────────────────────────
// A dependency-free, CSP-safe inline-SVG trend renderer. Given an array of
// numbers it returns an <svg> polyline string sized w x h in the given colour.
// No external library, no canvas, no animation (static by nature — nothing to
// gate behind prefers-reduced-motion). Degrades gracefully: an empty or single-
// point array renders a flat baseline rather than a NaN path, so a brand-new hive
// with no history yet shows a calm flat line instead of a broken chart.
var SPARK_W=64;   // default sparkline width in px
var SPARK_H=18;   // default sparkline height in px
var SPARK_PAD=2;  // top/bottom padding so the stroke is not clipped at extremes
function sparkline(values,w,h,color){
  values=values||[];
  w=w||SPARK_W;h=h||SPARK_H;color=color||'#8b949e';
  var innerH=h-SPARK_PAD*2;
  if(innerH<1)innerH=1;
  var pts=[];
  // Flat baseline for empty / single-point series: a centred horizontal line.
  if(values.length<2){
    var y=SPARK_PAD+innerH/2;
    pts=[[0,y],[w,y]];
  }else{
    var min=values[0],max=values[0],i;
    for(i=1;i<values.length;i++){if(values[i]<min)min=values[i];if(values[i]>max)max=values[i];}
    var range=max-min;
    var stepX=w/(values.length-1);
    for(i=0;i<values.length;i++){
      var x=i*stepX;
      // Invert Y (SVG origin is top-left) and flatten a zero-range series to the
      // vertical centre so a constant value reads as a steady line, not a spike.
      var norm=range>0?(values[i]-min)/range:0.5;
      var yy=SPARK_PAD+(1-norm)*innerH;
      pts.push([x,yy]);
    }
  }
  var d='';
  for(var j=0;j<pts.length;j++){
    d+=(j===0?'M':'L')+pts[j][0].toFixed(1)+' '+pts[j][1].toFixed(1);
  }
  return '<span class="spark" aria-hidden="true"><svg width="'+w+'" height="'+h+'" viewBox="0 0 '+w+' '+h+'" preserveAspectRatio="none">'+
    '<path d="'+d+'" fill="none" stroke="'+color+'" stroke-width="1.5" stroke-linejoin="round" stroke-linecap="round"/>'+
    '</svg></span>';
}
// setSpark injects a sparkline into the element with the given id, if present.
function setSpark(id,values,w,h,color){
  var el=document.getElementById(id);
  if(el)el.innerHTML=sparkline(values,w,h,color);
}
// ccMetrics caches the last /api/contribute/metrics payload so the leaderboard
// render (which runs independently of opsPoll) can read per-user history without
// its own fetch. Null until the first successful poll.
var ccMetrics=null;
// ccMetricsPoll fetches the persistent hourly series and paints the four Ops-tab
// sparklines. Called from opsPoll() on its existing cadence — hourly data does
// not need a fast dedicated timer, so every opsPoll tick is more than enough.
function ccMetricsPoll(){
  return fetch('/api/contribute/metrics').then(function(r){return r.json();}).then(function(d){
    ccMetrics=d||{};
    // (a) Ready-work queue header → queue-depth trend.
    setSpark('spark-queue',ccMetrics.queue_depth,SPARK_W,SPARK_H,'#388bfd');
    // (b) Tasks-completed / hour throughput.
    setSpark('spark-throughput',ccMetrics.tasks_done,SPARK_W,SPARK_H,getComputedStyle(document.documentElement).getPropertyValue('--status-ok').trim()||'currentColor');
    // (c) Connected-clanker fleet-size trend.
    setSpark('spark-fleet',ccMetrics.fleet_size,SPARK_W,SPARK_H,getComputedStyle(document.documentElement).getPropertyValue('--status-warn').trim()||'currentColor');
    // (d) Your own per-hour completions — the daily-quota trend and the matching
    // trend on the "Your contribution" card. Both read the SAME series, which is
    // now zero-filled onto the shared 168-bucket timeline (#6543), so it lines up
    // with the three sparklines above instead of stretching a handful of active
    // hours across a strip labelled "last 7 days".
    ccRenderMineSpark();
    // If the user sorted Rankings by the sparkline column, a metrics refresh can
    // change the row order; re-render from cached standings before painting lines.
    if(opsSortRead('leaderboard').col==='trend'&&lbLastData){try{renderLeaderboard(lbLastData.contribs);return;}catch(e){console.error('leaderboard trend sort refresh failed',e);}}
    // Leaderboard hive-wide trend + per-row sparklines, if the tab is rendered.
    ccRenderLeaderboardSparklines();
  }).catch(function(e){console.error('metrics poll failed',e);});
}
// ccRenderLeaderboardSparklines paints the hive-wide total-tasks trend strip and
// each per-contributor row sparkline from the cached metrics. Safe to call any
// time — it no-ops when the leaderboard is not on screen or metrics are absent.
function ccRenderLeaderboardSparklines(){
  if(!ccMetrics)return;
  var trend=document.getElementById('spark-lb-trend');
  if(trend)trend.innerHTML=sparkline(ccMetrics.tasks_done,120,20,getComputedStyle(document.documentElement).getPropertyValue('--status-ok').trim()||'currentColor');
  var pud=ccMetrics.per_user_done||{};
  var rows=document.querySelectorAll('.lb-spark[data-user]');
  for(var i=0;i<rows.length;i++){
    var u=rows[i].getAttribute('data-user');
    var series=(u&&pud[u])?pud[u]:[];
    rows[i].innerHTML=sparkline(series,60,16,'#8b949e');
  }
}

// ── Clickable GitHub issue/PR references (#2616) ────────────────────────────────
// The Operations tab shows plenty of "repo#number" references (ready-work queue,
// my-work, opportunistic-work, dev-log) but until now they were plain monospace
// text — Jorge's ask is to make them real, obvious links to GitHub so this page
// can actually be used to manage work, not just read about it.
//
// ccIssueURL prefers the item's own "url" field (the backend's canonical
// issue/PR link — ReadyQueueItem/OpportunisticItem both carry it) and only
// constructs a fallback when it's absent. GitHub's /issues/<n> route redirects
// to /pull/<n> automatically when the number is actually a PR, so the
// constructed fallback works for both without knowing which one it is.
function ccIssueURL(item){
  if(item&&item.url)return item.url;
  if(item&&item.repo&&item.number)return 'https://github.com/'+item.repo+'/issues/'+item.number;
  return '';
}
// ccIssueLinkHTML renders the repo#number reference as an <a> with an obvious
// "go to GitHub" affordance: link-blue text, an external-link glyph, and a
// title tooltip. stopPropagation on click/mousedown keeps the click from ever
// reaching a row's drag/select handlers (queue drag-reorder in particular) —
// opening the issue must never start a drag. Opens in a new tab; rel carries
// noopener+noreferrer since target=_blank hands the new tab a window.opener
// handle otherwise. Returns a plain esc'd span (no link) when no URL can be
// produced, so a malformed item never renders a dead/empty link.
function ccIssueLinkHTML(item,label,extraClass){
  var url=ccIssueURL(item);
  if(!url)return '<span class="'+(extraClass||'')+'">'+esc(label)+'</span>';
  return '<a class="cc-issue-link '+(extraClass||'')+'" href="'+esc(url)+'" target="_blank" rel="noopener noreferrer" '+
    'title="Open on GitHub" data-stop-prop="1">'+
    esc(label)+
    '<svg class="cc-issue-link-ic" viewBox="0 0 16 16" width="11" height="11" aria-hidden="true" focusable="false">'+
    '<path fill="currentColor" d="M6.22 8.72a.75.75 0 0 0 1.06 1.06l5.22-5.22v1.69a.75.75 0 0 0 1.5 0v-3.5a.75.75 0 0 0-.75-.75h-3.5a.75.75 0 0 0 0 1.5h1.69L6.22 8.72Z"/>'+
    '<path fill="currentColor" d="M3.75 3A1.75 1.75 0 0 0 2 4.75v7.5c0 .966.784 1.75 1.75 1.75h7.5A1.75 1.75 0 0 0 13 12.25v-3.5a.75.75 0 0 0-1.5 0v3.5a.25.25 0 0 1-.25.25h-7.5a.25.25 0 0 1-.25-.25v-7.5a.25.25 0 0 1 .25-.25h3.5a.75.75 0 0 0 0-1.5h-3.5Z"/>'+
    '</svg></a>';
}
function rel(ts){if(!ts)return '';var d=new Date(ts);if(isNaN(d))return '';var s=Math.floor((Date.now()-d.getTime())/1000);if(s<60)return s+'s ago';var m=Math.floor(s/60);if(m<60)return m+'m ago';var h=Math.floor(m/60);if(h<24)return h+'h ago';return Math.floor(h/24)+'d ago';}

// ── #2534 Operator admin controls (mirror of the Governor Hub config) ──────────
// adminEnabled gates everything: it is only ever set true after /api/role reports
// owner or read-write. A read viewer never sees a control, and the server enforces
// the same boundary independently (roleEnforcement blocks non-GET on
// /api/config/governor/hub for read; requireContributorWrite blocks the
// contributor endpoints), so hiding is UX, not the security boundary.
var adminEnabled=false;
var adminHub=null;      // last-loaded Config.HubView().* snapshot (contribute_* fields)
var adminDirty=false;   // filter edits pending Save
var adminGrantableAgentRoles=[];
var adminAssignableAgentRoles=['outreach','quality','scanner'];
var privilegedAgentRoles={};
['ci-maintainer','sec-check','architect'].forEach(function(r){privilegedAgentRoles[r]=true;});

function toast(msg,ok){
  var t=document.createElement('div');
  t.textContent=msg;
  t.style.cssText='position:fixed;bottom:24px;left:50%%;transform:translateX(-50%%);z-index:1100;padding:10px 18px;border-radius:8px;font-size:.85rem;color:var(--surface-0);background:'+(ok===false?'#da3633':'#238636')+';box-shadow:0 4px 16px rgba(1,4,9,.5)';
  document.body.appendChild(t);
  setTimeout(function(){t.style.opacity='0';t.style.transition='opacity .4s';setTimeout(function(){t.remove();},400);},2600);
}

// Themed confirm — dashboard house rule: no browser-native dialogs.
var _confirmCb=null;
function adminConfirm(title,msg,okLabel,cb){
  document.getElementById('admin-confirm-title').textContent=title;
  document.getElementById('admin-confirm-msg').textContent=msg;
  var ok=document.getElementById('admin-confirm-ok');
  ok.textContent=okLabel||'Confirm';
  _confirmCb=cb;
  document.getElementById('admin-confirm-back').classList.add('show');
}
// The confirm-modal buttons (#admin-confirm-cancel / #admin-confirm-ok) are
// emitted AFTER this <script> block closes (see #admin-confirm-back near the end
// of the page), so at script-eval time getElementById returns null here. The old
// code called .addEventListener on that null directly, which THREW and ABORTED
// the rest of this inline block — which is where ADMIN_TIER_ORDER, ccActivity and
// ccActivitySeen are initialized — leaving them undefined for the whole page
// (empty Live Activity rail + Done-filter throwing every poll). Wire the buttons
// once the DOM has fully parsed (so the elements actually exist), and null-guard
// besides, so this block can never again abort mid-way.

function adminPrompt(title,msg,defaultValue,okLabel,cb){
  var back=document.getElementById('admin-prompt-back'), input=document.getElementById('admin-prompt-input');
  document.getElementById('admin-prompt-title').textContent=title;
  document.getElementById('admin-prompt-msg').textContent=msg;
  document.getElementById('admin-prompt-ok').textContent=okLabel||'OK';
  input.value=defaultValue||'';
  back.classList.add('show');
  setTimeout(function(){input.focus();input.select();},0);
  function cleanup(){back.classList.remove('show');document.removeEventListener('keydown',key,true);}
  function key(e){if(!back.classList.contains('show'))return;if(e.key==='Escape'){e.preventDefault();cleanup();}else if(e.key==='Enter'){e.preventDefault();var v=input.value.trim();cleanup();cb(v);}}
  document.addEventListener('keydown',key,true);
  document.getElementById('admin-prompt-cancel').onclick=function(){cleanup();};
  document.getElementById('admin-prompt-ok').onclick=function(){var v=input.value.trim();cleanup();cb(v);};
  back.onclick=function(e){if(e.target===back)cleanup();};
}

function _wireConfirmModal(){
  var cancel=document.getElementById('admin-confirm-cancel');
  if(cancel)cancel.addEventListener('click',function(){var b=document.getElementById('admin-confirm-back');if(b)b.classList.remove('show');_confirmCb=null;});
  var ok=document.getElementById('admin-confirm-ok');
  if(ok)ok.addEventListener('click',function(){var cb=_confirmCb;var b=document.getElementById('admin-confirm-back');if(b)b.classList.remove('show');_confirmCb=null;if(cb)cb();});
}
if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',_wireConfirmModal);else _wireConfirmModal();

// _wireCooldownInfo toggles the cooldown explainer popover (#2649 companion). The
// ⓘ button flips the popover's [hidden] + aria-expanded; a click anywhere else or
// Escape closes it. Null-guarded so a missing element never throws (matching the
// confirm-modal wiring above).
function _wireCooldownInfo(){
  var btn=document.getElementById('cooldown-info-btn');
  var pop=document.getElementById('cooldown-info-pop');
  if(!btn||!pop)return;
  function place(){if(!pop.hidden)ccPlaceFixedPopover(btn,pop,{fallbackWidth:300,boundary:btn.closest('.ops-card')});}
  function close(){pop.hidden=true;btn.setAttribute('aria-expanded','false');}
  btn.addEventListener('click',function(e){
    e.stopPropagation();
    var open=pop.hidden;
    if(open){pop.hidden=false;btn.setAttribute('aria-expanded','true');place();}
    else close();
  });
  pop.addEventListener('click',function(e){e.stopPropagation();});
  window.addEventListener('resize',place);
  window.addEventListener('scroll',place,true);
  document.addEventListener('click',function(e){if(!pop.hidden&&e.target!==btn&&!pop.contains(e.target))close();});
  document.addEventListener('keydown',function(e){if(e.key==='Escape')close();});
}
if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',_wireCooldownInfo);else _wireCooldownInfo();

// _wireAffinityInfo toggles the label-interests explainer popover (#2637), mirroring
// _wireCooldownInfo exactly: the ⓘ button flips [hidden] + aria-expanded; a click
// elsewhere or Escape closes it. Null-guarded so a missing element never throws.
function _wireAffinityInfo(){
  var btn=document.getElementById('affinity-info-btn');
  var pop=document.getElementById('affinity-info-pop');
  if(!btn||!pop)return;
  function place(){if(!pop.hidden)ccPlaceFixedPopover(btn,pop,{fallbackWidth:300,boundary:btn.closest('.ops-card')});}
  function close(){pop.hidden=true;btn.setAttribute('aria-expanded','false');}
  btn.addEventListener('click',function(e){
    e.stopPropagation();
    var open=pop.hidden;
    if(open){pop.hidden=false;btn.setAttribute('aria-expanded','true');place();}
    else close();
  });
  pop.addEventListener('click',function(e){e.stopPropagation();});
  window.addEventListener('resize',place);
  window.addEventListener('scroll',place,true);
  document.addEventListener('click',function(e){if(!pop.hidden&&e.target!==btn&&!pop.contains(e.target))close();});
  document.addEventListener('keydown',function(e){if(e.key==='Escape')close();});
}
if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',_wireAffinityInfo);else _wireAffinityInfo();

// ccPlaceFixedPopover places an already-visible popover/menu using viewport
// coordinates so it is not clipped by card/queue overflow. It prefers below the
// trigger, flips above when needed, and clamps inside the viewport plus an optional
// boundary element (for example the visible .cc-queue-scroll panel).
function ccPlaceFixedPopover(anchor,pop,opts){
  opts=opts||{};
  var edge=opts.edge||8,gap=opts.gap||8;
  pop.style.position='fixed';
  pop.style.left='0px';
  pop.style.top='0px';
  pop.style.right='auto';
  pop.style.bottom='auto';
  var b=anchor.getBoundingClientRect();
  var vw=document.documentElement.clientWidth||window.innerWidth||0;
  var vh=document.documentElement.clientHeight||window.innerHeight||0;
  var r=pop.getBoundingClientRect();
  var w=r.width||pop.offsetWidth||opts.fallbackWidth||320;
  var h=r.height||pop.offsetHeight||opts.fallbackHeight||0;
  var minTop=edge,maxBottom=vh-edge;
  if(opts.boundary&&opts.boundary.getBoundingClientRect){
    var cb=opts.boundary.getBoundingClientRect();
    minTop=Math.max(minTop,cb.top+edge);
    maxBottom=Math.min(maxBottom,cb.bottom-edge);
  }
  if(maxBottom<=minTop){minTop=edge;maxBottom=vh-edge;}
  var rawLeft=(opts.align==='right')?(b.right-w):b.left;
  var maxLeft=Math.max(edge,vw-w-edge);
  var left=Math.min(Math.max(rawLeft,edge),maxLeft);
  var below=maxBottom-b.bottom-gap;
  var above=b.top-gap-minTop;
  var top=(below>=h||below>=above)?(b.bottom+gap):(b.top-gap-h);
  var maxTop=Math.max(minTop,maxBottom-h);
  top=Math.min(Math.max(top,minTop),maxTop);
  pop.style.left=left+'px';
  pop.style.top=top+'px';
}

// _wireCustomCSSInfo toggles the compact custom-stylesheet help next to the
// Leaderboard/Profile style picker. The element is rendered with the Me card, so
// renderMeCard() calls this after replacing that fragment.
function _wireCustomCSSInfo(){
  var btn=document.getElementById('custom-css-info-btn');
  var pop=document.getElementById('custom-css-info-pop');
  if(!btn||!pop||btn.getAttribute('data-wired')==='1')return;
  btn.setAttribute('data-wired','1');
  function place(){
    if(pop.hidden)return;
    ccPlaceFixedPopover(btn,pop,{fallbackWidth:320});
  }
  function close(){pop.hidden=true;btn.setAttribute('aria-expanded','false');}
  btn.addEventListener('click',function(e){
    e.stopPropagation();
    var open=pop.hidden;
    if(open){pop.hidden=false;btn.setAttribute('aria-expanded','true');place();}
    else close();
  });
  pop.addEventListener('click',function(e){e.stopPropagation();});
  window.addEventListener('resize',place);
  window.addEventListener('scroll',place,true);
  document.addEventListener('click',function(){if(!pop.hidden)close();});
  document.addEventListener('keydown',function(e){if(e.key==='Escape')close();});
}

// ccRenderCooldownCount surfaces the current cooldown tally next to the Management
// tab's Task cooldown control (#2649): "M issues currently cooling down". It reads
// the ccCooldownCount stashed by opsPoll and writes into #admin-cooldown-count.
// Hidden entirely when 0 so the control stays clean.
function ccRenderCooldownCount(){
  var el=document.getElementById('admin-cooldown-count');
  if(!el)return;
  if(ccCooldownCount>0){
    el.textContent=ccCooldownCount+(ccCooldownCount===1?' issue currently cooling down':' issues currently cooling down');
    el.style.display='';
  }else{
    el.textContent='';
    el.style.display='none';
  }
}

// Persist a subset of Config.HubView().* through the SAME endpoint the Governor Hub
// dialog uses. Only the passed keys are sent; the handler ignores omitted fields.
function adminDateTimeLocalToRFC3339(v){if(!v)return '';var d=new Date(v);return isNaN(d.getTime())?'':d.toISOString();}
function adminRFC3339ToDateTimeLocal(v){if(!v)return '';var d=new Date(v);if(isNaN(d.getTime()))return '';var pad=function(n){return String(n).padStart(2,'0');};return d.getFullYear()+'-'+pad(d.getMonth()+1)+'-'+pad(d.getDate())+'T'+pad(d.getHours())+':'+pad(d.getMinutes());}
function renderAdminAnnouncement(){
  var ann=(adminHub&&adminHub.contribute_announcement)||{};
  var txt=document.getElementById('admin-announcement-text');if(txt)txt.value=ann.text||'';
  var lvl=document.getElementById('admin-announcement-level');if(lvl)lvl.value=(ann.level==='warning')?'warning':'info';
  var exp=document.getElementById('admin-announcement-expires');if(exp)exp.value=adminRFC3339ToDateTimeLocal(ann.expires_at||'');
}
async function adminSaveAnnouncement(){
  var txt=document.getElementById('admin-announcement-text'),lvl=document.getElementById('admin-announcement-level'),exp=document.getElementById('admin-announcement-expires');
  var ann={text:(txt&&txt.value)||'',level:(lvl&&lvl.value)||'info',expires_at:adminDateTimeLocalToRFC3339((exp&&exp.value)||'')};
  var ok=false;
  try{var res=await fetch('/api/contribute/announcement',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(ann)});
    if(!res.ok){var msg='Save failed ('+res.status+')';try{var d=await res.json();if(d&&d.error)msg=d.error;}catch(e){}toast(msg,false);return;}
    ok=true;toast(ann.text?'Announcement saved':'Announcement cleared',true);
  }catch(e){toast('Save failed: '+(e&&e.message||'network error'),false);return;}
  if(ok){adminHub.contribute_announcement=ann;ccLoadAnnouncement();}
}
function formatHelpLinksForAdmin(links){return (links||[]).map(function(l){return (l.label||'')+' | '+(l.url||'');}).join('\n');}
function parseAdminHelpLinks(v){return (v||'').split(/\r?\n/).map(function(line){line=line.trim();if(!line)return null;var i=line.indexOf('|');if(i<0)return {label:line,url:''};return {label:line.slice(0,i).trim(),url:line.slice(i+1).trim()};}).filter(Boolean);}
function renderAdminHelpLinks(){
  var txt=document.getElementById('admin-help-links-text');if(txt)txt.value=formatHelpLinksForAdmin((adminHub&&adminHub.contribute_help_links)||ccHelpLinks||[]);
}
async function adminSaveHelpLinks(){
  var txt=document.getElementById('admin-help-links-text');
  var links=parseAdminHelpLinks((txt&&txt.value)||'');
  try{var res=await fetch('/api/contribute/help-links',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({help_links:links})});
    if(!res.ok){var msg='Save failed ('+res.status+')';try{var d=await res.json();if(d&&d.error)msg=d.error;}catch(e){}toast(msg,false);return false;}
    var data=await res.json();adminHub.contribute_help_links=(data&&data.help_links)||links;ccSetHelpLinks(adminHub.contribute_help_links);renderAdminHelpLinks();toast('Help links saved',true);return true;
  }catch(e){toast('Save failed: '+(e&&e.message||'network error'),false);return false;}
}
async function adminSaveHub(patch,okMsg){
  try{
    var res=await fetch('/api/config/governor/hub',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(patch)});
    if(!res.ok){
      var msg='Save failed ('+res.status+')';
      try{var d=await res.json();if(d&&d.error)msg=d.error;}catch(e){}
      toast(msg,false);return false;
    }
    toast(okMsg||'Saved',true);
    return true;
  }catch(e){toast('Save failed: '+(e&&e.message||'network error'),false);return false;}
}

// renderAdminFilter renders one admission filter (Titles / Authors / Labels). The
// CANONICAL list field is contribute_deny_<kind> — despite the "deny" in the name it
// holds the filter's list in BOTH modes (the mode decides allow vs deny; see
// config.go: the *DenyTitles/*DenyAuthors/*DenyLabels fields hold the LIST regardless
// of mode, and the backend filter — LabelsFilterPasses/FilterPasses — reads ONLY that
// field). So we bind to contribute_deny_<kind> in every mode. Hardcoding a mismatch —
// an Allow-mode filter whose tags land in a field the backend never reads — was the
// empty-queue bug: allow-mode ran against an empty effective list and admitted
// NOTHING. kind is the plural noun ("titles"/"authors"/"labels").
function adminFilterListKey(kind){return 'contribute_deny_'+kind;}
function renderAdminFilter(fieldId,label,noun,modeKey,kind){
  var el=document.getElementById(fieldId);
  if(!el||!adminHub)return;
  var mode=(adminHub[modeKey]==='allow')?'allow':'deny';
  // Bind to the CANONICAL list field the backend actually reads, in every mode.
  var listKey=adminFilterListKey(kind);
  var list=adminHub[listKey]||[];
  var chips=list.map(function(v){
    return '<span class="admin-chip">'+esc(v)+'<span class="x" data-list="'+listKey+'" data-val="'+esc(v)+'">&times;</span></span>';
  }).join('');
  el.innerHTML='<label>'+esc(label)+' filter</label>'+
    '<div class="admin-modeseg" data-mode-key="'+modeKey+'">'+
      '<button type="button" data-mode="deny"'+(mode==='deny'?' class="on"':'')+'>Deny</button>'+
      '<button type="button" data-mode="allow"'+(mode==='allow'?' class="on"':'')+'>Allow</button>'+
    '</div>'+
    '<div class="admin-chips">'+(chips||'<span class="admin-toggle-sub">none</span>')+'</div>'+
    '<div class="admin-addrow"><input type="text" data-add-list="'+listKey+'" placeholder="add '+esc(noun)+'&hellip;"><button class="hv-btn btn-primary" type="button" data-add-list-btn="'+listKey+'">Add</button></div>';
}

function renderAdminModels(){
  var el=document.getElementById('admin-allow-models');
  if(!el||!adminHub)return;
  var list=adminHub.contribute_allow_models||[];
  el.innerHTML=list.length?list.map(function(v){
    return '<span class="admin-chip">'+esc(v)+'<span class="x" data-list="contribute_allow_models" data-val="'+esc(v)+'">&times;</span></span>';
  }).join(''):'<span class="admin-toggle-sub">all models accepted</span>';
}

function adminRepoShortName(repoFull){return String(repoFull||'').split('/').pop();}
function adminRepoWildcardMatch(text,pattern){
  text=String(text||'').toLowerCase();pattern=String(pattern||'').toLowerCase();
  if(pattern==='*')return true;
  if(pattern.indexOf('*')<0)return text.indexOf(pattern)>=0;
  var parts=pattern.split('*'),idx=0;
  for(var i=0;i<parts.length;i++){var part=parts[i];if(!part)continue;var found=text.indexOf(part,idx);if(found<0)return false;idx=found+part.length;}
  if(pattern.charAt(0)!=='*'&&text.indexOf(parts[0])!==0)return false;
  var last=parts[parts.length-1];
  if(pattern.charAt(pattern.length-1)!=='*'&&last&&text.slice(-last.length)!==last)return false;
  return true;
}
function adminRepoIsRegexEntry(entry){
  entry=String(entry||'').trim();
  return entry.length>1&&entry.charAt(0)==='/'&&entry.charAt(entry.length-1)==='/';
}
// Mirrors config.RepoMatchesAny: a plain entry must equal the full or bare
// name (case-insensitive); * globs and /regex/ entries match either form.
function adminRepoDisabledEntryMatches(repoFull,entry){
  var full=String(repoFull||''),short=adminRepoShortName(full);
  entry=String(entry||'').trim();
  if(!entry)return false;
  if(adminRepoIsRegexEntry(entry)){
    var re;try{re=new RegExp(entry.slice(1,-1),'i');}catch(e){return false;}
    return re.test(full)||re.test(short);
  }
  if(entry.indexOf('*')>=0)return adminRepoWildcardMatch(full,entry)||adminRepoWildcardMatch(short,entry);
  entry=entry.toLowerCase();
  return full.toLowerCase()===entry||short.toLowerCase()===entry;
}
function adminRepoMatchingDisabledEntries(repoFull,disabled){
  return (disabled||[]).filter(function(entry){return adminRepoDisabledEntryMatches(repoFull,entry);});
}
function adminRepoFilters(){if(!adminHub.contribute_repo_filters)adminHub.contribute_repo_filters={};return adminHub.contribute_repo_filters;}
function adminRepoFilter(repo){var filters=adminRepoFilters();if(!filters[repo])filters[repo]={};return filters[repo];}
function adminRepoFilterExisting(repo){return (adminHub.contribute_repo_filters&&adminHub.contribute_repo_filters[repo])||{};}
function adminRepoFilterListKey(kind){return 'deny_'+kind;}
function adminRepoHasFilter(f){return !!(f&&(((f.deny_titles||[]).length)||((f.deny_authors||[]).length)||((f.deny_labels||[]).length)));}
function adminCleanRepoFilters(filters){
  var out={};
  Object.keys(filters||{}).forEach(function(repo){var f=filters[repo]||{};if(adminRepoHasFilter(f))out[repo]=f;});
  return out;
}
function renderAdminRepoFilter(repo){
  var f=adminRepoFilterExisting(repo);
  function block(label,noun,modeKey,kind){
    var mode=(f[modeKey]==='allow')?'allow':'deny',listKey=adminRepoFilterListKey(kind),list=f[listKey]||[];
    var chips=list.map(function(v){return '<span class="admin-chip">'+esc(v)+'<span class="x" data-repo-filter-list="'+listKey+'" data-repo="'+esc(repo)+'" data-val="'+esc(v)+'">&times;</span></span>';}).join('');
    return '<div class="admin-field admin-repo-filter-field"><label>'+esc(label)+' filter</label>'+
      '<div class="admin-modeseg" data-repo="'+esc(repo)+'" data-repo-mode-key="'+modeKey+'">'+
      '<button type="button" data-mode="deny"'+(mode==='deny'?' class="on"':'')+'>Deny</button>'+
      '<button type="button" data-mode="allow"'+(mode==='allow'?' class="on"':'')+'>Allow</button></div>'+
      '<div class="admin-chips">'+(chips||'<span class="admin-toggle-sub">none</span>')+'</div>'+
      '<div class="admin-addrow"><input type="text" data-repo-filter-add="'+listKey+'" data-repo="'+esc(repo)+'" placeholder="add '+esc(noun)+'&hellip;"><button class="hv-btn btn-primary" type="button" data-repo-filter-add-btn="'+listKey+'" data-repo="'+esc(repo)+'">Add</button></div></div>';
  }
  return '<details class="admin-repo-filter"'+(adminRepoHasFilter(f)?' open':'')+'><summary>Filters '+(adminRepoHasFilter(f)?'<span class="pill pill-warn">override</span>':'<span class="admin-toggle-sub">inherit hive-wide</span>')+'</summary>'+
    '<p class="admin-toggle-sub">Applied after hive-wide filters; allow mode narrows only this repo and deny mode extends the hive-wide deny lists.</p>'+
    block('Titles','title','titles_mode','titles')+block('Authors','author','authors_mode','authors')+block('Labels','label','labels_mode','labels')+'</details>';
}

// ── Repos-for-Contribute enable toggles (Governor Hub mirror) ──────────────────
// A repo is ENABLED unless it appears in disabled_repos. The toggle edits the
// disabled_repos list (the field the backend + Governor Hub both use). available_
// repos comes from the config GET (the live repo set). Owner/RW only (gated by the
// enclosing admin controls); persists via the same PUT as the other filters.
// NOTE: ADMIN_TIER_ORDER is declared+initialized at the top of this IIFE (init-order
// hoist) so renderAdminTierLimits() can never see it undefined.
function renderAdminRepos(){
  var el=document.getElementById('admin-repos');
  if(!el||!adminHub)return;
  var repos=adminHub.available_repos||[];
  var disabled=adminHub.disabled_repos||[];
  if(!repos.length){el.innerHTML='<span class="admin-toggle-sub">No repos known yet — they appear once the hive syncs its backlog.</span>';return;}
  el.innerHTML='<div class="admin-repos">'+repos.map(function(r){
    var off=adminRepoMatchingDisabledEntries(r,disabled).length>0;
    return '<div class="admin-repo"><span class="admin-switch'+(off?'':' on')+'" data-repo="'+esc(r)+'"></span><span class="admin-repo__name">'+esc(r)+'</span>'+renderAdminRepoFilter(r)+'</div>';
  }).join('')+'</div>';
}
// ── Tier access & rate limits (Governor Hub mirror) ────────────────────────────
// Per-tier enable toggle + max_per_hour / max_per_day / max_concurrent. Enable maps
// to disabled_tiers (a tier is enabled unless listed there); the numerics map to
// tier_limits[tier]. Both persist via the same PUT.
function renderAdminTierLimits(){
  var el=document.getElementById('admin-tiers');
  if(!el||!adminHub)return;
  var limits=adminHub.tier_limits||{};
  var disabled=adminHub.disabled_tiers||[];
  var tierRows=ADMIN_TIER_ORDER.map(function(t){var lim=limits[t]||{};return{tier:t,max_per_hour:lim.max_per_hour||0,max_per_day:lim.max_per_day||0,max_concurrent:lim.max_concurrent||0};});
  var sortable=opsSortableTable('admin-tier-limits',{rows:tierRows,columns:[
    {key:'tier',type:'text',value:function(r){return r.tier;}},
    {key:'max_per_hour',type:'number',value:function(r){return r.max_per_hour;}},
    {key:'max_per_day',type:'number',value:function(r){return r.max_per_day;}},
    {key:'max_concurrent',type:'number',value:function(r){return r.max_concurrent;}}
  ]});
  var head='<div class="admin-tier admin-tier--head" role="row"><span class="admin-tier__col" style="text-align:left" aria-sort="'+sortable.ariaSort('tier')+'">'+sortable.header('tier','Tier')+'</span><span class="admin-tier__col" aria-sort="'+sortable.ariaSort('max_per_hour')+'">'+sortable.header('max_per_hour','Per hr')+'</span><span class="admin-tier__col" aria-sort="'+sortable.ariaSort('max_per_day')+'">'+sortable.header('max_per_day','Per day')+'</span><span class="admin-tier__col" aria-sort="'+sortable.ariaSort('max_concurrent')+'">'+sortable.header('max_concurrent','Concurr.')+'</span></div>';
  el.innerHTML=head+sortable.rows.map(function(row){var t=row.tier;
    var lim=limits[t]||{};
    var off=disabled.indexOf(t)>=0;
    var h=(lim.max_per_hour||0),d=(lim.max_per_day||0),c=(lim.max_concurrent||0);
    var dis=off?' disabled':'';
    return '<div class="admin-tier">'+
      '<div class="admin-tier__head"><span class="admin-switch'+(off?'':' on')+'" data-tier="'+esc(t)+'"></span><span class="admin-tier__name">'+esc(t)+'</span></div>'+
      '<input type="number" min="0" value="'+h+'" data-tier-field="max_per_hour" data-tier="'+esc(t)+'"'+dis+' aria-label="'+esc(t)+' max per hour">'+
      '<input type="number" min="0" value="'+d+'" data-tier-field="max_per_day" data-tier="'+esc(t)+'"'+dis+' aria-label="'+esc(t)+' max per day">'+
      '<input type="number" min="0" value="'+c+'" data-tier-field="max_concurrent" data-tier="'+esc(t)+'"'+dis+' aria-label="'+esc(t)+' max concurrent">'+
    '</div>';
  }).join('');
}

// renderQueueSuspendControl paints the Ready-work queue's play/pause button +
// status pill from the SAME contribute_suspended value the Management "Suspend
// contributions" switch reads (adminHub.contribute_suspended when available, or
// the read-only policy snapshot as a fallback for a viewer with no adminHub).
// There is no separate queue-local state — this is a pure render of one shared
// value, called from every place that value can change (renderAdminControls
// after a toggle/hub load, and renderPolicy on every opsPoll tick so a change
// made on the OTHER surface — or by another operator — shows up here too).
function renderQueueSuspendControl(suspended){
  var pill=document.getElementById('queue-suspend-pill');
  if(pill){
    pill.style.display='';
    pill.className='pill '+(suspended?'pill-blocked':'pill-passed');
    pill.textContent=suspended?'paused':'active';
  }
  var btn=document.getElementById('queue-suspend-btn');
  if(!btn)return;
  if(!adminEnabled){btn.style.display='none';return;} // read viewer: status pill only, no control
  btn.style.display='';
  btn.classList.toggle('paused',!!suspended);
  btn.title=suspended?'Resume contributions':'Pause contributions';
  btn.setAttribute('aria-label',btn.title);
  var icon=document.getElementById('queue-suspend-icon');
  // SVG glyphs (not bar/triangle chars) so both stay dead-center in the circle.
  if(icon)icon.innerHTML=suspended
    ?'<svg viewBox="0 0 12 12" aria-hidden="true"><path d="M3.5 2.2v7.6a.6.6 0 0 0 .92.5l6-3.8a.6.6 0 0 0 0-1l-6-3.8a.6.6 0 0 0-.92.5Z"/></svg>' // play triangle
    :'<svg viewBox="0 0 12 12" aria-hidden="true"><rect x="2.5" y="2" width="2.4" height="8" rx="0.6"/><rect x="7.1" y="2" width="2.4" height="8" rx="0.6"/></svg>'; // pause bars
}

// setContributeSuspended is the SINGLE handler for the contribute_suspended
// toggle, shared by the Management "Suspend contributions" switch and the
// Ready-work queue play/pause button — they are the same logical control
// surfaced twice, not two independent toggles. It PUTs through the existing
// governor-hub endpoint (adminSaveHub) and, on success, updates adminHub and
// re-renders BOTH surfaces so they can never drift apart.
var contributeSuspendBusy=false;
function setContributeSuspended(next,source){
  if(contributeSuspendBusy)return;
  contributeSuspendBusy=true;
  adminSaveHub({contribute_suspended:next},next?'Contributions paused':'Contributions resumed').then(function(ok){
    contributeSuspendBusy=false;
    if(!ok)return;
    if(adminHub)adminHub.contribute_suspended=next;
    renderAdminControls();
    renderQueueSuspendControl(next);
  });
}

onEl('queue-suspend-btn','click',function(){
  if(!adminEnabled)return;
  var next=!(adminHub&&adminHub.contribute_suspended);
  setContributeSuspended(next,'queue');
});

function renderAdminControls(){
  if(!adminEnabled||!adminHub)return;
  // Immediate toggles.
  document.getElementById('admin-suspend-switch').classList.toggle('on',!!adminHub.contribute_suspended);
  document.getElementById('admin-suspend-switch').classList.toggle('danger',!!adminHub.contribute_suspended);
  document.getElementById('admin-wall-switch').classList.toggle('on',!!adminHub.contribute_wall_enabled);
  document.getElementById('admin-skip-switch').classList.toggle('on',!!adminHub.contribute_skip_assigned_to_others);
  document.getElementById('admin-reject-switch').classList.toggle('on',!!adminHub.contribute_reject_unknown_models);
  // Task cooldown: the GET resolves contribute_cooldown_enabled to a concrete
  // bool (unset -> true), and contribute_cooldown_hours to the EFFECTIVE period
  // (168 default surfaces when unset), so we render both directly. The period
  // input is disabled while cooldown is off.
  var cdOn=(adminHub.contribute_cooldown_enabled!==false);
  document.getElementById('admin-cooldown-switch').classList.toggle('on',cdOn);
  var cdHours=document.getElementById('admin-cooldown-hours');
  if(cdHours){
    if(document.activeElement!==cdHours)cdHours.value=adminHub.contribute_cooldown_hours||ADMIN_COOLDOWN_DEFAULT_HOURS;
    cdHours.disabled=!cdOn;
    cdHours.style.opacity=cdOn?'1':'0.5';
  }
  renderQueueSuspendControl(!!adminHub.contribute_suspended);
  // Filters (mirror Governor Hub: titles/authors/labels + modes, allow-models).
  renderAdminFilter('admin-filter-titles','Titles','title','contribute_titles_mode','titles');
  renderAdminFilter('admin-filter-authors','Authors','author','contribute_authors_mode','authors');
  renderAdminFilter('admin-filter-labels','Labels','label','contribute_labels_mode','labels');
  var nd=document.getElementById('admin-needs-decision-label');
  if(nd&&document.activeElement!==nd)nd.value=adminHub.contribute_needs_decision_label||'';
  renderAdminModels();
  renderAdminRepos();
  renderAdminTierLimits();
  ccLoadWallFlags();
  var save=document.getElementById('admin-save-btn');
  if(save)save.disabled=!adminDirty;
}

// Immediate-apply toggle (suspend / skip): flips config and persists at once,
// like the Governor Hub toggle switches. Filters are the deferred-Save path.
function bindImmediateToggle(id){
  var sw=document.getElementById(id);
  if(!sw)return;
  sw.addEventListener('click',function(){
    var key=sw.getAttribute('data-key');
    var next=!(adminHub&&adminHub[key]);
    // contribute_suspended is the SAME control as the queue play/pause button —
    // route both through the one shared handler so there is exactly one code
    // path that PUTs this field and exactly one place that renders both surfaces.
    if(key==='contribute_suspended'){setContributeSuspended(next,'management');return;}
    var patch={};patch[key]=next;
    adminSaveHub(patch,next?'Enabled '+key.replace(/_/g,' '):'Disabled '+key.replace(/_/g,' ')).then(function(ok){
      if(ok){adminHub[key]=next;renderAdminControls();}
    });
  });
}

// bindCooldownHoursInput persists the Task Cooldown PERIOD immediately on change
// (like the immediate toggles, not the deferred filter Save), through the same
// governor-hub PUT. The value is clamped client-side to [min,max]; the server
// clamps again. On success adminHub is updated and both surfaces re-rendered so
// the Governor Hub tab picks up the new value on its next poll.
var cooldownHoursBusy=false;
function bindCooldownHoursInput(){
  var inp=document.getElementById('admin-cooldown-hours');
  if(!inp)return;
  inp.addEventListener('change',function(){
    if(cooldownHoursBusy||!adminHub)return;
    var v=parseInt(inp.value,10);
    if(isNaN(v)||v<ADMIN_COOLDOWN_MIN_HOURS)v=ADMIN_COOLDOWN_MIN_HOURS;
    if(v>ADMIN_COOLDOWN_MAX_HOURS)v=ADMIN_COOLDOWN_MAX_HOURS;
    inp.value=v;
    cooldownHoursBusy=true;
    adminSaveHub({contribute_cooldown_hours:v},'Cooldown period set to '+v+'h').then(function(ok){
      cooldownHoursBusy=false;
      if(ok){adminHub.contribute_cooldown_hours=v;renderAdminControls();}
    });
  });
}

// Delegated handlers for the filter editors (mode switch, add, remove) — mark
// dirty so nothing is sent until the operator clicks Save.
onEl('ops-admin','click',function(e){
  var t=e.target;
  var seg=t.closest?t.closest('.admin-modeseg button'):null;
  if(seg){
    var parent=seg.parentNode,mk=parent.getAttribute('data-mode-key'),repoMode=parent.getAttribute('data-repo-mode-key');
    if(repoMode){adminRepoFilter(parent.getAttribute('data-repo'))[repoMode]=seg.getAttribute('data-mode');}
    else{adminHub[mk]=seg.getAttribute('data-mode');}
    adminDirty=true;renderAdminControls();return;
  }
  if(t.classList&&t.classList.contains('x')&&t.getAttribute('data-repo-filter-list')){
    var repo=t.getAttribute('data-repo'),rlk=t.getAttribute('data-repo-filter-list'),rval=t.getAttribute('data-val'),rf=adminRepoFilter(repo);
    rf[rlk]=(rf[rlk]||[]).filter(function(v){return v!==rval;});
    adminDirty=true;renderAdminControls();return;
  }
  if(t.classList&&t.classList.contains('x')&&t.getAttribute('data-list')){
    var lk=t.getAttribute('data-list'),val=t.getAttribute('data-val');
    adminHub[lk]=(adminHub[lk]||[]).filter(function(v){return v!==val;});
    adminDirty=true;renderAdminControls();return;
  }
  if(t.getAttribute&&t.getAttribute('data-repo-filter-add-btn')){
    var repo2=t.getAttribute('data-repo'),rlk2=t.getAttribute('data-repo-filter-add-btn');
    var rinp=document.querySelector('[data-repo-filter-add="'+rlk2+'"][data-repo="'+repo2+'"]');
    if(rinp&&rinp.value.trim()){var rf2=adminRepoFilter(repo2);rf2[rlk2]=(rf2[rlk2]||[]).concat([rinp.value.trim()]);rinp.value='';adminDirty=true;renderAdminControls();}
    return;
  }
  if(t.getAttribute&&t.getAttribute('data-add-list-btn')){
    var lk2=t.getAttribute('data-add-list-btn');
    var inp=document.querySelector('[data-add-list="'+lk2+'"]');
    if(inp&&inp.value.trim()){adminHub[lk2]=(adminHub[lk2]||[]).concat([inp.value.trim()]);inp.value='';adminDirty=true;renderAdminControls();}
    return;
  }
  // Repo enable toggle: flip membership in disabled_repos (enabled == NOT listed).
  if(t.getAttribute&&t.getAttribute('data-repo')!==null&&t.classList&&t.classList.contains('admin-switch')){
    var repo=t.getAttribute('data-repo');
    var dr=(adminHub.disabled_repos||[]).slice();
    var matches=adminRepoMatchingDisabledEntries(repo,dr);
    if(matches.length){
      var wild=matches.filter(function(r){return String(r||'').indexOf('*')>=0||adminRepoIsRegexEntry(r);});
      if(wild.length){toast('This repo is disabled by wildcard or regex disabled_repos entry: '+wild.join(', '),false);renderAdminControls();return;}
      dr=dr.filter(function(r){return !adminRepoDisabledEntryMatches(repo,r);});
    }else{
      dr.push(repo);
    }
    adminHub.disabled_repos=dr;adminDirty=true;renderAdminControls();return;
  }
  // Tier enable toggle: flip membership in disabled_tiers (enabled == NOT listed).
  if(t.getAttribute&&t.getAttribute('data-tier')!==null&&t.classList&&t.classList.contains('admin-switch')){
    var tier=t.getAttribute('data-tier');
    var dt=(adminHub.disabled_tiers||[]).slice();
    var ti=dt.indexOf(tier);
    if(ti>=0)dt.splice(ti,1);else dt.push(tier);
    adminHub.disabled_tiers=dt;adminDirty=true;renderAdminControls();return;
  }
});
// Tier rate-limit numeric edits: update tier_limits[tier][field] and mark dirty. A
// separate 'input' handler (numbers change on input, not click). Non-negative ints;
// blank/NaN coerces to 0 (== unlimited), matching the backend's "<=0 = unlimited".
onEl('ops-admin','input',function(e){
  var t=e.target;
  if(t&&t.id==='admin-needs-decision-label'&&adminHub){adminHub.contribute_needs_decision_label=t.value;adminDirty=true;var saveBtn=document.getElementById('admin-save-btn');if(saveBtn)saveBtn.disabled=false;return;}
  if(!t.getAttribute||t.getAttribute('data-tier-field')===null||!adminHub)return;
  var tier=t.getAttribute('data-tier'),field=t.getAttribute('data-tier-field');
  var v=parseInt(t.value,10);if(isNaN(v)||v<0)v=0;
  var tl=adminHub.tier_limits||{};if(!tl[tier])tl[tier]={};
  tl[tier][field]=v;adminHub.tier_limits=tl;adminDirty=true;
  var save=document.getElementById('admin-save-btn');if(save)save.disabled=false;
});

onEl('admin-add-model','click',function(){
  var inp=document.getElementById('admin-allow-model-input');
  if(inp&&inp.value.trim()){adminHub.contribute_allow_models=(adminHub.contribute_allow_models||[]).concat([inp.value.trim()]);inp.value='';adminDirty=true;renderAdminControls();}
});

onEl('admin-save-btn','click',function(){
  if(!adminDirty||!adminHub)return;
  // Persist the mode + the CANONICAL list field (contribute_deny_*) for each filter.
  // The mode decides allow vs deny; the list lives in the deny-named field in BOTH
  // modes (that is the only field the backend filter reads). Also clear the legacy
  // allow_labels field so a stale migration remnant can never mask the real list
  // (the empty-queue bug: an allow-mode filter with a lingering allow_labels value
  // that the backend never reads). We send it explicitly emptied.
  var patch={
    contribute_titles_mode:adminHub.contribute_titles_mode||'deny',
    contribute_authors_mode:adminHub.contribute_authors_mode||'deny',
    contribute_labels_mode:adminHub.contribute_labels_mode||'deny',
    contribute_deny_titles:adminHub.contribute_deny_titles||[],
    contribute_deny_authors:adminHub.contribute_deny_authors||[],
    contribute_deny_labels:adminHub.contribute_deny_labels||[],
    contribute_allow_labels:[],
    contribute_allow_models:adminHub.contribute_allow_models||[],
    contribute_repo_filters:adminCleanRepoFilters(adminHub.contribute_repo_filters),
    contribute_needs_decision_label:adminHub.contribute_needs_decision_label||'',
    // Governor Hub mirror sections (#2562 parity): repos-for-contribute (as the
    // disabled_repos exclusion list) + per-tier access & rate limits.
    disabled_repos:adminHub.disabled_repos||[],
    disabled_tiers:adminHub.disabled_tiers||[],
    tier_limits:adminHub.tier_limits||{}
  };
  adminSaveHub(patch,'Admission &amp; hub settings saved').then(function(ok){if(ok){adminHub.contribute_repo_filters=patch.contribute_repo_filters;adminDirty=false;renderAdminControls();}});
});

// Per-contributor actions (delegated on the clanker list). Each calls an EXISTING
// endpoint; destructive ones go through the themed confirm.
onEl('clanker-list','change',function(e){
  var sel=e.target;
  if(!adminEnabled)return;
  var controlRole=sel.getAttribute('data-role');
  if(controlRole==='agent-role-add'){
    var addRole=sel.value;
    sel.value='';
    if(addRole)updateContributorAgentRoleGrants(sel.getAttribute('data-cid'),null,addRole);
    return;
  }
  if(controlRole==='agent-role'){
    var cidRole=sel.getAttribute('data-cid'),picked=clankerRoleChoice(sel.value,sel.getAttribute('data-relay-key')),acting=picked.agent_role;
    var onWhich=' - '+sel.options[sel.selectedIndex].parentNode.label;
    fetch('/api/contributors/'+encodeURIComponent(cidRole)+'/agent-role',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(picked)})
      .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
      .then(function(x){if(x.ok){toast((acting==='none'?'Acting as general work':(acting==='unassigned'?'Relay decides its own role at its next connect':'Acting as '+acting))+onWhich,true);opsPoll();}else{toast((x.d&&x.d.error)||'Failed to set acting role',false);opsPoll();}})
      .catch(function(){toast('Failed to set acting role',false);opsPoll();});
    return;
  }
  if(controlRole!=='tier')return;
  var cid=sel.getAttribute('data-cid'),tier=sel.value;
  fetch('/api/contributors/'+encodeURIComponent(cid)+'/trust',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({tier:tier})})
    .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
    .then(function(x){if(x.ok){toast('Trust tier set to '+tier,true);opsPoll();}else{toast((x.d&&x.d.error)||'Failed to set tier',false);}})
    .catch(function(){toast('Failed to set tier',false);});
});
onEl('clanker-list','click',function(e){
  var b=e.target;
  if(!adminEnabled||b.tagName!=='BUTTON')return;
  var role=b.getAttribute('data-role');
  if(role==='agent-role-remove'){
    updateContributorAgentRoleGrants(b.getAttribute('data-cid'),b.getAttribute('data-agent-role'),null);
    return;
  }
  if(role==='message'){ccToggleMessageForm(b.getAttribute('data-cid'),b.getAttribute('data-user')||'this contributor',b);return;}
  if(role!=='revoke'&&role!=='remove'&&role!=='requeue')return;
  // #24203: these live in the card's "⋯" menu; close it once one is chosen.
  var menu=b.closest?b.closest('details.clanker-menu'):null;
  if(menu)menu.open=false;
  var cid=b.getAttribute('data-cid'),user=b.getAttribute('data-user')||'this contributor';
  if(role==='requeue'){
    // Reassign (kubestellar/hive#2568 + follow-up): take the clanker off its in-flight
    // task and immediately hand it its next-priority item, so it keeps working instead of
    // idling. The released task goes back to the ready queue for someone else. Not
    // destructive to the contributor (no revoke/remove). The released task is booked for
    // the same short cooldown as an auto-release and briefly not re-offered to THIS same
    // clanker, so it moves to different work. Uses the existing
    // POST /api/contributors/{id}/requeue endpoint (owner/read-write only), whose handler
    // now performs the release + reassignment.
    adminConfirm('Reassign '+user,'Take '+user+' off their current task and hand them their next-priority item; that task goes back to the ready queue for someone else. The released task won&rsquo;t be re-offered to '+user+' for a short window. If nothing else is available the contributor agent is simply released and idle. This uses the existing POST /api/contributors/{id}/requeue endpoint.','Reassign',function(){
      // Let the operator attach an optional reason. It is recorded in the audit +
      // activity log and pushed to the still-connected worker on task_revoke.
      adminPrompt('Reason for reassigning '+user,'Optional reason for reassigning this contributor agent','wedged: moving to different work','Continue',function(reason){
        fetch('/api/contributors/'+encodeURIComponent(cid)+'/requeue',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({reason:reason})})
          .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
          .then(function(x){
            if(x.ok){
              var msg=(x.d&&x.d.reassigned)?('Reassigned '+user+' &rarr; '+x.d.assigned_repo+'#'+x.d.assigned_number):('Reassigned '+user+' (released; no other work available, now idle)');
              toast(msg,true);opsPoll();
            }else{toast((x.d&&x.d.error)||'Reassign failed',false);}
          })
          .catch(function(){toast('Reassign failed',false);});
      });
    });
    return;
  }
  if(role==='revoke'){
    adminConfirm('Revoke '+user,'Set '+user+' to the revoked tier. Their agent stops receiving scoped tokens for new work. This uses the existing POST /api/contributors/{id}/revoke endpoint.','Revoke',function(){
      fetch('/api/contributors/'+encodeURIComponent(cid)+'/revoke',{method:'POST'})
        .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
        .then(function(x){if(x.ok){toast(user+' revoked',true);opsPoll();}else{toast((x.d&&x.d.error)||'Revoke failed',false);}})
        .catch(function(){toast('Revoke failed',false);});
    });
  }else{
    adminConfirm('Remove '+user,'Permanently delete '+user+'&rsquo;s contributor profile from this hive. This uses the existing DELETE /api/contributors/{id} endpoint and cannot be undone.','Remove',function(){
      fetch('/api/contributors/'+encodeURIComponent(cid),{method:'DELETE'})
        .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
        .then(function(x){if(x.ok){toast(user+' removed',true);opsPoll();}else{toast((x.d&&x.d.error)||'Remove failed',false);}})
        .catch(function(){toast('Remove failed',false);});
    });
  }
});

// Gate: only owner / read-write get the controls. Mirrors the main dashboard,
// which reads the viewer role from /api/role.
function adminRevokeToken(id){
  if(!adminEnabled)return;
  adminConfirm('Revoke registration '+(id?'token':'tokens'),id?'Disconnect this contributor until they log in again?':'Disconnect ALL contributors and require every contributor to log in again?','Revoke',function(){
    var path=id?'/api/contributors/'+encodeURIComponent(id)+'/token/revoke':'/api/contributors/tokens/revoke-all';
    fetch(path,{method:'POST'}).then(function(r){if(!r.ok)throw new Error('Revocation failed; refresh and retry');return r.json();})
      .then(function(){toast('Registration tokens revoked',true);adminLoadTokens();})
      .catch(function(e){toast(e.message,false);});
  });
}
function adminLoadTokens(){
  if(!adminEnabled)return;
  fetch('/api/contributors').then(function(r){if(!r.ok)throw new Error('Unable to load token ages');return r.json();}).then(function(d){
    var rows=d.contributors||[],due=rows.filter(function(p){return p.token_rotation_due&&p.active;}).length;
    document.getElementById('admin-token-status').textContent=due?('Warning: '+due+' active contributor token(s) past 80 percent of maximum age. Ask contributors to run hivectl contribute login.'):'No active tokens need rotation.';
    var list=document.getElementById('admin-token-list');list.replaceChildren();
    rows.forEach(function(p){
      var row=document.createElement('p');
      row.textContent=p.github_username+' — issued '+p.token_issued_at+'; expires '+p.token_expires_at+(p.token_rotation_due?' — rotation due':'')+' ';
      var button=document.createElement('button');button.type='button';button.className='hv-btn btn-secondary btn-sm';button.textContent='Revoke token';
      button.addEventListener('click',function(){adminRevokeToken(p.contributor_id);});row.appendChild(button);list.appendChild(row);
    });
  }).catch(function(e){document.getElementById('admin-token-status').textContent=e.message;});
}
onEl('admin-token-refresh','click',adminLoadTokens);
onEl('admin-token-revoke-all','click',function(){adminRevokeToken('');});
async function initAdmin(){
  var role='owner';
  try{var r=await fetch('/api/role');var d=await r.json();if(d&&d.role)role=d.role;}catch(e){}
  if(role!=='owner'&&role!=='read-write')return; // read viewer: controls stay hidden
  adminEnabled=true;
  adminLoadTokens();
  var badge=document.getElementById('admin-role-badge');if(badge)badge.textContent=role;
  document.getElementById('ops-admin').classList.add('enabled');
  bindImmediateToggle('admin-suspend-switch');
  bindImmediateToggle('admin-wall-switch');
  bindImmediateToggle('admin-skip-switch');
  bindImmediateToggle('admin-reject-switch');
  bindImmediateToggle('admin-cooldown-switch');
  bindCooldownHoursInput();
  try{
    // The Governor config GET is what carries the hub.contribute_* fields the
    // Governor Hub dialog edits (GET /api/config, by contrast, is a thin summary
    // without them). Reading the same source keeps this mirror in lockstep.
    var cr=await fetch('/api/config/governor');var cd=await cr.json();
    adminHub=(cd&&cd.hub)?cd.hub:{};
  }catch(e){adminHub={};}
  syncGrantableAgentRoles(null);
  renderAdminControls();
  renderAdminAnnouncement();
  var annBtn=document.getElementById('admin-announcement-save');if(annBtn&&!annBtn._wired){annBtn._wired=true;annBtn.addEventListener('click',adminSaveAnnouncement);}
  renderAdminHelpLinks();
  var helpBtn=document.getElementById('admin-help-links-save');if(helpBtn&&!helpBtn._wired){helpBtn._wired=true;helpBtn.addEventListener('click',adminSaveHelpLinks);}
  // Resume-all (#queue-hold): wire the header button once, now that we know the viewer
  // is owner/read-write. Visibility is still driven by ccRenderResumeAll (count-gated).
  var resumeAllBtn=document.getElementById('queue-resume-all-btn');
  if(resumeAllBtn&&!resumeAllBtn._wired){resumeAllBtn._wired=true;resumeAllBtn.addEventListener('click',function(e){e.stopPropagation();ccResumeAll();});}
  // The ready-work queue may have rendered before this role check resolved (SSE
  // hello / poll fires immediately on tab open). Re-render now that adminEnabled is
  // true so the grab bars appear for this owner/read-write viewer.
  if(typeof ccRenderQueue==='function')ccRenderQueue();
}

// capabilityLine renders the client-declared runtime posture (#2547 DECLARE half)
// as a compact, READ-ONLY sub-line: "declares: podman &middot; linux/arm64 &middot;
// cli 1.2.3 &middot; proto 1.1 &middot; cred:app &middot; isolation:microvm-krun". It returns '' when the client
// declared nothing (an unversioned relay), so those rows look exactly as before.
// The literal "declares:" prefix and the title tooltip keep the SELF-REPORTED
// nature visible at the point of use: this data is advisory only and is never used
// to route, gate, or trust — a client can claim anything (see kubestellar/hive#2547
// risk section). Purely display; nothing here feeds a dispatch or permission
// decision.
function capabilityLine(caps){
  if(!caps)return '';
  var parts=[];
  if(caps.container_runtime)parts.push(esc(caps.container_runtime));
  var osArch=[caps.os,caps.arch].filter(Boolean).map(esc).join('/');
  if(osArch)parts.push(osArch);
  if(caps.agent_cli_version)parts.push('cli '+esc(caps.agent_cli_version));
  if(caps.relay_protocol_version)parts.push('proto '+esc(caps.relay_protocol_version));
  if(caps.credential_type)parts.push('cred:'+esc(caps.credential_type));
  if(caps.isolation_class)parts.push('isolation:'+esc(caps.isolation_class));
  if(caps.pi_binary)parts.push('pi binary:'+esc(caps.pi_binary));
  if(caps.pi_configuration)parts.push('config:'+esc(caps.pi_configuration));
  if(caps.pi_authentication)parts.push('auth:'+esc(caps.pi_authentication));
  if(caps.pi_invocation)parts.push('invoke:'+esc(caps.pi_invocation));
  if(caps.can_update_workflows===false)parts.push('workflow scope: missing');
  if(!parts.length)return '';
  return '<div class="clanker-sub clanker-declares" title="Self-declared by the client. Advisory only — the hub records and shows it but never routes, gates, or trusts work on it.">declares: '+parts.join(' &middot; ')+'</div>';
}
// protocolLine (#2547 peer-compatibility criterion) renders the hub-vs-client
// contributor-protocol comparison the fleet snapshot derives. Until now the ops
// row showed the client's declared "proto 1.1" with NOTHING to compare it
// against, so an operator could not tell a current relay from one three minors
// behind — the issue's "the only way to learn that an old relay is talking to a
// new hub is to watch it misbehave", still true after both sides gained a version.
//
// It returns '' unless there is genuinely something to say: an exact match and an
// undeclared version (every relay predating the versioned handshake) both render
// nothing, so this adds no noise to a healthy fleet and no shaming of an old
// client that works fine. The mismatch flag is the server's own boolean, so the
// UI does not re-derive the verdict set.
//
// Advisory ONLY. A drifted or even majorly-incompatible peer is admitted and
// assigned work exactly as before — the title text says so explicitly, because a
// warning-coloured line an operator cannot act on invites them to invent a
// remedy (disabling the contributor) that the hub never asked for.
function protocolLine(p){
  if(!p||!p.mismatch)return '';
  var label={older:'older than this hub',newer:'newer than this hub',
    incompatible:'INCOMPATIBLE with this hub',malformed:'unparseable'}[p.verdict];
  if(!label)return '';
  var cls='clanker-proto'+(p.verdict==='incompatible'?' incompatible':'');
  var shown=p.peer?esc(p.peer):'(none)';
  return '<div class="'+cls+'" title="'+esc(p.detail||'')+' The hub does not gate on this — the client is served exactly as before.">'+
    'protocol: client '+shown+' &middot; hub '+esc(p.hub||'')+' &middot; '+label+'</div>';
}
var knowledgeStateProtocolVersion={{KNOWLEDGE_STATE_PROTOCOL_VERSION}};
function parseContributorProtocolVersion(v){
  v=String(v||'').trim();
  var m=/^(\d+)\.(\d+)$/.exec(v);
  return m?{major:parseInt(m[1],10),minor:parseInt(m[2],10)}:null;
}
function protocolAtLeast(v,min){
  var got=parseContributorProtocolVersion(v),want=parseContributorProtocolVersion(min);
  if(!got||!want)return false;
  return got.major>want.major||(got.major===want.major&&got.minor>=want.minor);
}
function knowledgeLine(c){
  if(c&&c.knowledge_loaded===true)return '';
  if(c&&c.knowledge_loaded===false){
    var missingTitle=c.knowledge_error?(' title="'+esc(c.knowledge_error)+'"'):'';
    return '<div class="clanker-sub"><span class="clanker-knowledge"'+missingTitle+'>no knowledge loaded</span></div>';
  }
  var peer=c&&c.protocol&&c.protocol.peer?c.protocol.peer:'';
  var supports=protocolAtLeast(peer,knowledgeStateProtocolVersion);
  if(c&&c.knowledge_loaded!=null&&c.knowledge_loaded!==undefined){
    return '<div class="clanker-sub"><span class="clanker-knowledge" title="Relay reported an unrecognized knowledge state.">knowledge: unknown</span></div>';
  }
  if(!supports){
    var cli=c&&c.capabilities&&c.capabilities.agent_cli_version?('relay cli '+c.capabilities.agent_cli_version+' '):'This relay ';
    var oldTitle=cli+'predates knowledge reporting. Update it with \u0060git pull\u0060 in the hive checkout and restart \u0060just contribute-hive\u0060. See the docs and the protocol line: this client is older than this hub.';
    return '<div class="clanker-sub"><span class="clanker-knowledge neutral" title="'+esc(oldTitle)+'">knowledge: not reported — relay too old</span></div>';
  }
  return '<div class="clanker-sub"><span class="clanker-knowledge" title="This relay supports knowledge reporting but did not send a state; this may indicate a relay or hub bug.">knowledge: not reported</span></div>';
}
// #2546: human-readable label for the machine reason a clanker is idle. Keeps the
// raw reason as a fallback so a new server-side reason still renders legibly.
function idleReasonLabel(r){
  var m={contribution_suspended:'contribution suspended',hub_not_ready:'hub not ready',
    no_matching_work:'no matching work',queue_empty:'queue empty',token_mint_failed:'token mint failed',
    tier_disabled:'tier disabled',concurrency_limit:'concurrency limit'};
  return m[r]||String(r).replace(/_/g,' ');
}
// clankerInterestsLine (#2677) renders one contributor's OWN label interests as
// a compact read-only chip line for the operator fleet view. Purely
// observability: an owner sees who prefers what, but this never offers a way
// to set/edit another contributor's interests — that stays contributor-owned
// via PUT /api/contribute/interests (see the "My label interests" editor
// above). Returns '' when the contributor has none declared, matching how
// capabilityLine() omits itself for an unversioned client.
function clankerInterestsLine(interests){
  if(!interests||!interests.length)return '';
  var chips=interests.map(function(l){return '<span class="clanker-interest-chip">'+esc(l)+'</span>';}).join('');
  return '<div class="clanker-interests" title="This contributor&rsquo;s own opt-in label interests. Read-only here &mdash; they set these themselves."><span class="clanker-interests-label">prefers:</span>'+chips+'</div>';
}
function syncGrantableAgentRoles(policy){
  var roles=(policy&&policy.agent_role_grantable_roles)||[];
  if((!roles||!roles.length)&&adminHub&&adminHub.contribute_delegatable_roles){
    roles=adminHub.contribute_delegatable_roles;
  }
  var seen={},out=[];
  (roles||[]).forEach(function(r){
    r=String(r||'').trim().toLowerCase();
    if(r&&r!=='supervisor'&&privilegedAgentRoles[r]&&!seen[r]){seen[r]=true;out.push(r);}
  });
  adminGrantableAgentRoles=out.sort();
}
function syncAssignableAgentRoles(policy){
  var roles=(policy&&policy.agent_role_assignable_roles)||[];
  if((!roles||!roles.length)&&adminHub&&adminHub.contribute_delegatable_roles){
    roles=['scanner','quality','outreach'].concat(adminHub.contribute_delegatable_roles||[]);
  }
  if(!roles||!roles.length)roles=['scanner','quality','outreach'];
  var seen={},out=[];
  (roles||[]).forEach(function(r){
    r=String(r||'').trim().toLowerCase();
    if(r&&r!=='supervisor'&&!seen[r]){seen[r]=true;out.push(r);}
  });
  adminAssignableAgentRoles=out.sort();
}
// clankerRoleChoice turns an "Acting as" option into the request body: a
// "relay:" option is for the relay on this card, any other for all relays.
function clankerRoleChoice(value,relayKey){
  var v=value||'none';
  if(v.indexOf('relay:')!==0)return {agent_role:v};
  return {agent_role:v.slice(6),relay_key:relayKey};
}
function clankerActingAsControl(c,cid){
  var current=String(c.role||'').trim().toLowerCase();
  var assigned=String(c.assigned_agent_role||'').trim().toLowerCase();
  var roles=adminAssignableAgentRoles.slice();
  if(current&&roles.indexOf(current)<0)roles.push(current);
  if(assigned&&assigned!=='none'&&roles.indexOf(assigned)<0)roles.push(assigned);
  roles.sort();
  var own=!!c.relay_role_assigned,same=c.same_name_relays|0;
  var all='<option value="unassigned"'+(!own&&!assigned?' selected':'')+'>relay decides</option>'+
    '<option value="none"'+(!own&&assigned==='none'?' selected':'')+'>none (general work)</option>'+
    roles.map(function(r){return '<option value="'+esc(r)+'"'+(!own&&r===assigned?' selected':'')+'>'+esc(r)+'</option>';}).join('');
  // A role for one relay is stored under the relay's name, so a relay without
  // a name gets only the choices for all relays.
  var one='';
  if(c.relay_key&&same>0){
    one='<optgroup label="'+(same>1?'These '+same+' relays (same name)':'This relay only')+'">'+
      [['unassigned','relay decides'],['none','none (general work)']].concat(roles.map(function(r){return [r,r];})).map(function(o){
        return '<option value="relay:'+esc(o[0])+'"'+(own&&o[0]===(assigned||'unassigned')?' selected':'')+'>'+esc(o[1])+'</option>';
      }).join('')+'</optgroup>';
  }
  var opts=one+'<optgroup label="All relays of '+esc(c.github_username||'this contributor')+'">'+all+'</optgroup>';
  var tip=c.role_mismatch||'Owner assignment takes effect on the next task request and never rewrites the current in-flight task.';
  return '<select class="hv-btn btn-secondary btn-sm admin-act" title="'+esc(tip)+'" data-cid="'+cid+'" data-relay-key="'+esc(c.relay_key||'')+'" data-role="agent-role">'+opts+'</select>'+
    '<span class="clanker-sub">'+(!own?'all relays':(same>1?'these '+same+' relays':'this relay only'))+'</span>';
}
function clankerAgentRoleGrantControl(c,cid){
  var grants=(c.agent_role_grants||[]).map(function(r){return String(r||'').trim().toLowerCase();}).filter(Boolean);
  var seen={};grants=grants.filter(function(r){if(seen[r])return false;seen[r]=true;return true;}).sort();
  var chips=grants.length?grants.map(function(r){
    return '<span class="agent-role-chip">'+esc(r)+'<button class="hv-btn btn-danger" type="button" aria-label="Remove '+esc(r)+' grant" title="Remove '+esc(r)+' grant" data-cid="'+cid+'" data-agent-role="'+esc(r)+'" data-role="agent-role-remove">&times;</button></span>';
  }).join(''):'<span class="clanker-sub">none</span>';
  var granted={};grants.forEach(function(r){granted[r]=true;});
  var addOpts=adminGrantableAgentRoles.filter(function(r){return !granted[r];}).map(function(r){return '<option value="'+esc(r)+'">'+esc(r)+'</option>';}).join('');
  var add=addOpts?('<select class="agent-role-add" title="Grant a privileged agent role" data-cid="'+cid+'" data-role="agent-role-add"><option value="">+ grant</option>'+addOpts+'</select>'):'';
  var tip='These per-contributor grants cover owner Acting as assignments of privileged roles (ci-maintainer, sec-check, architect, hive-doctor), which also require trusted+ tier. A relay that asks for a role itself (HIVE_AGENT_ROLE) is not covered by them: on a configured hub it needs the role in hub.clanker_agent_roles and a hub.clanker_agent_grants entry for its login since #26319. Scanner, quality and outreach need no per-contributor grant; supervisor is never delegatable.';
  return '<div class="agent-role-grants"><span class="agent-role-grants__label">Agent roles</span><span class="info-affordance"><button type="button" class="hv-btn btn-icon btn-sm info-btn" tabindex="-1" aria-label="How agent-role grants work" title="'+tip+'">&#9432;</button></span>'+chips+add+'</div>';
}
function updateContributorAgentRoleGrants(cid,removeRole,addRole){
  if(!cid)return;
  var row=null;
  document.querySelectorAll('[data-role-grants-cid]').forEach(function(el){if(el.getAttribute('data-role-grants-cid')===cid)row=el;});
  var grants=[];
  if(row){
    row.querySelectorAll('[data-agent-role]').forEach(function(b){var r=b.getAttribute('data-agent-role');if(r)grants.push(r);});
  }
  if(removeRole)grants=grants.filter(function(r){return r!==removeRole;});
  if(addRole&&grants.indexOf(addRole)<0)grants.push(addRole);
  fetch('/api/contributors/'+encodeURIComponent(cid)+'/agent-role-grants',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({agent_role_grants:grants})})
    .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
    .then(function(x){if(x.ok){toast('Agent-role grants updated',true);opsPoll();}else{toast((x.d&&x.d.error)||'Failed to update grants',false);}})
    .catch(function(){toast('Failed to update grants',false);});
}
var ccDeferredClankers=null;
function renderClankers(list){
  list=list||[];
  var el=document.getElementById('clanker-list');
  var cnt=document.getElementById('clanker-count');
  if(cnt)cnt.textContent=(list.length)+(list.length===1?' connected':' connected');
  // Update the "your army" roster FIRST and independently of the row render. The
  // roster (working/reviewing/idle) is derived from the same snapshot, so it must
  // hydrate even if building an individual clanker row throws — otherwise a single
  // malformed row leaves BOTH the list on "Loading…" AND the roster at 0/0/0
  // (regression #2574: the exact live symptom). ccUpdateArmy is itself nil-safe.
  ccUpdateArmy(list);
  // #2637 owner roster: aggregate the fleet's label interests into the owner-facing
  // "which labels to target, and who" summary. Independent of the row render below so
  // a malformed row can't leave the roster stuck on "Loading…".
  try{ccRenderInterestRoster(list);}catch(e){console.error('interest roster render failed',e);}
  // typeof: some node render tests run this function without the filter code.
  if(typeof clankerToolsSync==='function')clankerToolsSync(list);
  if(!el)return;
  // Keep drafts, focus and selection intact across fleet polls, including disconnects.
  // Summaries above stay live; only the cards wait until the last form closes, or
  // until the viewer lets go of text they selected in an agent pane.
  if(el.querySelector('.op-msg-form')||ccPaneSelectionActive(el)){ccDeferredClankers=list;return;}
  // An open menu on a card is lost when the card is redrawn, so wait for it too.
  // typeof: some node render tests run this function without the menu code.
  if(typeof ccMenuActive==='function'&&ccMenuActive()){ccDeferredClankers=list;return;}
  ccDeferredClankers=null;
  if(!list.length){el.innerHTML='<div class="ops-empty">No contributor agents connected right now.</div>';return;}
  if(typeof clankerView==='function'){
    list=clankerView(list);
    if(!list.length){el.innerHTML='<div class="ops-empty">No connected relay matches this filter.</div>';return;}
  }
  var paneScrolls=ccPaneScrollsRead(el);
  el.innerHTML=list.map(function(c){return clankerCardHTML(c);}).join('');
  ccPaneScrollsRestore(el,paneScrolls);
}
// #24839: the card body's blocks (current work or the rework alert, the
// loadout line, the relay details / run history row) each sit in their own
// section, and every section after the first carries the divider class so
// the reader can tell where one block ends and the next begins. Blocks that
// render nothing ('') are skipped, so a card missing a block gets no empty
// section and no divider before its first block.
function clankerBodySections(blocks){
  var out='',seen=0;
  for(var i=0;i<(blocks||[]).length;i++){
    var b=blocks[i];
    if(!b)continue;
    out+='<div class="clanker-section'+(seen>0?' clanker-section-div':'')+'">'+b+'</div>';
    seen++;
  }
  return out;
}
// One fleet card (a row of the clanker-list), extracted from renderClankers
// so the node render tests exercise the exact markup the fleet poll draws
// (#24839). Reads the page globals adminEnabled, ccKnownClankers and
// ccOpenPanes exactly as the inline code did.
function clankerCardHTML(c){
  var user=c.github_username||c.contributor_id||'contributor agent';
  // Row key: the data-clanker attribute, and paneKey's fallback. Both are declared
  // first because the pane block below reads paneKey; a later var left it undefined
  // there, so an open pane closed on every 4-second poll.
  var key=(c.github_username||c.contributor_id||'').toLowerCase();
  // Open panels are remembered per relay: one person can have many connected.
  // Hubs older than relay_key fall back to the person.
  var paneKey=c.relay_key||key;
  var av=c.github_username?'<img class="clanker-av" src="https://avatars.githubusercontent.com/'+esc(c.github_username)+'" alt="">':'<span class="clanker-av"></span>';
  // Trust tier is now surfaced as a compact medallion beside the identity (below),
  // so drop it from the middot sub-line to avoid duplicating the same string.
  // #21934: with prewalk, the running model (and its phase) and the whole
  // planner/executor pair are shown side by side: the handoff moves the
  // former and never hides the planner.
  var pwLabel=ccPrewalkLabel(c);
  // #22390: the model line carries the effort WITH its provenance
  // ("high · observed", or default-legacy for a pre-provenance relay).
  // #24203: the card shows the effort value; its provenance label
  // (observed, default-legacy, ...) moves into the tooltip.
  var modelBit='';
  if(!pwLabel&&c.model){
    var efSrc=ccEffortWithSource(c),efVal=String(c.reasoning_effort||'').trim();
    modelBit=ccModelWithSource(c)+(efSrc?(' (<span title="'+'reasoning effort: '+efSrc+'. observed, explicit_override and inferred_default describe where the reasoning effort came from, not the identity of the model'+'">'+(efVal?esc(efVal):efSrc)+'</span>)'):'');
  }
  var sub=[c.cli_backend&&!(modelBit&&c.resolved_model_source==='proxy_config')?esc(c.cli_backend):'',modelBit].filter(Boolean).concat(pwLabel?[ccPrewalkActiveLabel(c),pwLabel].filter(Boolean):[]).concat(ccAdvisorLabel(c)?[ccAdvisorLabel(c)]:[]).concat(c.role?[esc(c.role)]:[]).join(' &middot; ');
  // Small tier badge from this clanker's REAL trust_tier (defaults to newcomer).
  var tierPill=tierBadge(c.trust_tier,'tier-inline');
  var trustedBadge=c.eligible_for_trusted?'<span class="clanker-status reviewing" title="20+ PR tasks; use the tier dropdown to grant trusted">eligible for trusted</span>':'';
  // #12502: capacity, every in-flight item tagged NEW/REWORK, and the
  // contributor's returned PRs that have not been dispatched to them. The
  // in-flight list supersedes the single "on repo#N" line; the idle line
  // is suppressed while rework is waiting (the pending-rework line right
  // after it carries the count); otherwise it reads "idle: ..." as before.
  // #24203: these make up the card's "Now" block, in the body font; the
  // capacity moves onto the one setup line below.
  var task=clankerInFlightLines(c)+clankerIdleLine(c)+clankerPendingReworkLine(c);
  var nowBlock=task?('<div class="clanker-now">'+task+'</div>'):'';
  var capBit=clankerCapacityLine(c);
  var setup=[sub,capBit].filter(Boolean).join(' &middot; ');
  // #2547 (DECLARE half): the client-declared runtime posture, surfaced READ-ONLY
  // exactly like cli_backend/model/role above. It is a self-report and is NEVER
  // used to route or gate work — see capabilityLine() for the "self-declared" note
  // that keeps that visible at the point of use (per the issue's risk section).
  var capsLine=capabilityLine(c.capabilities);
  // #2547 (peer-compatibility): the declared protocol version above is only
  // meaningful next to the hub's own. Renders nothing when they agree or when
  // the client declared none, so this is silent for a healthy fleet.
  var protoLine=protocolLine(c.protocol);
  var knowLine=knowledgeLine(c);
  // #2677: this contributor's own label interests, read-only, so the operator
  // gets a fleet-wide view of who prefers what without cross-referencing each
  // profile separately (the data already travels in this same fleet snapshot).
  var interestsLine=clankerInterestsLine(c.label_interests);
  // #7317 item 3: the most recent failure this connection reported, in the
  // operator's terms (kind, reason, when, which task) — it has travelled on
  // this snapshot since #2547 and was never drawn. Plus a link that fills the
  // run-history lookup below with this login, which is where the record of
  // EVERY run (not just the last failure) lives.
  var failLine=clankerFailureLine(c.last_failure,paneKey);
  var histLink=c.github_username?('<button type="button" class="clanker-link" data-role="runs" data-ux-tier="beginner" data-user="'+esc(c.github_username)+'">run history &rarr;</button>'):'';
  // #22612: console history stays reachable after a handoff, revocation or
  // reconnect; the read itself is read-write/owner gated server-side.
  var consLink=(adminEnabled&&c.github_username)?('<div class="clanker-sub">'+ccConsoleLinks(c.github_username,'')+'</div>'):'';
  // #24203: support details that are rarely needed sit in a collapsed
  // "Relay details" disclosure, whose open state survives the fleet poll
  // through ccOpenPanes like the agent pane. Run history stays visible.
  var relayBody=clankerReworkDetailLine(c)+capsLine+knowLine+interestsLine+consLink;
  var relayKey=paneKey+':relay';
  var relayBlock=relayBody?('<details class="clanker-relay" data-pane="'+esc(relayKey)+'"'+(ccOpenPanes[relayKey]?' open':'')+'><summary data-ux-tier="advanced">Relay details</summary><div class="clanker-relay-body">'+relayBody+'</div></details>'):'';
  var moreRow=(relayBlock||histLink)?('<div class="clanker-more">'+relayBlock+histLink+'</div>'):'';
  // The agent's terminal, as the relay last reported it, while a task is in
  // flight. Server-gated: the field is absent for a viewer the hub does not
  // admit, and then nothing renders — no "sign in" nag on every row.
  var paneBlock=clankerPaneBlock(c.pane_tail,paneKey);
  // #2534: owner/read-write get per-contributor admin actions wired to the
  // EXISTING endpoints — set trust tier / promote (PUT /api/contributors/{id}/trust),
  // revoke (POST .../revoke), remove (DELETE .../{id}). Hidden for read viewers.
  // The contributor id (not the username) keys those endpoints.
  var actions='';
  if(adminEnabled&&c.contributor_id){
    var cid=esc(c.contributor_id);
    var tier=c.trust_tier||'newcomer';
    var opts=['newcomer','contributor','trusted','merger','advisor'].map(function(t){
      return '<option value="'+t+'"'+(t===tier?' selected':'')+'>'+t+'</option>';
    }).join('');
    // Reassign (kubestellar/hive#2568 + follow-up) is only meaningful while the clanker
    // is HOLDING a task — an operator moves work they can see is wedged. Hidden when
    // idle. It reuses the existing requeue endpoint/role; its handler now releases the
    // task AND immediately reassigns this clanker its next-priority item. An ⓘ marker
    // (same info-btn affordance as the cooldown explainer) states the outcome on hover,
    // so the operator understands it WITHOUT opening the confirm dialog.
    var reassignInfo='Reassign takes this contributor agent off its current task and immediately hands it the next-priority item, so it keeps working. The released task goes back to the ready queue for another contributor, and isn&rsquo;t re-offered to this agent for a short window.';
    var requeueBtn=c.current_task
      ?('<span class="info-affordance"><button type="button" class="hv-btn btn-secondary btn-sm admin-act" title="'+reassignInfo+'" data-cid="'+cid+'" data-user="'+esc(user)+'" data-role="requeue">Reassign</button>'+
        '<button type="button" class="hv-btn btn-icon btn-sm info-btn" tabindex="-1" aria-label="What does Reassign do?" title="'+reassignInfo+'">&#9432;</button></span>')
      :'';
    // #24203: Message plus compact Tier / Acting as dropdowns; the rarer
    // Reassign, Revoke and Remove sit behind a "⋯" menu (same buttons, same
    // confirm dialogs), whose open state survives the poll.
    var menuKey=paneKey+':menu';
    var menu='<details class="clanker-menu" data-pane="'+esc(menuKey)+'"'+(ccOpenPanes[menuKey]?' open':'')+'>'+
      '<summary class="hv-btn btn-secondary btn-sm admin-act" data-ux-tier="advanced" aria-label="More actions for '+esc(user)+'" title="More actions">&#8943;</summary>'+
      '<div class="clanker-menu-items">'+requeueBtn+
      '<button type="button" class="hv-btn btn-danger btn-sm admin-act danger" data-ux-tier="advanced" data-cid="'+cid+'" data-user="'+esc(user)+'" data-role="revoke">Revoke</button>'+
      '<button type="button" class="hv-btn btn-danger btn-sm admin-act danger" data-ux-tier="advanced" data-cid="'+cid+'" data-user="'+esc(user)+'" data-role="remove">Remove</button>'+
      '</div></details>';
    actions='<div class="admin-actions" data-role-grants-cid="'+cid+'">'+
      ccOperatorMessageStatus(c)+
      '<button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-cid="'+cid+'" data-user="'+esc(user)+'" data-role="message">Message</button>'+
      '<label class="clanker-act-as">Tier <select class="hv-btn btn-secondary btn-sm admin-act" title="Set trust tier (maintainer voucher)" data-ux-tier="advanced" data-cid="'+cid+'" data-role="tier">'+opts+'</select></label>'+
      '<label class="clanker-act-as">Acting as '+clankerActingAsControl(c,cid)+'</label>'+
      menu+
      clankerAgentRoleGrantControl(c,cid)+
      '</div>';
  }
  // #command-center: at-a-glance status pill (working / reviewing / idle) and a
  // stable data-clanker key so the travel animation can target this row. "review"
  // is inferred when the in-flight task carries a review-ish signal; otherwise a
  // task in flight is "working" and no task is "idle". A relay in its own review
  // round (#28138), or on a pull request the hive handed it to review (#28572),
  // is "reviewing". Same rule as clankerStatus.
  var busy=c.current_task||(c.in_flight&&c.in_flight.length)||c.hive_review;
  var st=busy?'working':'idle';
  if(c.current_task&&/review|lgtm|approve/i.test((c.current_task.kind||'')+' '+(c.current_task.title||'')))st='reviewing';
  if(!c.current_task&&(c.review_round||c.hive_review))st='reviewing';
  var statusText=st;
  if(busy&&c.role)statusText=st+' &middot; as '+esc(c.role);
  var statusPill='<span class="clanker-status '+st+'">'+statusText+'</span>';
  // Enter pop-in for a clanker we haven't seen in the previous render (army framing).
  var isNew=key&&!ccKnownClankers[key];
  var rowCls='clanker-row'+(isNew?' cc-enter':'');
  var rowTitle=c.role_mismatch?(' title="'+esc(c.role_mismatch)+'"'):'';
  return '<div class="'+rowCls+'" data-clanker="'+esc(key)+'"'+rowTitle+'><span class="clanker-dot'+(c.stale?' stale':'')+'"></span>'+av+
    '<div class="clanker-main"><div class="clanker-user">'+(c.github_username?ccPersonName(user):esc(user))+statusPill+tierPill+trustedBadge+'</div>'+
    clankerBodySections([nowBlock,'<div class="clanker-sub clanker-setup">'+(setup||'&mdash;')+'</div>'+failLine+protoLine+paneBlock,moreRow])+'</div>'+
    (actions||('<span class="feed-time">'+esc(rel(c.connected_at))+'</span>'))+'</div>';
}
// #12502 helpers: capacity / in-flight / idle / awaiting-rework lines. Each
// returns '' when there is nothing to show.
function clankerCapacityLine(c){
  var n=c.parallel_capacity|0;
  var txt=n>0?('max parallel '+n):'max parallel: not advertised';
  var tip=n>0?('The contributor\'s relay advertised parallel_sessions: up to '+n+' sessions (primary + '+(n-1)+' fix sub-session'+(n===2?'':'s')+'), clamped by contribute.max_parallel_fixes.'):'The relay did not advertise parallel_sessions. A returned PR pauses its primary task (max parallel 1).';
  return '<span class="clanker-capacity" title="'+tip+'">'+txt+'</span>';
}
function clankerWorkRef(it){
  return ccIssueLinkHTML(it,(it.repo||'')+'#'+(it.number||''),'work-ref');
}
function workRepairLabel(it){
  var label='fixing PR';
  var tip='';
  if(it.mode==='boundary')tip='The relay was free, so this fix is its main task.';
  if(it.mode==='spawn'||it.mode==='preempt'){
    var ref=/^([\w.-]+\/[\w.-]+)#([1-9]\d*)$/.exec(it.primary_ref||'');
    var number=ref?'#'+ref[2]:'';
    var link=ref?ccIssueLinkHTML({repo:ref[1],number:ref[2],url:it.primary_url},number):'';
    if(it.mode==='spawn'){
      label+=link?' alongside '+link:' (second session)';
      tip='Running in a second session. Its main task'+(number?' ('+number+')':'')+' keeps going.';
    }else{
      label+=link?', '+link+' paused':' (main task paused)';
      tip='The relay paused '+(number||'its main task')+' to run this fix and resumes it afterwards.';
    }
  }
  return '<span'+(tip?' title="'+esc(tip)+'"':'')+'>'+label+'</span>';
}
function clankerInFlightLines(c){
  var items=c.in_flight||[];
  // #28138: the relay's own review round. The hub never assigned it, so it is
  // not an in_flight item and names no pull request.
  var round=c.review_round?('<div class="clanker-work">reviewing its own pull requests'+(c.review_round_started_at?(', started '+esc(rel(c.review_round_started_at))):'')+'</div>'):'';
  // #28572: the pull request the hive handed this relay to review. Like the
  // round it is no issue-queue task, so it is never an in_flight item.
  var hive=c.hive_review?('<div class="clanker-work">reviewing '+clankerWorkRef(c.hive_review)+(c.hive_review.started_at?(', started '+esc(rel(c.hive_review.started_at))):'')+'</div>'):'';
  if(!items.length){
    // Older hubs: fall back to the single current_task line.
    return round+hive+(c.current_task?('<div class="clanker-work">on '+esc(c.current_task.repo)+'#'+esc(c.current_task.number)+'</div>'):'');
  }
  // #24203: one block per item. The head is the badge, the link and the full
  // title (clamped to two lines). The meta line shows the stage, repair
  // activity and start time. The .cc-dots separators stay with their text.
  return round+hive+items.map(function(it){
    var rework=it.kind==='rework';
    var badge='<span class="work-kind '+(rework?'rework':'new')+'" title="'+(rework?'Repair of this contributor&rsquo;s own PR (fix-pr task or PR in a repair stage)':'Fresh work: a new issue claim or other non-repair task')+'">'+(rework?'REWORK':'NEW')+'</span>';
    var title=it.title?(' <span class="work-title" title="'+esc(it.title)+'">'+esc(it.title)+'</span>'):'';
    var meta=[];
    if(it.stage){
      var words=String(it.stage).replace(/^stage\//,'').replace(/^\d+-/,'').replace(/-/g,' ');
      meta.push('<span class="work-stage" title="'+esc(it.stage)+'">'+esc(words)+'</span>');
    }
    if(rework)meta.push(workRepairLabel(it));
    if(it.started_at)meta.push('<span>started '+esc(rel(it.started_at))+'</span>');
    return '<div class="clanker-work"><div class="work-head">'+badge+clankerWorkRef(it)+title+'</div>'+
      (meta.length?('<div class="work-meta cc-dots">'+meta.join('')+'</div>'):'')+'</div>';
  }).join('');
}
function clankerIdleLine(c){
  if(c.current_task||c.hive_review||(c.in_flight&&c.in_flight.length))return '';
  var pend=c.pending_rework|0;
  // Rework waiting: clankerPendingReworkLine, rendered right after this
  // line, carries the count, why it is held and the PR links. Repeating
  // the count here put "N PRs awaiting rework" on the card twice; the
  // status pill already reads "idle", so this line adds nothing.
  if(pend>0)return '';
  return c.idle_reason?('<div class="clanker-idle">idle: '+esc(idleReasonLabel(c.idle_reason))+'</div>'):'';
}
// The card shows a count and a pointer, not the PRs themselves. The list was
// the hub's one shared fix queue printed on every relay's card, so the same
// PR appeared under several contributors (hivecommons/hive#25450).
// The Rework queue card lists each PR once.
var CLANKER_REWORK_POINTER_TITLE='The Rework queue card lists these pull requests and who is working on each.';
function clankerPendingReworkLine(c){
  var pend=c.pending_rework|0;
  if(pend<=0)return '';
  // #24203: a short headline, then the reason on one muted line.
  // #24840: that line only when someone can act on the reason, in the
  // hub's plain words; the dispatcher's own reason and the fix queue depth
  // sit under Relay details (clankerReworkDetailLine).
  var notice=clankerReworkNotice(c);
  var why=notice?('<div class="clanker-alert-why cc-dots"><span class="clanker-rework-why">Not dispatched: '+esc(notice)+'</span></div>'):'';
  return '<div class="clanker-alert clanker-rework-pending" title="'+esc(CLANKER_REWORK_POINTER_TITLE)+'">&#9888; '+pend+' pull request'+(pend===1?'':'s')+' waiting for fixes &rarr; <button type="button" class="clanker-link" data-role="rework-queue" data-ux-tier="beginner">Rework queue</button>'+why+'</div>';
}
// clankerReworkNotice is the plain-language reason pending rework is held,
// only when the contributor or an operator can act on it (#24840); its
// "{at}" becomes pending_rework_notice_at in the viewer's time zone.
function clankerReworkNotice(c){
  if(!c||!c.pending_rework_blocked_actionable||!c.pending_rework_notice)return '';
  var n=String(c.pending_rework_notice);
  if(n.indexOf('{at}')<0)return n;
  var d=c.pending_rework_notice_at?new Date(c.pending_rework_notice_at):null;
  var at=(d&&!isNaN(d.getTime()))?d.toLocaleString():(c.pending_rework_notice_at||'an unknown time');
  return n.split('{at}').join(at);
}
// clankerReworkDetailLine shows the dispatcher's reasons, queue depth and
// internal dispatch modes under Relay details.
function clankerReworkDetailLine(c){
  var bits=[];
  if((c.pending_rework|0)>0){
    if(c.pending_rework_blocked)bits.push('<span class="clanker-rework-blocked">Dispatch: '+esc(c.pending_rework_blocked)+'</span>');
    var depth=c.fix_queue_depth|0;
    if(depth>0)bits.push('<span>fix queue '+depth+'</span>');
  }
  if((c.parallel_capacity|0)>0&&c.fix_mode)bits.push('<span>Fix capacity mode: '+esc(c.fix_mode)+'</span>');
  (c.in_flight||[]).forEach(function(it){
    if(it.mode)bits.push('<span>'+clankerWorkRef(it)+' dispatch mode: '+esc(it.mode)+'</span>');
  });
  return bits.length?('<div class="clanker-sub clanker-rework-detail cc-dots">'+bits.join('')+'</div>'):'';
}
// #7317 item 3 helpers. Both return '' when there is nothing to show so a
// healthy row is byte-for-byte what it was before.
// #24203: the last failure is a one-line headline ("Last failure ·
// environment · #24147 · 1h ago"); the full reason sits behind a disclosure
// keyed by clanker, whose open state survives the fleet poll.
function clankerFailureLine(f,key){
  if(!f||!f.reason)return '';
  var where=f.repo?(esc(f.repo)+(f.number?'#'+esc(f.number):'')):'';
  var bits=['<span>&#9888; Last failure</span>'];
  if(f.kind&&f.kind!=='unspecified')bits.push('<span>'+esc(f.kind)+'</span>');
  if(f.number)bits.push('<span title="'+where+'">#'+esc(f.number)+'</span>');
  else if(where)bits.push('<span>'+where+'</span>');
  if(f.at)bits.push('<span>'+esc(rel(f.at))+'</span>');
  if(f.permanent)bits.push('<span>permanent</span>');
  var k=(key||'')+':fail';
  return '<details class="clanker-alert clanker-fail" data-pane="'+esc(k)+'"'+(key&&ccOpenPanes[k]?' open':'')+'><summary class="cc-dots" data-ux-tier="beginner" title="'+esc(f.reason)+'">'+bits.join('')+' <span class="clanker-alert-more">details</span></summary>'+
    '<div class="clanker-fail-why">'+esc(f.reason)+'</div></details>';
}
// Open/closed state of each row's pane <details>, keyed by clanker, so the
// 4-second fleet re-render does not slam a pane shut while the operator is
// reading it. Toggle events do not bubble; the listener below uses capture.
var ccOpenPanes={};
function clankerPaneBlock(lines,key){
  if(!lines||!lines.length)return '';
  var open=key&&ccOpenPanes[key]?' open':'';
  return '<details class="clanker-pane" data-pane="'+esc(key)+'"'+open+'><summary>agent pane &middot; '+lines.length+' line'+(lines.length===1?'':'s')+'</summary><pre>'+esc(lines.join('\n'))+'</pre></details>';
}
onEl('clanker-list','toggle',function(e){
  var d=e.target;if(!d||!d.classList||!['clanker-pane','clanker-relay','clanker-fail','clanker-menu'].some(function(c){return d.classList.contains(c);}))return;
  var k=d.getAttribute('data-pane');if(!k)return;
  if(d.open)ccOpenPanes[k]=true;else delete ccOpenPanes[k];
},true);
// ccPaneSelectionActive reports whether the viewer has text selected inside an
// agent pane in el. The fleet re-render replaces the <pre>, which drops the
// selection, so renderClankers waits while one is held.
function ccPaneSelectionActive(el){
  var s=(typeof window!=='undefined'&&window.getSelection)?window.getSelection():null;
  if(!s||s.isCollapsed||!s.rangeCount)return false;
  return [s.anchorNode,s.focusNode].some(function(n){
    if(n&&n.nodeType!==1)n=n.parentNode;
    return !!(n&&n.closest&&n.closest('.clanker-pane')&&el.contains(n));
  });
}
// A menu (Tier, Acting as, + grant) on a contributor card closes when the fleet
// poll redraws the card. The browser does not say when such a menu is open, so
// the cards wait from the last click or key on it until a choice is made or the
// menu loses focus, or for 30 seconds when it is closed but keeps focus. Leaving
// the menu ends the wait so the fleet filters, search and sort draw at once.
var ccMenuTouchedAt=0;
function ccMenuTouch(e){if(e.target&&e.target.tagName==='SELECT')ccMenuTouchedAt=Date.now();}
function ccMenuDone(){ccMenuTouchedAt=0;}
function ccMenuActive(){return ccMenuTouchedAt>0&&Date.now()-ccMenuTouchedAt<30000;}
onEl('clanker-list','pointerdown',ccMenuTouch);
onEl('clanker-list','keydown',ccMenuTouch);
onEl('clanker-list','change',ccMenuDone);
onEl('clanker-list','focusout',function(e){if(e.target&&e.target.tagName==='SELECT')ccMenuDone();});
// The scroll offset of each open pane's <pre>, read just before the re-render
// and put back after it, so a reader scrolled inside the tail stays put.
function ccPaneScrollsRead(el){
  var out={};
  el.querySelectorAll('details.clanker-pane[open]').forEach(function(d){
    var k=d.getAttribute('data-pane'),p=d.querySelector('pre');
    if(k&&p&&p.scrollTop)out[k]=p.scrollTop;
  });
  return out;
}
function ccPaneScrollsRestore(el,scrolls){
  el.querySelectorAll('details.clanker-pane[open]').forEach(function(d){
    var k=d.getAttribute('data-pane'),p=d.querySelector('pre');
    if(k&&p&&scrolls[k])p.scrollTop=scrolls[k];
  });
}
// A fleet update held back for a pane selection is drawn once the selection
// is gone. Cheap: nothing runs unless an update is actually waiting.
document.addEventListener('selectionchange',function(){
  if(ccDeferredClankers===null)return;
  var el=document.getElementById('clanker-list');
  if(!el||el.querySelector('.op-msg-form')||ccPaneSelectionActive(el))return;
  renderClankers(ccDeferredClankers);
});
// The "run history" link is for every viewer, not just admins — the endpoint
// it drives is the same public read as the activity rail. Registered
// separately from the admin click handler below, which returns early for a
// non-admin viewer.
onEl('clanker-list','click',function(e){
  var b=e.target;
  if(!b||b.tagName!=='BUTTON'||b.getAttribute('data-role')!=='runs')return;
  ccLookupRuns(b.getAttribute('data-user'));
  var card=document.getElementById('runs-card');
  if(card&&card.scrollIntoView)card.scrollIntoView({behavior:'smooth',block:'start'});
});
// The "Rework queue" pointer on a contributor card scrolls to the Rework
// queue card (hivecommons/hive#25450). For every viewer, like
// "run history".
onEl('clanker-list','click',function(e){
  var b=e.target;
  if(!b||b.tagName!=='BUTTON'||b.getAttribute('data-role')!=='rework-queue')return;
  var card=document.getElementById('cc-rework-card');
  if(card&&card.scrollIntoView)card.scrollIntoView({behavior:'smooth',block:'start'});
});
// ccUpdateArmy summarises the fleet into working/reviewing/idle counts. Army framing
// derived entirely from the live fleet snapshot — no fabricated numbers.
function ccUpdateArmy(list){
  var w=0,rv=0,idle=0;
  (list||[]).forEach(function(c){
    var st=clankerStatus(c);
    if(st==='reviewing')rv++;else if(st==='working')w++;else idle++;
  });
  var setTxt=function(id,v){var el=document.getElementById(id);if(el)el.textContent=v;};
  setTxt('cc-army-working',w);setTxt('cc-army-reviewing',rv);setTxt('cc-army-idle',idle);
  // Refresh the known-clanker set so the NEXT render only pops-in genuinely new
  // arrivals (enter animation). ccKnownClankers is also read by the SSE join event.
  var next={};(list||[]).forEach(function(c){var k=(c.github_username||c.contributor_id||'').toLowerCase();if(k)next[k]=true;});
  ccKnownClankers=next;
}
// Filter and sort for the contributor card. A view only: it changes which cards
// this viewer sees and in what order, never the fleet. Not saved, so a reload
// always shows every relay.
var clankerFilter={q:'',who:'',status:'',sort:'oldest',allWho:false};
var clankerLastList=[];
var CLANKER_WHO_MAX=8;
function clankerOwnerKey(c){return String(c.github_username||c.contributor_id||'').toLowerCase();}
// Same rule as the status pill in clankerCardHTML. ccUpdateArmy counts with it.
// review_round is the relay's own review round, which is no hub task (#28138);
// hive_review is the pull request the hive handed the relay to review (#28572).
function clankerStatus(c){
  if(c.current_task)return /review|lgtm|approve/i.test((c.current_task.kind||'')+' '+(c.current_task.title||''))?'reviewing':'working';
  if(c.review_round||c.hive_review)return 'reviewing';
  return c.in_flight&&c.in_flight.length?'working':'idle';
}
function clankerHaystack(c){
  var parts=[c.github_username,c.contributor_id,c.role,c.cli_backend,c.model,c.resolved_model];
  [c.current_task,c.hive_review].concat(c.in_flight||[]).forEach(function(it){
    if(it)parts.push((it.repo||'')+'#'+(it.number||''),it.title);
  });
  return parts.filter(Boolean).join(' ').toLowerCase();
}
function clankerFilterOn(){return !!(clankerFilter.q.trim()||clankerFilter.who||clankerFilter.status);}
// clankerView returns the relays to draw, filtered and sorted. Every word of
// the search must match. The hub sends the list longest connected first, and
// Array sort is stable, so ties keep that order.
function clankerView(list){
  var f=clankerFilter,words=f.q.toLowerCase().split(/\s+/).filter(Boolean);
  var out=(list||[]).filter(function(c){
    if(f.who&&clankerOwnerKey(c)!==f.who)return false;
    if(f.status&&clankerStatus(c)!==f.status)return false;
    if(!words.length)return true;
    var hay=clankerHaystack(c);
    return words.every(function(w){return hay.indexOf(w)>=0;});
  });
  var rank={working:0,reviewing:1,idle:2};
  if(f.sort==='newest')out.sort(function(a,b){return (Date.parse(b.connected_at)||0)-(Date.parse(a.connected_at)||0);});
  if(f.sort==='status')out.sort(function(a,b){return rank[clankerStatus(a)]-rank[clankerStatus(b)];});
  if(f.sort==='name')out.sort(function(a,b){return clankerOwnerKey(a).localeCompare(clankerOwnerKey(b));});
  return out;
}
// clankerWhoHTML is the summary at the top of the card: how many people, relays
// and busy relays there are, then one button per person showing busy/open
// relays, most open relays first. Past CLANKER_WHO_MAX people the rest sit
// behind "+N more"; the chosen person is always shown.
function clankerWhoHTML(list){
  var by={},people=[],busy=0;
  (list||[]).forEach(function(c){
    var isBusy=clankerStatus(c)!=='idle';
    if(isBusy)busy++;
    var k=clankerOwnerKey(c);if(!k)return;
    if(!by[k]){by[k]={key:k,user:c.github_username||'',name:c.github_username||c.contributor_id,n:0,busy:0};people.push(by[k]);}
    by[k].n++;
    if(isBusy)by[k].busy++;
  });
  if(!people.length)return '';
  people.sort(function(a,b){return b.n-a.n||a.key.localeCompare(b.key);});
  var shown=people.filter(function(p,i){return clankerFilter.allWho||i<CLANKER_WHO_MAX||p.key===clankerFilter.who;});
  var html=shown.map(function(p){
    var words=esc(p.name)+': '+p.n+(p.n===1?' relay':' relays')+' open, '+p.busy+' busy';
    return '<button type="button" data-who="'+esc(p.key)+'" aria-pressed="false" title="'+words+'" aria-label="'+words+'">'+
      (p.user?'<img src="https://avatars.githubusercontent.com/'+esc(p.user)+'" alt="">':'')+esc(p.name)+
      ' <span class="cc-who-count">'+(p.busy?'<b>':'<b class="cc-who-zero">')+p.busy+'</b><span class="cc-who-total">/'+p.n+'</span></span></button>';
  }).join('');
  if(people.length>CLANKER_WHO_MAX)html+='<button type="button" data-who-more="1">'+(clankerFilter.allWho?'Show fewer':'+'+(people.length-shown.length)+' more')+'</button>';
  return '<div><b>'+people.length+'</b> '+(people.length===1?'person':'people')+', <b>'+list.length+'</b> '+(list.length===1?'relay':'relays')+', <b>'+busy+'</b> busy</div><div class="cc-who-list" role="group" aria-label="Show only one person&#39;s relays">'+html+'</div>';
}
// clankerToolsSync updates everything above the list. The people buttons are
// rewritten only when they changed, and busy counts change often, so a rewrite
// gives the focused button its keyboard focus back.
var clankerWhoLast='';
function clankerToolsSync(list){
  var who=document.getElementById('cc-who');
  if(who){
    var html=clankerWhoHTML(list);
    if(html!==clankerWhoLast){
      var on=who.contains(document.activeElement)?document.activeElement:null;
      who.innerHTML=html;clankerWhoLast=html;
      if(on){
        var back=on.hasAttribute('data-who-more')?who.querySelector('[data-who-more]'):
          Array.from(who.querySelectorAll('[data-who]')).find(function(b){return b.getAttribute('data-who')===on.getAttribute('data-who');});
        if(back)back.focus();
      }
    }
    who.hidden=!html;
  }
  document.querySelectorAll('#cc-who [data-who]').forEach(function(b){b.setAttribute('aria-pressed',b.getAttribute('data-who')===clankerFilter.who?'true':'false');});
  document.querySelectorAll('#cc-army [data-status]').forEach(function(b){b.setAttribute('aria-pressed',b.getAttribute('data-status')===clankerFilter.status?'true':'false');});
  var wrap=document.getElementById('clanker-search-wrap');
  if(wrap)wrap.classList.toggle('has-text',!!clankerFilter.q);
  var bar=document.getElementById('clanker-shown'),txt=document.getElementById('clanker-shown-text');
  if(bar)bar.hidden=!clankerFilterOn();
  if(txt)txt.textContent='Showing '+clankerView(list).length+' of '+(list||[]).length;
}
// clankerFilterToggle picks a person or a status; picking it again clears it.
function clankerFilterToggle(field,value){
  clankerFilter[field]=clankerFilter[field]===value?'':value;
  renderClankers(clankerLastList);
}
function clankerSearchSet(q){
  var input=document.getElementById('clanker-search');
  if(input&&input.value!==q)input.value=q;
  clankerFilter.q=q;
  renderClankers(clankerLastList);
}
onEl('cc-who','click',function(e){
  var b=e.target.closest('button');if(!b)return;
  if(b.hasAttribute('data-who-more')){
    clankerFilter.allWho=!clankerFilter.allWho;
    renderClankers(clankerLastList);
    var more=document.querySelector('#cc-who [data-who-more]');if(more)more.focus();
    return;
  }
  clankerFilterToggle('who',b.getAttribute('data-who'));
});
onEl('cc-army','click',function(e){
  var b=e.target.closest('button');if(b)clankerFilterToggle('status',b.getAttribute('data-status'));
});
onEl('clanker-search','input',function(e){clankerSearchSet(e.target.value);});
onEl('clanker-search-clear','click',function(){clankerSearchSet('');var i=document.getElementById('clanker-search');if(i)i.focus();});
onEl('clanker-sort','change',function(e){clankerFilter.sort=e.target.value;renderClankers(clankerLastList);});
onEl('clanker-show-all','click',function(){clankerFilter.who='';clankerFilter.status='';clankerSearchSet('');});

// ccRenderInterestRoster (#2637) builds the OWNER-facing aggregate: for each label
// any connected contributor subscribes to, show the label + how many contributors
// want it + who — so the owner can label matching issues to route work. Aggregated
// from the SAME fleet snapshot renderClankers gets (each clanker carries its own
// label_interests), so it updates every poll. Labels sort by descending count, ties
// alphabetical. A graceful empty state shows when NO connected clanker set interests
// (the explainer above still renders, so the owner learns the feature exists).
function ccRenderInterestRoster(list){
  var body=document.getElementById('label-affinity-body');
  if(!body)return;
  list=list||[];
  // label(lower) -> {label: display, who: [usernames]}. First-seen casing wins for
  // the display label; matching is case-insensitive so 'nvidia'/'NVIDIA' aggregate.
  var agg={};
  list.forEach(function(c){
    var who=c.github_username||c.contributor_id||'contributor agent';
    var interests=c.label_interests||[];
    for(var i=0;i<interests.length;i++){
      var raw=(interests[i]||'').trim();if(!raw)continue;
      var lk=raw.toLowerCase();
      if(!agg[lk])agg[lk]={label:raw,who:[]};
      if(agg[lk].who.indexOf(who)<0)agg[lk].who.push(who);
    }
  });
  var labels=Object.keys(agg);
  if(!labels.length){
    body.innerHTML='<div class="affinity-empty">No contributors have set label interests yet &mdash; when they do, you&rsquo;ll see which labels to target here.</div>';
    return;
  }
  // Sort by descending contributor count, then alphabetically for a stable order.
  labels.sort(function(a,b){
    var d=agg[b].who.length-agg[a].who.length;
    if(d!==0)return d;
    return agg[a].label<agg[b].label?-1:(agg[a].label>agg[b].label?1:0);
  });
  body.innerHTML=labels.map(function(lk){
    var e=agg[lk];
    var whoStr=e.who.map(esc).join(', ');
    return '<div class="affinity-row">'+
      '<span class="affinity-chip">'+esc(e.label)+'<span class="affinity-count">'+e.who.length+'</span></span>'+
      '<span class="affinity-who">'+whoStr+'</span>'+
    '</div>';
  }).join('');
}

// workMatchesFilter and workMatchesScope answer for the selected buttons.
// workInFilter and workInScope answer for any button, which is what the numbers
// on the buttons need (#28148).
function workMatchesFilter(w){
  return workInFilter(w,currentFilter);
}
function workInFilter(w,filter){
  if(filter==='all')return true;
  if(filter==='active')return w.status==='in-progress';
  if(filter==='new')return workIsNew(w);
  if(filter==='rework')return workIsRework(w);
  if(filter==='review')return w.status==='review'||(w.who==='hive'&&w.activity==='reviewing');
  if(filter==='done')return w.status==='done';
  return true;
}
// workIsRework (#22587) selects PR repairs actively running: an in-progress row
// the hub marked work_kind=rework, or any in-progress fix-pr task. Queued repairs
// never reach the work array, so they never match.
function workIsRework(w){
  if(!w||w.status!=='in-progress')return false;
  if(w.who==='hive'&&(w.activity==='rework'||w.activity==='ci_repair'))return true;
  return w.work_kind==='rework'||w.kind==='fix-pr';
}
// workIsNew selects fresh work running now for the New work filter: a
// contributor's issue task or a hive agent fixing an item, unless it is a
// repair. It checks the kind too, because the hub marks every task that is not
// a repair work_kind=new. A task resumed after a reconnect can have no kind.
function workIsNew(w){
  if(!w||w.status!=='in-progress'||workIsRework(w))return false;
  if(w.who==='hive')return w.activity==='fixing';
  return !w.kind||w.kind==='issue';
}
// workMatchesScope is the identity half of the Fleet work filter (#6945). The
// comparison is the SAME one lbRow makes to highlight the viewer's own row in
// the standings: case-insensitive, because the login a session hands us and the
// case a profile was registered under are the same account spelled two ways.
//
// An anonymous viewer matches nothing — deliberately, and it is not an error:
// every row IS somebody else's, and renderWork says so in words rather than
// leaving an unexplained empty list.
// 'hive' (#23606) keeps only the hive's own agents' rows. A contributor row
// carries role when its relay is acting as one of the hive's agent roles
// (scanner, reviewer and so on): 'acting' keeps those rows and 'contributor'
// keeps the other contributor rows, so a row from an older hub without a who
// or role field still counts as a contributor's. 'all' (shown as Everyone)
// keeps every row. Hive rows carry no github_username, so Mine never matches
// one.
function workMatchesScope(w){
  return workInScope(w,currentScope);
}
function workInScope(w,scope){
  if(scope==='hive')return !!w&&w.who==='hive';
  if(scope==='acting')return !!w&&w.who!=='hive'&&!!String(w.role||'').trim();
  if(scope==='contributor')return !!w&&w.who!=='hive'&&!String(w.role||'').trim();
  if(scope!=='mine')return true;
  if(!ccMeUsername)return false;
  var who=w&&w.github_username;
  return !!who&&String(who).toLowerCase()===String(ccMeUsername).toLowerCase();
}
// workMatchesSearch is the search half of the Fleet work filter (#28672):
// case-insensitive, over the repo, the number with or without '#', the title
// and who works on the item (a contributor's login and the agent role its relay
// acts as, or a hive agent's name and role). Empty text matches every row.
function workMatchesSearch(w){
  if(!workSearch)return true;
  if(!w)return false;
  var num=w.number?String(w.number):'';
  var hay=[(w.repo||'')+(num?'#'+num:''),num,w.title,w.github_username,w.role,w.agent_name,w.agent_role]
    .map(function(x){return String(x||'');}).join('\n').toLowerCase();
  return hay.indexOf(workSearch)>=0;
}
function statusPill(s){
  if(s==='in-progress')return '<span class="pill pill-progress">in-progress</span>';
  if(s==='review')return '<span class="pill pill-review">review</span>';
  if(s==='done')return '<span class="pill pill-passed">done</span>';
  if(s==='blocked')return '<span class="pill pill-blocked">blocked</span>';
  return '<span class="pill pill-idle">'+esc(s)+'</span>';
}
// workHiveRowHTML renders one hive agent's row (#23606). It reads only the
// public-safe fields the hub projects onto a hive row: agent name and role,
// the item, the activity, started_at and backend/model. There is no prompt
// preview, log or pane output to show, and none is ever sent.
function workHiveRowHTML(w){
  var words={fixing:'fixing',reviewing:'reviewing',rework:'fixing PR',ci_repair:'CI repair'};
  var repoLabel=(w.repo||'')+(w.number?('#'+w.number):'');
  var act=(words.hasOwnProperty(w.activity)&&words[w.activity])||w.activity||'working';
  var name=w.agent_name||'hive agent';
  var role=w.agent_role&&String(w.agent_role).trim().toLowerCase()!==String(name).trim().toLowerCase()?w.agent_role:'';
  var agent=esc(name)+(role?(' ('+esc(role)+')'):'');
  var model=[w.cli_backend,w.model].filter(Boolean).map(esc).join(' / ');
  var since=w.started_at?rel(w.started_at):'';
  return '<div class="work-item"><div class="work-repo">'+ccIssueLinkHTML(w,repoLabel)+'</div>'+
    '<div class="work-title">'+agent+' '+esc(act)+'</div>'+
    '<div class="work-meta">'+statusPill(w.status)+'<span class="pill pill-idle">Hive</span>'+
    (model?(' &middot; '+model):'')+(since?(' &middot; <span title="'+esc(w.started_at)+'">started '+esc(since)+'</span>'):'')+'</div></div>';
}
// renderWorkCounts puts a number on every Fleet work button (#28148): how many
// rows the list holds if that button is clicked and the other group stays as it
// is. Done counts the completed activity rows the Done list shows, not lastWork.
// Every number counts only the rows that match the search text (#28672).
// The selector is limited to this card because the Rework queue card reuses
// .ops-scope for a different list.
function renderWorkCounts(){
  var done=ccCompletedWorkItems(30);
  function count(filter,scope){
    var rows=filter==='done'?done:lastWork.filter(function(w){return workInFilter(w,filter);});
    return rows.filter(function(w){return workInScope(w,scope)&&workMatchesSearch(w);}).length;
  }
  document.querySelectorAll('[data-ops-card="work"] .ops-filter,[data-ops-card="work"] .ops-scope').forEach(function(b){
    var n=count(b.getAttribute('data-filter')||currentFilter,b.getAttribute('data-scope')||currentScope);
    var el=b.querySelector('.ops-chip-count');
    if(!el||el.textContent===String(n))return;
    el.textContent=n;
    b.setAttribute('aria-label',b.firstChild.textContent.trim()+', '+n+(n===1?' item':' items'));
  });
}
// renderWorkActivity repaints after new activity events. They change the Done
// list, and the Done number whichever filter is selected.
function renderWorkActivity(){
  if(currentFilter==='done')renderWork(lastWork);
  else renderWorkCounts();
}
function renderWork(list){
  lastWork=list;
  // reload bridge — overwritten by the next poll, including to empty.
  ccOpsCacheWrite(OPS_CACHE_WORK_KEY,lastWork);
  // "Done" is special: the fleet work array holds ONLY in-flight tasks, so a naive
  // status filter is always empty. Instead, source "Done" from the completed activity
  // events (the real completion history). All/Active/Review keep filtering the
  // in-flight list as before.
  var shown;
  if(currentFilter==='done'){shown=(typeof ccCompletedWorkItems==='function')?ccCompletedWorkItems(30):[];}
  else{shown=list.filter(workMatchesFilter);}
  // Scope is applied AFTER the status branch so it covers both sources — the
  // in-flight array and the completed-activity rows "Done" is built from. Both
  // carry github_username, so "Mine + Done" is as answerable as "Mine + Active".
  shown=shown.filter(workMatchesScope);
  // The search (#28672) applies last, to both sources as well.
  shown=shown.filter(workMatchesSearch);
  document.getElementById('work-count').textContent=shown.length+(shown.length===1?' item':' items');
  if(typeof renderWorkCounts==='function')renderWorkCounts();
  var el=document.getElementById('work-list');
  if(!shown.length){
    // An empty "Mine" is the one empty state that has a cause worth naming. For
    // an anonymous viewer it is not "no work" at all — it is "we don't know who
    // you are", so say that and reuse the Profile tab's .me-signin treatment
    // rather than reporting a fleet-wide fact about a list scoped to nobody.
    if(currentScope==='mine'&&!ccMeUsername){
      el.innerHTML='<div class="me-signin">'+ccSignInCTA('Sign in with GitHub')+' to see your own work here. '
        +'Switch back to <b>Everyone</b> for everything in flight across the hive.</div>';
      return;
    }
    var msg;
    if(workSearch){
      // Rows exist that the search hid, or none at all: either way, name the
      // text, so an empty list is not read as "no work".
      msg='No Fleet work matches &ldquo;'+esc(workSearchText)+'&rdquo;'+
        ((currentFilter!=='all'||currentScope!=='all')?' with the selected buttons.':'.')+
        (currentFilter==='done'?' Done searches the newest 30 completions.':'');
    }else if(currentScope==='hive'){
      msg=(currentFilter==='done')
        ?'Done lists contributor completions only; switch to Everyone.'
        :('No hive agent is holding an issue or PR'+(currentFilter!=='all'?' for this filter.':' right now.'));
    }else if(currentScope==='acting'){
      msg=(currentFilter==='done')
        ?'No completed tasks from a contributor acting as a hive agent yet.'
        :('No contributor acting as a hive agent has work'+(currentFilter!=='all'?' for this filter.':' in flight right now.'));
    }else if(currentScope==='contributor'){
      msg=(currentFilter==='done')
        ?'No completed contributor tasks yet — finished work will appear here.'
        :('No contributor work'+(currentFilter!=='all'?' for this filter.':' in flight right now.'));
    }else if(currentScope==='mine'){
      msg=(currentFilter==='done')
        ?'You have no completed tasks yet — finished work will appear here.'
        :('You have no work in flight'+(currentFilter!=='all'?' for this filter.':'.'));
    }else{
      msg=(currentFilter==='done')
        ?'No completed tasks yet — finished work will appear here.'
        :('No work items in flight'+(currentFilter!=='all'?' for this filter.':'.'));
    }
    el.innerHTML='<div class="ops-empty">'+msg+'</div>';return;
  }
  // opsPoll re-renders this list every 4s. Without preserving state, an open
  // "Prompt preview" <details> would slam shut on the next tick (the "opens then
  // closes ~2s later" bug). Snapshot which previews the user has expanded — keyed
  // by a stable data-wkey (repo#number, or title as a fallback) — and re-apply
  // the open attribute to the matching ones after the innerHTML swap. Stays open
  // until the user clicks the summary to close it, surviving every poll.
  var openKeys={};
  var priorDetails=el.querySelectorAll('details.prompt-preview[open]');
  for(var p=0;p<priorDetails.length;p++){var pk=priorDetails[p].getAttribute('data-wkey');if(pk)openKeys[pk]=true;}
  el.innerHTML=shown.map(function(w){
    if(w.who==='hive')return workHiveRowHTML(w);
    var who=w.github_username?('<span class="pill pill-idle">Contributor</span><span class="feed-role">'+ccPersonName(w.github_username)+'</span>'):'';
    var cli=w.cli_backend?(' &middot; '+esc(w.cli_backend)):'';
    var rework=workIsRework(w)?(' &middot; <span class="feed-role">'+workRepairLabel(w)+'</span>'):'';
    var acting=String(w.role||'').trim();
    var actingAs=acting?(' &middot; <span class="feed-role" title="This contributor relay is acting as the hive agent role '+esc(acting)+'">acting as '+esc(acting)+'</span>'):'';
    var since=w.started_at?rel(w.started_at):'';
    var started=since?(' &middot; <span title="'+esc(w.started_at)+'">started '+esc(since)+'</span>'):'';
    // #2539: read-only prompt preview. Show the exact prompt the agent runs plus
    // task metadata (repo/number/title). The server never puts the github_token in
    // prompt_preview, so this can never leak the credential.
    var labels=(w.labels&&w.labels.length)?('<div class="prompt-labels">'+w.labels.map(function(l){return '<span class="pill pill-idle">'+esc(l)+'</span>';}).join(' ')+'</div>'):'';
    var repoLabel=(w.repo||'')+(w.number?('#'+w.number):'');
    var wkey=repoLabel||(w.title||'');
    var wasOpen=openKeys[wkey]?' open':'';
    var preview=w.prompt_preview
      ?('<details class="prompt-preview" data-wkey="'+esc(wkey)+'"'+wasOpen+'><summary>Prompt preview</summary>'+labels+
        '<pre class="prompt-text">'+esc(w.prompt_preview)+'</pre>'+
        '<p class="ops-note">Read-only. This is the instruction the agent receives; the scoped GitHub token is delivered separately and is never shown here.</p></details>')
      :'';
    return '<div class="work-item"><div class="work-repo">'+ccIssueLinkHTML(w,repoLabel)+'</div>'+
      '<div class="work-title">'+esc(w.title||'(untitled task)')+'</div>'+
      '<div class="work-meta">'+statusPill(w.status)+who+actingAs+cli+rework+started+'</div>'+preview+'</div>';
  }).join('');
}
// ccModelAllowlistCell renders the "Model allowlist" row of the policy card.
// #24110 added the owner's readable names; #24279: once those are set, a
// contributor sees only the names (a raw /regex/ is unreadable and fills a
// phone screen), and the stored patterns sit behind a collapsed "Show patterns"
// for a viewer who can edit the hub settings (canEdit = adminEnabled, i.e.
// /api/role reported owner or read-write). With no readable names the row lists
// the names the server read out of the patterns (#24561). The server sends a
// /regex/ and model_names_warning only to a viewer who can edit the settings.
// #24637: a stored allowlist that is not enforced (Reject Unknown Models off)
// says so; an editor sees its readable names (allow_model_names) with the
// patterns behind the same collapsed toggle, never a raw /regex/ inline.
function ccModelAllowlistCell(p,canEdit){
  function list(a){return (a&&a.length)?a.map(esc).join(', '):'&mdash;';}
  var strict=p.reject_unknown_models?'strict &middot; ':'';
  var n=p.model_notice;
  var stored=(canEdit&&p.allow_models&&p.allow_models.length)
    ?' <details class="ops-model-patterns"><summary class="ops-note">Show patterns</summary><span class="ops-note">'+list(p.allow_models)+'</span></details>'
    :'';
  var warning=(canEdit&&p.model_names_warning)
    ?'<div class="ops-note">'+esc(p.model_names_warning)+' <a href="/#settings/hub.contribute_accepted_model_names[]">Open this setting</a></div>'
    :'';
  if(n&&n.models_enforced&&n.model_guidance){
    var examples=n.models&&n.models.length?' Examples of accepted model patterns: '+list(n.models):'';
    return strict+esc(n.model_guidance)+examples+stored+warning;
  }
  if(n&&n.models_enforced&&n.models&&n.models.length){
    return strict+list(n.models)+(list(n.models)===list(p.allow_models)?'':stored)+warning;
  }
  if(p.allow_models&&p.allow_models.length&&!(n&&n.models_enforced)){
    var off='not enforced (Reject Unknown Models is off)';
    if(!canEdit)return off+': '+list(p.allow_models);
    return off+(p.allow_model_names&&p.allow_model_names.length?': '+list(p.allow_model_names):'')+stored;
  }
  return strict+list(p.allow_models);
}
function renderPolicy(p){
  var el=document.getElementById('policy-body');
  if(!p){el.innerHTML='<div class="ops-empty">Policy unavailable.</div>';return;}
  // Keep the queue play/pause in sync every poll tick — this is what makes the
  // two surfaces converge even when the change came from elsewhere (the other
  // tab, another operator, a page that hasn't loaded adminHub yet). If adminHub
  // is already loaded, prefer it (freshest, updated synchronously on toggle);
  // otherwise fall back to this read-only policy snapshot so a read viewer (who
  // never loads adminHub) still sees the correct paused/active status.
  renderQueueSuspendControl(adminHub?!!adminHub.contribute_suspended:!!p.suspended);
  function list(a){return (a&&a.length)?a.map(esc).join(', '):'&mdash;';}
  function repoFilterList(filters){
    var keys=Object.keys(filters||{}).sort();
    if(!keys.length)return '&mdash;';
    return keys.map(function(repo){
      var f=filters[repo]||{};
      return '<div><strong>'+esc(repo)+'</strong>: titles '+esc(f.titles_mode||'deny')+' '+list(f.deny_titles)+
        '; authors '+esc(f.authors_mode||'deny')+' '+list(f.deny_authors)+
        '; labels '+esc(f.labels_mode||'deny')+' '+list(f.deny_labels)+'</div>';
    }).join('');
  }
  var rows=[
    ['Contribute queue',p.suspended?'<span class="pill pill-blocked">suspended</span>':'<span class="pill pill-passed">active</span>'],
    ['Title filter',esc(p.titles_mode||'deny')+': '+list(p.deny_titles)],
    ['Author filter',esc(p.authors_mode||'deny')+': '+list(p.deny_authors)],
    /* The canonical label list lives in deny_labels in BOTH modes (the mode name is
       legacy; the backend filter reads deny_labels regardless of mode). Reading
       allow_labels in allow-mode showed an empty list even when a real allow-list
       was configured (the source of the "Allow: (nothing)" + empty-queue confusion). */
    ['Label filter',esc(p.labels_mode||'deny')+': '+list(p.deny_labels)],
    ['Model allowlist',ccModelAllowlistCell(p,adminEnabled)],
    ['Reasoning-effort floor',p.min_reasoning_effort?(p.reject_unknown_effort?'strict &middot; ':'')+'&ge; '+esc(p.min_reasoning_effort):'none'],
    ['Skip assigned-to-others',p.skip_assigned_to_others?'yes':'no'],
    ['Repo filter overrides',repoFilterList(p.repo_filters)],
    ['Disabled tiers',list(p.disabled_tiers)],
    ['Disabled repos',list(p.disabled_repos)],
    ['Assignable agent roles',list(p.agent_role_assignable_roles)],
    ['Privileged agent-role grants',list(p.agent_role_grantable_roles)],
    ['Auto-promote at',esc(p.auto_promote_at)+' tasks that produced a PR &rarr; contributor'],
    ['Trusted at','~'+esc(p.trusted_at)+' PR tasks, then granted by a maintainer']
  ];
  el.innerHTML=rows.map(function(r){return '<div class="policy-row"><span class="policy-key">'+r[0]+'</span><span class="policy-val">'+r[1]+'</span></div>';}).join('')+
    '<p class="ops-note">Promotion counts completions that reported a pull request (not bare completed tasks). Auto-promotion only lifts newcomer &rarr; contributor; the trusted tier is granted by an operator, not unlocked automatically.</p>';
}
// safeRender runs one panel render in isolation: a throw in one panel must NOT
// prevent the others from hydrating (regression #2574 left all three stuck when a
// single render threw). Errors are logged, never silently swallowed.
function safeRender(name,fn){try{fn();}catch(e){console.error('opsPoll render failed: '+name,e);}}
// ── Contributor run history (#7317) ───────────────────────────────────────
// Renders GET /api/contribute/runs?username=<u> for one login. Deliberately not
// on the opsPoll cadence: it is a lookup the operator asks for, and a stale
// answer is re-fetched with one click. ccRunsUser remembers the last lookup so
// the fleet-row link and the form share one path.
var ccRunsUser='';
// #22612: the contributor's shared launcher/relay console diagnostics, from
// the same GET /api/logs/read the admin MCP log_read wraps, so the view, the
// download and MCP return the same records under the same read-write gate.
function ccConsoleLinks(user,task){
  if(!user)return '';
  var q='/api/logs/read?source=contributor-console&contributor='+encodeURIComponent(user)+(task?'&task='+encodeURIComponent(task):'');
  return 'console diagnostics: <a href="'+esc(q+'&format=text')+'" target="_blank" rel="noopener noreferrer">view</a> &middot; <a href="'+esc(q+'&download=1&format=text')+'">download</a> &middot; <a href="'+esc(q+'&download=1&format=jsonl')+'">jsonl</a>';
}
function ccFmtDuration(sec){
  if(typeof sec!=='number'||!(sec>0))return '';
  if(sec<60)return Math.round(sec)+'s';
  var m=Math.round(sec/60);if(m<60)return m+'m';
  var h=Math.floor(m/60);return h+'h '+(m%%60)+'m';
}
function ccScenarioLabel(sc){
  var map={verdict_complete:'completed on its own verdict',idle_complete:'completed via idle fallback',headless_complete:'completed (headless)',
    env_failure:'environment failure',task_failure:'failed on the work',unspecified_failure:'failed (unspecified)',
    abandoned_handback:'handed back (relay asked for new work)',abandoned_disconnect:'handed back (connection lost)',abandoned_release:'released by the contributor (no failure)',abandoned_other:'handed back'};
  return map[sc]||(sc||'').replace(/_/g,' ');
}
// ccModelEvidenceFailTip (#18721) is the tooltip on a wall post's "failed"
// model-evidence figure: the model's runs split by scenario (labelled as in the
// run history above), then its failed runs by kind, so a high failure figure
// reads as "the contributors' environments" or "the work". Plain text for a
// title attribute; empty when the server sent no split (an older hub).
function ccModelEvidenceFailTip(me){
  var sc=(me&&me.scenarios)||{},lines=[];
  var order=['verdict_complete','idle_complete','headless_complete','env_failure','task_failure','unspecified_failure','abandoned_handback','abandoned_disconnect','abandoned_release','abandoned_other'];
  Object.keys(sc).filter(function(k){return order.indexOf(k)<0;}).sort().forEach(function(k){order.push(k);});
  order.forEach(function(k){if(sc[k])lines.push(ccScenarioLabel(k)+': '+sc[k]);});
  var fk=me&&me.failure_kinds;
  if(fk&&((fk.environment||0)+(fk.task||0)+(fk.unspecified||0))>0){
    lines.push('Failed runs by kind: environment '+(fk.environment||0)+' \u00b7 task '+(fk.task||0)+' \u00b7 unspecified '+(fk.unspecified||0));
  }
  return lines.join('\n');
}
// ccAuthorLink (#24967) is a login's GitHub profile link, as the rework row's
// author note shows it.
function ccAuthorLink(login){
  return '<a href="https://github.com/'+esc(login)+'" target="_blank" rel="noopener noreferrer">@'+esc(login)+'</a>';
}
// ccPRAuthorNote (#24967) is the muted note after a rework row's PR link:
// whose PR the run reworked. A rerouted fix says where it came from; the
// history's own contributor gets "(own PR)"; another author is linked; a
// record with no author for that PR (written before the field existed, or a
// PR whose author the hive never learned) shows nothing extra.
function ccPRAuthorNote(r,idx,user){
  var from=(r.pr_rerouted_from||[])[idx];
  if(from)return ' <span class="run-pr-author">&middot; rerouted from '+ccAuthorLink(from)+'</span>';
  var a=(r.pr_authors||[])[idx];
  if(!a)return '';
  if(user&&a.toLowerCase()===user.toLowerCase())return ' <span class="run-pr-author">(own PR)</span>';
  return ' <span class="run-pr-author">&middot; PR by '+ccAuthorLink(a)+'</span>';
}
// ccModelsUsedNote (#25038) renders a run's models_used breakdown: the
// models beyond the recorded one — mostly subagents — with their turn
// counts, so a run's model line says what else worked on it. '' when the
// relay reported no breakdown (an older relay, or a backend whose
// transcripts expose no models), and when the breakdown names no model
// besides the recorded one.
function ccModelsUsedNote(r){
  var rows=(r&&r.models_used)||[];
  var main=String((r&&r.model)||'').trim();
  var parts=[];
  rows.forEach(function(m){
    if(!m||!m.model)return;
    var name=String(m.model).trim();
    if(!name||(main&&name===main))return;
    var t=Number(m.turns||0);
    if(!(t>0))return;
    var sub=Number(m.subagent_turns||0);
    parts.push(esc(name)+' &middot; '+t+' turn'+(t===1?'':'s')+(sub===t?' (subagents)':(sub>0?' ('+sub+' subagent)':'')));
  });
  return parts.length?('models used: '+parts.join(', ')):'';
}
function ccRenderRuns(user,data,target){
  // target: the person panel (#24414) renders the same rows into its own list.
  var el=target||document.getElementById('runs-list'),cnt=target?null:document.getElementById('runs-count');
  if(!el)return;
  var runs=(data&&data.runs)||[];
  var days=data&&typeof data.window_days==='number'?data.window_days:7;
  var reworkRows=runs.filter(function(r){return r.kind==='fix-pr';});
  var reworkCount=reworkRows.length;
  // #24967: split the rework count by whose PRs the runs reworked. A run is
  // own only when every PR with a known author is the history's own
  // contributor; runs whose records predate the field count in neither
  // bucket, and the split is left off when no run has a known author.
  var ownCount=0,otherCount=0;
  reworkRows.forEach(function(r){
    var known=(r.pr_authors||[]).filter(function(a){return a;});
    if(!known.length)return;
    var own=true;
    for(var i=0;i<known.length;i++){if(known[i].toLowerCase()!==(user||'').toLowerCase()){own=false;break;}}
    if(own)ownCount++;else otherCount++;
  });
  var reworkLabel=reworkCount+' rework';
  if(ownCount||otherCount)reworkLabel+=' ('+ownCount+' own PR'+(ownCount===1?'':'s')+', '+otherCount+' for others)';
  if(cnt)cnt.textContent=runs.length+' run'+(runs.length===1?'':'s')+' \u00b7 '+(days?days+'d':'all available')+
    ' ('+(runs.length-reworkCount)+' issue, '+reworkLabel+')';
  var html='<div class="run-pane-note">Rework from before this hive started recording it is not included.</div>';
  if(!runs.length){el.innerHTML=html+'<div class="ops-empty">No runs recorded for <b>'+esc(user)+'</b>'+(days?' in the last '+esc(days)+' days':'')+'.</div>';return;}
  // Only say the pane is withheld when there is something it would have shown
  // — a list of clean completions has no pane to miss.
  var diagnosable=runs.some(function(r){return r.outcome==='failed'||r.outcome==='abandoned'||r.no_result;});
  if(diagnosable&&data&&data.pane_tail_visible===false){
    html+='<div class="run-pane-note">Terminal output at the moment each run stopped is shown to this hive&rsquo;s owner and read-write viewers only.</div>';
  }
  html+=runs.map(function(r,i){
    var oc=r.outcome||'';
    // #24003: a completion with nothing behind it (no PR, no verdict) is not
    // shown as a green COMPLETED; the outcome on the wire stays "completed".
    var ocLabel=oc,ocClass=oc;
    if(r.no_result){ocLabel='no result';ocClass='noresult';}
    var rework=r.kind==='fix-pr',taskHtml;
    if(rework){
      taskHtml=(r.fix_prs||[]).map(function(ref,idx){
        var m=/^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#([1-9][0-9]*)$/.exec(ref);
        return (m?('<a href="https://github.com/'+esc(m[1])+'/pull/'+esc(m[2])+'" target="_blank" rel="noopener noreferrer">'+esc(ref)+'</a>'):esc(ref))+ccPRAuthorNote(r,idx,user);
      }).join(', ')||esc(r.task_id||'');
    }else{
      var taskTxt=r.repo?(esc(r.repo)+(r.number?'#'+esc(r.number):'')):esc(r.task_id||'');
      var taskURL=ccIssueURL(r);
      taskHtml=taskURL?('<a href="'+esc(taskURL)+'" target="_blank" rel="noopener noreferrer">'+taskTxt+'</a>'):taskTxt;
    }
    var bits=[];
    if(rework)bits.push(r.fix_push==='pushed'?'pushed':r.fix_push==='not_pushed'?'not pushed':r.fix_push==='refused'?'push refused':'push unknown');
    if(r.duration_s)bits.push(ccFmtDuration(r.duration_s));
    var rc=r.run_config;
    if(rc&&!rc.legacy&&rc.summary){
      if(rc.mode==='solo'){
        // #22390: the effort shows with its provenance, and a legacy
        // "default" with no source reads default-legacy, never observed.
        bits.push((rc.executor_model?ccModelWithSource(r,rc.executor_model):'unknown')+(rc.executor_effort?(' ('+ccEffortWithSource({effort:rc.executor_effort,effort_source:r.effort_source})+')'):''));
      }else{
        bits.push(esc(rc.summary));
      }
    }else{
      // A legacy model may be the planner, not the executor; missing roles
      // must not make an assisted run look like a solo run of that model.
      var recorded=r.model?('recorded model: '+ccModelWithSource(r)):esc(r.backend||'');
      var advisor=ccAdvisorLabel(r);
      if(advisor)recorded+=(recorded?' + ':'')+advisor;
      bits.push((recorded?recorded+' | ':'')+(rc&&rc.legacy?'legacy / ':'')+'configuration unknown');
    }
    // #25038: what else the run's session worked on, subagents included.
    var mu=ccModelsUsedNote(r);
    if(mu)bits.push('<span class="run-models-used">'+mu+'</span>');
    if(r.ts)bits.push(esc(rel(r.ts)));
    var reason=r.reason||r.verdict_reason||'';
    var kind=r.failure_kind&&r.failure_kind!=='unspecified'?('<b>'+esc(r.failure_kind)+'</b> &middot; '):'';
    var pr=r.pr_url?('<div class="run-reason"><a href="'+esc(r.pr_url)+'" target="_blank" rel="noopener noreferrer">'+esc(r.pr_url)+'</a></div>'):'';
    var cons=(data&&data.pane_tail_visible===true)?('<div class="run-reason">'+ccConsoleLinks(user,r.task_id)+'</div>'):'';
    var pane=(r.pane_tail&&r.pane_tail.length)?('<details class="clanker-pane"><summary>terminal when it stopped &middot; '+r.pane_tail.length+' line'+(r.pane_tail.length===1?'':'s')+'</summary><pre>'+esc(r.pane_tail.join('\n'))+'</pre></details>'):'';
    var reworkBadge=rework?'<span class="run-outcome">rework</span>':'';
    return '<div class="run-item"><div class="run-head">'+reworkBadge+'<span class="run-outcome '+esc(ocClass)+'">'+esc(ocLabel)+'</span><span class="run-task">'+taskHtml+'</span><span class="run-meta">'+bits.join(' &middot; ')+'</span></div>'+
      '<div class="run-reason" title="'+esc(ccScenarioLabel(r.scenario))+'">'+kind+(reason?esc(reason):esc(ccScenarioLabel(r.scenario)))+'</div>'+pr+pane+cons+'</div>';
  }).join('');
  el.innerHTML=html;
}
// ── Person panel (#24414) ───────────────────────────────────────────────────
// Clicking a contributor's name (Fleet, Fleet work, Live Activity, rankings)
// opens a drawer with that login's contribution tiles, the same ones "Your
// contribution" shows, and their recent runs. It reads only what is already
// public per login: GET /api/contribute/contributor (the /me builder) and
// GET /api/contribute/runs, which keeps pane output owner/read-write only. The
// Message action is the existing owner one. The run-history Look up is untouched.
var ccPersonUser='';
function ccPersonName(user){
  return '<span class="person-link" role="button" tabindex="0" data-person="'+esc(user)+'" title="Show '+esc(user)+'&rsquo;s contribution summary">'+esc(user)+'</span>';
}
function ccPersonPanel(){
  var el=document.getElementById('person-panel');
  if(el)return el;
  el=document.createElement('aside');
  el.id='person-panel';el.className='person-panel';el.hidden=true;
  el.setAttribute('role','dialog');el.setAttribute('aria-label','Contributor summary');
  document.body.appendChild(el);
  return el;
}
function ccClosePersonPanel(){
  var el=document.getElementById('person-panel');
  if(el)el.hidden=true;
  ccPersonUser='';
}
function ccOpenPersonPanel(user){
  user=(user||'').trim().replace(/^@/,'');
  if(!user)return;
  var el=ccPersonPanel();
  ccPersonUser=user;
  var q=encodeURIComponent(user);
  el.hidden=false;
  el.innerHTML='<div class="person-panel__head"><h3>'+esc(user)+'</h3><button type="button" class="hv-btn btn-secondary btn-sm" data-person-close="1" aria-label="Close">&times;</button></div>'
    +'<div class="person-panel__links"><a href="https://github.com/'+q+'" target="_blank" rel="noopener noreferrer">GitHub profile</a>'
    +'<a href="/contribute/dossier/'+q+'">Dossier</a></div>'
    +(adminEnabled?'<div class="admin-actions"><button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-person-message="'+esc(user)+'">Message '+esc(user)+'</button></div>':'')
    +'<div id="person-summary"><div class="ops-empty">Loading summary&hellip;</div></div>'
    +'<h4>Recent runs</h4><div id="person-runs"><div class="ops-empty">Loading runs for '+esc(user)+'&hellip;</div></div>';
  fetch('/api/contribute/contributor?username='+q)
    .then(function(r){if(!r.ok)throw new Error('HTTP '+r.status);return r.json();})
    .then(function(d){
      if(ccPersonUser!==user)return;
      var box=document.getElementById('person-summary');if(!box)return;
      if(!d||d.has_profile===false){box.innerHTML='<div class="ops-empty"><b>'+esc(user)+'</b> has no contributor tasks on this hive yet.</div>';return;}
      var tier=d.trust_tier?('<div class="ops-note">'+esc(ccTierLabel(d.trust_tier))+'</div>'):'';
      box.innerHTML=tier+'<div class="cc-mine">'+ccMineTilesHTML(d)+'</div><span class="spark spark-inline" id="spark-person" title="Completions per hour, last 7 days"></span>';
      var pud=ccMetrics&&ccMetrics.per_user_done,series=null;
      if(pud){for(var k in pud){if(Object.prototype.hasOwnProperty.call(pud,k)&&k.toLowerCase()===user.toLowerCase()){series=pud[k];break;}}}
      if(series)setSpark('spark-person',series,SPARK_W,SPARK_H,getComputedStyle(document.documentElement).getPropertyValue('--status-ok').trim()||'currentColor');
    })
    .catch(function(err){var box=document.getElementById('person-summary');if(box&&ccPersonUser===user)box.innerHTML='<div class="ops-empty">Could not load the summary for '+esc(user)+' ('+esc(err.message)+').</div>';});
  fetch('/api/contribute/runs?username='+q+'&days=7&limit=50')
    .then(function(r){if(!r.ok)throw new Error('HTTP '+r.status);return r.json();})
    .then(function(d){var box=document.getElementById('person-runs');if(box&&ccPersonUser===user)ccRenderRuns(user,d,box);})
    .catch(function(err){var box=document.getElementById('person-runs');if(box&&ccPersonUser===user)box.innerHTML='<div class="ops-empty">Could not load runs for '+esc(user)+' ('+esc(err.message)+').</div>';});
}
document.addEventListener('click',function(e){
  var t=e.target;if(!t||!t.closest)return;
  if(t.closest('[data-person-close]')){ccClosePersonPanel();return;}
  var msg=t.closest('[data-person-message]');
  if(msg){if(adminEnabled){var u=msg.getAttribute('data-person-message');ccToggleMessageForm(u,u,msg);}return;}
  var p=t.closest('[data-person]');
  if(!p||e.button||e.metaKey||e.ctrlKey||e.shiftKey||e.altKey)return;
  e.preventDefault();
  ccOpenPersonPanel(p.getAttribute('data-person'));
});
document.addEventListener('keydown',function(e){
  if(e.key==='Escape'&&ccPersonUser){ccClosePersonPanel();return;}
  if((e.key==='Enter'||e.key===' ')&&e.target&&e.target.getAttribute&&e.target.getAttribute('role')==='button'&&e.target.hasAttribute('data-person')){
    e.preventDefault();ccOpenPersonPanel(e.target.getAttribute('data-person'));
  }
});
function ccLookupRuns(user){
  user=(user||'').trim().replace(/^@/,'');
  var input=document.getElementById('runs-user');
  if(input&&input.value!==user)input.value=user;
  ccRenderRunsMessageAction(user);
  // One lookup fills both cards (#7330): the relay's side and the hub's side of
  // the same session. Hoisted declaration, so order in the file does not matter.
  ccLookupDecisions(user);
  var el=document.getElementById('runs-list');
  if(!user){if(el)el.innerHTML='<div class="ops-empty">Enter a contributor&rsquo;s GitHub login.</div>';return;}
  ccRunsUser=user;
  if(el)el.innerHTML='<div class="ops-empty">Loading runs for '+esc(user)+'&hellip;</div>';
  fetch('/api/contribute/runs?username='+encodeURIComponent(user)+'&days=7&limit=50')
    .then(function(r){if(!r.ok)throw new Error('HTTP '+r.status);return r.json();})
    .then(function(d){if(ccRunsUser!==user)return;ccRenderRuns(user,d);})
    .catch(function(err){if(el)el.innerHTML='<div class="ops-empty">Could not load runs for '+esc(user)+' ('+esc(err.message)+').</div>';});
}
onEl('runs-lookup','submit',function(e){e.preventDefault();var i=document.getElementById('runs-user');ccLookupRuns(i?i.value:'');});
function ccRenderRunsMessageAction(user){
  var el=document.getElementById('runs-message-actions');if(!el)return;
  user=(user||'').trim().replace(/^@/,'');
  if(!adminEnabled||!user){el.innerHTML='';return;}
  el.innerHTML='<div class="admin-actions"><button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-user="'+esc(user)+'" data-role="message-runs">Message '+esc(user)+'</button></div><div id="runs-message-form"></div>';
}
onEl('runs-message-actions','click',function(e){var b=e.target;if(!adminEnabled||!b||b.getAttribute('data-role')!=='message-runs')return;ccToggleMessageForm(b.getAttribute('data-user'),b.getAttribute('data-user'),b);});

function ccOperatorMessageStatus(c){
  var msgs=(c&&c.operator_messages)||[]; if(!msgs.length)return '';
  var pending=0,acked=0,delivered=0;
  msgs.forEach(function(m){if(m.acknowledged_at)acked++;else pending++; if(m.delivered_at)delivered++;});
  var txt=(pending?pending+' pending':'acked')+(delivered?' · delivered':'');
  return '<span class="op-msg-state" title="Operator messages">'+esc(txt)+'</span>';
}
function ccCloseMessageForm(form){
  form.remove();
  if(ccDeferredClankers!==null)renderClankers(ccDeferredClankers);
}
function ccToggleMessageForm(cid,user,btn){
  var host=(btn&&btn.getAttribute('data-role')==='message-runs')?document.getElementById('runs-message-form'):(btn&&btn.parentNode);
  if(!host)return;
  var old=host.querySelector('.op-msg-form'); if(old){ccCloseMessageForm(old);return;}
  var target=cid||user;
  var form=document.createElement('div'); form.className='op-msg-form';
  form.innerHTML='<textarea maxlength="1000" placeholder="Short note for '+esc(user)+'"></textarea><button type="button" class="hv-btn btn-secondary btn-sm admin-act">Send</button>';
  form.querySelector('button').addEventListener('click',function(){
    var text=form.querySelector('textarea').value;
    fetch('/api/contribute/operators/message',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({contributor:target,text:text})})
      .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
      .then(function(x){if(x.ok){toast('Message sent to '+user,true);ccCloseMessageForm(form);opsPoll();ccLoadOperatorMessages();}else{toast((x.d&&x.d.error)||'Message failed',false);}})
      .catch(function(){toast('Message failed',false);});
  });
  host.appendChild(form);
}

// ── Hub decisions (#7330, item 4 of #7317) ────────────────────────────────
// The other half of the run history: what the HUB did, not what the relay
// reported. Driven by the same login lookup — the operator asks one question.
//
// Gated owner/read-write server-side, so a 403 is an EXPECTED answer for a
// read-only viewer and renders as a gate notice. It must not read as a failure:
// this card sits directly under one a read-only viewer CAN use, and "could not
// load" there would look like the hive was broken.
var ccDecUser='';
function ccDecisionLabel(ev){
  var map={stale_gen_rejected:'a report was fenced as stale \u2014 the relay believed it reported; the hub did not accept it',
    unassigned_ignored:'a terminal report arrived for a task this connection did not hold',
    abandoned:'a held task ended with no terminal report',
    resume_rejected:'a resume was refused \u2014 no matching server-issued lease',
    lease_expired:'the hub auto-released the task after its lease went unrenewed',
    no_evidence_release:'the hub released the claim: the lease kept renewing but no sign of work appeared on the item',
    refused:'the hub declined to hand out work',
    handed_back:'the task was handed back (or its pause hold ran out) \u2014 no failure booked'};
  return map[ev]||(ev||'').replace(/_/g,' ');
}
function ccRenderDecisions(user,data){
  var el=document.getElementById('decisions-list'),cnt=document.getElementById('decisions-count');
  if(!el)return;
  var items=(data&&data.decisions)||[];
  if(cnt)cnt.textContent=items.length?(items.length+' decision'+(items.length===1?'':'s')):'';
  // "since" is the hub's start time. Saying it is what makes an empty list
  // legible as "nothing since boot" rather than "nothing ever happened".
  var since=data&&data.since?('<div class="dec-note">In memory only \u2014 the hub has been recording since '+esc(rel(data.since))+'. A restart empties this.</div>'):'';
  if(!items.length){
    el.innerHTML=since+'<div class="ops-empty">The hub recorded no decisions about <b>'+esc(user)+'</b>'+(data&&data.since?' since it started':'')+'.</div>';
    return;
  }
  el.innerHTML=since+items.map(function(d){
    var ev=d.event||'';
    var taskTxt=d.repo?(esc(d.repo)+(d.number?'#'+esc(d.number):'')):esc(d.task_id||'');
    var taskURL=ccIssueURL(d);
    var taskHtml=taskTxt?(taskURL?('<a href="'+esc(taskURL)+'" target="_blank" rel="noopener noreferrer">'+taskTxt+'</a>'):taskTxt):'';
    var meta=d.ts?esc(rel(d.ts)):'';
    var detail=d.detail?esc(d.detail):ccDecisionLabel(ev);
    return '<div class="dec-item"><div class="dec-head"><span class="dec-event '+esc(ev)+'">'+esc(ev.replace(/_/g,' '))+'</span><span class="dec-task">'+taskHtml+'</span><span class="dec-meta">'+meta+'</span></div>'+
      '<div class="dec-detail" title="'+esc(ccDecisionLabel(ev))+'">'+detail+'</div></div>';
  }).join('');
}
function ccLookupDecisions(user){
  var el=document.getElementById('decisions-list'),cnt=document.getElementById('decisions-count');
  if(cnt)cnt.textContent='';
  if(!el)return;
  if(!user){el.innerHTML='<div class="ops-empty">Look up a contributor above to see what the hub decided about them.</div>';return;}
  ccDecUser=user;
  el.innerHTML='<div class="ops-empty">Loading hub decisions for '+esc(user)+'&hellip;</div>';
  return fetch('/api/contribute/decisions?username='+encodeURIComponent(user)+'&limit=100',{headers:{'Accept':'application/json'}})
    .then(function(r){
      if(r.status===401)throw new Error('Sign in to view hub decisions, then retry the lookup');
      if(r.status===403){var e=new Error('forbidden');e.gated=true;throw e;}
      if(!r.ok)throw new Error('HTTP '+r.status);
      // Proxies and older deployments can return a login page or HTML fallback
      // with status 200. Do not expose a JSON parser error or call it no decisions.
      var contentType=(r.headers.get('Content-Type')||'').split(';')[0].trim().toLowerCase();
      if(contentType!=='application/json'){
        throw new Error(r.redirected?'The request was redirected instead of returning decisions. Sign in again if needed, then retry; if this persists, ask the hive operator to check API routing':'The hub decisions API returned an unexpected response. Ask the hive operator to check the deployed version and API routing');
      }
      return r.json().catch(function(){throw new Error('The hub decisions API returned invalid JSON. Retry the lookup or contact the hive operator');});
    })
    .then(function(d){
      if(ccDecUser!==user)return;
      if(!d||!Array.isArray(d.decisions))throw new Error('The hub decisions API returned an unexpected response. Ask the hive operator to check the deployed version and API routing');
      ccRenderDecisions(user,d);
    })
    .catch(function(err){
      if(ccDecUser!==user)return;
      if(err&&err.gated){
        el.innerHTML='<div class="ops-empty">Hub decisions are visible to the hive&rsquo;s owner and read-write users. They carry the hub&rsquo;s internal protocol state &mdash; generation numbers, lease identity, configured rate limits &mdash; so the endpoint refuses rather than serving a stripped list.</div>';
        return;
      }
      el.innerHTML='<div class="ops-empty">Could not load hub decisions for '+esc(user)+' ('+esc(err.message)+').</div>';
    });
}

var adminTokenLastPoll=0;
var opsPollTimer;
async function opsPoll(){
  if(adminEnabled&&Date.now()-adminTokenLastPoll>60000){adminTokenLastPoll=Date.now();adminLoadTokens();}
  try{
    var res=await fetch('/api/contribute/fleet');
    var data=await res.json();
    syncGrantableAgentRoles(data&&data.policy);
    syncAssignableAgentRoles(data&&data.policy);
    // Each panel renders independently — one failing does not block the others.
    clankerLastList=(data&&data.clankers)||[];
    safeRender('clankers',function(){renderClankers(clankerLastList);});
    safeRender('work',function(){renderWork((data&&data.work)||[]);});
    safeRender('policy',function(){renderPolicy(data&&data.policy);});
    // Cooldown / in-flight tallies (#2649 companion): stash the read-only counts
    // from the fleet payload so the ready-queue header can annotate "N ready" with
    // "M in cooldown / K in flight", and the Management cooldown control can show
    // how many issues are currently cooling down. Coerced to a number; a missing
    // field stays 0. A re-render picks up the fresh values.
    ccCooldownCount=(data&&typeof data.cooldown_count==='number')?data.cooldown_count:0;
    ccInFlightCount=(data&&typeof data.in_flight_count==='number')?data.in_flight_count:0;
    ccHeldCount=(data&&typeof data.held_count==='number')?data.held_count:0;
    // #19078: umbrella / owner-only issues are never offered to a contributor; the
    // queue header says how many, so "N workable" is not mistaken for the whole backlog.
    ccUmbrellaCount=(data&&typeof data.umbrella_count==='number')?data.umbrella_count:0;
    ccHumanOnlyCount=(data&&typeof data.human_only_count==='number')?data.human_only_count:0;
    safeRender('queue-counts',function(){if(typeof ccRenderQueue==='function')ccRenderQueue();});
    safeRender('cooldown-count',function(){if(typeof ccRenderCooldownCount==='function')ccRenderCooldownCount();});
  }catch(e){
    // fetch/parse failed — log so the "Loading…" placeholders are diagnosable, and
    // fall through to reschedule so a transient failure self-heals on the next poll.
    console.error('opsPoll fetch failed',e);
  }
  // Persistent hourly sparklines (#persistent-history). Independent of the fleet
  // fetch above (its own try/catch inside ccMetricsPoll) so a metrics hiccup never
  // stalls the panels. Hourly data on the opsPoll cadence is plenty — no fast timer.
  ccMetricsPoll();
  // "Your contribution" (#6543). Self-throttled to 30s inside ccLoadMine, so
  // calling it on every 4s tick costs one request per half-minute; keeping the
  // call here means the tile row refreshes as the viewer's own tasks land.
  try{ccLoadMine();}catch(e){console.error('contribution stats poll failed',e);}
  try{ccLoadAssignments();}catch(e){console.error('assignments poll failed',e);}
  var tab=document.getElementById('tab-ops');
  // One loop only: every admin action calls opsPoll once more.
  if(tab&&tab.classList.contains('active')){clearTimeout(opsPollTimer);opsPollTimer=setTimeout(opsPoll,4000);}
}

// ── Operator messages addressed to the signed-in contributor ────────────────
function ccRenderOperatorMessages(messages){
  var mounts=[document.getElementById('operator-message-banner-ops'),document.getElementById('operator-message-banner-profile')];
  messages=(messages||[]).filter(function(m){return m&&!m.acknowledged_at;});
  var html='';
  if(messages.length){
    html=messages.map(function(m){return '<div class="op-msg-banner"><b>Message from the hive operator</b><pre>'+esc(m.text||'')+'</pre><div class="op-msg-actions"><input class="op-msg-reply" data-id="'+esc(m.id)+'" placeholder="Optional short reply"><button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-role="ack-operator-message" data-id="'+esc(m.id)+'">Acknowledge</button></div></div>';}).join('');
  }
  mounts.forEach(function(el){if(el)el.innerHTML=html;});
}
function ccLoadOperatorMessages(){
  fetch('/api/contribute/operators/message').then(function(r){if(r.status===401||r.status===403)return {messages:[]}; if(!r.ok)throw new Error('HTTP '+r.status); return r.json();})
    .then(function(d){ccRenderOperatorMessages(d&&d.messages);}).catch(function(){});
}
function ccAckOperatorMessage(id,reply){
  fetch('/api/contribute/operators/message/ack',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id:id,reply:reply||''})})
    .then(function(r){return r.json().then(function(d){return{ok:r.ok,d:d};});})
    .then(function(x){if(x.ok){toast('Message acknowledged',true);ccLoadOperatorMessages();opsPoll();}else{toast((x.d&&x.d.error)||'Acknowledge failed',false);}})
    .catch(function(){toast('Acknowledge failed',false);});
}
document.addEventListener('click',function(e){var b=e.target;if(!b||b.getAttribute('data-role')!=='ack-operator-message')return;var id=b.getAttribute('data-id')||'';var wrap=b.closest('.op-msg-banner');var inp=wrap&&wrap.querySelector('.op-msg-reply');ccAckOperatorMessage(id,inp?inp.value:'');});
try{ccLoadOperatorMessages();}catch(e){}

// ══ Operations command center: live SSE stream driving the ready-work queue, the
//    task-assign travel animation, the dev-log narration, achievements, and army
//    enter/leave motion. All from REAL events (ActivityEntry + ActionableIssues).
//    Degrades gracefully: if EventSource is unsupported or the stream drops, we
//    fall back to polling /api/contribute/queue so the tab still works. ═════════
var ccStarted=false;
var ccQueue=[];            // current ready-work items (top = next up)
var ccLogLines=[];         // dev-log scrollback
var ccLogCap=60;           // capped scrollback length
var ccEs=null;             // EventSource handle
var ccQueuePollTimer=null; // queue poll timer (fast while the stream is down, slow while it is open)
// The event stream carries the ready-work queue ONCE, in its hello frame; the
// server never pushes a later queue. So the queue is polled on both transports:
// every CC_QUEUE_POLL_MS while the stream is down and every CC_QUEUE_LIVE_POLL_MS
// while it is open. Stopping the poll on open left a tab whose stream stayed up
// showing the queue it connected with for hours: issues closed since, and the
// labels they were filed with.
var CC_QUEUE_POLL_MS=6000;
var CC_QUEUE_LIVE_POLL_MS=30000;
var ccStreamOpen=false;    // the event stream is open (set by onopen, cleared by onerror)
var ccKnownClankers={};    // username -> true, for enter/leave detection
// ccKnownQueueKeys tracks the queue-item keys (repo#number) present in the PREVIOUS
// row render so the cc-popin enter animation only plays for GENUINELY-new arrivals —
// mirroring ccKnownClankers for the fleet list. Without it, every poll re-render
// replayed the enter animation on EVERY row and the whole queue "blinked". Rebuilt
// at the end of each row render from the items actually painted.
var ccKnownQueueKeys={};
// ccQueueRenderDeferred is set when a poll re-render was SKIPPED because a ⋯ menu /
// "Move to #" dialog was open (a rebuild would wipe the open menu mid-interaction).
// ccCloseQueueMenus replays one render when it flips true, so the queue catches up to
// the latest data the moment the operator closes the menu.
var ccQueueRenderDeferred=false;
var ccCompleteStreak={};   // username -> consecutive completes (achievement combos)
var ccLastAch=0;           // debounce achievement pops
var ccCooldownCount=0;     // issues still within cooldown (from fleet payload, #2649)
var ccInFlightCount=0;     // issues currently held by a live connection (fleet payload)
var ccHeldCount=0;         // issues manually PARKED by the operator (fleet payload, on-hold tally)
var ccUmbrellaCount=0;     // umbrella / tracker issues withheld from contributors (fleet payload)
var ccHumanOnlyCount=0;    // owner-only issues withheld from contributors (fleet payload)
var ccWallPosts=[];
var ccWallEnabled=false;
function ccWallPostHTML(p){
  var tags=p.tags||{};
  var evidence='';
  if(p.model_evidence){
    // Name the canonical model id (the one the Governor's PRs-by-model card
    // groups by, #18718) when it differs from the tag, raw spelling in the tooltip.
    var evCanon=String(p.model_evidence.canonical_model||''),evRaw=String(p.model_evidence.model||tags.model||'');
    var evName=(evCanon&&evCanon!=='unknown'&&evCanon.toLowerCase()!==evRaw.toLowerCase())?' for <span class="wall-canonical-model" title="Reported as '+esc(evRaw)+'">'+esc(evCanon)+'</span>':'';
    var failTip=ccModelEvidenceFailTip(p.model_evidence);
    evidence='<div class="ops-note">model evidence'+evName+': '+(p.model_evidence.runs||0)+' runs · '+Math.round((p.model_evidence.verified_pr_share||0)*100)+'%% verified PR · <span'+(failTip?' title="'+esc(failTip)+'"':'')+'>'+Math.round((p.model_evidence.failure_rate||0)*100)+'%% failed</span></div>';
  }
  var controls='';
  if(ccMeUsername&&p.author&&p.author.toLowerCase()===ccMeUsername.toLowerCase())controls+='<button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-wall-del="'+esc(p.id)+'">delete</button>';
  else if(ccMeUsername)controls+='<button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-wall-flag="'+esc(p.id)+'">flag</button>';
  if(adminEnabled)controls+='<button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-wall-hide="'+esc(p.id)+'">hide</button>';
  var hidden=p.hidden?'<span class="pill pill-blocked">hidden</span> ':'';
  var tagLine=(tags.model||tags.backend||tags.repo)?'<div class="ops-note">'+(tags.model?('model '+esc(tags.model)+' '):'')+(tags.backend?('backend '+esc(tags.backend)+' '):'')+(tags.repo?('repo '+esc(tags.repo)):'')+'</div>':'';
  var head='<b>'+esc(p.author||'unknown')+'</b> '+tierBadge(p.author_trust_tier,'tier-lb')+' <span class="ops-note">'+(p.author_verified_prs||0)+' verified PRs</span>';
  return '<div class="cc-wall-post" style="padding:var(--sp-5) var(--sp-7);border-bottom:1px solid var(--line-strong)">'+
    '<div>'+hidden+head+'</div><div style="white-space:pre-wrap;margin-top:var(--sp-3)">'+esc(p.text||'')+'</div>'+tagLine+evidence+
    '<div style="display:flex;gap:var(--sp-3);margin-top:var(--sp-4)">'+controls+'</div>'+
    ((p.replies||[]).length?'<div style="margin-left:18px;margin-top:var(--sp-4);border-left:2px solid var(--line-strong)">'+(p.replies||[]).map(ccWallPostHTML).join('')+'</div>':'')+
    '</div>';
}
function ccRenderWall(){
  var card=document.getElementById('cc-wall-card'), list=document.getElementById('cc-wall-list'), cnt=document.getElementById('cc-wall-count'), form=document.getElementById('cc-wall-form');
  if(card)card.style.display=ccWallEnabled?'':'none';
  if(form)form.style.display=(ccWallEnabled&&ccMeUsername)?'flex':'none';
  if(cnt)cnt.textContent=ccWallPosts.length+' posts';
  if(list)list.innerHTML=ccWallPosts.length?ccWallPosts.map(ccWallPostHTML).join(''):'<div class="ops-empty">No wall posts yet.</div>';
}
function ccLoadWall(){
  fetch('/api/contribute/wall').then(function(r){return r.json();}).then(function(d){
    ccWallEnabled=!!(d&&d.enabled); ccWallPosts=(d&&d.posts)||[]; ccRenderWall(); if(adminEnabled)ccLoadWallFlags();
  }).catch(function(){});
}
function ccInitWallForm(){
  var f=document.getElementById('cc-wall-form'); if(!f||f.getAttribute('data-bound'))return; f.setAttribute('data-bound','1');
  f.addEventListener('submit',function(e){e.preventDefault();var t=document.getElementById('cc-wall-text'), m=document.getElementById('cc-wall-model');var text=(t&&t.value)||'';var model=(m&&m.value)||'';fetch('/api/contribute/wall',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({text:text,tags:{model:model}})}).then(function(r){return r.ok?r.json():null;}).then(function(p){if(p){if(t)t.value='';ccWallPosts=[p].concat(ccWallPosts);ccRenderWall();}}).catch(function(){});});
}
document.addEventListener('click',function(e){
  var b=e.target.closest&&e.target.closest('[data-wall-del],[data-wall-hide],[data-wall-flag]'); if(!b)return;
  var id=b.getAttribute('data-wall-del')||b.getAttribute('data-wall-hide')||b.getAttribute('data-wall-flag');
  var path='/api/contribute/wall/'+encodeURIComponent(id)+(b.hasAttribute('data-wall-hide')?'/hide':(b.hasAttribute('data-wall-flag')?'/flag':''));
  fetch(path,{method:b.hasAttribute('data-wall-del')?'DELETE':'POST'}).then(function(){ccLoadWall();ccLoadDossierWall();if(adminEnabled)ccLoadWallFlags();}).catch(function(){});
});
function ccLoadWallFlags(){
  var el=document.getElementById('admin-wall-flags'); if(!el||!adminEnabled)return;
  fetch('/api/contribute/wall?flagged=1').then(function(r){return r.ok?r.json():null;}).then(function(d){
    if(!d||!d.enabled){el.innerHTML='<div class="ops-empty">Contributor wall is disabled.</div>';return;}
    var posts=d.posts||[], mutes=d.mutes||[];
    el.innerHTML=(posts.length?posts.map(ccWallPostHTML).join(''):'<div class="ops-empty">No flagged posts.</div>')+
      (mutes.length?'<div class="ops-note">Muted: '+mutes.map(function(m){return esc(m.username);}).join(', ')+'</div>':'');
  }).catch(function(){});
}
function ccLoadDossierWall(){
  var card=document.getElementById('dossier-wall-card'), list=document.getElementById('dossier-wall-list'), cnt=document.getElementById('dossier-wall-count'); if(!card||!list)return;
  var who=ME_VIEW_USERNAME||ccMeUsername; if(!who){card.style.display='none';return;}
  fetch('/api/contribute/wall?author='+encodeURIComponent(who)).then(function(r){return r.json();}).then(function(d){
    if(!d||!d.enabled){card.style.display='none';return;} var posts=d.posts||[]; card.style.display=''; if(cnt)cnt.textContent=posts.length+' posts'; list.innerHTML=posts.length?posts.map(ccWallPostHTML).join(''):'<div class="ops-empty">No wall posts yet.</div>';
  }).catch(function(){});
}

// ── Label-affinity (#2637): the viewer's own label interests ───────────────────
// ccInterests is this viewer's opt-in label list (normalised lower-case). Loaded
// from /api/contribute/queue's "interests" echo (and the dedicated interests GET)
// when the viewer has a contributor profile; null means "not a known contributor"
// (or not loaded yet) so we hide the editor. It is a SOFT signal: we re-tag the
// queue client-side so matches highlight/float even on the anonymous SSE snapshot,
// but we NEVER drop a row — a viewer with no interests sees the shared queue as-is.
var ccInterests=null;
// ccInterestSet mirrors ccInterests as a lookup set for O(1) per-label matching.
var ccInterestSet={};
function ccRebuildInterestSet(){
  ccInterestSet={};
  (ccInterests||[]).forEach(function(l){var n=(l||'').trim().toLowerCase();if(n)ccInterestSet[n]=true;});
}
// ccItemMatchesInterests tags one queue item with matches_interest by comparing its
// labels (exact, case-insensitive) against the viewer's interest set. Mirrors the
// server rule so the client view agrees with a personalised /api/contribute/queue.
function ccItemMatchesInterests(q){
  var labels=q.labels||[];
  for(var i=0;i<labels.length;i++){
    if(ccInterestSet[(labels[i]||'').trim().toLowerCase()])return true;
  }
  return false;
}
// ccApplyInterestsToQueue re-tags every item's matches_interest and STABLY floats
// matches to the front — mirroring the server's personalizeQueueByInterests so the
// view is identical whether the queue arrived via the personalised poll or the
// anonymous SSE snapshot. No-op (order untouched) when the viewer set no interests:
// the anti-starvation guarantee holds client-side too.
function ccApplyInterestsToQueue(){
  for(var i=0;i<ccQueue.length;i++){ccQueue[i].matches_interest=ccItemMatchesInterests(ccQueue[i]);}
  var keys=Object.keys(ccInterestSet);
  if(!keys.length)return; // nothing to promote; leave order exactly as-is
  // Stable partition: matches first, keeping each group's relative order.
  var matched=[],rest=[];
  // A row not offered to this viewer (#23728) never floats above one they can be given.
  for(var j=0;j<ccQueue.length;j++){(ccQueue[j].matches_interest&&!ccQueue[j].not_offered_reason&&!ccQueue[j].held?matched:rest).push(ccQueue[j]);}
  ccQueue=matched.concat(rest);
}

// ── My-label-interests editor (#2637) ──────────────────────────────────────────
// The editor is shown ONLY to a viewer with a contributor profile (ccInterests is
// a real array, even if empty). ccApplyInterestsFromResponse is called with the
// "interests" field the personalised /api/contribute/queue returns; a present array
// means "known contributor" → show + render the editor.
function ccApplyInterestsFromResponse(interests){
  if(!Array.isArray(interests))return; // anonymous / no profile: leave hidden
  ccInterests=interests.slice();
  ccRebuildInterestSet();
  ccRenderInterests();
}
function ccRenderInterests(){
  var wrap=document.getElementById('cc-interests');if(!wrap)return;
  if(ccInterests===null){wrap.style.display='none';return;}
  wrap.style.display='';
  var chips=document.getElementById('cc-interests-chips');
  if(chips){
    if(!ccInterests.length){
      chips.innerHTML='<span class="cc-interests-empty">No interests yet &mdash; add a label (like <code>nvidia</code>) to have matching issues surfaced first for you.</span>';
    }else{
      chips.innerHTML=ccInterests.map(function(l){
        return '<span class="cc-interest-chip">'+esc(l)+'<span class="cc-interest-x" data-label="'+esc(l)+'" title="Remove" role="button" aria-label="Remove '+esc(l)+'">&times;</span></span>';
      }).join('');
      var xs=chips.querySelectorAll('.cc-interest-x');
      for(var i=0;i<xs.length;i++){(function(x){x.addEventListener('click',function(){ccRemoveInterest(x.getAttribute('data-label'));});})(xs[i]);}
    }
  }
}
function ccAddInterestFromInput(){
  var inp=document.getElementById('cc-interests-input');if(!inp)return;
  var v=(inp.value||'').trim().toLowerCase();
  inp.value='';
  if(!v||ccInterests===null)return;
  if(ccInterests.indexOf(v)>=0)return; // already present
  var next=ccInterests.concat([v]);
  ccSaveInterests(next);
}
function ccRemoveInterest(label){
  if(ccInterests===null)return;
  var next=ccInterests.filter(function(l){return l!==label;});
  ccSaveInterests(next);
}
// ccSaveInterests PUTs the new set and, on success, adopts the server-sanitised
// result (the server is the authority on normalisation/dedupe/cap), then re-renders
// the editor AND the queue so highlights/order update immediately.
function ccSaveInterests(next){
  fetch('/api/contribute/interests',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({interests:next})})
    .then(function(r){return r.ok?r.json():null;})
    .then(function(d){
      if(d&&Array.isArray(d.interests)){ccInterests=d.interests.slice();}
      else{ccInterests=next;} // optimistic fallback if the body was unexpected
      ccRebuildInterestSet();
      ccRenderInterests();
      ccRenderQueue(); // re-tag + re-float with the new interests
    })
    .catch(function(){});
}
// ═══ Withheld section (#6902) ════════════════════════════════════════════════
//
// "Why isn't this issue in the Contributor Queue?" used to be unanswerable from
// this page: every admission refusal was a bare skip server-side and the
// only symptom was an absent row. The server now retains the reason from the
// SAME sweep that produced the queue, and this renders it.
//
// Two rules this code exists to keep:
//   1. The reason TEXT comes from the server (item.detail). There is no
//      client-side reason vocabulary to drift out of step with the admission
//      ladder — if the UI invented its own wording it would eventually describe
//      a rule the server no longer applies.
//   2. A withheld row is inert. No grip, no ⋯ menu, no reorder, no hold control.
//      It is not in the offer order and displaying it must never make it
//      assignable.
var ccWithheld=[];          // last fetched withheld rows
var ccWithheldOpen=false;   // collapsed by default
var ccWithheldLoaded=false; // fetched at least once
// ccWithheldFetch pulls the explanation on demand. The opt-in query parameter is
// what keeps the normal queue payload byte-identical for every other caller, so
// this is the only place that asks for it.
function ccWithheldFetch(){
  return fetch('/api/contribute/queue?withheld=1')
    .then(function(r){return r.json();})
    .then(function(d){
      ccWithheld=(d&&d.withheld)||[];
      ccWithheldLoaded=true;
      ccRenderWithheld();
    })
    .catch(function(){});
}
function ccWithheldRowHTML(w){
  var key=w.key||((w.repo||'')+'#'+(w.number||''));
  // Same issue-link helper the ready rows use, so a withheld row links to
  // GitHub exactly as its offerable neighbours do.
  var link=ccIssueLinkHTML(w,key);
  // Evidence link, when the refusing gate had one. Only the claiming PR is a URL
  // today; every other reason's evidence is already inside detail.
  var ev='';
  if(w.claim_url)ev=' &middot; <a href="'+esc(w.claim_url)+'" target="_blank" rel="noopener noreferrer">pull request</a>';
  return '<div class="cc-w-item"><div class="cc-w-title">'+link+' '+esc(w.title||'(untitled)')+'</div>'+
    '<span class="cc-w-reason">'+esc(w.detail||w.reason||'')+ev+'</span></div>';
}
function ccRenderWithheld(){
  var wrap=document.getElementById('cc-withheld-wrap');
  var body=document.getElementById('cc-withheld');
  var label=document.getElementById('cc-withheld-label');
  var toggle=document.getElementById('cc-withheld-toggle');
  if(!wrap||!body||!label||!toggle)return;
  // The section only appears once we know there is something to explain, so a
  // hive with a fully-admitted backlog sees no extra chrome at all.
  if(ccWithheldLoaded&&!ccWithheld.length&&!ccWithheldOpen){wrap.style.display='none';return;}
  wrap.style.display='';
  label.textContent=ccWithheldLoaded?(ccWithheld.length+' withheld'):'Withheld';
  toggle.setAttribute('aria-expanded',ccWithheldOpen?'true':'false');
  body.style.display=ccWithheldOpen?'':'none';
  if(!ccWithheldOpen)return;
  if(!ccWithheldLoaded){body.innerHTML='<div class="ops-empty">Loading&hellip;</div>';return;}
  if(!ccWithheld.length){body.innerHTML='<div class="ops-empty">Nothing is being withheld &mdash; every known candidate is either offerable or on hold.</div>';return;}
  body.innerHTML=ccWithheld.map(ccWithheldRowHTML).join('');
}
function ccInitWithheld(){
  var toggle=document.getElementById('cc-withheld-toggle');
  if(!toggle)return;
  toggle.addEventListener('click',function(){
    ccWithheldOpen=!ccWithheldOpen;
    ccRenderWithheld();
    // Fetch lazily on first expand, then refresh on each subsequent expand so a
    // reopened drawer is not showing a stale answer.
    if(ccWithheldOpen)ccWithheldFetch();
  });
  // One cheap count-only fetch on load so the operator can SEE that there is
  // something to explain without opening the drawer first.
  ccWithheldFetch();
}
function ccInitInterestsEditor(){
  var btn=document.getElementById('cc-interests-add-btn');
  if(btn)btn.addEventListener('click',ccAddInterestFromInput);
  var inp=document.getElementById('cc-interests-input');
  if(inp)inp.addEventListener('keydown',function(e){if(e.key==='Enter'){e.preventDefault();ccAddInterestFromInput();}});
  // Seed interests from the personalised queue endpoint (which echoes them for a
  // known contributor). A dedicated GET is unnecessary — the queue we already poll
  // carries them — but this initial fetch guarantees the editor appears even before
  // the first SSE/poll render.
  fetch('/api/contribute/queue').then(function(r){return r.json();}).then(function(d){
    if(d)ccApplyInterestsFromResponse(d.interests);
  }).catch(function(){});
}

// ccQueueKey is the identity the operator's HOLD and REORDER controls persist,
// so it must be the server's canonical key (kubestellar/hive#4245). The server
// now sends it as q.key: "owner/repo#42" for GitHub-backed work (unchanged) and
// "owner/repo!ENG-123" for a string-keyed source. The fallback keeps rows from a
// pre-#4245 server working; without the q.key preference an external item
// produced "owner/repo#" — a key the server can never match, so holding or
// reordering it silently did nothing.
function ccQueueKey(q){return q.key||((q.repo||'')+'#'+(q.number||''));}

// ccQueueSearch is the current VIEW filter text (lower-cased). It changes only what
// is SHOWN — never the persisted order. Empty = show all. The reorder ACTIONS below
// always operate on the FULL ccQueue by qkey, so acting on a filtered row moves the
// RIGHT item in the real order, not the filtered index.
var ccQueueSearch='';
// ccQueueMatches: does an item pass the current search? Case-insensitive over repo,
// number, title and every label — the fields the row shows.
function ccQueueMatches(q){
  if(!ccQueueSearch)return true;
  var hay=((q.repo||'')+' #'+(q.number||'')+' '+(q.title||'')+' '+((q.labels||[]).join(' '))).toLowerCase();
  return hay.indexOf(ccQueueSearch)>=0;
}
function ccRenderQueue(flip){
  // Item count badge, same style as "Fleet work"'s #work-count — kept in sync on
  // every render path. Populated FIRST so it stays set even if the container is absent.
  // (The interest re-float below only reorders ccQueue, never changes its length.)
  var qc=document.getElementById('queue-count');
  // Header tally: "N ready" plus the read-only cooldown / in-flight segments from
  // the fleet payload (#2649 companion). A segment is OMITTED when its count is 0
  // so the header stays compact; " · " (a middot) separates present segments.
  if(qc){
    var segs=[ccQueue.length+' workable'];
    if(ccCooldownCount>0)segs.push(ccCooldownCount+' in cooldown');
    if(ccInFlightCount>0)segs.push(ccInFlightCount+' in flight');
    if(ccHeldCount>0)segs.push(ccHeldCount+' on hold');
    qc.textContent=segs.join(' · ');
  }
  // #19078: one quiet line naming the umbrella and owner-only issues that are not offered
  // to contributors. Hidden at zero. Text only (textContent), never markup.
  var xn=document.getElementById('queue-excluded-note');
  if(xn){
    var xcount=ccUmbrellaCount+ccHumanOnlyCount;
    xn.hidden=xcount<=0;
    xn.textContent=xcount>0?(xcount+' umbrella and owner-only item'+(xcount===1?' is':'s are')+' not offered to contributors'):'';
  }
  // No-blink guard: if a per-row ⋯ menu / "Move to #" dialog is OPEN and this is a
  // POLL re-render (flip is falsy — NOT a drag/move, which the operator initiated),
  // SKIP the row-list rebuild. A full innerHTML rebuild would destroy the open menu
  // mid-interaction; the queue data has not meaningfully changed under the operator's
  // hands. We already updated the header tally above so counts stay live; we mark the
  // render DEFERRED so ccCloseQueueMenus replays it the moment the menu closes.
  if(!flip&&document.querySelector('.cc-q-menu.open')){ccQueueRenderDeferred=true;return;}
  // Resume-all affordance (#queue-hold): a single "Resume all (H)" button next to the
  // header, shown ONLY to an owner/read-write viewer (adminEnabled) and ONLY when at
  // least one issue is on hold. Kept in sync with the tally above on every render.
  ccRenderResumeAll();
  // Label-affinity (#2637): re-tag + float this viewer's interested items. No-op
  // when no interests are set (order preserved); skipped mid-drag so an operator
  // reorder is not fought by an interest re-float. See ccApplyInterestsToQueue.
  if(!flip){try{ccApplyInterestsToQueue();}catch(e){}}
  var el=document.getElementById('cc-queue');if(!el)return;
  // reload bridge — overwritten by the next poll, including to empty.
  ccOpsCacheWrite(OPS_CACHE_QUEUE_KEY,ccQueue);
  // flip=true (set only from the drag-drop / move handlers) records each row's rect
  // BEFORE the rebuild so ccFlipPlay can glide displaced rows to their new slots
  // instead of a hard jump. Every other caller (initial load, SSE queue push, poll
  // fallback) omits it and gets the plain re-render — glide only on operator moves.
  var first=flip?ccFlipFirst(el):null;
  // Drag-reorder is an operator CONTROL: only owner/read-write viewers get grab
  // bars. adminEnabled is set true by initAdmin ONLY after /api/role reports owner
  // or read-write; a read/anon viewer never gets the handles and cannot reorder.
  // The server enforces the same boundary independently (403 on the order endpoint).
  el.classList.toggle('cc-q-draggable',!!adminEnabled);
  if(!ccQueue.length){el.innerHTML='<div class="ops-empty">No work is currently assignable &mdash; candidates may be disabled, filtered, on cooldown, dependency-blocked, or in flight.</div>';ccUpdateFilterNote(0,0);ccKnownQueueKeys={};return;}
  var shown=0,total=ccQueue.length;
  // Render over the FULL model, tagging each row with its TRUE position (i) so the
  // shown index and the move-to menu reflect the real queue position even while a
  // search filter hides other rows. Filtered-out rows are simply skipped from the
  // HTML — the model is untouched, so a subsequent action still targets the right
  // qkey in the full order. Drag-reorder is DISABLED while a filter is active (a
  // drag over a partial list would be ambiguous); the ⋯ menu is the filtered path.
  var filtering=!!ccQueueSearch;
  // nextQueueKeys collects the keys present in the FULL model this render (not just
  // the painted subset) so the NEXT render pops-in only genuinely-new arrivals and a
  // filter toggle never re-animates existing rows. Mirrors ccKnownClankers.
  var nextQueueKeys={};
  for(var qk=0;qk<ccQueue.length;qk++){nextQueueKeys[ccQueueKey(ccQueue[qk])]=true;}
  // NEXT UP is the first row this viewer could be handed: never a held row, and
  // never one the server marked not offered to them (#23728).
  var nextIdx=-1;
  for(var ni=0;ni<ccQueue.length;ni++){if(!ccQueue[ni].held&&!ccQueue[ni].not_offered_reason){nextIdx=ni;break;}}
  el.innerHTML=ccQueue.map(function(q,i){
    if(!ccQueueMatches(q))return '';
    shown++;
    // Enter pop-in ONLY for an item absent from the previous render — so existing
    // rows never re-animate on a poll (the "blink"). A drag/move FLIP re-render
    // (flip truthy) must not pop-in either: the glide is the animation there, so we
    // suppress the enter class whenever flip is set.
    var qkey=ccQueueKey(q);
    var isNewQ=!flip&&qkey&&!ccKnownQueueKeys[qkey];
    // Show ALL of the issue's gh labels as pills (the backend already carries the
    // full label set). "Fleet work" items render every label the same way, so the
    // queue is consistent with them. esc() guards each label.
    var labels=(q.labels&&q.labels.length)?('<div class="cc-q-labels">'+q.labels.map(function(l){return '<span class="pill pill-idle">'+esc(l)+'</span>';}).join('')+'</div>'):'';
    var next=(i===nextIdx)?'<span class="cc-q-next">next up</span>':'';
    // Not offered to you (#23728): a hold of this viewer's own (reclaim cooldown,
    // cool-off, yank, failure streak, fork-push hold) the shared queue cannot show.
    var notYours=!!q.not_offered_reason;
    var notYoursCls=notYours?' cc-q-notyours':'';
    var notYoursNote='';
    if(notYours){
      var nyText='Not offered to you: '+(q.not_offered_detail||q.not_offered_reason);
      if(q.not_offered_until){var nyAt=new Date(q.not_offered_until);nyText+=' (until '+(isNaN(nyAt.getTime())?q.not_offered_until:nyAt.toLocaleString())+')';}
      notYoursNote='<div class="cc-q-notyours-note" title="'+esc(q.not_offered_reason)+'">'+esc(nyText)+'</div>';
    }
    // The grab bar is always in the DOM but only VISIBLE via CSS when the queue
    // root carries .cc-q-draggable (owner/read-write). draggable is disabled while a
    // filter is active so a partial-list drop can't misplace an item. aria-hidden:
    // purely a mouse/pointer affordance.
    var canDrag=adminEnabled&&!filtering;
    var grip=adminEnabled?'<span class="cc-q-grip" aria-hidden="true" title="Drag to reprioritise">&#x283F;</span>':'';
    // Per-row "⋯" context menu — Apple-Music style. Owner/read-write ONLY (rendered
    // only when adminEnabled). Carries move-to-top + move-to-position, both keyed on
    // this row's qkey so they act on the right item in the FULL order.
    // Held (#queue-hold): the server tags a manually-parked issue with held:true. It
    // stays VISIBLE in the queue (never hidden) but rendered greyed with an "on hold"
    // badge so the operator can see and Resume it. The ⋯ menu shows Resume for it.
    var isHeld=!!q.held;
    var menu=adminEnabled?ccQueueMenuHTML(ccQueueKey(q),i,total,isHeld):'';
    // Label-affinity (#2637): the server sets matches_interest per VIEWER when one
    // of the issue's labels matches a label this contributor subscribed to. Tag the
    // row so CSS can highlight it; a small "for you" pill makes the reason explicit.
    var mine=!!q.matches_interest;
    var mineCls=mine?' cc-q-mine':'';
    var mineTag=mine?'<span class="cc-q-mine-tag" title="Matches one of your label interests">for you</span>':'';
    var heldCls=isHeld?' cc-q-held':'';
    // On-hold badge tooltip (#queue-hold-reason): when the operator attached a note,
    // show "On hold — <reason>"; otherwise fall back to the generic text. esc() guards
    // the operator-supplied reason so it can never inject markup into the title attr.
    var heldReason=(q.held_reason||'').toString();
    var heldTitle=heldReason?('On hold — '+heldReason):'On hold — parked by the operator; not offered until resumed';
    var heldTag=isHeld?'<span class="cc-q-held-tag" title="'+esc(heldTitle)+'">&#x23F8; on hold</span>':'';
    // PR→issue badge (#2612 part c): if the triage poll resolved a fixing PR for
    // this issue (open/merged), show a small link. Absent until ccTriagePoll runs,
    // and simply omitted when no PR is linked — never blocks the queue render.
    // PR links are a GitHub-only observer: an item with no issue number has no
    // GitHub issue for a PR to close, so it gets no badge rather than a lookup
    // on a fabricated key (kubestellar/hive#4245).
    var prBadge=q.number?ccPRBadgeHTML((q.repo||'')+'#'+q.number):'';
    var enterCls=isNewQ?' cc-q-enter':'';
    return '<div class="cc-q-item'+mineCls+heldCls+notYoursCls+enterCls+'"'+(canDrag?' draggable="true"':'')+' data-qkey="'+esc(ccQueueKey(q))+'">'+grip+'<span class="cc-q-idx">'+(i+1)+'</span>'+
      '<div class="cc-q-body"><div class="cc-q-repo">'+ccIssueLinkHTML(q,ccQueueKey(q))+mineTag+heldTag+'</div>'+
      '<div class="cc-q-title" title="'+esc(q.title||'')+'">'+esc(q.title||'(untitled)')+'</div>'+notYoursNote+labels+prBadge+'</div>'+next+menu+'</div>';
  }).join('');
  // Adopt the freshly-painted key set so the NEXT render only pops-in new arrivals.
  ccKnownQueueKeys=nextQueueKeys;
  if(filtering&&shown===0){el.innerHTML='<div class="ops-empty">No queued items match &ldquo;'+esc(ccQueueSearch)+'&rdquo;.</div>';}
  ccUpdateFilterNote(shown,total);
  // Drag binding only when NOT filtering (a partial list would drop ambiguously).
  if(adminEnabled&&!filtering)ccBindQueueDrag(el);
  if(adminEnabled)ccBindQueueMenus(el);
  if(first)ccFlipPlay(el,first);
  // End-of-queue block (#2595): the "all caught up" marker + hive settings + quota.
  // Only when the full list is shown (a filtered view isn't "the end of the queue").
  ccRenderQueueEnd(!filtering);
}
// ── Triage ladder (#2612 parts b + c) ─────────────────────────────────────────
// ccPRLinks maps "repo#number" -> {number,url,state} for issues whose fixing PR the
// triage endpoint resolved (open/merged). Populated by ccTriagePoll; consumed by
// the queue-row badge and the triage groups. Empty until the first poll lands, so
// the queue renders immediately without any PR data.
var ccPRLinks={};
// ccPRBadgeHTML returns the small "PR #NNN (open|merged)" link chip for an issue
// key, or '' when no PR is linked. esc()-guarded; opens the PR on GitHub.
function ccPRBadgeHTML(key){
  var pr=ccPRLinks[key];
  if(!pr||!pr.number)return '';
  var cls=(pr.state==='merged')?'pr-merged':'pr-open';
  var label='PR #'+pr.number+' ('+(pr.state==='merged'?'merged':'open')+')';
  var href=pr.url||'';
  return '<a class="cc-pr-badge '+cls+'" href="'+esc(href)+'" target="_blank" rel="noopener noreferrer" title="'+esc(label)+'">'+esc(label)+'</a>';
}
// CC_TRIAGE_LEVELS pins the ladder's render order + display labels client-side,
// mirroring triageLevelOrder/triageLevelLabel on the server so the chips/groups
// render in lifecycle order even if the JSON key order ever changed. The first
// rung keeps its 'triaging' key but reads Held back: it is every issue the queue
// is not offering right now, whatever the reason, not only ones awaiting triage.
var CC_TRIAGE_LEVELS=[['triaging','Held back'],['ready','Ready to implement'],['implementing','Implementing'],['reviewing','Reviewing'],['rework','Rework'],['closed','Closed']];
// ccTriagePoll fetches the live triage snapshot and renders the ladder + groups,
// then refreshes ccPRLinks and re-renders the queue so PR badges appear on queue
// rows too. Best-effort: any failure leaves the "Loading…"/prior state and is
// retried on the next tab open; it never throws into the ops bootstrap.
function ccTriagePoll(){
  fetch('/api/contribute/triage',{headers:{'Accept':'application/json'}})
    .then(function(r){return r.ok?r.json():null;})
    .then(function(d){if(d)ccRenderTriage(d);})
    .catch(function(){/* degrade silently — the panel keeps its last state */});
}
// ccRenderTriage paints the ladder summary chips + the per-level issue groups, and
// harvests the PR links into ccPRLinks so the queue rows can show badges.
function ccRenderTriage(snap){
  var groups=(snap&&snap.groups)||[];
  // Index groups by level for ordered lookup.
  var byLevel={};for(var i=0;i<groups.length;i++){byLevel[groups[i].level]=groups[i];}
  // Total count badge.
  var totEl=document.getElementById('cc-triage-total');
  if(totEl)totEl.textContent=(snap&&snap.total!=null?snap.total:0)+' issues';
  // Ladder chips.
  var ladder=document.getElementById('cc-triage-ladder');
  if(ladder){
    ladder.innerHTML=CC_TRIAGE_LEVELS.map(function(lv){
      var g=byLevel[lv[0]]||{count:0};
      return '<span class="cc-triage-chip lv-'+lv[0]+'"><span class="cc-tl-dot"></span><span class="cc-tl-n">'+(g.count||0)+'</span><span class="cc-tl-lbl">'+esc(lv[1])+'</span></span>';
    }).join('');
  }
  // Per-level groups with their issue lists.
  var wrap=document.getElementById('cc-triage-groups');
  if(wrap){
    ccPRLinks={};
    wrap.innerHTML=CC_TRIAGE_LEVELS.map(function(lv){
      var g=byLevel[lv[0]]||{count:0,issues:[]};
      var issues=g.issues||[];
      var rows=issues.map(function(it){
        var key=(it.repo||'')+'#'+(it.number||'');
        if(it.pr&&it.pr.number){ccPRLinks[key]=it.pr;}
        var repoLbl=esc((it.repo||'')+'#'+(it.number||''));
        var link=it.url?('<a class="cc-issue-link" href="'+esc(it.url)+'" target="_blank" rel="noopener noreferrer">'+repoLbl+'</a>'):repoLbl;
        var badge=(it.pr&&it.pr.number)?ccPRBadgeHTML(key):'';
        // Held back rows carry the server's reason tag (withheld_tag) with its
        // full sentence as the hover title. The words come from the server, as
        // in the Withheld section; 'Reason not recorded' only guards against a blank.
        var why='';
        if(lv[0]==='triaging'){
          var tag=it.withheld_tag||'Reason not recorded';
          why='<span class="cc-tg-why" title="'+esc(it.withheld_detail||tag)+'">'+esc(tag)+'</span>';
        }
        // Rework rows (#23601) name the Rework queue group their PR sits in.
        if(lv[0]==='rework'&&it.rework_group){
          var rwTag=ccReworkGroupLabel(it.rework_group);
          why='<span class="cc-tg-why" title="Its pull request is in the Rework queue: '+esc(rwTag)+'">'+esc(rwTag)+'</span>';
        }
        return '<div class="cc-tg-item"><div class="cc-tg-body"><div class="cc-tg-repo">'+link+'</div><div class="cc-tg-title" title="'+esc(it.title||'')+'">'+esc(it.title||'(untitled)')+'</div></div>'+why+badge+'</div>';
      }).join('');
      var body=issues.length?rows:'<div class="cc-tg-empty">None right now.</div>';
      return '<div class="cc-tg lv-'+lv[0]+'"><div class="cc-tg-head"><span class="cc-tg-dot"></span>'+esc(lv[1])+'<span class="cc-tg-count">'+(g.count||0)+'</span></div>'+body+'</div>';
    }).join('');
  }
  // Now that ccPRLinks is populated, re-render the queue so its rows pick up the
  // PR badges too (the queue endpoint intentionally does not resolve PR links).
  try{if(typeof ccRenderQueue==='function')ccRenderQueue();}catch(e){}
}
// ── Rework queue (#23601) ────────────────────────────────────────────────────
// Every open PR at a rework stage, from GET /api/contribute/rework (the stage
// tracker projected server-side, plus who is running a fix from the fleet). The
// groups and their order mirror reworkGroupOrder/reworkGroupLabel on the server.
// Scope is Fleet work's currentScope: Mine keeps the viewer's own PRs only.
var CC_REWORK_GROUPS=[['operator','Waiting on operator'],['waiting','Waiting on author'],['reworking','Reworking'],['hive','Hive fixing']];
var CC_REWORK_POLL_MS=30000;
var ccReworkSnap=null;
var ccReworkTimer=null;
var ccReworkWired=false;
function ccReworkGroupLabel(group){
  for(var i=0;i<CC_REWORK_GROUPS.length;i++){if(CC_REWORK_GROUPS[i][0]===group)return CC_REWORK_GROUPS[i][1];}
  return String(group||'');
}
// ccReworkPoll fetches the card, renders it and schedules the next poll. A
// failure keeps the last render; the next poll retries.
function ccReworkPoll(){
  ccWireRework();
  fetch('/api/contribute/rework',{headers:{'Accept':'application/json'}})
    .then(function(r){return r.ok?r.json():null;})
    .then(function(d){if(d){ccReworkSnap=d;ccRenderRework();}})
    .catch(function(e){console.error('rework queue fetch failed',e);})
    .then(function(){if(ccReworkTimer)clearTimeout(ccReworkTimer);ccReworkTimer=setTimeout(ccReworkPoll,CC_REWORK_POLL_MS);});
}
// reworkRowMatchesScope: Mine is the viewer's own PRs (the PR's author), compared
// case-insensitively like workMatchesScope. An anonymous viewer matches nothing.
function reworkRowMatchesScope(row,scope,me){
  if(scope!=='mine')return true;
  if(!me)return false;
  var who=row&&row.author;
  return !!who&&String(who).toLowerCase()===String(me).toLowerCase();
}
// ccReworkWhen renders a timestamp relative to now: "in 20m" ahead, "3h ago" behind.
function ccReworkWhen(ts,now){
  if(!ts)return '';
  var d=new Date(ts);if(isNaN(d.getTime()))return '';
  var s=Math.round((d.getTime()-(now==null?Date.now():now))/1000);
  var ahead=s>0;if(s<0)s=-s;
  var txt=s<60?s+'s':(s<3600?Math.floor(s/60)+'m':(s<86400?Math.floor(s/3600)+'h':Math.floor(s/86400)+'d'));
  return ahead?'in '+txt:txt+' ago';
}
// ccReworkPartyText names who owes the fix.
function ccReworkPartyText(p){
  if(!p||!p.kind)return 'unknown';
  if(p.kind==='hive')return 'the hive';
  var who=p.login?'@'+p.login:'the author';
  return p.kind==='clanker'?who+"'s clanker":who;
}
// ccReworkAgentHTML names who is running the fix now, or says nobody is.
function ccReworkAgentHTML(a){
  if(!a||!a.kind)return '<span class="cc-rw-none">nobody yet</span>';
  if(a.kind==='hive')return '<b>hive agent'+(a.agent?' '+esc(a.agent):'')+'</b>';
  var cfg=[a.hive,[a.backend,a.model].filter(Boolean).join(' / ')].filter(Boolean).map(esc).join(' &middot; ');
  var who=a.login?'@'+esc(a.login):'a contributor agent';
  return '<b>'+who+'</b>'+(cfg?' ('+cfg+')':'')+
    (a.task_id?' <button type="button" class="hv-btn btn-ghost btn-sm" data-rw-fleet="1" title="Show it in Fleet work">Fleet work</button>':'');
}
// ccReworkRowHTML renders one PR row: PR and the issues it closes, title, the
// facts line (owes the fix, reworking now, waiting, nudges, take-over, rework
// state), the reason pill, and an owner's Adopt now where the hive offers it.
function ccReworkRowHTML(row,now){
  var pr=ccIssueLinkHTML({repo:row.repo,number:row.number,url:row.url},(row.repo||'')+'#'+(row.number||''));
  var issues=(row.issues||[]).map(function(iss){
    return ccIssueLinkHTML({repo:row.repo,number:iss.number,url:iss.url},'#'+iss.number);
  });
  var head=pr+(issues.length?' &middot; closes '+issues.join(', '):'');
  var facts=[];
  facts.push('Owes the fix: <b>'+esc(ccReworkPartyText(row.owed_by))+'</b>');
  facts.push('Reworking now: '+ccReworkAgentHTML(row.reworker));
  var since=ccReworkWhen(row.since,now);
  if(since)facts.push('Waiting '+esc(since.replace(/ ago$/,''))+(row.nudges?(' &middot; '+row.nudges+(row.nudges===1?' nudge':' nudges')):''));
  else if(row.nudges)facts.push(row.nudges+(row.nudges===1?' nudge':' nudges'));
  var presence=row.presence&&row.presence!=='unknown'?' (author '+esc(row.presence)+')':'';
  if(row.adoption_blocked){
    var whyBlocked=row.adoption_blocked_text||String(row.adoption_blocked).replace(/-/g,' ');
    var opts=(row.decision_options||[]).filter(Boolean);
    // Only an adoption block the tracker still asks a person about (a
    // pending decision_question) reads "so decide". A block that is already
    // settled elsewhere (operator admission, a human claim, a covering PR)
    // only states why the hive will not take over.
    var msg="Hive won't take over: "+whyBlocked+((opts.length&&row.decision_question)?', so decide: '+opts.join(' / '):'');
    var tip=row.decision_question?' title="'+esc(row.decision_question)+'"':'';
    facts.push('<span class="cc-rw-blocked"'+tip+'>'+esc(msg)+'</span>'+presence);
  }else if(row.takeover_at||row.takeover_due){
    facts.push(row.takeover_due?'<span class="cc-rw-due">Hive takes over on its next pass</span>'+presence
      :'Hive takes over '+esc(ccReworkWhen(row.takeover_at,now))+presence);
  }else if(row.presence&&row.presence!=='unknown'){
    facts.push('Author '+esc(row.presence));
  }
  if(row.rework_state)facts.push('Rework: '+esc(String(row.rework_state).replace(/_/g,' ')));
  var whyText=row.why_text||'Returned for rework';
  var checks=(row.checks_failing||[]).join(', ');
  var whyTitle=whyText+(checks?': '+checks:'')+(row.caption?' \u2014 '+row.caption:'');
  var why='<span class="cc-tg-why" title="'+esc(whyTitle)+'">'+esc(whyText+(checks?': '+checks:''))+'</span>';
  var act='';
  if(adminEnabled&&row.adopt_now){
    act='<button type="button" class="hv-btn btn-secondary btn-sm cc-rw-act" data-rw-adopt="1" data-repo="'+esc(row.repo)+'" data-number="'+esc(row.number)+'" title="Have the hive take this PR over now">Adopt now</button>';
  }
  return '<div class="cc-tg-item"><div class="cc-tg-body"><div class="cc-tg-repo">'+head+'</div>'+
    '<div class="cc-tg-title" title="'+esc(row.title||'')+'">'+esc(row.title||'(untitled)')+'</div>'+
    '<div class="cc-rw-meta">'+facts.map(function(f){return '<span>'+f+'</span>';}).join('')+'</div></div>'+why+act+'</div>';
}
// ccRenderRework paints the card from the last snapshot under the current scope.
function ccRenderRework(){
  var wrap=document.getElementById('cc-rework-groups');
  var cnt=document.getElementById('cc-rework-count');
  if(!wrap||!ccReworkSnap)return;
  var snap=ccReworkSnap;
  var mine=currentScope==='mine';
  if(mine&&!ccMeUsername){
    if(cnt)cnt.textContent='';
    wrap.innerHTML='<div class="me-signin">'+ccSignInCTA('Sign in with GitHub')+' to see your own PRs that need fixing. '
      +'Switch back to <b>All contributors</b> for every PR in rework.</div>';
    return;
  }
  if(snap.available===false){
    if(cnt)cnt.textContent='';
    wrap.innerHTML='<div class="ops-empty">The hive has not published its stage tracker yet; the rework queue appears once it has.</div>';
    return;
  }
  var byGroup={};(snap.groups||[]).forEach(function(g){byGroup[g.group]=g;});
  var now=Date.now(),total=0;
  wrap.innerHTML=CC_REWORK_GROUPS.map(function(lv){
    var g=byGroup[lv[0]]||{count:0,rows:[]};
    var rows=(g.rows||[]).filter(function(r){return reworkRowMatchesScope(r,currentScope,ccMeUsername);});
    var n=mine?rows.length:(g.count||0);
    total+=n;
    var body=rows.length?rows.map(function(r){return ccReworkRowHTML(r,now);}).join('')
      :'<div class="cc-tg-empty">'+(mine?'None of yours right now.':'None right now.')+'</div>';
    return '<div class="cc-tg lv-rw-'+lv[0]+'"><div class="cc-tg-head"><span class="cc-tg-dot"></span>'+esc(lv[1])+'<span class="cc-tg-count">'+n+'</span></div>'+body+'</div>';
  }).join('');
  if(cnt)cnt.textContent=total+(total===1?' PR':' PRs');
}
// ccWireRework attaches the card's delegated clicks once: "Fleet work" shows the
// running repair under Fleet work's Reworking PRs filter; "Adopt now" asks the
// hive to take the PR over through the same decision endpoint the Activity
// monitor uses (owner/read-write; the button is rendered only for them).
function ccWireRework(){
  if(ccReworkWired)return;
  var wrap=document.getElementById('cc-rework-groups');
  if(!wrap)return;
  ccReworkWired=true;
  wrap.addEventListener('click',function(e){
    var fleet=e.target.closest&&e.target.closest('[data-rw-fleet]');
    if(fleet){
      var chip=document.querySelector('.ops-filter[data-filter="rework"]');
      if(chip)chip.click();
      var card=document.querySelector('[data-ops-card="work"]');
      if(card&&card.scrollIntoView)card.scrollIntoView({behavior:'smooth',block:'start'});
      return;
    }
    var adopt=e.target.closest&&e.target.closest('[data-rw-adopt]');
    if(!adopt)return;
    var repo=adopt.getAttribute('data-repo')||'',num=adopt.getAttribute('data-number')||'';
    var parts=repo.split('/');
    if(parts.length!==2||!num)return;
    adminConfirm('Adopt now','Have the hive take '+repo+'#'+num+' over now instead of waiting for its author. The hive opens its own copy of the fix.','Adopt now',function(){
      fetch('/api/repos/'+encodeURIComponent(parts[0])+'/'+encodeURIComponent(parts[1])+'/items/'+encodeURIComponent(num)+'/decision',
        {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({decision:'adopt',force:true,type:'pr'})})
        .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
        .then(function(){toast('Adoption of '+repo+'#'+num+' requested',true);ccReworkPoll();})
        .catch(function(err){toast('Adopt now failed: '+err.message,false);});
    });
  });
}
// ccQueueMenuHTML renders the per-row ⋯ menu markup (owner/read-write only). pos is
// the row's ZERO-based position in the full queue; total is the queue length. The
// move-to-position input is pre-filled with the row's current 1-based position.
function ccQueueMenuHTML(key,pos,total,isHeld){
  var atTop=(pos===0);
  // A held item is at the bottom of the visible queue by construction (held rows
  // trail all offerable ones), and Move-to-bottom on it is a no-op anyway; the
  // atBottom guard below disables it whenever pos is the last slot.
  var atBottom=(pos===total-1);
  // Hold/Resume toggles the persistent operator hold. "Resume" is shown when the
  // item is already held (play glyph), "Hold" otherwise (pause glyph). data-act
  // carries the CURRENT held state so the click handler knows which way to flip.
  var holdLabel=isHeld?'Resume':'Hold';
  var holdIcon=isHeld?'&#x25B6;':'&#x23F8;'; // ▶ resume / ⏸ hold
  // Optional hold reason (#queue-hold-reason): an inline note field shown ONLY when the
  // item is NOT yet held (a reason is attached when parking). The Hold click reads this
  // input's value and passes it to ccToggleHold. Absent for a held item (Resume needs
  // no note). Uses a distinct id ('hr-'+key) so it never collides with the mover input.
  var reasonRow=isHeld?'':(
    '<div class="cc-q-holdreason">'+
      '<input type="text" id="hr-'+esc(key)+'" class="cc-q-holdreason-input" maxlength="200" placeholder="Optional hold reason&hellip;" data-qkey="'+esc(key)+'" aria-label="Optional hold reason" autocomplete="off">'+
    '</div>');
  return '<span class="cc-q-menu-wrap">'+
    '<button type="button" class="hv-btn btn-icon btn-sm cc-q-menu-btn" aria-haspopup="true" aria-expanded="false" title="More actions" data-qkey="'+esc(key)+'">&#x22EF;</button>'+
    '<div class="cc-q-menu" role="menu">'+
      '<button type="button" class="hv-btn btn-ghost btn-sm cc-q-act btn-danger" role="menuitem" data-act="top" data-qkey="'+esc(key)+'"'+(atTop?' disabled':'')+'><span class="cc-q-menu-ic">&#x2B06;</span>Move to top</button>'+
      '<button type="button" class="hv-btn btn-ghost btn-sm cc-q-act btn-danger" role="menuitem" data-act="bottom" data-qkey="'+esc(key)+'"'+(atBottom?' disabled':'')+'><span class="cc-q-menu-ic">&#x2B07;</span>Move to bottom</button>'+
      '<div class="cc-q-menu-sep"></div>'+
      '<button type="button" class="hv-btn btn-ghost btn-sm cc-q-act" role="menuitem" data-act="hold" data-held="'+(isHeld?'1':'0')+'" data-qkey="'+esc(key)+'"><span class="cc-q-menu-ic">'+holdIcon+'</span>'+holdLabel+'</button>'+
      reasonRow+
      '<div class="cc-q-menu-sep"></div>'+
      '<div class="cc-q-moverow">'+
        '<label for="mv-'+esc(key)+'">Move to&nbsp;#</label>'+
        '<input type="number" id="mv-'+esc(key)+'" min="1" max="'+total+'" value="'+(pos+1)+'" data-qkey="'+esc(key)+'" aria-label="Target position">'+
        '<button type="button" class="cc-q-act-go" data-qkey="'+esc(key)+'">Go</button>'+
      '</div>'+
    '</div>'+
  '</span>';
}
// ccUpdateFilterNote shows a small "showing N of M" line while a filter is active,
// and hides it when the filter is clear. Purely informational.
function ccUpdateFilterNote(shown,total){
  var n=document.getElementById('cc-q-filternote');if(!n)return;
  if(!ccQueueSearch){n.style.display='none';n.textContent='';return;}
  n.style.display='';
  n.textContent='Showing '+shown+' of '+total+' — filter is a view only; the queue order is unchanged.';
}
// ── Per-row ⋯ menu wiring (owner/read-write only) ──────────────────────────────
// A single open menu at a time; clicking the ⋯ toggles it, clicking elsewhere or
// pressing Escape closes it. Actions read data-qkey so they target the right item
// in the FULL ccQueue regardless of any active search filter.
function ccCloseQueueMenus(){
  var open=document.querySelectorAll('.cc-q-menu.open');
  for(var i=0;i<open.length;i++){open[i].classList.remove('open');}
  var btns=document.querySelectorAll('.cc-q-menu-btn[aria-expanded=true]');
  for(var j=0;j<btns.length;j++)btns[j].setAttribute('aria-expanded','false');
  // No-blink guard companion: a poll re-render that arrived while a menu was open was
  // SKIPPED (ccQueueRenderDeferred). Now that no menu is open, catch the queue up to
  // the latest data with a single plain (non-flip) re-render.
  if(ccQueueRenderDeferred){ccQueueRenderDeferred=false;try{ccRenderQueue();}catch(e){}}
}
function ccBindQueueMenus(root){
  // Clicks INSIDE an open menu (the number input, its label, whitespace) must not
  // bubble to the global document dismiss handler — otherwise focusing the
  // "Move to #" field instantly closes the menu before Go can run. Swallow the
  // bubble on the menu container itself; the ⋯/top/Go handlers still fire because
  // they run in the same bubble phase before it reaches this element.
  var menus=root.querySelectorAll('.cc-q-menu');
  for(var m=0;m<menus.length;m++){(function(menu){
    menu.addEventListener('mousedown',function(e){e.stopPropagation();});
    menu.addEventListener('click',function(e){e.stopPropagation();});
  })(menus[m]);}
  var btns=root.querySelectorAll('.cc-q-menu-btn');
  for(var i=0;i<btns.length;i++){(function(btn){
    btn.addEventListener('click',function(e){
      e.stopPropagation();
      var menu=btn.parentNode.querySelector('.cc-q-menu');
      var isOpen=menu.classList.contains('open');
      ccCloseQueueMenus();
      if(!isOpen){
        // Position with viewport coordinates BEFORE it paints so the menu escapes
        // the scrolling .cc-queue-scroll overflow clip and flips/clamps when near the
        // viewport or visible queue-panel bottom.
        menu.classList.add('open');
        ccPlaceFixedPopover(btn,menu,{align:'right',gap:6,fallbackWidth:220,fallbackHeight:220,boundary:btn.closest('.cc-queue-scroll')});
        btn.setAttribute('aria-expanded','true');
      }
    });
  })(btns[i]);}
  var acts=root.querySelectorAll('.cc-q-act[data-act=top]');
  for(var a=0;a<acts.length;a++){(function(act){
    act.addEventListener('click',function(e){e.stopPropagation();if(act.disabled)return;ccCloseQueueMenus();ccMoveToTop(act.getAttribute('data-qkey'));});
  })(acts[a]);}
  var bots=root.querySelectorAll('.cc-q-act[data-act=bottom]');
  for(var b2=0;b2<bots.length;b2++){(function(act){
    act.addEventListener('click',function(e){e.stopPropagation();if(act.disabled)return;ccCloseQueueMenus();ccMoveToBottom(act.getAttribute('data-qkey'));});
  })(bots[b2]);}
  var holds=root.querySelectorAll('.cc-q-act[data-act=hold]');
  for(var h2=0;h2<holds.length;h2++){(function(act){
    act.addEventListener('click',function(e){
      e.stopPropagation();if(act.disabled)return;
      var key=act.getAttribute('data-qkey');
      var willHold=act.getAttribute('data-held')!=='1';
      // Read the optional inline reason (present only on the not-yet-held menu) BEFORE
      // closing the menu tears the input out of the DOM. Ignored on resume (willHold=false).
      var reason='';
      if(willHold){var ri=root.querySelector('#'+cssEscRaw('hr-'+key));if(ri)reason=ri.value||'';}
      ccCloseQueueMenus();
      ccToggleHold(key,willHold,reason);
    });
  })(holds[h2]);}
  var gos=root.querySelectorAll('.cc-q-act-go');
  for(var g=0;g<gos.length;g++){(function(go){
    var key=go.getAttribute('data-qkey');
    // cssEscId already returns the escaped FULL id ('mv-'+key), so only the '#'
    // selector prefix is added here. (Prepending '#mv-' would double the 'mv-' and
    // never match — the bug that made "Move to #" silently no-op.)
    var input=root.querySelector('#'+cssEscId(key));
    function apply(){ccCloseQueueMenus();ccMoveToPosition(key,input?parseInt(input.value,10):NaN);}
    go.addEventListener('click',function(e){e.stopPropagation();apply();});
    if(input)input.addEventListener('keydown',function(e){if(e.key==='Enter'){e.preventDefault();apply();}});
  })(gos[g]);}
}
// cssEscId escapes a qkey for use in a querySelector id lookup (the key contains
// '/' and '#'). Prefer CSS.escape when present; fall back to a manual escape.
function cssEscId(id){
  return cssEscRaw('mv-'+id);
}
// cssEscRaw escapes an ALREADY-PREFIXED id (e.g. 'hr-owner/repo#1') for a
// querySelector '#'+... lookup. Same escape as cssEscId but without the baked-in
// 'mv-' prefix, so callers that use a different prefix (the hold-reason input's
// 'hr-') get a correct selector instead of a doubled 'mv-' that never matches.
function cssEscRaw(raw){
  if(window.CSS&&CSS.escape)return CSS.escape(raw);
  return raw.replace(/([^a-zA-Z0-9_-])/g,'\\$1');
}
// ── Move-to-top / move-to-position (playlist actions) ──────────────────────────
// Both operate on the FULL ccQueue by qkey (never the filtered index), reorder the
// model, re-render with the FLIP glide, and persist the SAME ContributeQueueOrder
// via the existing PUT endpoint — so all four controls (drag, search+act, top,
// position) write the one authoritative order and only change OFFER PRIORITY.
function ccQueueIndexOf(key){
  for(var i=0;i<ccQueue.length;i++){if(ccQueueKey(ccQueue[i])===key)return i;}
  return -1;
}
function ccMoveToTop(key){ccMoveToPosition(key,1);}
function ccMoveToBottom(key){ccMoveToPosition(key,ccQueue.length);}
function ccMoveToPosition(key,n){
  var from=ccQueueIndexOf(key);if(from<0)return;
  // Validate N (1..len). Clamp rather than reject so an out-of-range value lands at
  // the nearest valid edge instead of silently no-op'ing.
  if(isNaN(n))return;
  if(n<1)n=1;if(n>ccQueue.length)n=ccQueue.length;
  var to=n-1;if(to===from)return;
  var moved=ccQueue.splice(from,1)[0];
  ccQueue.splice(to,0,moved);
  ccRenderQueue(true); // FLIP glide so the row visibly travels to its new slot.
  ccPersistQueueOrder();
}

// ── Operator drag-reorder (grab bars) — owner/read-write only ──────────────────
// Dependency-free HTML5 drag-and-drop. On drop it recomputes ccQueue from the new
// DOM order, re-renders (so indices / "next up" update), and PERSISTS the order to
// the authenticated endpoint. The persisted order becomes the offer-priority
// override that ReadyQueue AND selectTask honour — but it only reorders OFFER
// PRIORITY; the server still applies every admission/cooldown filter, so a pinned
// issue that is filtered out or no longer actionable is skipped, never forced in.
var ccDragKey=null; // qkey of the row currently being dragged
function ccBindQueueDrag(root){
  var items=root.querySelectorAll('.cc-q-item');
  for(var i=0;i<items.length;i++){(function(it){
    it.addEventListener('dragstart',function(e){
      ccDragKey=it.getAttribute('data-qkey');it.classList.add('cc-q-dragging');
      try{e.dataTransfer.effectAllowed='move';e.dataTransfer.setData('text/plain',ccDragKey);}catch(err){}
    });
    it.addEventListener('dragend',function(){it.classList.remove('cc-q-dragging');
      var all=root.querySelectorAll('.cc-q-item');for(var k=0;k<all.length;k++)all[k].classList.remove('cc-q-over');});
    it.addEventListener('dragover',function(e){e.preventDefault();try{e.dataTransfer.dropEffect='move';}catch(err){}it.classList.add('cc-q-over');});
    it.addEventListener('dragleave',function(){it.classList.remove('cc-q-over');});
    it.addEventListener('drop',function(e){
      e.preventDefault();it.classList.remove('cc-q-over');
      var from=ccDragKey,to=it.getAttribute('data-qkey');if(!from||from===to)return;
      // Reorder the ccQueue model: pull the dragged item, insert it before the drop target.
      var fromIdx=-1,toIdx=-1;
      for(var a=0;a<ccQueue.length;a++){if(ccQueueKey(ccQueue[a])===from)fromIdx=a;if(ccQueueKey(ccQueue[a])===to)toIdx=a;}
      if(fromIdx<0||toIdx<0)return;
      var moved=ccQueue.splice(fromIdx,1)[0];
      // After splice the target index may have shifted; recompute against the moved-out array.
      toIdx=-1;for(var b=0;b<ccQueue.length;b++){if(ccQueueKey(ccQueue[b])===to){toIdx=b;break;}}
      if(toIdx<0)toIdx=ccQueue.length;
      ccQueue.splice(toIdx,0,moved);
      ccRenderQueue(true); // FLIP: glide displaced items to their new slots instead of a hard jump.
      ccPersistQueueOrder();
    });
  })(items[i]);}
}
// ── FLIP animation for drag-reorder (First-Last-Invert-Play) ───────────────────
// Dependency-free: record each row's bounding rect BEFORE the re-render (First),
// let ccRenderQueue() rebuild the DOM in the new order, then read each row's rect
// AFTER (Last). For every row keyed the same before/after that actually moved,
// apply an inverse translateY so it appears at its old spot, then transition it to
// translateY(0) — a smooth glide, not a snap. Reads are batched before writes to
// avoid layout thrash. Rows that did not move (delta 0) are left alone. Skipped
// entirely under prefers-reduced-motion, matching the rest of this page's motion.
function ccFlipFirst(root){
  var first={};
  var items=root.querySelectorAll('.cc-q-item');
  for(var i=0;i<items.length;i++){
    var k=items[i].getAttribute('data-qkey');
    if(k)first[k]=items[i].getBoundingClientRect().top;
  }
  return first;
}
function ccFlipPlay(root,first){
  if(window.matchMedia&&matchMedia('(prefers-reduced-motion:reduce)').matches)return;
  var items=root.querySelectorAll('.cc-q-item');
  // Batch reads (Last) before any writes (Invert), then batch writes, then batch
  // the rAF that clears the inversion — no interleaved read/write layout thrash.
  var moves=[];
  for(var i=0;i<items.length;i++){
    var it=items[i],k=it.getAttribute('data-qkey');
    if(!k||!(k in first))continue;
    var last=it.getBoundingClientRect().top;
    var delta=first[k]-last;
    if(Math.abs(delta)<1)continue; // didn't move (or scrolled out of view symmetrically) — no-op
    moves.push([it,delta]);
  }
  if(!moves.length)return;
  for(var m=0;m<moves.length;m++){
    moves[m][0].style.transition='none';
    moves[m][0].style.transform='translateY('+moves[m][1]+'px)';
  }
  // Force one reflow so the inverted position is committed before we animate to 0.
  void root.offsetHeight;
  requestAnimationFrame(function(){
    for(var n=0;n<moves.length;n++){
      var el=moves[n][0];
      el.classList.add('cc-q-flip');
      el.style.transition='';
      el.style.transform='';
    }
    setTimeout(function(){
      for(var p=0;p<moves.length;p++)moves[p][0].classList.remove('cc-q-flip');
    },300); // matches .cc-q-flip transition duration (260ms) + a small margin
  });
}
function ccPersistQueueOrder(){
  var order=ccQueue.map(ccQueueKey);
  fetch('/api/contribute/queue/order',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({order:order})})
    .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
    .catch(function(){/* a read viewer would 403 here, but the UI never shows handles to them */});
}
// ccToggleHold parks (held=true) or resumes (held=false) one ready-work issue via
// the authenticated POST /api/contribute/queue/hold endpoint. A held issue is never
// offered until resumed — a persistent operator hold, distinct from cooldown. On
// success it re-fetches the queue so the held/offerable split (which the SERVER
// computes) is reflected: a newly-held row re-appears greyed at the bottom, a
// resumed row rejoins the offerable list. Owner/read-write only; a read viewer 403s
// here, but the Hold/Resume action is never rendered for them (adminEnabled gate).
function ccToggleHold(key,held,reason){
  if(!key)return;
  // reason is OPTIONAL and only meaningful on hold=true; the server ignores it on
  // resume. Trimmed here so a whitespace-only note is treated as "no reason".
  var body={key:key,held:!!held};
  if(held&&reason&&reason.trim())body.reason=reason.trim();
  fetch('/api/contribute/queue/hold',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
    .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
    .then(function(){
      // Re-hydrate from the server so held tagging + offer-eligibility are authoritative.
      return fetch('/api/contribute/queue').then(function(r){return r.json();});
    })
    .then(function(d){if(d&&d.queue){ccQueue=d.queue.slice();ccRenderQueue();}})
    .catch(function(){/* a read viewer would 403; the UI never shows the action to them */});
}
// ccRenderResumeAll shows/hides the header "Resume all" button. It is visible ONLY
// when the viewer is owner/read-write (adminEnabled) AND at least one issue is on
// hold (ccHeldCount>0); otherwise it is hidden. The label carries the live count so
// the operator sees how many resuming will clear. Called on every ccRenderQueue.
function ccRenderResumeAll(){
  var btn=document.getElementById('queue-resume-all-btn');if(!btn)return;
  if(adminEnabled&&ccHeldCount>0){
    btn.style.display='';
    btn.textContent='▶ Resume all ('+ccHeldCount+')'; // ▶ Resume all (N)
  }else{
    btn.style.display='none';
  }
}
// ccResumeAll bulk-clears the ENTIRE operator hold set via POST
// /api/contribute/queue/hold/clear, after a themed confirmation; never browser-native.
// On success it re-fetches the queue so every previously-held row rejoins the
// offerable list. Owner/read-write only; a read viewer 403s, but the button is never
// shown to them (adminEnabled gate in ccRenderResumeAll).
function ccResumeAll(){
  if(ccHeldCount<=0)return;
  adminConfirm('Resume all held issues','Resume every issue currently on hold ('+ccHeldCount+') so they can be offered again. This clears the entire operator hold set at once. Individual holds can be re-applied afterwards from each row&rsquo;s ⋯ menu.','Resume all',function(){
    fetch('/api/contribute/queue/hold/clear',{method:'POST',headers:{'Content-Type':'application/json'}})
      .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
      .then(function(){
        return fetch('/api/contribute/queue').then(function(r){return r.json();});
      })
      .then(function(d){if(d&&d.queue){ccQueue=d.queue.slice();ccRenderQueue();}toast('Resumed all held issues',true);})
      .catch(function(){toast('Could not resume all held issues',false);});
  });
}
function ccSetLive(state){ // 'live' | 'poll' | 'connecting'
  // Drive BOTH the queue-head pill (#cc-live, unchanged) and the mirror pill that
  // now lives in the dev-log rail head (#cc-live-rail). Same SSE stream feeds both;
  // each is set independently so a missing node never blocks the other.
  var text=state==='live'?'live':(state==='poll'?'polling':'connecting');
  [['cc-live','cc-live-label'],['cc-live-rail','cc-live-rail-label']].forEach(function(ids){
    var el=document.getElementById(ids[0]),lbl=document.getElementById(ids[1]);
    if(!el||!lbl)return;
    if(state==='live')el.classList.remove('stale');else el.classList.add('stale');
    lbl.textContent=text;
  });
}

// ── Operations card layout: drag/keyboard reorder, persisted per viewer ────────
// Keyed by stable data-ops-card names, never DOM positions. The saved shape is
// {v:1,left:[...],main:[...],wide:[...]}; unknown ids are dropped, and new cards
// are appended to their template region so an upgrade cannot hide them.
// The layout constants and drag state are in the init-order hoist at the top of
// this IIFE (#23648).
function opsRegionEl(name){return document.querySelector('[data-ops-region="'+name+'"]');}
function opsCardEl(id){return document.querySelector('[data-ops-card="'+id+'"]');}
function opsLayoutAnnounce(msg){var live=document.getElementById('ops-layout-live');if(live)live.textContent=msg;}
function opsLayoutCardName(card){var h=card&&card.querySelector('.ops-card-head h3,.ops-card-title,.ops-rail-head h3');return h?h.textContent.trim():(card?card.getAttribute('data-ops-card'):'card');}
function opsLayoutTemplateRegion(id){for(var i=0;i<OPS_LAYOUT_REGIONS.length;i++){var r=OPS_LAYOUT_REGIONS[i],arr=OPS_LAYOUT_TEMPLATE[r];if(arr.indexOf(id)>=0)return r;}return 'main';}
function opsLayoutAllIds(){return OPS_LAYOUT_TEMPLATE.left.concat(OPS_LAYOUT_TEMPLATE.main,OPS_LAYOUT_TEMPLATE.wide);}
function opsLayoutRegionAllowed(id,region){return !OPS_LAYOUT_ALLOWED_REGION[id]||OPS_LAYOUT_ALLOWED_REGION[id]===region;}
function opsLayoutRead(){try{var raw=localStorage.getItem(OPS_LAYOUT_KEY);return raw?JSON.parse(raw):null;}catch(e){return null;}}
function opsLayoutCurrent(){var out={v:OPS_LAYOUT_VERSION,left:[],main:[],wide:[]};OPS_LAYOUT_REGIONS.forEach(function(r){var el=opsRegionEl(r);if(!el)return;Array.prototype.forEach.call(el.querySelectorAll(':scope > '+OPS_LAYOUT_CARD_SELECTOR),function(card){var id=card.getAttribute('data-ops-card');if(id&&id!=='log')out[r].push(id);});});out.rail=opsRailSlotNow();return out;}
function opsLayoutWrite(){try{localStorage.setItem(OPS_LAYOUT_KEY,JSON.stringify(opsLayoutCurrent()));}catch(e){}opsRailWriteSlot();}
function opsLayoutNormalize(saved){var valid=opsLayoutAllIds(),seen={},out={v:OPS_LAYOUT_VERSION,left:[],main:[],wide:[]};OPS_LAYOUT_REGIONS.forEach(function(r){var arr=saved&&Array.isArray(saved[r])?saved[r]:[];arr.forEach(function(id){if(valid.indexOf(id)<0||seen[id]||!opsLayoutRegionAllowed(id,r))return;seen[id]=true;out[r].push(id);});});OPS_LAYOUT_REGIONS.forEach(function(r){OPS_LAYOUT_TEMPLATE[r].forEach(function(id){if(!seen[id]){seen[id]=true;out[r].push(id);}});});return out;}
function opsApplyLayout(layout){OPS_LAYOUT_REGIONS.forEach(function(r){var region=opsRegionEl(r);if(!region)return;(layout[r]||[]).forEach(function(id){var card=opsCardEl(id);if(card)region.appendChild(card);});});}
function opsResetLayout(){try{localStorage.removeItem(OPS_LAYOUT_KEY);localStorage.removeItem(OPS_RAIL_SLOT_KEY);}catch(e){}opsApplyLayout(opsLayoutNormalize(null));opsRailPlace();opsRailWidthReset();opsLeftWidthReset();opsLayoutAnnounce('Operations card layout reset to the default order.');}
function opsResetCard(card){if(!card)return;if(card.getAttribute('data-ops-card')==='log'){try{localStorage.removeItem(OPS_RAIL_SLOT_KEY);}catch(e){}opsRailPlace();opsLayoutAnnounce('Live Activity returned to its default slot.');return;}var id=card.getAttribute('data-ops-card'),region=opsRegionEl(opsLayoutTemplateRegion(id));if(!region)return;var after=null,template=OPS_LAYOUT_TEMPLATE[opsLayoutTemplateRegion(id)];for(var i=0;i<template.length;i++){if(template[i]===id)break;var prev=opsCardEl(template[i]);if(prev&&prev.parentElement===region)after=prev;}if(after)after.insertAdjacentElement('afterend',card);else region.insertBefore(card,region.firstElementChild);opsLayoutWrite();opsLayoutAnnounce(opsLayoutCardName(card)+' returned to its default slot.');}
function opsLayoutSlot(region,x,y,skip){var cards=Array.prototype.filter.call(region.querySelectorAll(':scope > '+OPS_LAYOUT_CARD_SELECTOR),function(c){return c!==skip;});if(!cards.length)return {region:region,before:null};var vertical=window.matchMedia&&matchMedia('(max-width:900px)').matches;var best=null,bestDist=Infinity;cards.forEach(function(card){var rect=card.getBoundingClientRect(),before=vertical?y<(rect.top+rect.height/2):y<(rect.top+rect.height/2);var anchor=before?rect.top:rect.bottom,dist=Math.abs(y-anchor)+Math.abs(x-(rect.left+rect.width/2));if(dist<bestDist){bestDist=dist;best={region:region,before:before?card:card.nextElementSibling};}});return best||{region:region,before:null};}
function opsNearestRegion(x,y,card){var id=card&&card.getAttribute('data-ops-card'),regions=OPS_LAYOUT_REGIONS.map(opsRegionEl).filter(function(r){return r&&opsLayoutRegionAllowed(id,r.getAttribute('data-ops-region'));}),best=null,bestDist=Infinity;regions.forEach(function(r){var rect=r.getBoundingClientRect();var cx=Math.max(rect.left,Math.min(x,rect.right)),cy=Math.max(rect.top,Math.min(y,rect.bottom));var dx=x-cx,dy=y-cy,dist=dx*dx+dy*dy;if(dist<bestDist){bestDist=dist;best=r;}});return best||opsRegionEl('main');}
function opsMoveIndicator(slot){var indicator=opsDragState&&opsDragState.indicator;if(!indicator||!slot||!slot.region)return;if(slot.before)slot.region.insertBefore(indicator,slot.before);else slot.region.appendChild(indicator);}
function opsClearIndicator(){if(opsDragState&&opsDragState.indicator&&opsDragState.indicator.parentElement)opsDragState.indicator.parentElement.removeChild(opsDragState.indicator);}
function opsRailNarrow(){return !!(window.matchMedia&&window.matchMedia('(max-width:900px)').matches);}
function opsRailSlotNow(){var rail=document.getElementById('ops-rail');if(!rail||!rail.parentElement)return null;var region=rail.parentElement.getAttribute('data-ops-region');if(!region)return null;var prev=rail.previousElementSibling;while(prev&&!prev.hasAttribute('data-ops-card'))prev=prev.previousElementSibling;return {region:region,after:prev?prev.getAttribute('data-ops-card'):null};}
function opsRailReadSlot(){try{var raw=localStorage.getItem(OPS_RAIL_SLOT_KEY),s=raw?JSON.parse(raw):null;if(s&&OPS_LAYOUT_REGIONS.indexOf(s.region)>=0)return s;}catch(e){}return null;}
function opsRailWriteSlot(){var s=opsRailSlotNow();if(!s)return;try{localStorage.setItem(OPS_RAIL_SLOT_KEY,JSON.stringify(s));}catch(e){}}
function opsRailPlace(){var rail=document.getElementById('ops-rail'),shell=document.getElementById('ops-shell');if(!rail||!shell)return;if(!opsRailNarrow()){if(rail.parentElement!==shell)shell.appendChild(rail);return;}var s=opsRailReadSlot(),region=opsRegionEl(s?s.region:'wide');if(!region)return;var after=s&&s.after?opsCardEl(s.after):null;if(s&&s.after===null)region.insertBefore(rail,region.firstElementChild);else if(after&&after.parentElement===region)after.insertAdjacentElement('afterend',rail);else region.appendChild(rail);}
// Live Activity width: dragged on wide screens, stored in px per browser. The
// CSS caps it at half the window, so the saved value survives a small window.
function opsRailWidthMax(){return Math.max(OPS_RAIL_WIDTH_MIN,Math.floor(window.innerWidth/2));}
function opsRailWidthDefault(){return Math.round(Math.min(420,Math.max(340,window.innerWidth*0.34)));}
function opsRailWidthRead(){try{var w=parseInt(localStorage.getItem(OPS_RAIL_WIDTH_KEY),10);return w>=OPS_RAIL_WIDTH_MIN?w:null;}catch(e){return null;}}
function opsRailWidthWrite(w){try{if(w===null)localStorage.removeItem(OPS_RAIL_WIDTH_KEY);else localStorage.setItem(OPS_RAIL_WIDTH_KEY,String(w));}catch(e){}}
function opsRailWidthClamp(w){return Math.round(Math.max(OPS_RAIL_WIDTH_MIN,Math.min(opsRailWidthMax(),w)));}
function opsRailWidthApply(w){
  var rail=document.getElementById('ops-rail'),handle=document.getElementById('ops-rail-resize');if(!rail||!handle)return;
  if(w===null)rail.style.removeProperty('--ops-rail-w');else rail.style.setProperty('--ops-rail-w',w+'px');
  handle.setAttribute('aria-valuemin',String(OPS_RAIL_WIDTH_MIN));
  handle.setAttribute('aria-valuemax',String(opsRailWidthMax()));
  handle.setAttribute('aria-valuenow',String(opsRailWidthClamp(w===null?opsRailWidthDefault():w)));
}
function opsRailWidthReset(){opsRailWidthWrite(null);opsRailWidthApply(null);}
function initOpsRailResize(){
  var rail=document.getElementById('ops-rail'),handle=document.getElementById('ops-rail-resize');if(!rail||!handle)return;
  opsRailWidthApply(opsRailWidthRead());
  function end(save){if(!opsRailDrag)return;var d=opsRailDrag;opsRailDrag=null;rail.classList.remove('resizing');if(save&&d.width!==null)opsRailWidthWrite(d.width);else opsRailWidthApply(opsRailWidthRead());}
  handle.addEventListener('pointerdown',function(ev){if(ev.button)return;ev.preventDefault();handle.focus();opsRailDrag={x:ev.clientX,start:rail.getBoundingClientRect().width,width:null};rail.classList.add('resizing');try{handle.setPointerCapture(ev.pointerId);}catch(e){}});
  handle.addEventListener('pointermove',function(ev){if(!opsRailDrag||ev.clientX===opsRailDrag.x&&opsRailDrag.width===null)return;opsRailDrag.width=opsRailWidthClamp(opsRailDrag.start+opsRailDrag.x-ev.clientX);opsRailWidthApply(opsRailDrag.width);});
  handle.addEventListener('pointerup',function(){end(true);});
  handle.addEventListener('pointercancel',function(){end(false);});
  handle.addEventListener('dblclick',function(ev){ev.preventDefault();opsRailWidthReset();});
  handle.addEventListener('keydown',function(ev){
    if(ev.key==='Escape'){end(false);return;}
    if(ev.key!=='ArrowLeft'&&ev.key!=='ArrowRight')return;
    ev.preventDefault();
    var saved=opsRailWidthRead(),now=opsRailWidthClamp(saved===null?opsRailWidthDefault():saved);
    var next=opsRailWidthClamp(now+(ev.key==='ArrowLeft'?OPS_RAIL_WIDTH_STEP:-OPS_RAIL_WIDTH_STEP));
    opsRailWidthWrite(next);opsRailWidthApply(next);
  });
}
// Left column width: the same handle for the other side, stored in px per browser.
// The CSS (.ops-left-sized) applies the cap that opsLeftWidthMax mirrors, so the
// saved value survives a small window or a wide Live Activity log.
function opsLeftWidthMax(){
  var grid=document.getElementById('ops-grid');if(!grid)return OPS_LEFT_WIDTH_MIN;
  var room=grid.clientWidth,gap=parseFloat(window.getComputedStyle(grid).columnGap)||0;
  return Math.max(0,Math.floor(Math.max(room/2-gap,room-gap-OPS_LEFT_MIDDLE_MIN)));
}
function opsLeftWidthNow(){var col=document.getElementById('ops-left-column');return col?Math.round(col.getBoundingClientRect().width):0;}
function opsLeftWidthRead(){try{var w=parseInt(localStorage.getItem(OPS_LEFT_WIDTH_KEY),10);return w>=OPS_LEFT_WIDTH_MIN?w:null;}catch(e){return null;}}
function opsLeftWidthWrite(w){try{if(w===null)localStorage.removeItem(OPS_LEFT_WIDTH_KEY);else localStorage.setItem(OPS_LEFT_WIDTH_KEY,String(Math.max(OPS_LEFT_WIDTH_MIN,w)));}catch(e){}}
// The width to use when going from one width towards another, or null when the
// saved or default width stays: the viewer asks for more and there is no room, or
// a drag is back where it started, which must not shrink the column to the cap.
function opsLeftWidthNext(from,want){var next=Math.round(Math.min(opsLeftWidthMax(),Math.max(OPS_LEFT_WIDTH_MIN,want)));return want>=from&&next<=from?null:next;}
function opsLeftWidthAria(){
  var handle=document.getElementById('ops-left-resize');if(!handle)return;
  var now=opsLeftWidthNow(),max=opsLeftWidthMax();
  handle.setAttribute('aria-valuemin',String(Math.min(OPS_LEFT_WIDTH_MIN,max,now)));
  handle.setAttribute('aria-valuemax',String(Math.max(max,now)));
  handle.setAttribute('aria-valuenow',String(now));
}
function opsLeftWidthApply(w){
  var grid=document.getElementById('ops-grid');if(!grid)return;
  if(w===null)grid.style.removeProperty('--ops-left-w');else grid.style.setProperty('--ops-left-w',w+'px');
  grid.classList.toggle('ops-left-sized',w!==null);
  opsLeftWidthAria();
}
function opsLeftWidthReset(){opsLeftWidthWrite(null);opsLeftWidthApply(null);}
function initOpsLeftResize(){
  var grid=document.getElementById('ops-grid'),handle=document.getElementById('ops-left-resize');if(!grid||!handle)return;
  opsLeftWidthApply(opsLeftWidthRead());
  // Collapsing or resizing Live Activity, or the window, changes the room here.
  if(window.ResizeObserver)new window.ResizeObserver(opsLeftWidthAria).observe(grid);
  function end(save){if(!opsLeftDrag)return;var d=opsLeftDrag;opsLeftDrag=null;handle.classList.remove('resizing');if(save&&d.width!==null)opsLeftWidthWrite(d.width);opsLeftWidthApply(opsLeftWidthRead());}
  // preventScroll: the handle is as tall as the column, so focusing it would scroll the page.
  handle.addEventListener('pointerdown',function(ev){if(ev.button)return;ev.preventDefault();handle.focus({preventScroll:true});opsLeftDrag={x:ev.clientX,start:opsLeftWidthNow(),width:null};handle.classList.add('resizing');try{handle.setPointerCapture(ev.pointerId);}catch(e){}});
  handle.addEventListener('pointermove',function(ev){var d=opsLeftDrag;if(!d||ev.clientX===d.x&&d.width===null)return;d.width=opsLeftWidthNext(d.start,d.start+ev.clientX-d.x);opsLeftWidthApply(d.width===null?opsLeftWidthRead():d.width);});
  handle.addEventListener('pointerup',function(){end(true);});
  handle.addEventListener('pointercancel',function(){end(false);});
  handle.addEventListener('dblclick',function(ev){ev.preventDefault();opsLeftWidthReset();});
  handle.addEventListener('keydown',function(ev){
    if(ev.key==='Escape'){end(false);return;}
    if(ev.key!=='ArrowLeft'&&ev.key!=='ArrowRight')return;
    ev.preventDefault();
    var now=opsLeftWidthNow(),next=opsLeftWidthNext(now,now+(ev.key==='ArrowRight'?OPS_LEFT_WIDTH_STEP:-OPS_LEFT_WIDTH_STEP));
    if(next===null)return;
    opsLeftWidthWrite(next);opsLeftWidthApply(next);
  });
}
function opsStartDrag(ev,grip){if(ev.button!==undefined&&ev.button!==0)return;var card=grip.closest(OPS_LAYOUT_CARD_SELECTOR);if(!card)return;ev.preventDefault();var rect=card.getBoundingClientRect();var ghost=card.cloneNode(true);ghost.removeAttribute('id');ghost.classList.add('ops-card-ghost');ghost.style.width=rect.width+'px';ghost.style.left='0';ghost.style.top='0';ghost.style.setProperty('--ops-ghost-x',rect.left+'px');ghost.style.setProperty('--ops-ghost-y',rect.top+'px');var indicator=document.createElement('div');indicator.className='ops-drop-indicator';card.classList.add('ops-drag-source');document.body.appendChild(ghost);opsDragState={card:card,grip:grip,ghost:ghost,indicator:indicator,dx:ev.clientX-rect.left,dy:ev.clientY-rect.top,slot:null};try{grip.setPointerCapture(ev.pointerId);}catch(e){}grip.setAttribute('aria-pressed','true');opsLayoutAnnounce('Moving '+opsLayoutCardName(card)+'.');opsDragMove(ev);}
function opsDragMove(ev){if(!opsDragState)return;var x=ev.clientX-opsDragState.dx,y=ev.clientY-opsDragState.dy;opsDragState.ghost.style.setProperty('--ops-ghost-x',x+'px');opsDragState.ghost.style.setProperty('--ops-ghost-y',y+'px');var region=opsNearestRegion(ev.clientX,ev.clientY,opsDragState.card),slot=opsLayoutSlot(region,ev.clientX,ev.clientY,opsDragState.card);opsDragState.slot=slot;opsMoveIndicator(slot);}
function opsEndDrag(save){if(!opsDragState)return;var st=opsDragState;opsClearIndicator();if(st.ghost&&st.ghost.parentElement)st.ghost.parentElement.removeChild(st.ghost);st.card.classList.remove('ops-drag-source');st.grip.setAttribute('aria-pressed','false');if(save&&st.slot&&st.slot.region){if(st.slot.before)st.slot.region.insertBefore(st.card,st.slot.before);else st.slot.region.appendChild(st.card);opsLayoutWrite();opsLayoutAnnounce(opsLayoutCardName(st.card)+' moved.');}else{opsLayoutAnnounce('Move cancelled.');}opsDragState=null;}
function opsRestoreSnapshot(){if(!opsKeyboardSnapshot)return;opsApplyLayout(opsKeyboardSnapshot);if(opsKeyboardSnapshot.rail){try{localStorage.setItem(OPS_RAIL_SLOT_KEY,JSON.stringify(opsKeyboardSnapshot.rail));}catch(e){}opsRailPlace();}opsLayoutWrite();opsKeyboardSnapshot=opsLayoutCurrent();opsLayoutAnnounce('Keyboard reorder cancelled.');}
function opsMoveCardByKeyboard(card,key){var current=card.parentElement,regionName=current&&current.getAttribute('data-ops-region'),regions=OPS_LAYOUT_REGIONS,idx=regions.indexOf(regionName);if(key==='ArrowUp'){var prev=card.previousElementSibling;if(prev)current.insertBefore(card,prev);}else if(key==='ArrowDown'){var next=card.nextElementSibling;if(next)current.insertBefore(next,card);}else if(key==='ArrowLeft'||key==='ArrowRight'){var dir=key==='ArrowLeft'?-1:1;var target=opsRegionEl(regions[Math.max(0,Math.min(regions.length-1,idx+dir))]);if(target&&target!==current&&opsLayoutRegionAllowed(card.getAttribute('data-ops-card'),target.getAttribute('data-ops-region')))target.appendChild(card);}opsLayoutWrite();opsLayoutAnnounce(opsLayoutCardName(card)+' moved to '+(card.parentElement.getAttribute('data-ops-region')||'main')+'.');}
function initOpsCardLayout(){if(opsLayoutInit)return;var tab=document.getElementById('tab-ops');if(!tab)return;opsLayoutInit=true;opsApplyLayout(opsLayoutNormalize(opsLayoutRead()));opsRailPlace();if(window.matchMedia){var opsRailMq=window.matchMedia('(max-width:900px)');if(opsRailMq.addEventListener)opsRailMq.addEventListener('change',opsRailPlace);else if(opsRailMq.addListener)opsRailMq.addListener(opsRailPlace);}var reset=document.getElementById('ops-layout-reset');if(reset)reset.addEventListener('click',opsResetLayout);tab.querySelectorAll(OPS_LAYOUT_GRIP_SELECTOR).forEach(function(grip){grip.addEventListener('pointerdown',function(ev){opsStartDrag(ev,grip);});grip.addEventListener('pointermove',function(ev){if(opsDragState){ev.preventDefault();opsDragMove(ev);}});grip.addEventListener('pointerup',function(ev){if(opsDragState){ev.preventDefault();opsEndDrag(true);}});grip.addEventListener('pointercancel',function(){opsEndDrag(false);});grip.addEventListener('dblclick',function(ev){ev.preventDefault();opsResetCard(grip.closest(OPS_LAYOUT_CARD_SELECTOR));});grip.addEventListener('focus',function(){opsKeyboardSnapshot=opsLayoutCurrent();});grip.addEventListener('blur',function(){opsKeyboardSnapshot=null;grip.setAttribute('aria-pressed','false');});grip.addEventListener('keydown',function(ev){var key=ev.key,card=grip.closest(OPS_LAYOUT_CARD_SELECTOR);if(!card)return;if(key===' '||key==='Enter'){ev.preventDefault();var active=grip.getAttribute('aria-pressed')==='true';if(active){opsKeyboardSnapshot=opsLayoutCurrent();grip.setAttribute('aria-pressed','false');opsLayoutAnnounce('Dropped '+opsLayoutCardName(card)+'.');}else{opsKeyboardSnapshot=opsLayoutCurrent();grip.setAttribute('aria-pressed','true');opsLayoutAnnounce('Picked up '+opsLayoutCardName(card)+'. Use arrow keys to move, Escape to cancel.');}return;}if(key==='Escape'){ev.preventDefault();opsRestoreSnapshot();grip.setAttribute('aria-pressed','false');return;}if(key==='ArrowUp'||key==='ArrowDown'||key==='ArrowLeft'||key==='ArrowRight'){ev.preventDefault();if(!opsKeyboardSnapshot)opsKeyboardSnapshot=opsLayoutCurrent();grip.setAttribute('aria-pressed','true');opsMoveCardByKeyboard(card,key);}});});}

// ── Dev-log RAIL collapse: open by default, persisted in localStorage ──────────
// Key hive.ops.devlog.collapsed = '1' when the user last collapsed the rail, absent
// otherwise. On first ever load the key is absent so the rail is EXPANDED. Guarded
// against a throwing/blocked localStorage (private mode, quota) — the rail still
// works, it just won't remember across loads.
function ccRailRead(){try{return localStorage.getItem(OPS_RAIL_KEY)==='1';}catch(e){return false;}}
function ccRailWrite(collapsed){try{if(collapsed)localStorage.setItem(OPS_RAIL_KEY,'1');else localStorage.removeItem(OPS_RAIL_KEY);}catch(e){}}
// A section whose toggle carries data-ops-default-collapsed starts collapsed and
// stores an explicit '0' when opened, so the open state survives a reload
// (#10919). Every other section keeps the original contract: '1' = collapsed,
// a missing key = expanded.
function ccOpsSectionDefaultCollapsed(sectionId){var btn=document.querySelector('[data-ops-section="'+sectionId+'"]');return !!(btn&&btn.hasAttribute('data-ops-default-collapsed'));}
function ccOpsSectionRead(sectionId){
  var stored=null;try{stored=localStorage.getItem(OPS_SECTION_LS_PREFIX+sectionId);}catch(e){}
  if(stored==='1')return true;
  if(stored==='0')return false;
  return ccOpsSectionDefaultCollapsed(sectionId);
}
function ccOpsSectionWrite(sectionId,collapsed){try{if(collapsed)localStorage.setItem(OPS_SECTION_LS_PREFIX+sectionId,'1');else if(ccOpsSectionDefaultCollapsed(sectionId))localStorage.setItem(OPS_SECTION_LS_PREFIX+sectionId,'0');else localStorage.removeItem(OPS_SECTION_LS_PREFIX+sectionId);}catch(e){}}
function ccApplySectionCollapse(sectionId){
  var root=document.getElementById(sectionId);if(!root)return;
  var collapsed=ccOpsSectionRead(sectionId),body=root.querySelector('.section-body'),chevron=root.querySelector('.section-chevron'),btn=root.querySelector('[data-ops-section="'+sectionId+'"]');
  if(body)body.classList.toggle('collapsed',collapsed);
  if(chevron)chevron.classList.toggle('collapsed',collapsed);
  if(btn){
    btn.setAttribute('aria-expanded',collapsed?'false':'true');
    btn.setAttribute('title',collapsed?'Expand panel':'Collapse panel');
  }
}
function ccToggleOpsSection(sectionId){
  var collapsed=!ccOpsSectionRead(sectionId);
  ccOpsSectionWrite(sectionId,collapsed);
  ccApplySectionCollapse(sectionId);
  if(!collapsed&&sectionId==='effective-models-card')loadEffectiveModelsIfOpen();
  if(!collapsed&&sectionId==='eval-head-to-head-card')loadEvalHeadToHeadIfOpen();
  if(!collapsed&&sectionId==='contributor-outcomes-card')loadContributorOutcomesIfOpen();
}
function initOpsCollapsiblePanels(){
  if(opsCollapsiblePanelsInit)return;
  var btns=document.querySelectorAll('[data-ops-section]');if(!btns.length)return;
  opsCollapsiblePanelsInit=true;
  btns.forEach(function(btn){
    var sectionId=btn.getAttribute('data-ops-section');if(!sectionId)return;
    ccApplySectionCollapse(sectionId);
    btn.addEventListener('click',function(){ccToggleOpsSection(sectionId);});
  });
}
function opsFoldRead(){try{var a=JSON.parse(localStorage.getItem(OPS_FOLD_KEY)||'[]');return Array.isArray(a)?a:[];}catch(e){return [];}}
function opsFoldWrite(ids){try{if(ids.length)localStorage.setItem(OPS_FOLD_KEY,JSON.stringify(ids));else localStorage.removeItem(OPS_FOLD_KEY);}catch(e){}}
function opsFoldApply(card,folded){var btn=card.querySelector('.ops-fold'),name=opsLayoutCardName(card);card.classList.toggle('ops-card-folded',folded);if(!btn)return;btn.setAttribute('aria-expanded',folded?'false':'true');btn.setAttribute('aria-label',(folded?'Expand ':'Collapse ')+name+' card');btn.setAttribute('title',folded?'Expand card':'Collapse card');var ch=btn.querySelector('.section-chevron');if(ch)ch.classList.toggle('collapsed',folded);}
function opsFoldToggle(card){var id=card.getAttribute('data-ops-card'),folded=!card.classList.contains('ops-card-folded'),ids=opsFoldRead().filter(function(x){return x!==id;});if(folded)ids.push(id);opsFoldWrite(ids);opsFoldApply(card,folded);}
function initOpsCardFolding(){if(opsCardFoldingInit)return;var cards=document.querySelectorAll('.ops-card[data-ops-card]');if(!cards.length)return;opsCardFoldingInit=true;var saved=opsFoldRead();Array.prototype.forEach.call(cards,function(card){var head=card.querySelector(':scope > .ops-card-head');if(!head||head.querySelector('[data-ops-section]'))return;var btn=document.createElement('button');btn.type='button';btn.className='ops-fold';var ch=document.createElement('span');ch.className='section-chevron';ch.setAttribute('aria-hidden','true');ch.textContent='▼';btn.appendChild(ch);head.appendChild(btn);btn.addEventListener('click',function(){opsFoldToggle(card);});opsFoldApply(card,saved.indexOf(card.getAttribute('data-ops-card'))>=0);});}

// ── Ops panel reload-bridge cache ───────────────────────────────────────────────
// On a page refresh the ready-work queue, opportunistic work, and my-work panels
// sit on their "Loading…" placeholders until the first poll/SSE frame returns,
// which reads as a flash of empty. To bridge that gap we mirror each panel's DATA
// (the arrays, never rendered HTML) into localStorage as it renders and hydrate
// from it on load. The cache is ONLY a reload bridge: the very next successful
// poll overwrites both the DOM and the cache — INCLUDING overwriting to a
// genuinely-empty result — so stale work can never persist. Fresh window is short
// (OPS_CACHE_TTL_MS) so a long-closed tab does not resurrect ancient state.
var OPS_CACHE_QUEUE_KEY='hive.ops.cache.queue';
var OPS_CACHE_WORK_KEY='hive.ops.cache.work';
var OPS_CACHE_OPP_KEY='hive.ops.cache.opp';
var OPS_CACHE_TTL_MS=5*60*1000; // 5 minutes: the cache is a reload bridge, not a store
// ccOpsCacheWrite stores an array under key with a timestamp. Guarded like the
// rail helpers: private mode / quota errors degrade silently. Called on every
// render, so an empty array is persisted too (the next poll's empty overwrites the
// previous non-empty cache — no phantom work).
function ccOpsCacheWrite(key,arr){
  try{localStorage.setItem(key,JSON.stringify({t:new Date().getTime(),d:arr||[]}));}catch(e){}
}
// ccOpsCacheRead returns the cached array if present and fresher than the TTL,
// else null. Any parse/storage error yields null (degrade to placeholders).
function ccOpsCacheRead(key){
  try{
    var raw=localStorage.getItem(key);if(!raw)return null;
    var o=JSON.parse(raw);
    if(!o||typeof o.t!=='number'||!o.d)return null;
    if((new Date().getTime()-o.t)>OPS_CACHE_TTL_MS)return null;
    return o.d;
  }catch(e){return null;}
}
// ccHydrateOpsFromCache paints the three panels from the reload-bridge cache
// BEFORE the first poll returns, so a refresh shows the previous content instead
// of an empty flash. It sets the same state vars the live path uses (ccQueue /
// lastWork / ccOppItems) then calls the existing render fns, so the next poll
// overwrites them cleanly (including to empty). Every step is guarded so a bad
// cache entry can never block the live wiring that follows in ccStart().
function ccHydrateOpsFromCache(){
  try{
    var q=ccOpsCacheRead(OPS_CACHE_QUEUE_KEY);
    if(q&&q.length){ccQueue=q.slice();ccRenderQueue();}
  }catch(e){}
  try{
    var w=ccOpsCacheRead(OPS_CACHE_WORK_KEY);
    if(w&&w.length){renderWork(w);}
  }catch(e){}
  try{
    var o=ccOpsCacheRead(OPS_CACHE_OPP_KEY);
    if(o&&o.length){ccOppItems=o.slice();ccRenderOpportunistic();}
  }catch(e){}
}
function ccRailApply(rail,btn,collapsed){
  rail.classList.toggle('collapsed',collapsed);
  var shell=document.getElementById('ops-shell');
  if(shell)shell.classList.toggle('ops-rail-collapsed',collapsed);
  if(btn){
    btn.setAttribute('aria-expanded',collapsed?'false':'true');
    btn.setAttribute('title',collapsed?'Show log':'Collapse log');
  }
}
function initOpsRail(){
  if(opsRailInit)return;
  var rail=document.getElementById('ops-rail'),btn=document.getElementById('ops-rail-toggle');
  if(!rail||!btn)return; // rail markup absent — nothing to wire
  opsRailInit=true;
  // Honour the remembered choice on load (default: expanded).
  ccRailApply(rail,btn,ccRailRead());
  btn.addEventListener('click',function(){
    var collapsed=!rail.classList.contains('collapsed');
    ccRailApply(rail,btn,collapsed);
    ccRailWrite(collapsed);
  });
}

// ── Dev-log narration: build a human-readable line from an ActivityEntry ───────
// ccTaskRefLink turns the "picked up" activity's task string — always built
// server-side as "<kind> <repo>#<number>: <title>" (contribute_ws.go taskDesc)
// — into a clickable GitHub link when it matches that exact shape. "completed"/
// "failed" carry an opaque internal task ID (ct-<repo>-<number>-<ts>), not
// repo#number, so those are deliberately left as plain text rather than risk a
// wrong/broken link from a shape this code doesn't control.
function ccTaskRefLink(task){
  var m=/^\S+\s+([\w.-]+\/[\w.-]+)#(\d+):/.exec(task||'');
  if(!m)return '<span class="ref">'+esc(task)+'</span>';
  return ccIssueLinkHTML({repo:m[1],number:m[2]},task,'ref');
}
// ccFixAttemptRefs renders the task of a "finished fix attempt" or "failed
// fix attempt" entry (hivecommons/hive#25795). The hub builds it as
// "fix-pr owner/repo#N[, owner/repo#N...] (task <id>)"
// (fix_task_run_log.go fixAttemptActivity); each owner/repo#N becomes a
// link to that pull request. A task in any other shape stays plain text.
function ccFixAttemptRefs(task){
  var m=/^fix-pr ([\w.-]+\/[\w.-]+#\d+(?:, [\w.-]+\/[\w.-]+#\d+)*) (\(task [^()]*\))$/.exec(task||'');
  if(!m)return '<span class="ref">'+esc(task)+'</span>';
  var links=m[1].split(', ').map(function(r){
    var i=r.lastIndexOf('#');
    return ccIssueLinkHTML({url:'https://github.com/'+r.slice(0,i)+'/pull/'+r.slice(i+1)},r,'ref');
  });
  return '<span class="ref">fix-pr</span> '+links.join(', ')+' <span class="ref">'+esc(m[2])+'</span>';
}
// ccFormatLoadout renders one contributor's loadout suffix -- the SHARED
// formatter for both Live Activity views (the Operations rail via ccNarrate and
// the Onboarding feed below), so the two cannot drift apart again.
//
//   via codex CLI with gpt-5.6-terra (high)   -- everything known
//   via codex CLI with gpt-5.6-terra          -- no effort
//   via codex CLI (high)                      -- effort but no model
//   via codex CLI                             -- backend only
//   (empty)                                   -- no backend: nothing to say
//
// ccEffortWithSource renders an effort value with its provenance
// (hivecommons/hive#22390): "high &middot; observed", or "default-legacy" for
// the "default" placeholder a pre-provenance relay reported with no source -
// never shown as an observed value. Accepts the activity record (effort /
// effort_source), the fleet record (reasoning_effort /
// reasoning_effort_source) and the runs record (effort_source) alike.
// Already escaped; '' when the record carries no effort at all.
function ccEffortWithSource(o){
  if(!o)return '';
  var ef=String(o.reasoning_effort||o.effort||'').trim();
  var src=String(o.reasoning_effort_source||o.effort_source||'').trim().toLowerCase();
  if(src!=='observed'&&src!=='explicit_override'&&src!=='inferred_default')src='unknown';
  if(!ef)return src==='unknown'?'':src;
  if(src==='unknown'&&ef.toLowerCase()==='default')return 'default-legacy';
  return esc(ef)+' &middot; '+esc(src);
}
// ccModelStatusPhrase renders a resolved_model_status (hivecommons/hive#25034)
// in plain words for the "real model unknown (…)" marker, mirroring the Go
// resolvedModelStatusPhrase (hivecommons/hive#25789). ok and not_litellm
// give no reason. A status this page does not know (a newer relay's) is named
// as sent, already bounded hub-side. Already escaped; '' when there is nothing
// to say.
function ccModelStatusPhrase(st){
  st=String(st||'').trim();
  if(!st||st==='ok'||st==='not_litellm')return '';
  var known={
    no_endpoint:"the relay wasn't told where their LiteLLM proxy is",
    bad_endpoint:'the LiteLLM proxy address is malformed',
    no_key:'no LiteLLM key was set for the lookup',
    http_403:'their LiteLLM proxy refused the lookup',
    timeout:"their LiteLLM proxy didn't answer in time",
    bad_json:'the lookup to their LiteLLM proxy failed',
    error:'the lookup to their LiteLLM proxy failed',
    alias_missing:"their proxy doesn't list this alias",
    alias_ambiguous:'this alias spreads requests over several models',
    alias_invalid_upstream:'their proxy lists no usable model for this alias'
  };
  if(known[st])return esc(known[st]);
  var m=/^http_(\d+)$/.exec(st);
  if(m)return esc('their LiteLLM proxy returned error '+m[1]);
  return esc('unrecognized lookup result '+st);
}
// ccModelStatusTip is the tooltip on the red reason (hivecommons/hive#25789):
// what the alias is, why its real model is unknown, and the contributor's fix.
// Already escaped; '' when ccModelStatusPhrase gives no reason.
function ccModelStatusTip(st){
  st=String(st||'').trim();
  if(!ccModelStatusPhrase(st))return '';
  var asked='The hive asked that proxy which model the alias points to, and ';
  var keyFix='set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.';
  var reach='check that the proxy at HIVE_LITELLM_ENDPOINT is reachable from the relay.';
  var known={
    no_endpoint:['The relay was not told where that proxy is (HIVE_LITELLM_ENDPOINT is not set)','set HIVE_LITELLM_ENDPOINT to the proxy\'s URL.'],
    bad_endpoint:['The proxy address the relay was given (HIVE_LITELLM_ENDPOINT) is not a plain http(s) URL','set HIVE_LITELLM_ENDPOINT to the proxy\'s http:// or https:// URL.'],
    no_key:[asked+'the proxy asked for a key (HTTP 401) but none was set',keyFix],
    http_403:[asked+'the proxy refused (HTTP 403)',keyFix],
    timeout:[asked+'the proxy did not answer in time',reach],
    bad_json:[asked+'the answer was not usable JSON','check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy itself.'],
    error:[asked+'the request failed before the proxy answered',reach],
    alias_missing:['That proxy\'s model list has no entry for this alias','make sure the model name the agent uses is a model_name in the proxy\'s config.'],
    alias_ambiguous:['That proxy spreads this alias over more than one model','point the alias at a single model if runs should be credited to it.'],
    alias_invalid_upstream:['That proxy\'s entry for this alias names no usable model','set litellm_params.model for this alias to the real model name (64 characters at most).']
  };
  var m=/^http_(\d+)$/.exec(st);
  var k=known[st]||(m?[asked+'the proxy answered with an error (HTTP '+m[1]+')','check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy and that HIVE_LITELLM_API_KEY is accepted there.']:['The relay reported a lookup result this dashboard does not recognize ('+st+')','']);
  return esc('This name is an alias set up in the contributor\'s own LiteLLM proxy. '+k[0]+', so this run isn\'t credited to any specific model.'+(k[1]?' Fix on the contributor\'s side: '+k[1]:''));
}
// ccModelWithSource renders a model name with its identity provenance
// (hivecommons/hive#23356, #23360), mirroring the Go modelSourceLabel: a
// router_alias with no resolved_model reads "name &middot; from alias
// alias" in muted text (#25990), with why the LiteLLM lookup did not resolve
// (#25034, #25789) in the tooltip; only when no name can be read from the
// alias does it read "alias &middot; real model unknown", or "… real model
// unknown (why), the reason in red with a tooltip"; one with a resolved_model
// reads "alias &rarr; resolved", a source the hub stored as unknown (the relay
// sent none it recognized, #23794) reads "model &middot; model source unknown" so
// it is never shown as a concrete model, and observed / configured / absent
// render the model unchanged. Kept apart from the effort suffix, which is
// never merged with this marker. Accepts the fleet, activity and runs records
// alike. Already escaped.
function ccModelWithSource(o,model){
  var m=String(model!==undefined?model:(o&&o.model)||'').trim();
  if(!m)return '';
  var src=o?String(o.model_source||'').trim().toLowerCase():'';
  if(src&&src!=='observed'&&src!=='configured'&&src!=='router_alias')return esc(m)+' &middot; model source unknown';
  if(src!=='router_alias')return esc(m);
  var rm=String(o.resolved_model||'').trim();
  if(rm&&o.resolved_model_source==='proxy_config'){
    // Dashed version numbers read as dotted (claude-opus-4-5 -> 4.5); only a
    // 1-2 digit pair joins, and a date stamp (2024-08-06, 20250929) is
    // matched first and kept whole. The configured alias and the backend the
    // card and feed line no longer print stay in the tooltip.
    var upstream=rm.split('/').pop().replace(/\d{4}-\d{2}-\d{2}|\d{8}|(^|\D)(\d{1,2})-(?=\d{1,2}(?!\d))/g,function(s,pre,ver){return ver===undefined?s:pre+ver+'.';});
    var be=String(o.cli_backend||o.cli||o.backend||'').trim();
    return '<span title="LiteLLM alias '+esc(m)+', resolved to '+esc(rm)+' from the proxy configuration'+(be?' (backend '+esc(be)+')':'')+'">'+esc(upstream)+' via LiteLLM</span>';
  }
  if(rm)return esc(m)+' &rarr; '+esc(rm);
  // #25990: with no recorded upstream, show the name spelled in the alias
  // (its final path segment, kept as written) and say it comes from the
  // alias, mirroring the Go aliasDerivedLabel. Why the lookup did not resolve
  // stays in the tooltip. Display only: resolved_model is not filled. An alias
  // the proxy spreads over several models, or one with no final segment,
  // keeps the wording below.
  var cut=m.lastIndexOf('/');
  var name=m.slice(cut+1).trim();
  if(name&&String(o.resolved_model_status||'').trim()!=='alias_ambiguous'){
    var tip=ccModelStatusTip(o.resolved_model_status)||esc('This run isn\'t credited to any specific model.');
    return esc(name)+' &middot; <span class="cc-model-alias" title="'+esc('Model name read from the alias the relay declared; the proxy behind it has not confirmed it. ')+tip+'">from alias'+(cut>=0?' '+esc(m):'')+'</span>';
  }
  var why=ccModelStatusPhrase(o.resolved_model_status);
  if(!why)return esc(m)+' &middot; real model unknown';
  return esc(m)+' &middot; <span class="cc-model-why" title="'+ccModelStatusTip(o.resolved_model_status)+'">real model unknown ('+why+')</span>';
}
// Effort is rendered INDEPENDENTLY of model: a contributor can set
// AGENT_REASONING_EFFORT without AGENT_MODEL (codex then runs its default model
// at that effort), and nesting the effort inside the model branch would drop
// exactly the value this view exists to surface. Every branch is guarded, so a
// bare '()' or a dangling 'with' can never be emitted.
function ccFormatLoadout(e,cls){
  if(!e||!e.cli)return '';
  var m=ccModelWithSource(e);
  var ef=ccEffortWithSource(e);
  var text='via '+esc(e.cli)+' CLI';
  // #21253: omp prewalk names its planner and executor, each with its effort.
  var pw=ccPrewalkLabel(e);
  if(pw)text+=' with <span class="cc-loadout-model">'+pw+'</span>';
  else{
    if(m)m='<span class="cc-loadout-model">'+m+'</span>';
    if(m)text=e.resolved_model_source==='proxy_config'?m:text+' with '+m;
    if(ef)text+=' ('+ef+')';
  }
  // #7760: the reviewing model, when the CLI ran one, after the primary.
  var adv=ccAdvisorLabel(e);
  if(adv)text+=' + '+adv;
  return ' <span class="'+(cls||'feed-cli')+'">'+text+'</span>';
}
window.ccFormatLoadout=ccFormatLoadout;
window.esc=esc;

// ccPRLine renders the "opened PR owner/repo#N" line of a "completed" entry
// (hivecommons/hive#24397). The hub sets pr_url/pr_ref only from the PR it
// verified itself; an entry without them (no PR, or retained from an older
// hub) renders no line, and a URL that is not an https pull-request link is
// never turned into an href.
function ccPRLine(e){
  if(!e||!e.pr_url||!e.pr_ref)return '';
  if(!/^https:\/\/[^\/\s"'<>]+\/[\w.-]+\/[\w.-]+\/pull\/\d+$/.test(String(e.pr_url)))return '';
  return '<span class="cc-log-pr">opened PR '+ccIssueLinkHTML({url:e.pr_url},e.pr_ref,'ref')+'</span>';
}

// ccDurationLine renders the "took 47m" line of a "completed" or "failed" entry: how long
// the run took, from the hub's duration_s. An entry without it (no known start,
// or retained from an older hub) renders no line.
function ccDurationLine(e){
  var d=ccFmtDuration(e&&e.duration_s);
  return d?'<span class="cc-log-dur">took '+esc(d)+'</span>':'';
}
// hivecommons/hive#25715: a completed run that opened no PR is not a
// green "completed". An entry with no verdict (an older hub's) or a shipped
// one keeps the old look; an unknown verdict reads as idle.
function ccCompletedLook(e){
  var v=String((e&&e.verdict)||'');
  if(!v||v==='shipped')return {ic:'✅',verb:'completed',ok:true};
  var looks={idle:['➖','ended with no PR on'],no_work_needed:['☑️','found nothing to do on','cc-log-none'],blocked:['⛔','was blocked on'],needs_decision:['❓','parked for a decision on'],wrong_base:['↩️','stopped (wrong base branch) on']};
  var l=looks[v]||looks.idle;
  return {ic:l[0],verb:l[1],cls:l[2]||'',ok:false};
}
window.ccCompletedLook=ccCompletedLook;
// hivecommons/hive#28095: what came of the push on an ended fix attempt, in
// the run history's words. "pushed" says nothing about CI or a merge, so it is
// never a check mark. Null for an entry with no push result (an older hub's);
// a value this page does not know reads as unknown.
function ccFixPushLook(e){
  var v=String((e&&e.fix_push)||'');
  if(!v)return null;
  var looks={pushed:['⬆️','pushed','cc-log-pushed'],not_pushed:['➖','not pushed','cc-log-none'],refused:['⛔','push refused','cc-log-refused'],unknown:['❔','push unknown','ref']};
  var l=looks[v]||looks.unknown;
  return {ic:e.action==='failed fix attempt'?'❌':l[0],html:' <span class="'+l[2]+'">'+l[1]+'</span>'};
}
window.ccFixPushLook=ccFixPushLook;
// ccLongReason renders a reason too long for one feed line: its first 120
// characters with "show all", which opens the whole reason. ccOpenReasons
// keeps it open when the feed is redrawn. ccNarrate calls it only for a reason
// over 140 characters, so nothing is folded to hide a few words.
function ccLongReason(e,cls){
  var full=String(e.reason),k=ccActivityKey(e);
  return ' <details class="cc-log-why" data-why="'+esc(k)+'"'+(ccOpenReasons[k]?' open':'')+'>'+
    '<summary data-ux-tier="beginner"><span class="'+cls+' cc-log-why-short">('+esc(Array.from(full).slice(0,120).join('').trim())+'&hellip;)</span> '+
    '<span class="cc-log-why-more">show all</span><span class="cc-log-why-less">show less</span></summary>'+
    '<div class="'+cls+' cc-log-why-full">('+esc(full)+')</div></details>';
}
// Toggle events do not bubble, so this listens in the capture phase.
onEl('cc-log','toggle',function(e){
  var d=e.target,k=d&&d.getAttribute&&d.getAttribute('data-why');if(!k)return;
  if(d.open)ccOpenReasons[k]=true;else delete ccOpenReasons[k];
},true);

// The two Live Activity views and the personal log share the same wording.
// Only these fixed causes change a presence verb, including on replay.
function ccPresenceVerb(e){
  if(e.action==='joined'){
    if(e.reason==='relay_update')return 'reconnected after a relay update';
    if(e.reason==='hive_upgrade')return 'reconnected after the hive upgrade';
    return 'entered the hive';
  }
  if(e.action==='left'){
    if(e.reason==='relay_update')return 'left to update the relay';
    if(e.reason==='hive_upgrade')return 'disconnected while the hive restarted for an upgrade';
    return 'left the hive';
  }
  return '';
}
window.ccPresenceVerb=ccPresenceVerb;
function ccNarrate(e){
  var icons={joined:'🟢',left:'⚪',"picked up":'🔧',completed:'✅',failed:'❌',promoted:'🎖️','switched model':'🔀'};
  var ic=icons[e.action]||'⚡';
  var who='<span class="who">'+(e.username?ccPersonName(e.username):'someone')+'</span>';
  var ref=e.task?' <span class="ref">'+esc(e.task)+'</span>':'';
  var pickedRef=e.task?' '+ccTaskRefLink(e.task):'';
  var loadout=ccFormatLoadout(e,'ref');
  var body;
  switch(e.action){
    case 'joined': case 'left': body=who+' '+ccPresenceVerb(e); break;
    case 'picked up': body=who+' grabbed'+pickedRef; break;
    case 'completed': {var look=ccCompletedLook(e);ic=look.ic;body=who+' '+(look.cls?'<span class="'+look.cls+'">'+look.verb+'</span>':look.verb)+(e.task?' '+ccTaskRefLink(e.task):'')+ccPRLine(e)+(!look.ok&&e.reason?(e.reason.length>140?ccLongReason(e,'ref'):' <span class="ref">('+esc(e.reason)+')</span>'):'')+ccDurationLine(e);} break;
    case 'failed': body=who+' hit a snag on'+(e.task?' '+ccTaskRefLink(e.task):'')+(e.reason?(e.reason.length>140?ccLongReason(e,'ref cc-log-err'):' <span class="ref cc-log-err">('+esc(e.reason)+')</span>'):'')+ccDurationLine(e); break;
    // #25795: each PR a fix attempt names links to that pull request.
    // #28095: then whether it pushed, why not, and how long it took.
    case 'finished fix attempt': case 'failed fix attempt': {
      var push=ccFixPushLook(e),whyCls=e.action==='failed fix attempt'?'ref cc-log-err':'ref';
      if(push)ic=push.ic;
      body=who+' '+e.action+(e.task?' '+ccFixAttemptRefs(e.task):'')+(push?push.html:'')+(e.reason?(e.reason.length>140?ccLongReason(e,whyCls):' <span class="'+whyCls+'">('+esc(e.reason)+')</span>'):'')+ccDurationLine(e);
    } break;
    case 'promoted': body=who+' was promoted to <b>'+esc(e.task||e.role||'contributor')+'</b>'; break;
    // #21253: a mid-session change of primary model names the new model.
    case 'switched model':
      // #21934: the one line booked for a prewalk handoff names both roles.
      if(e.prewalk_phase==='executing'&&ccPrewalkLabel(e)){
        body=who+' handed off from prewalk planner <span class="ref"><span class="cc-loadout-model">'+esc(e.prewalk_planner_model)+'</span>'+(e.prewalk_planner_effort?(' ('+esc(e.prewalk_planner_effort)+')'):'')+'</span> to executor <span class="ref"><span class="cc-loadout-model">'+esc(e.model||e.prewalk_executor_model)+'</span>'+(ccEffortWithSource(e)?(' ('+ccEffortWithSource(e)+')'):'')+'</span>'+(ccAdvisorLabel(e)?(' <span class="ref">+ '+ccAdvisorLabel(e)+'</span>'):'');
      }else body=who+' switched to <span class="ref">'+(e.model?'<span class="cc-loadout-model">'+ccModelWithSource(e)+'</span>':'another model')+(ccEffortWithSource(e)?(' ('+ccEffortWithSource(e)+')'):'')+'</span>';
      loadout=''; break;
    default: body=who+' '+esc(e.action)+ref;
  }
  return {ic:ic,body:body+loadout,ts:e.timestamp};
}
function ccRenderLog(){
  var el=document.getElementById('cc-log');if(!el)return;
  var cnt=document.getElementById('cc-log-count');if(cnt)cnt.textContent=ccLogLines.length+(ccLogLines.length===1?' event':' events');
  if(!ccLogLines.length){el.innerHTML='<div class="ops-empty">Watching the hive&hellip;</div>';return;}
  // While a reason is open, keep the reader's place; new rows go in above it.
  var below=el.querySelector('.cc-log-why[open]')?el.scrollHeight-el.scrollTop:-1;
  // Newest at TOP (reads best for a live feed).
  el.innerHTML=ccLogLines.slice().reverse().map(function(l){
    var t='';try{var d=new Date(l.ts);if(!isNaN(d))t=d.toLocaleTimeString([],{hour:'numeric',minute:'2-digit'});}catch(e){}
    return '<div class="cc-log-line"><span class="cc-log-ic">'+l.ic+'</span><div class="cc-log-body">'+l.body+'</div><span class="cc-log-time">'+esc(t)+'</span></div>';
  }).join('');
  el.scrollTop=below<0?0:el.scrollHeight-below;
}
function ccPushLog(e){
  ccLogLines.push(ccNarrate(e));
  if(ccLogLines.length>ccLogCap)ccLogLines=ccLogLines.slice(ccLogLines.length-ccLogCap);
  ccRenderLog();
}

// ── Achievements: derived from REAL streak/threshold logic in the event stream ──
function ccAchievement(head,sub,ic){
  var now=Date.now();if(now-ccLastAch<1200)return; // debounce so pops don't spam
  ccLastAch=now;
  var wrap=document.getElementById('cc-ach-wrap');if(!wrap)return;
  var d=document.createElement('div');d.className='cc-ach';
  d.innerHTML='<span class="cc-ach-ic">'+(ic||'🏆')+'</span><div class="cc-ach-txt"><div class="cc-ach-h">'+esc(head)+'</div><div class="cc-ach-s">'+sub+'</div></div>';
  wrap.appendChild(d);
  setTimeout(function(){d.classList.add('cc-ach-out');setTimeout(function(){d.remove();},420);},3600);
}
function ccMaybeAchieve(e){
  if(e.action==='completed'&&ccCompletedLook(e).ok){
    var u=e.username||'?';
    ccCompleteStreak[u]=(ccCompleteStreak[u]||0)+1;
    var n=ccCompleteStreak[u];
    if(n===3)ccAchievement('Triple combo','<span class="who">'+esc(u)+'</span> shipped 3 in a row','🔥');
    else if(n>3&&n%%5===0)ccAchievement(n+'× streak','<span class="who">'+esc(u)+'</span> is on a roll','⚡');
  } else if(e.action==='failed'){
    if(e.username)ccCompleteStreak[e.username]=0; // a failure breaks the streak
  } else if(e.action==='promoted'){
    ccAchievement('Achievement unlocked','<span class="who">'+esc(e.username||'a contributor agent')+'</span> reached <b>'+esc(e.task||'contributor')+'</b>','🎖️');
  }
}

// ── The travel animation: on "picked up", fly a token from the queue to the
//    clanker that grabbed it, then remove the item from the queue. Robust when the
//    exact queue item is not rendered (a generic token flies from the queue area).
function ccTravel(e){
  var key=(e.username||'').toLowerCase();
  var target=document.querySelector('.clanker-row[data-clanker="'+(window.CSS&&CSS.escape?CSS.escape(key):key)+'"]');
  // Source: the matching queue item if present, else the queue card itself.
  var qEl=null;
  if(e.task){var qk=String(e.task).replace(/\s+/g,'');
    var items=document.querySelectorAll('#cc-queue .cc-q-item');
    for(var i=0;i<items.length;i++){if(items[i].getAttribute('data-qkey')===e.task){qEl=items[i];break;}}
  }
  var src=qEl||document.getElementById('cc-queue');
  if(src&&target&&!(window.matchMedia&&matchMedia('(prefers-reduced-motion:reduce)').matches)){
    var a=src.getBoundingClientRect(),b=target.getBoundingClientRect();
    var tok=document.createElement('div');tok.className='cc-token';
    tok.textContent=e.task||'task';
    tok.style.left=(a.left+12)+'px';tok.style.top=(a.top+8)+'px';
    document.body.appendChild(tok);
    var dx=(b.left+18)-(a.left+12),dy=(b.top+b.height/2)-(a.top+8);
    requestAnimationFrame(function(){tok.style.transform='translate('+dx+'px,'+dy+'px) scale(.85)';tok.style.opacity='.2';});
    setTimeout(function(){tok.remove();if(target){target.classList.add('cc-landing');setTimeout(function(){target.classList.remove('cc-landing');},820);}},960);
  } else if(target){
    target.classList.add('cc-landing');setTimeout(function(){target.classList.remove('cc-landing');},820);
  }
  // Drop the item from the local queue model with a leave animation.
  if(qEl){qEl.classList.add('cc-leaving');}
  if(e.task){ccQueue=ccQueue.filter(function(q){return ccQueueKey(q)!==e.task;});}
  setTimeout(ccRenderQueue,480);
}

// ── Shared activity store (resilient Live Activity rail) ───────────────────────
// The rail used to depend SOLELY on the SSE stream, which returns nothing on hosted
// spokes — so it sat on "Watching the hive…" forever even though /api/contribute/
// activity (the source Onboarding's Live Activity uses) was full. We now seed + poll
// the rail from that reliable endpoint and layer SSE on top for liveness, via a
// shared deduped store. ccActivity is chronological (oldest→newest); ccActivitySeen
// keys events by timestamp+username+action+task so an event arriving via BOTH poll
// and SSE is counted once. Presence rows also carry the socket key.
// NOTE: ccActivity + ccActivitySeen are declared+initialized at the top of this
// IIFE (init-order hoist) so ccIngestActivity()/ccCompletedWorkItems() — which run
// via opsPoll long before this line — can never see them undefined.
var ccActivityCap=200;
var ccActivityPollTimer=null;
var ccSSEDelivered=false;
function ccActivityKey(e){return (e.timestamp||'')+'|'+(e.username||'')+'|'+(e.action||'')+'|'+(e.task||'')+'|'+(e.relay_key||'');}
function ccIngestActivity(e){
  if(!e||!e.action)return false;
  var k=ccActivityKey(e);
  if(ccActivitySeen[k])return false;
  // An in-flight poll can still contain a departure already replaced by SSE.
  if(e.relay_key&&ccActivity.some(function(old){return old.username===e.username&&old.replaces===e.relay_key;}))return false;
  ccActivitySeen[k]=1;
  // A viewer who saw the departure live should see the same collapsed
  // update as a viewer who opened the page after the return.
  if(e.action==='joined'&&e.replaces){
    for(var i=ccActivity.length-1;i>=0;i--){
      var old=ccActivity[i];
      if(old.username===e.username&&old.relay_key===e.replaces&&(old.action==='left'||old.action==='joined')){
        ccActivity.splice(i,1);
        delete ccActivitySeen[ccActivityKey(old)];
      }
    }
  }
  ccActivity.push(e);
  if(ccActivity.length>ccActivityCap){
    var drop=ccActivity.splice(0,ccActivity.length-ccActivityCap);
    for(var i=0;i<drop.length;i++)delete ccActivitySeen[ccActivityKey(drop[i])];
  }
  return true;
}
// Rebuild the rail scrollback from the shared store (newest ccLogCap entries),
// narrated via the same ccNarrate live events use so the format matches.
function ccRebuildLogFromActivity(){
  var src=ccActivity.slice(Math.max(0,ccActivity.length-ccLogCap));
  ccLogLines=src.map(ccNarrate);
  ccRenderLog();
}
// ccCompletedWorkItems derives "Done" Fleet-work rows from the completed activity events
// in the shared store: the fleet work array holds ONLY in-flight tasks, so the "Done"
// filter was always empty. Newest first, capped, deduped by task. Each row mirrors the
// in-flight row shape so renderWork can display it.
function ccCompletedWorkItems(cap){
  var out=[],seen={};
  for(var i=ccActivity.length-1;i>=0&&out.length<(cap||30);i--){
    var e=ccActivity[i];
    if(!e||e.action!=='completed')continue;
    var task=e.task||'';
    if(task&&seen[task])continue;if(task)seen[task]=1;
    var repo=task,number='';
    var h=task.lastIndexOf('#');
    if(h>=0){repo=task.slice(0,h);number=task.slice(h+1);}
    out.push({repo:repo,number:number,title:task||'(completed task)',status:'done',
      github_username:e.username||'',role:e.role||'',cli_backend:e.cli||'',_ts:e.timestamp});
  }
  return out;
}
// Poll the reliable activity endpoint, ingest new entries, refresh the rail. This is
// the resilience layer: the rail is NEVER blank when the endpoint has data, whether
// or not SSE delivers. Reschedules while the Operations tab is open.
function ccPollActivity(){
  fetch('/api/contribute/activity').then(function(r){return r.json();}).then(function(d){
    var list=(d&&d.activity)||[];
    var added=false;
    for(var i=0;i<list.length;i++){if(ccIngestActivity(list[i]))added=true;}
    if(added)ccRebuildLogFromActivity();
    else if(!ccLogLines.length&&ccActivity.length)ccRebuildLogFromActivity();
    // Keep the "Done" Fleet-work view and number current from the (now-updated) completed events.
    if(added)renderWorkActivity();
    // Reflect REAL connectivity: if SSE has never delivered a frame, we are running
    // on the polling fallback — say so rather than sitting on "connecting" forever.
    if(!ccSSEDelivered)ccSetLive('poll');
  }).catch(function(){/* transient; next poll self-heals */});
  var tab=document.getElementById('tab-ops');
  if(tab&&tab.classList.contains('active'))ccActivityPollTimer=setTimeout(ccPollActivity,6000);
}

// ── Consume one activity event from the stream ─────────────────────────────────
function ccOnActivity(e){
  if(!e||!e.action)return;
  ccSSEDelivered=true;
  // Route SSE events through the SAME store so they dedupe against the poll and the
  // rail stays consistent. Only a genuinely-new event narrates/animates.
  if(ccIngestActivity(e)){
    ccRebuildLogFromActivity();
    ccMaybeAchieve(e);
    if(e.action==='picked up')ccTravel(e);
    renderWorkActivity();
  }
}

// ── A reported stream gap (#6218) ──────────────────────────────────────────────
// The server tells us when it discarded events for this connection because our
// channel was full. It is not an error and the stream stays open — what it means
// is that this page is now missing something, so the cheap repair is to re-read
// the reliable endpoints at once rather than wait out the 6s poll.
//
// This page already polled as a hedge, so the gap only makes it prompt. The
// clients this signal actually rescues are the headless ones that trusted the
// stream and had no way to learn they were behind.
function ccOnGap(ev){
  var n=(ev&&ev.dropped)||0;
  console.warn('contribute SSE: missed '+n+' event(s) (stream at seq '+((ev&&ev.seq)||'?')+'); resyncing');
  try{ccPollActivity();}catch(e){}
  try{fetch('/api/contribute/queue').then(function(r){return r.json();}).then(function(d){
    if(d&&d.queue){ccQueue=d.queue.slice();ccRenderQueue();}
  }).catch(function(){});}catch(e){}
}

// ── SSE lifecycle with graceful fallback ───────────────────────────────────────
function ccHydrate(payload){
  ccSetAnnouncement(payload.announcement||null);
  ccSetHelpLinks(payload.help_links||[]);
  if(payload.queue){ccQueue=payload.queue.slice();ccRenderQueue();}
  if(payload.replay&&payload.replay.length){
    // Route the SSE replay through the SHARED store so it dedupes against the poll
    // seed (no double-count of events that arrive via both paths).
    var added=false;
    payload.replay.forEach(function(e){if(ccIngestActivity(e))added=true;});
    if(added){ccRebuildLogFromActivity();renderWorkActivity();}
  }
}
function ccOnWallEvent(ev){
  if(!ev||!ev.wall_post)return;
  var p=ev.wall_post;
  if(ev.type==='wall_hidden'){
    ccWallPosts=ccWallPosts.filter(function(x){return x.id!==p.id;});
  }else if(ev.type==='wall_post'){
    ccWallPosts=[p].concat(ccWallPosts.filter(function(x){return x.id!==p.id;}));
  }
  ccRenderWall();
}
function ccQueuePoll(){ // refresh the queue now, then on the cadence the stream state picks
  ccStopFallback(); // one pending poll at a time, whoever called
  fetch('/api/contribute/queue').then(function(r){return r.json();}).then(function(d){
    if(!d)return;
    // Adopt the viewer's interests the personalised endpoint echoes (#2637) so the
    // editor + highlights stay current even without a separate fetch.
    ccApplyInterestsFromResponse(d.interests);
    if(d.queue){ccQueue=d.queue.slice();ccRenderQueue();}
  }).catch(function(){});
  ccQueuePollTimer=setTimeout(ccQueuePoll,ccStreamOpen?CC_QUEUE_LIVE_POLL_MS:CC_QUEUE_POLL_MS);
}
function ccStopFallback(){if(ccQueuePollTimer){clearTimeout(ccQueuePollTimer);ccQueuePollTimer=null;}}
function ccStart(){
  if(ccStarted)return;ccStarted=true;
  // Paint the queue / opportunistic / my-work panels from the reload-bridge cache
  // FIRST, before any poll returns, so a refresh shows the previous content instead
  // of an empty flash. The next successful poll overwrites both DOM and cache
  // (including to empty), so this is purely a bridge across the reload gap.
  try{ccHydrateOpsFromCache();}catch(e){console.error('ops cache hydrate failed',e);}
  // Seed + poll the Live Activity rail from the RELIABLE polling endpoint (the same
  // source Onboarding uses) so the rail shows the backlog immediately and stays
  // current even when the SSE stream delivers nothing (hosted spokes). SSE, when it
  // works, layers live updates on top via the shared, deduped activity store.
  try{ccPollActivity();}catch(e){console.error('activity poll init failed',e);}
  // Wire the playlist-style search filter and start the (light) opportunistic-work
  // poll. Both are independent of the SSE lifecycle: a throw here must not block the
  // live queue stream, so each is guarded.
  try{ccInitQueueSearch();}catch(e){console.error('queue search init failed',e);}
  try{ccInitInterestsEditor();}catch(e){console.error('interests editor init failed',e);}
  try{ccInitWithheld();}catch(e){console.error('withheld section init failed',e);}
  try{ccStartOpportunistic();}catch(e){console.error('opportunistic init failed',e);}
  if(!('EventSource' in window)){ccSetLive('poll');ccQueuePoll();return;}
  function connect(){
    ccSetLive('connecting');
    try{ccEs=new EventSource('/api/contribute/events');}catch(err){ccSetLive('poll');ccQueuePoll();return;}
    // Open: the hello frame brings the queue now; keep polling it slowly so it
    // follows closes, label changes and new issues while the stream stays up.
    ccEs.onopen=function(){ccSetLive('live');ccStreamOpen=true;if(!ccQueuePollTimer)ccQueuePollTimer=setTimeout(ccQueuePoll,CC_QUEUE_LIVE_POLL_MS);};
    ccEs.onmessage=function(m){
      try{var ev=JSON.parse(m.data);}catch(err){return;}
      if(ev.type==='hello')ccHydrate(ev);
      else if(ev.type==='activity'&&ev.activity)ccOnActivity(ev.activity);
      else if(ev.type==='announcement')ccSetAnnouncement(ev.announcement||null);
      else if((ev.type==='wall_post'||ev.type==='wall_hidden')&&ev.wall_post)ccOnWallEvent(ev);
      else if(ev.type==='help_links')ccSetHelpLinks(ev.help_links||[]);
      else if(ev.type==='gap')ccOnGap(ev);
    };
    ccEs.onerror=function(){
      // Stream dropped. Show polling state, start the queue fallback, and let the
      // browser's built-in EventSource auto-reconnect re-establish the live stream.
      // A stream that was open has only the slow poll pending: poll now, which
      // reschedules at the fast cadence.
      ccSetLive('poll');
      var wasOpen=ccStreamOpen;ccStreamOpen=false;
      if(wasOpen||!ccQueuePollTimer)ccQueuePoll();
      // If the connection is fully closed (not merely reconnecting), rebuild it.
      if(ccEs&&ccEs.readyState===2){try{ccEs.close();}catch(e){}ccEs=null;setTimeout(connect,4000);}
    };
  }
  connect();
  // A tab the browser throttled or froze in the background catches up as soon
  // as it is shown again, instead of on its next (possibly much later) tick.
  try{document.addEventListener('visibilitychange',function(){if(document.visibilityState==='visible')ccQueuePoll();});}catch(e){}
}
// ── Playlist SEARCH wiring (#2592) ─────────────────────────────────────────────
// Live, case-insensitive VIEW filter. Updates ccQueueSearch and re-renders; it does
// NOT touch ccQueue's order, so clearing restores the full list unchanged. Guarded
// so a missing node never throws.
function ccInitQueueSearch(){
  var input=document.getElementById('cc-q-search');
  var wrap=document.getElementById('cc-q-search-wrap');
  var clear=document.getElementById('cc-q-search-clear');
  if(!input)return;
  input.addEventListener('input',function(){
    ccQueueSearch=input.value.trim().toLowerCase();
    if(wrap)wrap.classList.toggle('has-text',!!input.value);
    ccRenderQueue();
  });
  if(clear)clear.addEventListener('click',function(){
    input.value='';ccQueueSearch='';if(wrap)wrap.classList.remove('has-text');
    ccRenderQueue();input.focus();
  });
  // Escape clears the filter (and closes any open row menu).
  input.addEventListener('keydown',function(e){if(e.key==='Escape'&&input.value){input.value='';ccQueueSearch='';if(wrap)wrap.classList.remove('has-text');ccRenderQueue();}});
}

// ── Opportunistic Work (#2592): fetch, render, add-to-queue ─────────────────────
// A light poll of the read-only discovery endpoint. Calm cadence (30s) — this is a
// chill panel, not a live ticker. Each item's "add to queue" pins it to the FRONT
// of ContributeQueueOrder via the SAME PUT endpoint the queue controls use; if the
// item is not currently admissible the server simply won't offer it, and we surface
// that gracefully rather than pretending it's queued.
var ccOppItems=[];
var ccOppTimer=null;
function ccStartOpportunistic(){
  ccOppPoll();
}
function ccOppPoll(){
  fetch('/api/contribute/opportunistic').then(function(r){return r.json();}).then(function(d){
    ccOppItems=(d&&d.opportunistic)||[];
    ccRenderOpportunistic();
  }).catch(function(){/* leave the last render; a transient failure self-heals next poll */});
  var tab=document.getElementById('tab-ops');
  if(tab&&tab.classList.contains('active'))ccOppTimer=setTimeout(ccOppPoll,30000);
}
// heatClass buckets the light heat score into a calm 3-step dot (hot/warm/cool).
// Thresholds are gentle — this is a mood indicator, not a precise gauge.
function ccOppHeatClass(h){h=h||0;if(h>=6)return '';if(h>=3)return 'warm';return 'cool';}
function ccRenderOpportunistic(){
  var el=document.getElementById('opp-list');if(!el)return;
  // reload bridge — overwritten by the next poll, including to empty.
  ccOpsCacheWrite(OPS_CACHE_OPP_KEY,ccOppItems);
  var cnt=document.getElementById('opp-count');
  if(cnt)cnt.textContent=ccOppItems.length?(ccOppItems.length+' found'):'';
  if(!ccOppItems.length){el.innerHTML='<div class="ops-empty">Nothing fresh to surface right now &mdash; the backlog is quiet.</div>';return;}
  el.innerHTML=ccOppItems.map(function(o){
    var key=(o.repo||'')+'#'+(o.number||'');
    var reason=o.reason?('<div class="opp-reason">'+esc(o.reason)+'</div>'):'';
    // "Add to queue" is an owner/read-write ACTION — rendered only when adminEnabled.
    // A read/anon viewer sees the item but no add control (server also 403s the PUT).
    var add=adminEnabled?('<button type="button" class="opp-add" data-oppkey="'+esc(key)+'" title="Add to the top of the ready-work queue">Add to queue</button>'):'';
    return '<div class="opp-item">'+
      '<span class="opp-heat '+ccOppHeatClass(o.heat)+'" aria-hidden="true"></span>'+
      '<div class="opp-body"><div class="opp-repo">'+ccIssueLinkHTML(o,key)+'</div>'+
      '<div class="opp-title" title="'+esc(o.title||'')+'">'+esc(o.title||'(untitled)')+'</div>'+reason+'</div>'+
      add+'</div>';
  }).join('');
  if(adminEnabled)ccBindOppAdd(el);
}
function ccBindOppAdd(root){
  var btns=root.querySelectorAll('.opp-add');
  for(var i=0;i<btns.length;i++){(function(btn){
    btn.addEventListener('click',function(){ccOppAddToQueue(btn.getAttribute('data-oppkey'),btn);});
  })(btns[i]);}
}
// ccOppAddToQueue pins an opportunistic item to the FRONT of the persisted order.
// It builds the new order = [key, ...existing order minus key] and PUTs it through
// the same endpoint. On success it nudges the queue to refresh so the item appears
// (if admissible). If the item is not currently admissible it won't show in the
// queue — we tell the operator so rather than implying it was force-queued.
function ccOppAddToQueue(key,btn){
  if(!key)return;
  // Current authoritative order = the live queue's keys (the server stores exactly
  // this on every reorder). Prepend the new key, drop any existing copy.
  var order=[key];
  for(var i=0;i<ccQueue.length;i++){var k=ccQueueKey(ccQueue[i]);if(k!==key)order.push(k);}
  if(btn){btn.disabled=true;btn.textContent='Adding…';}
  fetch('/api/contribute/queue/order',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({order:order})})
    .then(function(r){if(!r.ok)throw new Error('http '+r.status);return r.json();})
    .then(function(){
      // Refresh the queue snapshot so a now-admissible item surfaces at the top.
      return fetch('/api/contribute/queue').then(function(r){return r.json();});
    })
    .then(function(d){
      if(d&&d.queue){ccQueue=d.queue.slice();ccRenderQueue();}
      var inQueue=ccQueueIndexOf(key)>=0;
      if(btn){
        if(inQueue){btn.textContent='Added ✓';}
        // Admissible-but-filtered: pinned in the order, but not offered right now.
        else{btn.textContent='Pinned (not admissible yet)';btn.title='Pinned to the queue order, but this item is not admissible right now (cooldown/filter/in-flight), so it is not offered. It will surface when it becomes admissible.';}
      }
    })
    .catch(function(){if(btn){btn.disabled=false;btn.textContent='Add to queue';}});
}

// ── Hive settings / rate limits + daily quota (#2595) ──────────────────────────
// A read of the managed-queue's per-tier rate limits + the viewer's own daily
// usage. Cached after first load (limits change rarely); the me-card and the
// end-of-queue block both render from it. Public read — everyone sees the tier
// table; the "you" quota block appears only when the viewer is identified.
var ccLimits=null;
function ccLoadLimits(cb){
  fetch('/api/contribute/limits').then(function(r){return r.json();}).then(function(d){
    ccLimits=d||{};
    if(cb)try{cb();}catch(e){}
    // Refresh any already-rendered surfaces now that we have the data.
    try{ccRenderQueueEnd(!ccQueueSearch);}catch(e){}
    try{ccRenderMeQuota();}catch(e){}
  }).catch(function(){/* leave ccLimits null; surfaces degrade quietly */});
}
// tierLabel — capitalised tier name for display.
function ccTierLabel(t){t=String(t||'');return t?(t.charAt(0).toUpperCase()+t.slice(1)):'';}
// limNum renders a limit value, showing "unlimited" for the 0 (== no cap) sentinel.
function ccLimNum(n){n=n||0;return n>0?String(n):'unlimited';}
// ccLimitsLead builds the human-friendly "managed queue" sentence from real tiers.
function ccLimitsLead(){
  if(!ccLimits||!ccLimits.tiers||!ccLimits.tiers.length)return '';
  var by={};ccLimits.tiers.forEach(function(t){by[t.tier]=t;});
  var parts=[];
  ['newcomer','contributor','trusted'].forEach(function(name){
    if(by[name]&&by[name].max_per_hour>0)parts.push(ccTierLabel(name)+'s get '+by[name].max_per_hour+'/hour');
  });
  if(!parts.length)return 'This hive runs a managed queue with trust-based rate limits.';
  return 'This hive runs a managed queue: '+parts.join(', ')+' — rate limits scale with your trust tier, so it stays fair, not spammy.';
}
// ccTierTableHTML renders the per-tier limit cards, highlighting the viewer's tier.
function ccTierTableHTML(){
  if(!ccLimits||!ccLimits.tiers||!ccLimits.tiers.length)return '';
  var youTier=(ccLimits.you&&ccLimits.you.tier)||'';
  return '<div class="hs-tiers">'+ccLimits.tiers.map(function(t){
    var isYou=(t.tier===youTier);
    return '<div class="hs-tier'+(isYou?' is-you':'')+'">'+
      '<div class="hs-tier__name">'+esc(ccTierLabel(t.tier))+(isYou?' <span class="hs-tier__youtag">you</span>':'')+'</div>'+
      '<div class="hs-tier__lim">'+ccLimNum(t.max_per_hour)+'/hr · '+ccLimNum(t.max_per_day)+'/day</div>'+
    '</div>';
  }).join('')+'</div>';
}
// ccQuotaHTML renders the daily-quota meter from the viewer's REAL used_day count
// vs their tier's max_per_day. variant: '' (end-of-queue) or 'me-quota' (me-card).
// Returns '' when we have no identified viewer or no daily cap (unlimited tiers).
function ccQuotaHTML(variant){
  var you=ccLimits&&ccLimits.you;
  if(!you)return '';
  var max=you.max_per_day||0;
  var used=(typeof you.used_day==='number')?you.used_day:0;
  if(max<=0){
    // Unlimited tier — no meter, just an honest note.
    return '<div class="quota '+(variant||'')+'"><div class="quota__head"><span class="quota__lbl">Your daily usage ('+esc(ccTierLabel(you.tier))+')</span><span class="quota__val">'+used+' today · no daily cap</span></div></div>';
  }
  var pct=Math.max(0,Math.min(100,Math.round(used/max*100)));
  var cls=pct>=100?'full':(pct>=80?'near':'');
  var remaining=Math.max(0,max-used);
  return '<div class="quota '+(variant||'')+'">'+
    '<div class="quota__head"><span class="quota__lbl">Your daily quota ('+esc(ccTierLabel(you.tier))+' set)</span><span class="quota__val">'+used+' / '+max+' tasks</span></div>'+
    // Your usage trend (#persistent-history): the viewer's own per-hour completions
    // over the last 7 days, hydrated by ccMetricsPoll once metrics + identity load.
    // Only on the end-of-queue variant (variant==='') so the id stays unique — the
    // Me-card renders the same quota widget with a different variant.
    ((variant||'')===''?'<div class="quota__sub" style="text-align:right;margin-top:var(--sp-1)"><span class="spark" id="spark-quota" title="Your completions per hour, last 7 days"></span></div>':'')+
    '<div class="quota__bar"><div class="quota__fill '+cls+'" style="width:'+pct+'%%"></div></div>'+
    '<div class="quota__sub">'+(remaining>0?(remaining+' left in your allowance today.'):'You&rsquo;ve used your daily allowance — it refreshes on a rolling 24h window.')+'</div>'+
  '</div>';
}
// ── Your contribution (#6543) ─────────────────────────────────────────────────
// The signed-in contributor's OWN stats, read from the self-service
// /api/contribute/me (identity resolved server-side — there is no username
// parameter, so this can only ever be the caller's own record).
//
// Throttled to ccMineMinGap instead of riding opsPoll's 4s cadence: these are
// cumulative counters plus an HOURLY bucket, so a fast poll would spend requests
// re-reading numbers that cannot have moved.
var ccMineData=null;   // last /api/contribute/me payload, null until first load
var ccMineLast=0;      // epoch ms of the last fetch, for the throttle
var ccMineMinGap=30000;
// Sentinel returned by a status branch that has already painted the card, so
// the render step below can tell "handled" from "a 200 arrived in a shape we
// cannot read" instead of treating both as nothing to do.
var ccMineHandled={};
function ccLoadMine(force){
  var now=Date.now();
  if(!force&&ccMineLast&&(now-ccMineLast)<ccMineMinGap)return;
  ccMineLast=now;
  fetch('/api/contribute/me').then(function(r){
    // 401 (anonymous) is the NORMAL answer for a visitor, not a failure — but
    // it is still an ANSWER, and the card now renders it instead of staying
    // hidden (#6937). Hiding it meant a signed-out viewer saw a page that
    // looked complete, with nothing to suggest that signing in would reveal
    // anything. The Profile tab already drew this distinction with .me-signin;
    // Operations draws the same one, same class.
    if(r.status===401){ccRenderMineSignIn();return ccMineHandled;}
    // 403 is what a spoke older than #12111 answers for "signed in, no profile
    // on this hive". Newer spokes say the same thing as a 200 with
    // has_profile:false (handled below), because on a hosted spoke the Ingress
    // intercepted this 403 and replaced it with an HTML error page — which is
    // exactly the fault the catch below then reported as a bug.
    if(r.status===403){ccRenderMineNoProfile(ccMeUsername);return ccMineHandled;}
    // Anything else non-2xx is a fault, not a statement about who is looking.
    if(!r.ok){console.error('contribution stats load failed: HTTP '+r.status);ccRenderMineError();return ccMineHandled;}
    // A 2xx that is not JSON is the Ingress error backend speaking in the
    // spoke's place (#12111): say which, so the console names the layer at
    // fault instead of a bare SyntaxError from the parser.
    var ct=(r.headers&&r.headers.get&&r.headers.get('content-type'))||'';
    if(ct&&ct.indexOf('json')<0){console.error('contribution stats load failed: HTTP '+r.status+' with content-type '+ct+' — an intermediary answered instead of the hive');ccRenderMineError();return ccMineHandled;}
    return r.json();
  }).then(function(d){
    if(d===ccMineHandled)return;
    // A 200 we cannot read is a BUG, not an absent profile — saying so is the
    // same call renderMeError makes on the Profile tab.
    if(!d||!d.github_username){console.error('contribution stats payload unusable',d);ccRenderMineError();return;}
    // Adopt the profile's STORED username when we have no viewer identity yet.
    // The metrics rings are keyed on that exact string, so this is also what lets
    // the personal sparklines find their series on a tab where the leaderboard
    // (the other setter of ccMeUsername) never ran.
    if(!ccMeUsername)ccMeUsername=d.github_username;
    // Signed in, identified, but no contributor record on this hive yet — the
    // hive's own owner is routinely here (#12111). An empty state, not tiles
    // of zeros, and never the error message.
    if(d.has_profile===false){ccMineData=null;ccRenderMineNoProfile(d.github_username);return;}
    ccMineData=d;
    ccRenderMine();
    // Paint the sparkline immediately if metrics already landed; otherwise the
    // next ccMetricsPoll picks it up.
    try{ccRenderMineSpark();}catch(e){}
  }).catch(function(e){console.error('contribution stats load failed',e);ccRenderMineError();});
}
// ── Your assignments (#13454) ───────────────────────────────────────────────
// Reads the caller's own relay_* audit rows through GET /api/audit?contributor=,
// self-throttled like ccLoadMine. The endpoint is role-gated; any non-2xx (an
// anonymous viewer, a role the audit log refuses) leaves the card hidden rather
// than advertising a panel the viewer cannot read.
var ccAssignLast=0;
var ccAssignMinGap=30000;
function ccLoadAssignments(force){
  if(!ccMeUsername){try{ccResolveViewer();}catch(e){}return;}
  var now=Date.now();
  if(!force&&ccAssignLast&&(now-ccAssignLast)<ccAssignMinGap)return;
  ccAssignLast=now;
  var who=ccMeUsername;
  fetch('/api/audit?contributor='+encodeURIComponent(who)).then(function(r){
    if(!r.ok)return null;
    return r.json();
  }).then(function(d){
    if(!d||who!==ccMeUsername)return;
    var rows=(Array.isArray(d.entries)?d.entries:[]).filter(function(e){return e&&String(e.action||'').indexOf('relay_')===0;});
    ccRenderAssignments(rows);
  }).catch(function(e){console.error('assignments load failed',e);});
}
function ccRenderAssignments(rows){
  var card=document.getElementById('cc-assign-card');
  var body=document.getElementById('cc-assign-body');
  if(!card||!body)return;
  var count=document.getElementById('cc-assign-count');
  if(count)count.textContent=rows.length?String(rows.length):'';
  if(!rows.length){
    body.innerHTML='<li class="ops-empty">No relay activity recorded for you on this hive yet.</li>';
  }else{
    body.innerHTML=rows.map(function(e){
      var ref=(e.repo&&e.target)?ccIssueLinkHTML({repo:e.repo,number:e.target},e.repo+'#'+e.target):'';
      var when=e.ts?('<span class="cc-assign-when" title="'+esc(e.ts)+'">'+esc(rel(e.ts))+'</span>'):'';
      var detail=e.detail?('<span class="cc-assign-detail">'+esc(e.detail)+'</span>'):'';
      return '<li class="cc-assign-row"><span class="cc-assign-action">'+esc(e.action)+'</span>'+ref+when+detail+'</li>';
    }).join('');
  }
  card.hidden=false;
}
// ccRenderMineMessage reveals the card carrying ONE sentence in place of the
// tiles. The tier chip, sparkline and PR note are cleared alongside it: each of
// them annotates numbers that are not on screen, and a stale tier left over from
// a previous render would be the only identity claim on an anonymous page.
function ccRenderMineMessage(html){
  var card=document.getElementById('cc-mine-card');
  var body=document.getElementById('cc-mine-body');
  if(!card||!body)return;
  body.classList.add('is-message');
  body.innerHTML='<div class="me-signin">'+html+'</div>';
  var tier=document.getElementById('cc-mine-tier');if(tier)tier.textContent='';
  var spark=document.getElementById('spark-mine');if(spark)spark.innerHTML='';
  var note=document.getElementById('cc-mine-note');if(note)note.innerHTML='';
  card.style.display='';
}
// Anonymous viewer (401): a prompt, not an error — the same register the Profile
// tab's renderMeSignIn uses, named for the stats this card actually shows.
function ccRenderMineSignIn(){
  ccRenderMineMessage(ccSignInCTA('Sign in with GitHub')+' to see your own contribution stats '
    +'&mdash; issues worked, PRs produced, and your trust tier on this hive.');
}
// Signed in, but no contributor profile on this hive yet (a 200 with
// has_profile:false, or a 403 from a spoke older than #12111). The username is
// whatever identity the page already resolved; it is routinely empty on the
// Operations tab, where nothing else fetches the viewer, so the sentence has to
// read correctly without it.
function ccRenderMineNoProfile(username){
  var who=username?('<b>'+esc(username)+'</b>, you'):'You';
  ccRenderMineMessage(who+' have no contributor tasks on this hive yet &mdash; '
    +'connect a contributor agent to get started, and your issues worked, PRs produced and trust tier will show here.');
}
// A transport, status or parse fault is shown AS a fault. Anonymous, profile-less
// and broken used to render identically — as absence — so a bug here looked
// exactly like a visitor who simply had no numbers.
function ccRenderMineError(){
  ccRenderMineMessage('Your contribution stats could not be loaded. This is a bug, '
    +'not a problem with your account &mdash; the details are in the browser console.');
}
// ccMineTile renders one stat tile: a number, its label, and an optional short
// sub-line that qualifies it (never decorates it).
function ccMineTile(val,label,sub,cls){
  return '<div class="cc-mine-tile'+(cls?(' '+cls):'')+'">'+
    '<div class="cc-mine-val">'+val+'</div>'+
    '<div class="cc-mine-lbl">'+esc(label)+'</div>'+
    (sub?('<div class="cc-mine-sub">'+esc(sub)+'</div>'):'')+
  '</div>';
}
// ccMineRecent turns one trailing-window figure from the /me payload into the
// text a 24h tile shows: the number when an hourly series backs it, otherwise
// an em dash, with a sub-line saying why the number is short or absent. A
// contributor who registered since the last rollup has no buckets at all, and
// printing "0" there would read as "you did nothing today" rather than "not
// measured yet" — so that case shows the dash and says so. Shared by the
// issues and PRs tiles (#7894) so the two cannot drift in what they call honest.
function ccMineRecent(available,value,covered,winH){
  var num=function(x){return (typeof x==='number'&&isFinite(x))?x:0;};
  var c=num(covered);
  return {
    val:available?String(num(value)):'&mdash;',
    sub:!available?'no hourly history yet':(c<winH?(c+'h of history so far'):'')
  };
}
// ccNoPRNote is the sub-line of the PRs-produced tile (#24414). The server splits
// the runs that shipped no PR by verdict, so a run that found nothing to do or
// asked a person is not read as a failure (#24302); only a bare remainder, with
// no split on the wire (an older hub), falls back to the single figure.
function ccNoPRNote(split,remainder){
  var n=function(x){return (typeof x==='number'&&isFinite(x)&&x>0)?x:0;};
  if(split){
    var parts=[];
    if(n(split.no_work_needed))parts.push(n(split.no_work_needed)+' found nothing to do');
    if(n(split.asked_person))parts.push(n(split.asked_person)+' asked a person');
    if(n(split.gave_up))parts.push(n(split.gave_up)+' gave up');
    // The split reads the retained run log; the remainder is a lifetime
    // counter. Say so when older runs fall outside the split.
    var rest=n(remainder)-n(split.no_work_needed)-n(split.asked_person)-n(split.gave_up);
    if(rest>0)parts.push(rest+' earlier unclassified');
    if(parts.length)return parts.join(' \u00b7 ');
  }
  return remainder?(remainder+' shipped no PR'):'';
}
// ccRenderMine paints the five tiles and reveals the card. Idempotent, and it
// undoes the message layout: a viewer who signs in mid-session gets the grid
// back rather than tiles stacked in one 94px column.
function ccRenderMine(){
  var card=document.getElementById('cc-mine-card');
  var body=document.getElementById('cc-mine-body');
  if(!card||!body||!ccMineData)return;
  body.classList.remove('is-message');
  var d=ccMineData;
  var tier=document.getElementById('cc-mine-tier');
  if(tier)tier.textContent=d.trust_tier?ccTierLabel(d.trust_tier):'';
  var trustedEligible=d.eligible_for_trusted?'<div class="cc-mine-eligible">eligible for trusted — awaiting maintainer grant</div>':'';
  body.innerHTML=trustedEligible+ccMineTilesHTML(d);
  var note=document.getElementById('cc-mine-note');
  if(note)note.innerHTML='<b>PRs produced</b> counts only completions that reported a pull request the hub could verify against GitHub &mdash; it is what auto-promotion reads, not the bare completion count. Both 24h figures are summed from the same hourly rollup that feeds the sparklines.';
  card.style.display='';
}
// ccMineTilesHTML is the tile grid shared by Your contribution and the person
// panel (#24414), so a person's panel shows the figures they see themselves.
function ccMineTilesHTML(d){
  var num=function(x){return (typeof x==='number'&&isFinite(x))?x:0;};
  var winH=num(d.window_hours)||24;
  var recent=ccMineRecent(d.history_available,d.tasks_completed_24h,d.window_hours_covered,winH);
  // The PR ring is younger than the completion ring (#7894), so it carries its
  // own availability and coverage: a spoke upgraded an hour ago has a day of
  // completions to sum and no PR hours at all, and the two tiles say so
  // independently instead of one borrowing the other's confidence.
  var recentPR=ccMineRecent(d.pr_history_available,d.prs_produced_24h,d.pr_window_hours_covered,winH);
  var done=num(d.total_tasks_completed);
  var prs=num(d.total_tasks_completed_with_pr);
  var noPR=Math.max(0,done-prs);
  return ccMineTile(recent.val,'Issues worked (24h)',recent.sub)+
    ccMineTile(String(done),'Issues worked (total)')+
    ccMineTile(recentPR.val,'PRs produced (24h)',recentPR.sub,'is-pr')+
    ccMineTile(String(prs),'PRs produced (total)',ccNoPRNote(d.no_pr_split,noPR),'is-pr')+
    ccMineTile(String(num(d.total_tasks_failed)),'Failed');
}
// ccUserSeries resolves the viewer's OWN per-hour completion ring from the cached
// metrics. A GitHub login is stable per account but not across the surfaces that
// hand us one (OAuth session vs the case the profile file was written under), so
// fall back to a case-insensitive match rather than silently drawing a flat line.
function ccUserSeries(){
  var pud=ccMetrics&&ccMetrics.per_user_done;
  if(!pud||!ccMeUsername)return null;
  if(pud[ccMeUsername])return pud[ccMeUsername];
  var want=String(ccMeUsername).toLowerCase();
  for(var k in pud){
    if(Object.prototype.hasOwnProperty.call(pud,k)&&k.toLowerCase()===want)return pud[k];
  }
  return null;
}
// ccRenderMineSpark paints the viewer's own completions-per-hour trend into both
// places that show it (the contribution card and the daily-quota meter). Safe to
// call any time: it no-ops when metrics or identity are not both resolved.
function ccRenderMineSpark(){
  var mine=ccUserSeries();
  if(!mine)return;
  var cs=getComputedStyle(document.documentElement);
  setSpark('spark-mine',mine,SPARK_W,SPARK_H,cs.getPropertyValue('--status-ok').trim()||'currentColor');
  setSpark('spark-quota',mine,SPARK_W,SPARK_H,cs.getPropertyValue('--status-info').trim()||'currentColor');
}
// ccRenderQueueEnd paints the end-of-queue block (#2595). show=false (a filter is
// active) hides it — a partial view isn't "the end". Loads limits lazily on first
// need. The block always includes the calm "caught up" marker + hive settings;
// the quota meter is added only for an identified viewer.
function ccRenderQueueEnd(show){
  var el=document.getElementById('cc-q-end');if(!el)return;
  if(!show){el.style.display='none';return;}
  if(ccLimits===null){ccLoadLimits();/* will re-call on load */}
  el.style.display='';
  var caughtUp='<div class="cc-q-end"><span class="cc-q-end-badge"><span class="cc-q-end-ic" aria-hidden="true">&#x2713;</span>End of queue reached &mdash; you&rsquo;re all caught up</span></div>';
  var settings='';
  if(ccLimits&&ccLimits.tiers&&ccLimits.tiers.length){
    settings='<div class="hive-settings"><h4>Managed queue &amp; rate limits</h4>'+
      '<p class="hs-lead">'+esc(ccLimitsLead())+'</p>'+
      ccTierTableHTML()+
      ccQuotaHTML('')+
    '</div>';
  }
  el.innerHTML=caughtUp+settings;
}
// ccRenderMeQuota injects the daily-quota widget into the Me card (#2595) if the
// card is mounted and we have the viewer's quota. Idempotent — replaces any prior
// widget. Called after the me-card renders and after limits load.
function ccRenderMeQuota(){
  var slot=document.getElementById('me-quota-slot');if(!slot)return;
  var html=ccQuotaHTML('me-quota');
  slot.innerHTML=html||'<div class="ops-note m-0">Ship a task to start tracking your daily quota.</div>';
}

// ── Global menu-dismiss: click outside or Escape closes any open row menu ───────
document.addEventListener('click',function(){ccCloseQueueMenus();});
document.addEventListener('keydown',function(e){if(e.key==='Escape')ccCloseQueueMenus();});
window.addEventListener('resize',function(){ccCloseQueueMenus();});
window.addEventListener('scroll',function(){ccCloseQueueMenus();},true);
})();
</script>
<script>
let prevCount=0;
// ── Cross-block helper resolution ────────────────────────────────────────────
// esc() and ccFormatLoadout() are declared inside the OPERATIONS script block's
// IIFE, so they are not in scope here; they reach this block only through the
// window.* republish at the end of that IIFE. A BARE cross-IIFE reference is
// exactly the shape that "threw ReferenceError on every dossier render" (see the
// ccProjectName note at the top of that IIFE), and it fails closed: if that IIFE
// ever throws before the republish -- it has regressed that way three times
// (#2603/#2604/#2606) -- the reference throws, poll()'s catch swallows it, and
// this feed silently freezes on a 3s loop with nothing in the console.
// Resolve through window with REAL local fallbacks instead, so the worst case is
// a feed that loses the loadout suffix rather than one that stops updating. The
// esc fallback is a genuine escaper, never a pass-through: falling back to no
// escaping would turn a rendering failure into an injection bug.
const feedEsc=(typeof window!=='undefined'&&window.esc)||function(s){return (s==null?'':String(s))
  .replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')
  .replace(/"/g,'&quot;').replace(/'/g,'&#39;');};
const feedLoadout=(typeof window!=='undefined'&&window.ccFormatLoadout)||function(){return '';};
const feedPresence=(typeof window!=='undefined'&&window.ccPresenceVerb)||function(){return '';};
async function poll(){try{
const[statusRes,actRes]=await Promise.all([fetch('/api/contribute/status'),fetch('/api/contribute/activity')]);
const status=await statusRes.json();
const act=await actRes.json();
document.getElementById('feed-count').textContent=(act.activity||[]).length+' events';
const f=document.getElementById('activity-feed');
if(!act.activity||!act.activity.length){f.innerHTML='<div class="feed-empty">No activity yet — be the first to contribute!</div>';return}
const newCount=act.activity.length;
const isNew=newCount>prevCount;
prevCount=newCount;
const html=act.activity.slice().reverse().map((e,i)=>{
const d=new Date(e.timestamp);const t=d.toLocaleTimeString([],{hour:'numeric',minute:'2-digit'});const tz=d.toLocaleTimeString([],{timeZoneName:'short'}).split(' ').pop();
const icons={joined:'🟢',left:'🔴','picked up':'🔧',completed:'✅',failed:'❌'};
const verbs={joined:'entered the hive',left:'left the hive','picked up':'picked up','completed':'completed','failed':'failed'};
const look=(e.action==='completed'&&typeof window!=='undefined'&&window.ccCompletedLook)?window.ccCompletedLook(e):null;
const push=(typeof window!=='undefined'&&window.ccFixPushLook)?window.ccFixPushLook(e):null;
const icon=look?look.ic:push?push.ic:(icons[e.action]||'⚡');
const verb=look?(look.cls?'<span class="'+look.cls+'">'+look.verb+'</span>':look.verb):(feedPresence(e)||verbs[e.action]||e.action);
const taskInfo=e.task?' <span class="feed-cli">'+feedEsc(e.task)+'</span>':'';
const role=e.role?' as <span class="feed-role">'+feedEsc(e.role)+'</span>':'';
const cliModel=feedLoadout(e,'feed-cli');
return '<div class="feed-entry"'+(i===0&&isNew?' style="background:color-mix(in srgb,var(--cc-green) 8%%,transparent)"':'')+'>'+
'<div class="feed-text">'+icon+' <b class="person-link" role="button" tabindex="0" data-person="'+feedEsc(e.username)+'">'+feedEsc(e.username)+'</b> '+verb+taskInfo+(push?push.html:'')+role+cliModel+'</div>'+
'<span class="feed-time">'+t+' '+tz+'</span></div>'
}).join('');
if(f.innerHTML!==html){f.innerHTML=html;if(isNew)f.scrollTop=0;}
}catch(e){}}
poll();setInterval(poll,3000);
</script>
<!-- Themed modals for the admin actions. The dashboard convention is a themed overlay, never a browser-native dialog. -->
<!-- Command-center overlays: achievement pops (top-right) + the travelling-task
     token layer. Fixed, pointer-events:none, purely presentational. -->
<div class="cc-ach-wrap" id="cc-ach-wrap"></div>
<div class="admin-modal-back" id="admin-confirm-back">
<div class="admin-modal" role="dialog" aria-modal="true" aria-labelledby="admin-confirm-title">
<h4 id="admin-confirm-title">Confirm</h4>
<p id="admin-confirm-msg"></p>
<div class="admin-modal-btns"><button class="hv-btn btn-primary" type="button" id="admin-confirm-cancel">Cancel</button><button type="button" class="confirm" id="admin-confirm-ok">Confirm</button></div>
</div>
</div>
<div class="admin-modal-back" id="admin-prompt-back">
<div class="admin-modal" role="dialog" aria-modal="true" aria-labelledby="admin-prompt-title">
<h4 id="admin-prompt-title">Input</h4>
<label id="admin-prompt-msg" for="admin-prompt-input"></label>
<input id="admin-prompt-input" type="text" autocomplete="off">
<div class="admin-modal-btns"><button class="hv-btn btn-primary" type="button" id="admin-prompt-cancel">Cancel</button><button type="button" class="confirm" id="admin-prompt-ok">OK</button></div>
</div>
</div>
<div style="margin-top:40px;padding:var(--sp-6) var(--sp-0);border-top:1px solid var(--line-strong);font-size:var(--fs-sm);color:var(--text-muted);display:flex;align-items:center;gap:var(--sp-4)">
  <span id="hive-version" role="status">Hive version unavailable</span>
</div>
<script>
function ccLoadVersion(){
  var el=document.getElementById('hive-version');
  if(!el)return;
  var settled=false, controller=new AbortController();
  el.textContent='Loading Hive version...';
  function finish(text){
    if(settled)return;
    settled=true;
    clearTimeout(timer);
    el.textContent=text;
  }
  var timer=setTimeout(function(){
    finish('Hive version unavailable');
    controller.abort();
  },10000);
  // This page is public on hosted hives, where the private /api/version
  // redirects anonymous visitors to login (#10682). Read the build SHA the
  // public /api/contribute/status already serves instead.
  return Promise.resolve().then(function(){
    return fetch('/api/contribute/status',{signal:controller.signal});
  }).then(function(r){
    if(!r.ok)throw new Error('Version request failed');
    return r.json();
  }).then(function(d){
    var sha=d&&typeof d.served_sha==='string'?d.served_sha.trim():'';
    if(!sha||sha==='unknown')throw new Error('Invalid version response');
    finish('Hive build '+sha);
  }).catch(function(){finish('Hive version unavailable');});
}
ccLoadVersion();
</script>
</body></html>`, "{{HIVE_BRANCH}}", upstreamBranch()), "{{HIVE_HUB_PROXIED}}", hubProxiedJS), "{{KNOWLEDGE_STATE_PROTOCOL_VERSION}}", knowledgeStateProtocolVersionJS), "{{DASHBOARD_ASSET_LINKS}}", contributeDashboardAssetLinksHTML), "{{CONTRIBUTOR_THEME_LINK}}", themeHeadHTML), "{{ACCEPTED_MODELS_ONBOARDING}}", onboardingModelNoticeHTML), "{{ACCEPTED_MODELS_OPERATIONS}}", opsModelNoticeHTML), "{{FORAGER_LAUNCH_SECTION}}", foragerSectionHTML), "{{ONBOARDING_STEPS_HEADING}}", stepsHeading), "{{EVAL_HEAD_TO_HEAD_CARD}}", evalHeadToHeadCardHTML), projectName, webstatic.MichromaFontFaceCSS, "", customStyleHeadHTML, projectName, len(profiles), tierBoxes.String(), hubURL, hubURLJS, projectNameJS, tierTableRows, customStyleNoticeHTML)
	webstatic.ApplyDocumentScriptSrcElem(w, page.Bytes())
	_, _ = w.Write(page.Bytes())
}
