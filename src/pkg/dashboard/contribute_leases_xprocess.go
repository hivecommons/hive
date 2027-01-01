package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
		scopeMode:       rec.ScopeMode,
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
	// ScopeMode (#29478): the hub.contribute_token_repo_scope mode the
	// task's credential was minted under; the resume path re-mints under it
	// rather than the live config, so a config flip cannot narrow an
	// in-flight task's credential. omitempty keeps a task assigned under the
	// default mode's record unchanged.
	ScopeMode string `json:"token_repo_scope,omitempty"`
}

func (h *ContributeWSHub) taskLeasesPath() string {
	if h != nil && h.taskLeasesFile != "" {
		return h.taskLeasesFile
	}
	return taskLeasesFile
}

// saveLeasesLocked writes the server-issued lease registry to disk (#5681).
//
// THE CALLER MUST HOLD leaseMu. The snapshot and the write happen under the same
// lock deliberately: if the snapshot were taken under the lock and the rename done
// outside it, two concurrent mutations could land their renames in the opposite
// order and leave the file describing an OLDER registry than the one in memory —
// and the whole point of the file is that it is what the next process boots from.
// The cost is negligible: the file holds one record per held task (bounded by
// contribute.max_relay_connections times the tier's max_concurrent) and every mutation site is
// low-frequency —
// assignment, release, and one task_progress per relay per PROGRESS_REPORT_INTERVAL_MS.
//
// Leases already past their expiry are skipped rather than written: a lease that
// can no longer be re-adopted must not be able to come back from disk.
//
// Every failure — marshal, mkdir, temp-file create, chmod, write, fsync, close,
// rename, directory fsync — is logged AND returned (#8287). It used to be logged
// and swallowed, so a caller that had just handed out a lease had no way to know
// the grant was not durable and reported success for a record that would be gone
// on the next restart. Callers decide what a failure means for them: a grant is
// refused (recordLeaseForKey), a renew keeps its in-memory window (renewLease),
// and a revoke stands regardless (revokeLease). The file is left describing the
// last registry that was successfully committed; a failed attempt never leaves a
// partial file or a stray temp file behind.
func (h *ContributeWSHub) saveLeasesLocked() error {
	if h == nil || !h.persistTaskLedgers {
		return nil
	}
	now := time.Now()
	h.adoptPeerLeasesLocked(now)
	records := make([]persistedLease, 0, len(h.leases)+len(h.retiredRuns))
	for key, reason := range h.retiredRuns {
		records = append(records, persistedLease{Key: key, RetiredReason: reason})
	}
	for _, l := range h.leases {
		if l == nil || l.expiresAt.IsZero() || now.After(l.expiresAt) {
			continue
		}
		h.noteLeaseSeenLocked(leaseKey(l.identity, l.taskID), l.gen)
		rec := persistedLease{
			Identity:        l.identity,
			TaskID:          l.taskID,
			Repo:            l.repo,
			Forge:           l.forge,
			Number:          l.number,
			Key:             l.key,
			Title:           l.title,
			Tier:            l.tier,
			Stage:           l.stage,
			Gen:             l.gen,
			TriageVerdict:   l.triageVerdict,
			TriageRationale: l.triageRationale,
			WorkItem:        l.workItem.Normalized(),
			ExpiresAt:       l.expiresAt,
			MCPTokenID:      l.mcpTokenID,
			MCPTokenHash:    l.mcpTokenHash,
			MCPTokenStage:   l.mcpTokenStage,
			IssuedAt:        l.issuedAt,
			ClaimedBy:       l.claimedBy,
			ClaimPosted:     l.claimPosted,
			StageRetries:    l.stageRetries,
			BundleKeys:      l.bundleKeys,
			FinishPR:        l.finishPR,
			FixRepo:         l.fixRepo,
			FixForge:        l.fixForge,
			ScopeMode:       l.scopeMode,
		}
		if !l.claimExpiresAt.IsZero() {
			exp := l.claimExpiresAt
			rec.ClaimExpiresAt = &exp
		}
		if !l.stageEscalatedAt.IsZero() {
			at := l.stageEscalatedAt
			rec.StageEscalatedAt = &at
		}
		if !l.assignedAt.IsZero() {
			at := l.assignedAt
			rec.AssignedAt = &at
		}
		if !l.pausedAt.IsZero() {
			at := l.pausedAt
			rec.PausedAt = &at
		}
		records = append(records, rec)
	}
	data, err := json.Marshal(records)
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases marshal failed", "error", err)
		return fmt.Errorf("task leases marshal: %w", err)
	}
	path := h.taskLeasesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.logger.Warn("[contribute-ws] task leases directory creation failed", "error", err)
		return fmt.Errorf("task leases directory creation: %w", err)
	}
	// Crash-safe persist per the #5625 idiom: a UNIQUE temp name (a fixed name
	// lets a non-cooperating process clobber a commit in flight), fsync of the
	// bytes before the rename (the whole point of this file is that the next
	// process boots from it, so the record must be durable, not just renamed),
	// and an fsync of the directory so the rename itself survives a crash.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases temp creation failed", "error", err)
		return fmt.Errorf("task leases temp creation: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	// 0600, unlike the sibling ledgers: this file is the C4 authorization record
	// that lookupLease matches a resume against, so it is owner-only on both sides
	// — nothing else on the host has any business reading which contributor holds
	// which work item, and nothing else has any business writing it. CreateTemp
	// already makes 0600; the explicit chmod pins the invariant rather than
	// inheriting it.
	if err := tmp.Chmod(0o600); err != nil {
		h.logger.Warn("[contribute-ws] task leases chmod failed", "error", err)
		return fmt.Errorf("task leases chmod: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		h.logger.Warn("[contribute-ws] task leases write failed", "error", err)
		return fmt.Errorf("task leases write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		h.logger.Warn("[contribute-ws] task leases sync failed", "error", err)
		return fmt.Errorf("task leases sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		h.logger.Warn("[contribute-ws] task leases close failed", "error", err)
		return fmt.Errorf("task leases close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		h.logger.Warn("[contribute-ws] task leases rename failed", "error", err)
		return fmt.Errorf("task leases rename: %w", err)
	}
	keep = true
	directory, err := os.Open(dir)
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases directory open failed", "error", err)
		return fmt.Errorf("task leases directory open: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		h.logger.Warn("[contribute-ws] task leases directory sync failed", "error", err)
		return fmt.Errorf("task leases directory sync: %w", err)
	}
	return nil
}

// loadLeases restores the server-issued lease registry at hub startup (#5681).
//
// Leases lived only in process memory. A hub restart — which self-upgrade rolls
// (#5391) make routine rather than rare — erased every record of what the hub had
// assigned, while the relays carried on working: they hold one task at a time and
// re-assert it on reconnect (#4260). With the registry empty, EVERY in-flight
// resume failed lookupLease, was answered "no active lease for this task", and had
// its agent interrupted mid-turn — then was handed the identical issue back seconds
// later. Ownership was never in question; only the record of it.
//
// This does not weaken C4. The restored record is still one the SERVER issued and
// wrote itself; a resume still has to match it exactly on
// {identity, task_id, repo, number, generation} and still has to be inside the
// window. Nothing is reconstructed from client-supplied fields, and a lease whose
// expiry has passed is dropped rather than loaded — so a stale file cannot
// resurrect a task that is no longer re-adoptable.
func (h *ContributeWSHub) loadLeases() {
	if h == nil || !h.persistTaskLedgers {
		return
	}
	h.leaseMu.Lock()
	h.leasesLoadedAt = time.Now()
	h.leaseMu.Unlock()
	data, err := os.ReadFile(h.taskLeasesPath())
	if err != nil {
		return
	}
	var records []persistedLease
	if json.Unmarshal(data, &records) != nil {
		h.logger.Warn("[contribute-ws] task leases file unreadable; starting with an empty registry")
		return
	}
	now := time.Now()
	var maxGen uint64
	restored := 0

	h.leaseMu.Lock()
	if h.leases == nil {
		h.leases = make(map[string]*taskLease)
	}
	for _, rec := range records {
		if rec.Key != "" && rec.RetiredReason != "" {
			if h.retiredRuns == nil {
				h.retiredRuns = make(map[string]string)
			}
			h.retiredRuns[rec.Key] = rec.RetiredReason
			continue
		}
		// gen == 0 could never be matched by lookupLease (it refuses clientGen 0),
		// so such a record is unusable; drop it rather than hold an issue hostage.
		if rec.Identity == "" || rec.TaskID == "" || rec.Gen == 0 {
			continue
		}
		expiresAt := rec.ExpiresAt
		if expiresAt.IsZero() || now.After(expiresAt) {
			// A pending stage lease outlived by a long outage is the run's only
			// record; re-arm it rather than lose the run (see
			// keepPendingStageLeasesAlive). Relay leases still drop.
			if rec.Stage == "" || !h.isPendingStageIdentity(rec.Identity) {
				continue
			}
			expiresAt = now.Add(leaseTTL)
		}
		key := rec.Key
		if key == "" {
			key = worksource.Ref{Repo: rec.Repo, Number: rec.Number}.Key()
		}
		// One record per task (#7774). A file written before that held at most
		// one record per identity and loads unchanged; a file written after may
		// hold several for one identity, each of which must come back.
		l := leaseFromRecord(rec, key, expiresAt)
		h.leases[leaseKey(rec.Identity, rec.TaskID)] = l
		h.noteLeaseSeenLocked(leaseKey(rec.Identity, rec.TaskID), rec.Gen)
		if rec.Gen > maxGen {
			maxGen = rec.Gen
		}
		restored++
	}
	h.leaseMu.Unlock()

	// #2568: taskGen is an in-memory counter that restarts at zero, so without this
	// a post-restart assignment would mint generations that ALIAS the ones just
	// restored — and the Gate (generationAccepted) would then accept a pre-restart
	// straggler against a brand-new task that happened to draw the same number.
	// Advancing the counter past every restored generation keeps what the hub
	// issues strictly ahead of what it has already issued.
	h.advanceTaskGenAtLeast(maxGen)

	if restored > 0 {
		h.logger.Info("[contribute-ws] restored task leases across restart",
			"count", restored, "max_gen", maxGen)
	}

}
