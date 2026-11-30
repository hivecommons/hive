package hub

import (
	"strings"
	"testing"
)

// The hub dashboard's GitHub link panel (#20467) runs the SHIPPED renderer out
// of dashboardHTML under node, the same way evidence_drilldown_ui_test.go does.

func githubLinkPanelHarness(t *testing.T) string {
	t.Helper()
	return strings.Join([]string{
		"function esc(s) { return String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;'); }",
		"function escAttr(s) { return esc(s).replace(/\"/g, '&quot;').replace(/'/g, '&#39;'); }",
		countryJSDecl(t, "GITHUB_LINK_START_PATH"),
		jsFunc(t, "githubLinkDate"),
		jsFunc(t, "githubLinkStartFormHTML"),
		jsFunc(t, "githubLinkPanelHTML"),
	}, "\n")
}

func TestGitHubLinkPanel_LinkedAndUnlinked(t *testing.T) {
	src := githubLinkPanelHarness(t) + `
var linked = {linkable: true, available: true, github_login: 'alice-gh',
  linked_at: '2026-01-01T00:00:00Z', lapses_at: '2026-04-01T00:00:00Z', lapsed: false, lapse_soon: false};
result = {
  unlinked: githubLinkPanelHTML({linkable: true, available: true}, false),
  linked: githubLinkPanelHTML(linked, false),
  justLinked: githubLinkPanelHTML(linked, true),
  soon: githubLinkPanelHTML(Object.assign({}, linked, {lapse_soon: true}), false),
  lapsed: githubLinkPanelHTML(Object.assign({}, linked, {lapsed: true}), false),
  githubSignIn: githubLinkPanelHTML({linkable: false, available: true}, false),
  noOAuth: githubLinkPanelHTML({linkable: true, available: false}, false),
  none: githubLinkPanelHTML(null, false),
  hostile: githubLinkPanelHTML(Object.assign({}, linked, {github_login: '"><img src=x>'}), false)
};`
	var got struct {
		Unlinked, Linked, JustLinked, Soon, Lapsed, GithubSignIn, NoOAuth, None, Hostile string
	}
	runEvidenceJS(t, src, &got)

	// Unlinked: a start form that asks for the login, no unlink button.
	for _, want := range []string{`action="/api/auth/github-link/start"`, `method="post"`, `name="login" required`, "Link GitHub"} {
		if !strings.Contains(got.Unlinked, want) {
			t.Fatalf("unlinked panel missing %q: %s", want, got.Unlinked)
		}
	}
	if strings.Contains(got.Unlinked, "Unlink") {
		t.Fatalf("unlinked panel offers Unlink: %s", got.Unlinked)
	}

	// Linked: the login, when it was proven, when it lapses, re-prove and unlink.
	for _, want := range []string{"alice-gh", "proven 2026-01-01", "lapses 2026-04-01", "Prove again", `type="hidden" name="login" value="alice-gh"`, "unlinkGitHub()"} {
		if !strings.Contains(got.Linked, want) {
			t.Fatalf("linked panel missing %q: %s", want, got.Linked)
		}
	}
	if strings.Contains(got.Linked, "github-link-notice") {
		t.Fatalf("a fresh link shows a notice: %s", got.Linked)
	}
	if !strings.Contains(got.JustLinked, "Linked GitHub login alice-gh") {
		t.Fatalf("success redirect shows no confirmation: %s", got.JustLinked)
	}

	// A week before the lapse, and after it, the panel asks for a new proof.
	if !strings.Contains(got.Soon, `data-status="warn"`) || !strings.Contains(got.Soon, "lapses on 2026-04-01") {
		t.Fatalf("lapse-soon panel has no warning: %s", got.Soon)
	}
	if !strings.Contains(got.Lapsed, `data-status="error"`) || !strings.Contains(got.Lapsed, "no longer use it") {
		t.Fatalf("lapsed panel has no notice: %s", got.Lapsed)
	}

	// Nothing to link, or no way to link: no panel.
	if got.GithubSignIn != "" || got.NoOAuth != "" || got.None != "" {
		t.Fatalf("panel rendered where nothing can be linked: %q %q %q", got.GithubSignIn, got.NoOAuth, got.None)
	}

	// The login is escaped in text and attribute.
	if strings.Contains(got.Hostile, "<img") {
		t.Fatalf("hostile login not escaped: %s", got.Hostile)
	}
}

// The success redirect's query value is the one the panel looks for.
func TestGitHubLinkPanel_DoneParamMatchesRedirect(t *testing.T) {
	decl := countryJSDecl(t, "GITHUB_LINK_DONE_PARAM")
	_, val, _ := strings.Cut(githubLinkDoneRedirect, "github_link=")
	if !strings.Contains(decl, "'"+val+"'") {
		t.Fatalf("GITHUB_LINK_DONE_PARAM (%s) does not match githubLinkDoneRedirect %q", decl, githubLinkDoneRedirect)
	}
	if !strings.Contains(dashboardHTML, `id="github-link-panel"`) {
		t.Fatal("dashboard has no GitHub link panel")
	}
}
