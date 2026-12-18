package dashboard

import (
	"net/http"
)

// The customers desktop-widget panel (GET /api/widget/customers, registered
// in api.go). The panel is aggregate-only (no names, domains or per-person
// rows), so the owner's sharing rule permits the derived aggregate for the
// read-only widget token and Linux widget keys. Every interactive customers
// route stays gated to verified owner, merger and read-write; a regular
// read-role session still receives the empty fallback.
func (s *Server) handleWidgetCustomersRoleGated(w http.ResponseWriter, r *http.Request) {
	// Widget identities (widget token, Linux widget key) receive the derived
	// aggregate even though they authenticate as the read role. This is the
	// sole exception to the customers role gate; all other customers surfaces
	// require owner/merger/read-write.
	if !customersRoleAllowed(r) && !isWidgetIdentity(r) {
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
