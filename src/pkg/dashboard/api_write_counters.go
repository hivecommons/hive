package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/intent"
)

// writeCountersPath is the durable attempted-vs-blocked agent write counters
// file (#12069), written only by the hive process: the writer's own
// proxy.WriteCountersPath, so the reader cannot point anywhere else.
var writeCountersPath = proxy.WriteCountersPath

// intentCountersPath is the durable evaluated-vs-would-block intent counters
// file (#12362), written only by the hive process: the writer's own
// intent.CountersPath, so the reader cannot point anywhere else.
var intentCountersPath = intent.CountersPath

// handleWriteCounters serves GET /api/evidence/write-counters: the durable
// counters by intent tier and block reason, with a weekly series. Read-only
// and observation-only; it never gates anything.
func (s *Server) handleWriteCounters(w http.ResponseWriter, r *http.Request) {
	if !requireMergerOrOwnerRole(w, r) {
		return
	}
	data, err := os.ReadFile(writeCountersPath)
	if errors.Is(err, os.ErrNotExist) {
		jsonResponse(w, map[string]interface{}{"totals": map[string]interface{}{}, "weeks": map[string]interface{}{}})
		return
	}
	if err != nil {
		jsonError(w, "write counters unreadable: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if !json.Valid(data) {
		jsonError(w, "write counters file is corrupt", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
