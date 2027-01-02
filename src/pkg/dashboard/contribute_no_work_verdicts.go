package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// The no-work verdicts ledger, split out of contribute_ledgers.go for the
// go-file-size ratchet: the on-disk record of a no_work_needed (and blocked,
// wrong_base, needs-decision) completion verdict, its path, and its load and
// save — the same code, in its own file, next to the verdict paths that read
// and write it (contribute_verdict_blocker.go, worker_finding_wait_hold.go).

// noWorkVerdictsFileName is the on-disk ledger for no_work_needed completion
// verdicts (#3987), living in the same PVC-backed contributors dir as the
// cooldown/streak ledgers so a hub pod restart does not forget a verdict.
// The full path comes from noWorkVerdictsPath(), which honours
// HIVE_CONTRIBUTORS_DIR exactly as the contributor profiles do — that is what
// lets the persistence round-trip test point it at a temp dir.
const noWorkVerdictsFileName = "no-work-verdicts.json"

func noWorkVerdictsPath() string {
	return filepath.Join(getContributorsDir(), noWorkVerdictsFileName)
}

func (h *ContributeWSHub) noWorkVerdictsPath() string {
	if h != nil && h.noWorkVerdictsFile != "" {
		return h.noWorkVerdictsFile
	}
	return noWorkVerdictsPath()
}

// noWorkVerdictRecord is the in-memory and on-disk shape of one no_work_needed
// verdict (#3987). RecordedAt anchors both the suppression window and the
// invalidation comparison (issue updated_at newer than RecordedAt voids the
// verdict). SuppressHours snapshots the operator's with-PR cooldown at record
// time so a later config change cannot retroactively stretch an old verdict;
// 0 (an older entry) falls back to the completedTaskCooldownHours default.
// Reporter/Reason are audit-only. Blocked marks a blocked verdict (#7924):
// the reason names an external dependency the issue is waiting on, not a
// settlement — an operator reading the ledger sees which it is.
type noWorkVerdictRecord struct {
	RecordedAt            time.Time `json:"recorded_at"`
	SuppressHours         float64   `json:"suppress_hours,omitempty"`
	Reporter              string    `json:"reporter,omitempty"`
	Reason                string    `json:"reason,omitempty"`
	NeedsDecision         bool      `json:"needs_decision,omitempty"`
	ReasonKind            string    `json:"reason_kind,omitempty"`
	EvidencePR            int       `json:"evidence_pr,omitempty"`
	EvidenceCommit        string    `json:"evidence_commit,omitempty"`
	AlreadyDoneUnverified bool      `json:"already_done_unverified,omitempty"`
	AwaitsNextRun         bool      `json:"awaits_next_run,omitempty"`
	CitedMergedAt         time.Time `json:"cited_merged_at,omitempty"`
	Blocked               bool      `json:"blocked,omitempty"`
	WrongBase             bool      `json:"wrong_base,omitempty"`
	OwnerAction           bool      `json:"owner_action,omitempty"`
	// ParkedAt is when the hive asked the owner about this verdict; Asked is
	// set once needs-human was seen on the issue (worker_finding.go).
	ParkedAt time.Time `json:"parked_at,omitzero"`
	Asked    bool      `json:"asked,omitempty"`
	// WaitsOnBlocker is set when the hive itself put the blocked-on marker and
	// the `blocked` label on the issue for this report (worker_finding_blocked_on.go).
	WaitsOnBlocker bool `json:"waits_on_blocker,omitempty"`
	// HeldWait is set when the hive held the issue for the wait this report
	// named (worker_finding_wait_hold.go): the `hold` label parks the item, so
	// the unmoved sweep adds no needs-human question on top of it.
	HeldWait bool `json:"held_wait,omitempty"`
	// Blocker is the item key ("owner/repo#n") that report waits on: the
	// cycle check walks it (blockerChainReaches), and the owner's question
	// names it once the wait runs out (laneBlockerWaitLimit).
	Blocker string `json:"blocker,omitempty"`
	// Unmoved marks a record the hive wrote itself: the issue's turns were
	// spent, and Reason is the sentence the owner reads.
	Unmoved      bool   `json:"unmoved,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
}

// suppressWindow is how long, from RecordedAt, this verdict withholds the
// issue from the contribute offer pool (absent earlier invalidation).
func (r noWorkVerdictRecord) suppressWindow() time.Duration {
	if r.SuppressHours > 0 {
		return time.Duration(r.SuppressHours * float64(time.Hour))
	}
	return completedTaskCooldownHours * time.Hour
}

func (h *ContributeWSHub) configuredAlreadyDoneUnverifiedHold() time.Duration {
	days := 30
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		days = h.server.deps.Config.HubView().ContributeAlreadyDoneHoldDaysOrDefault()
	}
	return time.Duration(days) * 24 * time.Hour
}

func (h *ContributeWSHub) loadNoWorkVerdicts() {
	if h != nil && !h.persistTaskLedgers {
		return
	}
	h.completedMu.Lock()
	defer h.completedMu.Unlock()
	data, err := os.ReadFile(h.noWorkVerdictsPath())
	if err != nil {
		return
	}
	records := make(map[string]noWorkVerdictRecord)
	if json.Unmarshal(data, &records) != nil {
		return
	}
	for k, rec := range records {
		if rec.RecordedAt.IsZero() {
			continue
		}
		// Drop entries already past their own suppression window so a stale
		// verdict is never resurrected across a restart.
		if h.verdictLapsed(rec, time.Now()) {
			continue
		}
		// Booked before the hub told a worker's own failure from a finding
		// about the issue (hivecommons/hive#27695): it would offer to close.
		if rec.saysDone() && !rec.WrongBase && !rec.Unmoved && isWorkerFailureReport(rec.Reason) {
			continue
		}
		if h.noWorkVerdicts != nil {
			h.noWorkVerdicts[k] = rec
		}
	}
	h.logger.Info("[contribute-ws] loaded no-work verdicts", "count", len(h.noWorkVerdicts))
}

func (h *ContributeWSHub) saveNoWorkVerdicts() {
	saveContributorLedger(h, &h.noWorkVerdictsSaveMu, h.noWorkVerdictsPath, func() map[string]noWorkVerdictRecord {
		saved := make(map[string]noWorkVerdictRecord, len(h.noWorkVerdicts))
		for k, rec := range h.noWorkVerdicts {
			if h.verdictLapsed(rec, time.Now()) {
				continue
			}
			saved[k] = rec
		}
		return saved
	})
}
