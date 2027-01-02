package dashboard

import (
	"html"
	"strings"
)

// The contributor page's "Use Forager in your browser" section
// (hivecommons/hive#28307). It is shown only while dashboard.forager_launch is
// on; while it is off the page renders exactly as before, with "How it works"
// as the heading of the terminal steps.
//
// The link and the install command are Forager's own (hivecommons/forager#798):
// the link is forager://hive/<the hive's address, percent-encoded>
// (hivecommons/forager#824, crates/forager-web/src/link.rs) and the install
// command is the one in Forager's README (hivecommons/forager#838). The link
// only names the hive: it carries no token, registration code or visitor name,
// and it joins, agrees to and starts nothing; Forager asks for all of that
// itself.
const (
	// foragerLaunchScheme is what every Forager link starts with.
	foragerLaunchScheme = "forager://hive/"
	// foragerInstallCommand is Forager's documented installer. It skips
	// pre-releases, even when they carry forager-web. The setting's help
	// text and docs say to keep the section off until a full release with
	// forager-web is published. Cutover: hivecommons/hive#29325.
	// It fetches the installer at an immutable commit, checks it against the
	// digest held here and only then runs it, never piping a moving ref into
	// a shell (hivecommons/hive#29616). To move the pin, change the ref and
	// the digest (sha256 of scripts/install.sh at that commit) together.
	foragerInstallCommand  = "f=$(mktemp) && curl -fsSL -o \"$f\" https://raw.githubusercontent.com/hivecommons/forager/" + foragerInstallerRef + "/scripts/install.sh && echo \"" + foragerInstallerSHA256 + "  $f\" | sha256sum -c - && bash \"$f\""
	foragerInstallerRef    = "3dcb679c4260bd8ea04b06d45fb371cc31317a51"
	foragerInstallerSHA256 = "3571acf553cecd8c61158cd14e5edec43ecfaa6f851581bf77f1a03641374e0c"
	foragerIssuesURL       = "https://github.com/hivecommons/forager/issues"
	foragerReleasesURL     = "https://github.com/hivecommons/forager/releases"

	// contributeStepsHeading is the terminal steps' heading as it is today;
	// contributeStepsHeadingForager replaces it while the Forager section
	// sits above them.
	contributeStepsHeading        = "How it works"
	contributeStepsHeadingForager = "Or use a terminal"
)

// foragerLaunchEnabled is the live dashboard.forager_launch: the page reads it
// on every request, so an owner's change applies without a restart.
func (s *Server) foragerLaunchEnabled() bool {
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.Dashboard.ForagerLaunch
}

// foragerHiveAddress is the hive's own address as Forager reads it: the
// http(s) origin of the page, built from the same sanitized host and scheme
// as the page's HIVE_HUB (wss://host/contribute), so the link names the hive
// whose contributor page this is, on any hive.
func foragerHiveAddress(wsProto, host string) string {
	scheme := "https"
	if wsProto == "ws" {
		scheme = "http"
	}
	return scheme + "://" + host
}

