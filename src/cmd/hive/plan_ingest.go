package main

import (
	"log/slog"
	"sort"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/planning"
)

// ingestArchitectPlans is the daemon half of decomposition
// (hivecommons/hive#25156): for every bead store, it turns architect plan
// files (BD_DIR/plans/<epic>.plan) for pending epics into child beads, so a
// plan lands even when the architect never runs `bd decompose`. Children are
// created as a draft plan; the ACMM pack's plan auto-approve sweep, which runs
// after it on the same cycle, decides whether they are released.
func ingestArchitectPlans(beadStores map[string]*beads.Store, dashSrv *dashboard.Server, logger *slog.Logger) planning.PlanIngestResult {
	var total planning.PlanIngestResult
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
			logger.Warn("plan-ingest: plan file left for a later pass", "epic", d.EpicID, "store", name, "reason", d.Reason)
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
		for _, id := range res.Rejected {
			reason := ""
			if epic, err := store.Get(id); err == nil {
				reason = planning.DecomposeFailedReason(epic)
			}
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_ingest_rejected", "epic="+id+" store="+name+" reason="+reason, planning.ArchitectAgentName)
			}
			logger.Warn("plan-ingest: architect plan file rejected", "epic", id, "store", name, "reason", reason)
		}
		total.Ingested = append(total.Ingested, res.Ingested...)
		total.AlreadyDecomposed = append(total.AlreadyDecomposed, res.AlreadyDecomposed...)
		total.Rejected = append(total.Rejected, res.Rejected...)
		total.Deferred = append(total.Deferred, res.Deferred...)
		if total.DirErr == nil {
			total.DirErr = res.DirErr
		}
	}
	return total
}
