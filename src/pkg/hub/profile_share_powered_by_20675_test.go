package hub

import (
	"os"
	"strings"
	"testing"
)

// TestProfileSharePagePoweredByColony20675 pins the Colony credit on the
// hub's Profile sharing page: the page edits customer records that live in
// the hub's colony store, so its header links to the Colony project.
func TestProfileSharePagePoweredByColony20675(t *testing.T) {
	const badge = `<a class="powered-by-badge" href="https://github.com/hivecommons/colony" target="_blank" rel="noopener noreferrer" title="Colony project">⚡ Powered by Colony</a>`
	page := profileSharePageHTML
	h1 := strings.Index(page, "<h1>Profile sharing</h1>")
	at := strings.Index(page, badge)
	if h1 < 0 || at < 0 {
		t.Fatalf("profile sharing page is missing its header or the Colony credit: h1=%d badge=%d", h1, at)
	}
	if strings.Contains(page[h1:at], "<section") {
		t.Error("the Colony credit must sit in the page header, right under the title")
	}
	css, err := os.ReadFile("static/profile-share.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".powered-by-badge {") {
		t.Error("profile-share.css has no .powered-by-badge style")
	}
}
