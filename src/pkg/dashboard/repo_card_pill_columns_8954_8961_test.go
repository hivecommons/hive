package dashboard

import (
	"strings"
	"testing"
)

func TestRepoCardPillColumnsStaticWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		".repo-pills { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);",
		".repo-pills.repo-pills-issues-only, .repo-pills.repo-pills-prs-only { grid-template-columns: minmax(0, 1fr); }",
		".repo-pills-issues-only .repo-pill-col-prs, .repo-pills-prs-only .repo-pill-col-issues { display: none; }",
		".repo-pill-col { display: flex; flex-direction: column; gap: var(--sp-2); min-width: 0; container: repo-pill-column / inline-size; overflow-x: hidden; padding-right: var(--sp-1); }",
		".repo-issue-pill-wrap, .repo-pr-pill-wrap { display: grid; grid-template-columns: max-content minmax(0, 1fr) max-content;",
		".repo-issue-pill-wrap .repo-issue-pill:not(.repo-pill-status) { min-width: 0; overflow: hidden; }",
		".repo-pr-pill-wrap .repo-pr-pill:not(.pill-icon):not(.repo-pill-status) { min-width: 0; overflow: hidden; }",
		".repo-issue-pill .pill-num { flex: 0 0 auto;",
		".repo-pr-pill .pill-num { flex: 0 0 auto;",
		".repo-issue-pill .pill-title { flex: 1 1 10rem; min-width: 0; white-space: normal; overflow-wrap: anywhere; }",
		".repo-pr-pill .pill-title { flex: 1 1 10rem; min-width: 0; white-space: normal; overflow-wrap: anywhere; }",
		"const pillColClass = issueCol && prCol ? '' : (issueCol ? ' repo-pills-issues-only' : ' repo-pills-prs-only');",
		"<div class=\"repo-pills${pillColClass}\">",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing repo-card pill column wiring %q", want)
		}
	}
}
