package hub

import (
	"strings"
	"testing"
)

// The hub-admin console (the "Hub Admin - Users" card and the "Hub Banner"
// card) is a server-privileged surface that was reachable from a read-only
// "View as <user>" session and from the Beginner tier. These tests pin the
// client half of the double gate: the sections only render for a viewer whose
// own auth payload says hub_admin AND whose tier is above Beginner. The server
// half (403 from /api/saas/admin/users) is covered by the handler tests.

// adminSectionWindow returns the body of a top-level function declaration,
// ending at the next top-level function (sync or async) or block comment.
func adminSectionWindow(t *testing.T, html, signature string) string {
	t.Helper()
	start := strings.Index(html, signature)
	if start < 0 {
		t.Fatalf("%s not found in dashboardHTML", signature)
	}
	window := html[start:]
	end := len(window)
	for _, marker := range []string{"\n    function ", "\n    async function ", "\n    /* "} {
		if i := strings.Index(window, marker); i > 0 && i < end {
			end = i
		}
	}
	return window[:end]
}

// TestHubAdminSectionsVisibleRequiresAdminAndTier: the predicate is the single
// source of truth for both gates, and it must be FALSE for a non-admin
// (including an impersonated read-only viewer, whose payload reports
// hub_admin=false) and for Beginner regardless of admin identity.
func TestHubAdminSectionsVisibleRequiresAdminAndTier(t *testing.T) {
	html := dashScript(t)

	body := adminSectionWindow(t, html, "function hubAdminSectionsVisible(")
	if !strings.Contains(body, "!!isAdmin") {
		t.Errorf("hubAdminSectionsVisible must require the admin signal; got:%s", body)
	}
	if !strings.Contains(body, "tier !== 'beginner'") {
		t.Errorf("hubAdminSectionsVisible must exclude the Beginner tier; got:%s", body)
	}
}

// TestHubAdminSectionsHiddenForNonAdminAndBeginner: every path that can paint
// the console must consult the predicate. The load path must check BEFORE the
// fetch (so no admin request is made on a non-admin's behalf) and again after
// it (so a passthrough 200 cannot reveal the console), and the tier switch must
// re-evaluate so choosing Beginner hides it without waiting for a poll.
func TestHubAdminSectionsHiddenForNonAdminAndBeginner(t *testing.T) {
	html := dashScript(t)

	load := adminSectionWindow(t, html, "async function loadAdminUsers(")
	gateAt := strings.Index(load, "hubAdminSectionsVisible(_isAdmin, hubExperiencePersistedTier())")
	fetchAt := strings.Index(load, "fetch('/api/saas/admin/users')")
	if gateAt < 0 {
		t.Fatal("loadAdminUsers must consult hubAdminSectionsVisible")
	}
	if fetchAt < 0 {
		t.Fatal("loadAdminUsers no longer fetches /api/saas/admin/users")
	}
	if gateAt > fetchAt {
		t.Error("the admin gate must run BEFORE the admin fetch, so a non-admin never requests the roster")
	}
	if n := strings.Count(load, "hubAdminSectionsVisible(_isAdmin, hubExperiencePersistedTier())"); n < 2 {
		t.Errorf("loadAdminUsers must re-check the gate after the response (a read-only passthrough can answer 200); found %d checks", n)
	}
	if !strings.Contains(load, "hubApplyAdminSectionVisibility()") {
		t.Error("loadAdminUsers must hide the sections through hubApplyAdminSectionVisibility")
	}

	/* The resolver owns the element ids; the applier owns the branch. Anchor
	   each half on the code that actually carries it, so moving a lookup into
	   the resolver (or a hide into the branch) never reads as a regression. */
	nodes := adminSectionWindow(t, html, "function hubAdminSectionNodes(")
	for _, mapping := range [][2]string{
		{"nps:", "'nps-section'"},
		{"users:", "'admin-section'"},
		{"banner:", "'hub-banner-section'"},
		{"sendBanner:", "'btn-send-banner-top'"},
	} {
		key, id := mapping[0], mapping[1]
		idx := strings.Index(nodes, key)
		end := idx + 120
		if end > len(nodes) {
			end = len(nodes)
		}
		if idx < 0 || !strings.Contains(nodes[idx:end], "document.getElementById("+id+")") {
			t.Errorf("hubAdminSectionNodes must map %s to getElementById(%s); got:%s", key, id, nodes)
		}
	}

	apply := adminSectionWindow(t, html, "function hubApplyAdminSectionVisibility(")
	// The not-allowed branch must hide every node the resolver returns.
	denyAt := strings.Index(apply, "if (!allowed) {")
	if denyAt < 0 {
		t.Fatalf("hubApplyAdminSectionVisibility must have a not-allowed branch; got:%s", apply)
	}
	denied := apply[denyAt:]
	if end := strings.Index(denied, "\n      }"); end > 0 {
		denied = denied[:end]
	}
	for _, hide := range []string{
		"nodes.nps.hidden = true",
		"nodes.users.style.display = 'none'",
		"nodes.banner.style.display = 'none'",
		"nodes.sendBanner.style.display = 'none'",
	} {
		if !strings.Contains(denied, hide) {
			t.Errorf("hubApplyAdminSectionVisibility's not-allowed branch must hide each node (%q missing); got:%s", hide, denied)
		}
	}

	// The tier switch calls it, so Beginner hides the console live.
	applyTier := adminSectionWindow(t, html, "function hubExperienceApplyTier(")
	if !strings.Contains(applyTier, "hubApplyAdminSectionVisibility()") {
		t.Error("hubExperienceApplyTier must re-evaluate the admin sections when the tier changes")
	}

	// Both sections still ship hidden by default, so a slow or failed auth
	// payload can never flash them on screen.
	if !strings.Contains(html, `<div id="admin-section" class="admin-collapsible-section" style="display:none">`) {
		t.Error("#admin-section must default to display:none")
	}
	if !strings.Contains(html, `<div id="hub-banner-section" style="display:none;margin-top:48px">`) {
		t.Error("#hub-banner-section must default to display:none")
	}
}

// TestHubAdminSectionsUnaffectedForAdminOperatorTiers is the positive control:
// the gate must not lock a real admin out of Intermediate/Full.
func TestHubAdminSectionsUnaffectedForAdminOperatorTiers(t *testing.T) {
	html := dashScript(t)

	pred := adminSectionWindow(t, html, "function hubAdminSectionsVisible(")
	// An admin at a non-beginner tier passes: !!isAdmin is true and the tier
	// is not 'beginner', so the expression evaluates true. The predicate must
	// not introduce any other condition that could hide the console from an
	// admin.
	if strings.Count(pred, "&&") != 1 {
		t.Errorf("hubAdminSectionsVisible must be exactly the two-gate AND (admin identity + tier); got:%s", pred)
	}
	apply := adminSectionWindow(t, html, "function hubApplyAdminSectionVisibility(")
	if !strings.Contains(apply, "var allowed = hubAdminSectionsVisible(_isAdmin, hubExperiencePersistedTier());") {
		t.Error("hubApplyAdminSectionVisibility must derive visibility from the shared predicate")
	}
	if !strings.Contains(apply, "if (!_adminLoaded) return;") {
		t.Error("hubApplyAdminSectionVisibility must not SHOW the console before the server confirms the viewer is an admin")
	}
	if !strings.Contains(apply, "nodes.users.style.display = ''") {
		t.Error("hubApplyAdminSectionVisibility must restore the sections for an admin switching back above Beginner")
	}
}