// foragerLaunchLink is the forager://hive/ link for address. Every byte that
// is not a letter, a digit or one of -._~ is %-escaped, as Forager's own
// encode_query does, so nothing in the address can end the link or name
// another page.
func foragerLaunchLink(address string) string {
	var b strings.Builder
	b.WriteString(foragerLaunchScheme)
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(address); i++ {
		c := address[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

// contributeForagerLaunchHTML is the section for link. The link is escaped
// again for its attribute even though foragerLaunchLink leaves only
// [A-Za-z0-9%._~-] in it. The script is inline, like the rest of the page:
// webstatic.ApplyDocumentScriptSrcElem hashes it into the CSP, and it binds
// its handlers with addEventListener (no on*= attributes, ADR-0016).
//
// Without JavaScript the Linux view shows, and Launch in browser still works
// as a plain link; the script picks the Mac or Windows sentence from the
// browser's own platform, not from the OS selector of the terminal steps
// below (which starts on macOS for everyone).
func contributeForagerLaunchHTML(link string) string {
	return strings.NewReplacer(
		"{{LINK}}", html.EscapeString(link),
		"{{INSTALL}}", html.EscapeString(foragerInstallCommand),
		"{{ISSUES}}", foragerIssuesURL,
		"{{RELEASES}}", foragerReleasesURL,
	).Replace(contributeForagerLaunchTemplate)
}

const contributeForagerLaunchTemplate = `
<style>
.forager-launch{margin:var(--sp-6) 0;background:var(--surface-1,var(--surface-2));border:1px solid var(--line-strong);border-radius:8px;padding:var(--sp-6);max-width:100%;box-sizing:border-box;overflow-wrap:anywhere}
.forager-launch h3{display:flex;align-items:center;flex-wrap:wrap;gap:var(--sp-4);margin:0 0 var(--sp-4)}
.forager-launch .fl-alpha{font-size:var(--fs-2xs,.7rem);font-weight:600;text-transform:uppercase;letter-spacing:.06em;color:var(--cc-amber);border:1px solid var(--cc-amber);border-radius:999px;padding:1px 8px;line-height:1.5}
.forager-launch p{color:var(--text-muted);font-size:.9rem;margin:0 0 var(--sp-4);line-height:1.5}
.forager-launch a{color:var(--cc-accent)}
.forager-launch .fl-actions{display:flex;flex-wrap:wrap;gap:var(--sp-4);margin:var(--sp-5) 0 0}
.forager-launch .fl-actions .hv-btn{text-decoration:none;color:inherit}
.forager-launch .fl-actions a.btn-primary{color:var(--text-on-accent,#fff)}
.forager-launch .fl-steps{margin-top:var(--sp-5);border-top:1px solid var(--line-strong);padding-top:var(--sp-5)}
.forager-launch .fl-steps ol{margin:0 0 var(--sp-4);padding-left:1.4em;color:var(--text);font-size:.9rem;line-height:1.6}
.forager-launch .fl-cmd{position:relative;background:var(--surface-0);border:1px solid var(--line-strong);border-radius:var(--r);padding:var(--sp-5) 72px var(--sp-5) var(--sp-5);margin:var(--sp-3) 0 var(--sp-4)}
.forager-launch .fl-cmd pre{margin:0;color:var(--text);font-size:.85rem;white-space:pre-wrap;word-break:break-all}
.forager-launch .fl-cmd .cc-copy-overlay{position:absolute;top:var(--sp-3);right:var(--sp-3)}
.forager-launch .fl-question{color:var(--text);font-weight:600}
.forager-launch [hidden]{display:none!important}
</style>
<section id="forager-launch" class="forager-launch" aria-labelledby="forager-launch-title">
<h3 id="forager-launch-title">Use Forager in your browser <span class="fl-alpha">Alpha</span></h3>
<p>Forager runs the contributor relay for you from pages in your browser: choose your AI tool and its limits, then start and pause it there, without terminal commands.</p>
<p>This is an early version that is still being tested. Something not working? <a href="{{ISSUES}}" target="_blank" rel="noopener">Tell us</a>.</p>
<div id="forager-launch-linux">
<div class="fl-actions">
<a id="forager-launch-open" class="hv-btn btn-primary" href="{{LINK}}">Launch in browser</a>
<button type="button" id="forager-launch-get" class="hv-btn btn-secondary" aria-expanded="false" aria-controls="forager-launch-steps">Get Forager</button>
</div>
<div id="forager-launch-steps" class="fl-steps" hidden>
<p id="forager-launch-question" class="fl-question" role="status" hidden>Did Forager not open? Then it is not installed on this computer yet.</p>
<ol>
<li>Install Forager with this command in a terminal:
<div class="fl-cmd"><button type="button" id="forager-launch-copy" class="hv-btn btn-primary btn-sm cc-copy-overlay" aria-label="Copy the install command">Copy</button><pre id="forager-launch-install">{{INSTALL}}</pre></div></li>
<li>Come back to this page and press <strong>Launch in browser</strong> again.</li>
</ol>
<p>Forager also needs Podman or Docker. See <a href="{{RELEASES}}" target="_blank" rel="noopener">Forager&rsquo;s releases</a>.</p>
</div>
</div>
<p id="forager-launch-other" hidden></p>
</section>
<script>
(function(){
var root=document.getElementById('forager-launch');
if(!root)return;
var platform='';
try{platform=((navigator.userAgentData&&navigator.userAgentData.platform)||navigator.platform||navigator.userAgent||'').toLowerCase();}catch(e){}
var other='';
if(/mac|iphone|ipad|ipod/.test(platform))other='Mac';
else if(/win/.test(platform))other='Windows';
if(other){
var note=document.getElementById('forager-launch-other');
note.textContent='Forager runs on Linux for now. On '+(other==='Mac'?'a Mac':'Windows')+', use the terminal commands below.';
note.hidden=false;
var linux=document.getElementById('forager-launch-linux');
if(linux&&linux.parentNode)linux.parentNode.removeChild(linux);
return;
}
var steps=document.getElementById('forager-launch-steps');
var question=document.getElementById('forager-launch-question');
var get=document.getElementById('forager-launch-get');
function show(withQuestion){
question.hidden=!withQuestion;
steps.hidden=false;
get.setAttribute('aria-expanded','true');
}
document.getElementById('forager-launch-open').addEventListener('click',function(){
// The page cannot know whether Forager is installed, so the steps show
// after every press; the link itself goes to the desktop as usual.
show(true);
});
get.addEventListener('click',function(){
if(!steps.hidden&&question.hidden){
steps.hidden=true;
get.setAttribute('aria-expanded','false');
return;
}
show(false);
});
var copy=document.getElementById('forager-launch-copy');
copy.addEventListener('click',function(){
var text=document.getElementById('forager-launch-install').textContent;
function done(ok){copy.textContent=ok?'Copied':'Copy failed';setTimeout(function(){copy.textContent='Copy';},1500);}
if(navigator.clipboard&&navigator.clipboard.writeText){
navigator.clipboard.writeText(text).then(function(){done(true);},function(){done(false);});
return;
}
try{var ta=document.createElement('textarea');ta.value=text;ta.setAttribute('readonly','');ta.style.position='absolute';ta.style.left='-9999px';document.body.appendChild(ta);ta.select();var ok=document.execCommand('copy');document.body.removeChild(ta);done(ok);}catch(e){done(false);}
});
})();
</script>
`
