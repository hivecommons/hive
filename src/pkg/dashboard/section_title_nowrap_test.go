package dashboard

import (
	"strings"
	"testing"
)

// TestSectionTitleTextNeverSplitsIconFromName guards #21013: on a phone the
// long subtitle squeezed the bare title text node and it wrapped between the
// icon and the name. The title now sits in its own non-wrapping span.
func TestSectionTitleTextNeverSplitsIconFromName(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, `<span class="dash-card-title-text">${title}</span>`) {
		t.Fatal("sectionCardShell must wrap the title in <span class=\"dash-card-title-text\">")
	}
	if body := cssRuleBody(html, ".dash-card-title-text"); !strings.Contains(body, "white-space: nowrap") {
		t.Fatalf(".dash-card-title-text must set white-space: nowrap, got %q", body)
	}
}
