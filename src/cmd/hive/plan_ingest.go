package main

import (
	"log/slog"
	"sort"
	"strconv"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/planning"
)

// ingestArchitectPlans is the daemon half of decomposition
// (hivecommons/hive#25156): for every bead store, it turns architect plan
// files (BD_DIR/plans/<epic>.plan) for pending epics into child beads, so a
// plan lands even when the architect never runs `bd decompose`. Children are
// created as a draft plan; the ACMM pack's plan auto-approve sweep, which runs
// after it on the same cycle, decides whether they are released. Every
// outcome is logged (and the ingests and rejections audited) here; the store
// is the record of what happened.
func ingestArchitectPlans(beadStores map[string]*beads.Store, dashSrv *dashboard.Server, logger *slog.Logger) {
	names := make([]string, 0, len(beadStores))
	for name := range beadStores {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		store := beadStores[name]
		if store == nil {
			continue
		}
		res := planning.IngestPendingPlans(store, planning.Options{})
		if res.DirErr != nil {
			logger.Warn("plan-ingest: plan directory unusable; architect plans in this store cannot be ingested", "store", name, "error", res.DirErr)
		}
		for _, d := range res.Deferred {
			logger.Warn("plan-ingest: epic left for a later pass", "epic", d.EpicID, "store", name, "reason", d.Reason)
		}
		for _, id := range res.Ingested {
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_ingested", "epic="+id+" store="+name, planning.ArchitectAgentName)
			}
			logger.Info("audit: architect plan ingested by daemon", "epic", id, "store", name)
		}
		for _, id := range res.AlreadyDecomposed {
			logger.Info("plan-ingest: epic already had children, cleared pending marker", "epic", id, "store", name)
		}
		for _, r := range res.Rejected {
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_ingest_rejected", "epic="+r.EpicID+" store="+name+" reason="+strconv.Quote(r.Reason), planning.ArchitectAgentName)
			}
			logger.Warn("plan-ingest: architect plan file rejected", "epic", r.EpicID, "store", name, "reason", r.Reason)
		}
	}
}
