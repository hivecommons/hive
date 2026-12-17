package dashboard

import (
	"net/http"
)

// The customers desktop-widget panel (GET /api/widget/customers, registered
// in api.go). The panel is aggregate-only, but its numbers are customer
// information, so the same role gate as every other customers surface
// applies: a role below read-write gets the panel's plain empty fallback
// (the shape the widget already renders when the feature is off) rather
// than a 403. The widget polls several panels on one token, and one denied
// panel must not blank the whole card set; the fallback payload carries no
// customer numbers at all, only zeroed fields and empty maps.
//
// The read-only widget token (widget_token.go) authenticates as the read
// role, so an exported desktop widget now renders the customers panel's
// fallback: read-only credentials see no customer information, counts
// included, by design.

// handleWidgetCustomersRoleGated is handleWidgetCustomers behind the
// customers role gate, with the empty fallback for disallowed roles.
func (s *Server) handleWidgetCustomersRoleGated(w http.ResponseWriter, r *http.Request) {
	if !customersRoleAllowed(r) {
		s.setWidgetSkinDigest(w, r)
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, CustomerAggregate{
			Derived:      true,
			ByTag:        map[string]int{},
			Satisfaction: map[string]int{},
			Sparkline:    []int{},
		})
		return
	}
	s.handleWidgetCustomers(w, r)
}
