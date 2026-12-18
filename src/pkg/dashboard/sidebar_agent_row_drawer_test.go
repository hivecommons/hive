package dashboard

import (
	"strings"
	"testing"
)

// TestSidebarAgentRowActionsDoNotOverlapModeInDrawer guards #21010: in the
// ≤1024px drawer the ⚙/✕ actions are always shown, and as an absolutely
// positioned overlay they covered the passive .oc-nav-mode icon.
func TestSidebarAgentRowActionsDoNotOverlapModeInDrawer(t *testing.T) {
	html := indexHTML(t)

	marker := ".oc-sidebar-group-header .oc-group-actions { display: flex; }"
	at := strings.Index(html, marker)
	if at < 0 {
		t.Fatalf("drawer rule %q not found", marker)
	}
	start := strings.LastIndex(html[:at], "@media (max-width: 1024px)")
	if start < 0 {
		t.Fatal("no @media (max-width: 1024px) block before the drawer actions rule")
	}
	block := html[start:]
	if end := strings.Index(block[len("@media"):], "\n    @media"); end >= 0 {
		block = block[:end+len("@media")]
	}

	body := cssRuleBody(block, ".oc-nav-item .oc-nav-actions")
	if body == "" {
		t.Fatal("no .oc-nav-item .oc-nav-actions rule in the drawer media block")
	}
	if !strings.Contains(body, "position: static") {
		t.Errorf("drawer row actions must be in flow (position: static) so they cannot cover .oc-nav-mode; got %q", body)
	}
}
