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

// persistedLease is the on-disk form of a taskLease (#5681).
//
// It carries the lease and nothing else. There is no credential in it: the scoped
// GitHub token is minted per assignment and delivered separately (#2537), never
// stored here. Restoring a lease therefore grants exactly one thing — the ability
// to RE-ADOPT a task the hub already issued to that identity — and never the
// ability to obtain a fresh credential without passing selectTask's gates.
type persistedLease struct {
	Identity        string                     `json:"identity"`
	TaskID          string                     `json:"task_id"`
	Repo            string                     `json:"repo"`
	Forge           string                     `json:"forge,omitempty"`
	Number          int                        `json:"number"`
	Key             string                     `json:"key,omitempty"`
	Title           string                     `json:"title,omitempty"`
	Tier            string                     `json:"tier"`
	Stage           string                     `json:"stage,omitempty"`
	Gen             uint64                     `json:"gen"`
	TriageVerdict   string                     `json:"triage_verdict,omitempty"`
	TriageRationale string                     `json:"triage_rationale,omitempty"`
	WorkItem        worksource.WorkItemContext `json:"work_item,omitempty"`
	ExpiresAt       time.Time                  `json:"expires_at"`
	IssuedAt        time.Time                  `json:"issued_at,omitzero"`
	MCPTokenID      string                     `json:"mcp_token_id,omitempty"`
	MCPTokenHash    string                     `json:"mcp_token_hash,omitempty"`
	MCPTokenStage   string                     `json:"mcp_token_stage,omitempty"`
	// Claim fields (#8380); all omitempty so a registry written with claims
	// off is byte-for-byte what it was.
	ClaimedBy      string     `json:"claimed_by,omitempty"`
	ClaimExpiresAt *time.Time `json:"claim_expires_at,omitempty"`
	ClaimPosted    bool       `json:"claim_posted,omitempty"`
	// Stage retry budget (#9143); omitempty keeps an unretried lease's
	// record unchanged.
	StageRetries     int        `json:"stage_retries,omitempty"`
	StageEscalatedAt *time.Time `json:"stage_escalated_at,omitempty"`
	// AssignedAt is the task's original assignment time, the run log's
	// duration anchor after a resume. omitempty and a pointer, so a lease
	// written before it existed loads with the start unknown.
	AssignedAt *time.Time `json:"assigned_at,omitempty"`
	// PausedAt (#24537); omitempty keeps an unpaused lease's record unchanged.
	PausedAt *time.Time `json:"paused_at,omitempty"`
	// Retirement tombstones share the atomic lease ledger, but never expire.
	RetiredReason string `json:"retired_reason,omitempty"`
	// BundleKeys (#22408); omitempty keeps a single-issue lease's record
	// unchanged.
	BundleKeys []string `json:"bundle_keys,omitempty"`
	// FinishPR; omitempty keeps a fresh-work lease's record unchanged.
	FinishPR int `json:"finish_pr,omitempty"`
	// FixRepo / FixForge (#28829): the managed repository the task's fix
	// belongs to when it is not the issue's repository, and its forge. The
	// resume path re-mints the credential for that repository. omitempty
	// keeps an ordinary lease's record byte-for-byte unchanged.
	FixRepo  string `json:"fix_repo,omitempty"`
	FixForge string `json:"fix_forge,omitempty"`
}
