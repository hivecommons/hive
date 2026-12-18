package dashboard

import (
	"net/http"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// handleSelfReportOutboxGet lists self-reports this hive could not deliver
// upstream (read-only, owner-only). The bodies are already scrubbed.
func (s *Server) handleSelfReportOutboxGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	entries, err := fleetreport.NewOutbox("").List()
	if err != nil {
		jsonError(w, "outbox unavailable", http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []fleetreport.OutboxEntry{}
	}
	jsonResponse(w, map[string]any{"count": len(entries), "entries": entries})
}
