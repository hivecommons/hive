package dashboard

// The contribute landing page's injected constants: the asset links the
// page's <head> carries, the pre-paint theme resolution that must stay equal
// to ME_LEGACY_THEME_IDS[0] in the page script, and the Operations page's
// Head-to-head (eval) card. Moved out of contribute_landing.go by the
// go-file-size ratchet (hivecommons/hive#29197): line moves only, no
// behaviour change.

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
