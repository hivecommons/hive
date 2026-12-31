package dashboard

import (
	"encoding/json"
	"os"
	"time"

	"github.com/hivecommons/hive/pkg/worksource"
)

// leaseHandoverWindow is how long after boot the hub also looks in
// task-leases.json when it is asked about a lease it does not have. A rolling
// update starts the new hub before it stops the old one, which keeps handing
// out tasks meanwhile (10 to 28 seconds observed, hivecommons/hive#27725).
const leaseHandoverWindow = 5 * time.Minute

// leaseFromRecord builds the lease a record on disk describes.
func leaseFromRecord(rec persistedLease, key string, expiresAt time.Time) *taskLease {
	l := &taskLease{
		identity:        rec.Identity,
		taskID:          rec.TaskID,
		repo:            rec.Repo,
		forge:           rec.Forge,
		number:          rec.Number,
		key:             key,
		title:           rec.Title,
		tier:            rec.Tier,
		stage:           rec.Stage,
		gen:             rec.Gen,
		triageVerdict:   rec.TriageVerdict,
		triageRationale: rec.TriageRationale,
		workItem:        rec.WorkItem.Normalized(),
		restored:        true,
		expiresAt:       expiresAt,
		mcpTokenID:      rec.MCPTokenID,
		mcpTokenHash:    rec.MCPTokenHash,
		mcpTokenStage:   rec.MCPTokenStage,
		issuedAt:        rec.IssuedAt,
		claimedBy:       rec.ClaimedBy,
		claimPosted:     rec.ClaimPosted,
		stageRetries:    rec.StageRetries,
		bundleKeys:      rec.BundleKeys,
		finishPR:        rec.FinishPR,
		fixRepo:         rec.FixRepo,
		fixForge:        rec.FixForge,
	}
	if rec.ClaimExpiresAt != nil {
		l.claimExpiresAt = *rec.ClaimExpiresAt
	}
	if rec.StageEscalatedAt != nil {
		l.stageEscalatedAt = *rec.StageEscalatedAt
	}
	if rec.AssignedAt != nil {
		l.assignedAt = *rec.AssignedAt
	}
	if rec.PausedAt != nil {
		l.pausedAt = *rec.PausedAt
	}
	return l
}

// inLeaseHandover reports whether an old hub may still be writing the file.
func (h *ContributeWSHub) inLeaseHandover(now time.Time) bool {
	return !h.leasesLoadedAt.IsZero() && now.Before(h.leasesLoadedAt.Add(leaseHandoverWindow))
}

// noteLeaseSeenLocked remembers that this hub knows generation gen of a lease.
// The caller must hold leaseMu.
func (h *ContributeWSHub) noteLeaseSeenLocked(key string, gen uint64) {
	if h.leaseSeen == nil {
		h.leaseSeen = make(map[string]uint64)
	}
	h.leaseSeen[key] = max(h.leaseSeen[key], gen)
}

// adoptPeerLeasesLocked takes over the task leases another hub wrote to the
// file since this one read it. A generation this hub has already seen is never
// adopted: if it is not in memory, this hub released it. Leases of staged runs
// are left alone. The caller must hold leaseMu.
func (h *ContributeWSHub) adoptPeerLeasesLocked(now time.Time) {
	if !h.persistTaskLedgers {
		return
	}
	data, err := os.ReadFile(h.taskLeasesPath())
	if err != nil {
		return
	}
	var records []persistedLease
	if json.Unmarshal(data, &records) != nil {
		return
	}
	for _, rec := range records {
		if rec.RetiredReason != "" || rec.Stage != "" || rec.Identity == "" || rec.TaskID == "" ||
			rec.Gen == 0 || now.After(rec.ExpiresAt) {
			continue
		}
		k := leaseKey(rec.Identity, rec.TaskID)
		if rec.Gen <= h.leaseSeen[k] || h.leases[k] != nil {
			continue
		}
		key := rec.Key
		if key == "" {
			key = worksource.Ref{Repo: rec.Repo, Number: rec.Number}.Key()
		}
		if h.leases == nil {
			h.leases = make(map[string]*taskLease)
		}
		h.leases[k] = leaseFromRecord(rec, key, rec.ExpiresAt)
		h.noteLeaseSeenLocked(k, rec.Gen)
		h.advanceTaskGenAtLeast(rec.Gen)
		h.logger.Info("[contribute-ws] adopted a task lease another hub process issued",
			"task", rec.TaskID, "repo", rec.Repo, "number", rec.Number, "gen", rec.Gen)
	}
}
