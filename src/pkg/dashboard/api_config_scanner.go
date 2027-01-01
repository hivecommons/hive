package dashboard

import (
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
)

// scannerSection is the dashboard view of the top-level scanner config
// (Config.Scanner). It holds scanner.autoscale and the dedupe-action switch; the section wrapper
// mirrors reviewSectionResponse so a later scanner knob can land beside it
// without changing the wire shape of the autoscale sub-object.
type scannerSection struct {
	Autoscale           config.ScannerAutoscaleConfig `json:"autoscale"`
	ActOnDedupeFindings bool                          `json:"act_on_dedupe_findings"`
}

// scannerSectionResponse renders Config.Scanner for the dashboard. It is the
// "before" half of the Settings preview: the governor bundle and the standalone
// GET both return it, and the PUT returns the same shape after applying the
// edit, so the control can show what changed.
func scannerSectionResponse(cfg *config.Config) scannerSection {
	if cfg == nil {
		return scannerSection{}
	}
	return scannerSection{Autoscale: cfg.Scanner.Autoscale, ActOnDedupeFindings: cfg.Scanner.IsActOnDedupeFindings()}
}

// handleScannerConfigGet returns the scanner config so the governor Features
// tab can prefill the scanner autoscale control. Like the review-section GET it
// is not owner-gated: the values are not secrets, and a non-owner needs them to
// render the read-only view.
func (s *Server) handleScannerConfigGet(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, scannerSectionResponse(s.deps.Config))
}

// handleScannerConfigPut updates scanner.autoscale from the governor Features
// dialog (hivecommons/hive#21296). Every field is a pointer so an absent key
// leaves the corresponding config untouched — the same "only what you send is
// changed" contract handleReviewConfigPut uses. saveConfig() persists a
// secret-free overlay that the entrypoint merges on restart.
//
// OWNER-ONLY: enabling the lane changes how many scanner replicas run, so this
// follows the same requireOwnerRole gate as the other governor-config writers.
//
// Validation is staged on a copy and rejected with the field name before
// anything is mutated. Max is CLAMPED to the fleet replica cap rather than
// refused, matching ScannerAutoscaleConfig.EffectiveMax: an operator who asks
// for more replicas than the fleet allows gets the cap, not a failed save. The
// remaining band rules (min <= max, non-negative thresholds, a positive
// cooldown) are hard 400s. A disabled block skips band validation, exactly as
// the loader does, so turning the lane off can never be blocked by stale
// numbers.
func (s *Server) handleScannerConfigPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		// Autoscale is scanner.autoscale. Pointer fields keep "absent means
		// unchanged"; the band is validated before anything is mutated.
		Autoscale *struct {
			Enabled                 *bool    `json:"enabled"`
			Min                     *int     `json:"min"`
			Max                     *int     `json:"max"`
			TargetBacklogPerScanner *int     `json:"target_backlog_per_scanner"`
			ScaleUpCycles           *int     `json:"scale_up_cycles"`
			ScaleDownCycles         *int     `json:"scale_down_cycles"`
			Cooldown                *string  `json:"cooldown"`
			CPUPerScanner           *float64 `json:"cpu_per_scanner"`
			MemPerScannerMB         *int     `json:"mem_per_scanner_mb"`
		} `json:"autoscale"`
		ActOnDedupeFindings *bool `json:"act_on_dedupe_findings"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	cfg := s.deps.Config
	// The staged band validates against the configured fleet replica cap;
	// load already stamps it, and this keeps the stamp in step with the
	// max_agent_replicas knob even on a config mutated since the load.
	cfg.StampReplicaCaps()
	prev := cfg.Scanner.Autoscale
	prevDedupe := cfg.Scanner.ActOnDedupeFindings
	if a := body.Autoscale; a != nil {
		next := cfg.Scanner.Autoscale
		if a.Enabled != nil {
			next.Enabled = *a.Enabled
		}
		if a.Min != nil {
			next.Min = *a.Min
		}
		if a.Max != nil {
			next.Max = *a.Max
		}
		if a.TargetBacklogPerScanner != nil {
			next.TargetBacklogPerScanner = *a.TargetBacklogPerScanner
		}
		if a.ScaleUpCycles != nil {
			next.ScaleUpCycles = *a.ScaleUpCycles
		}
		if a.ScaleDownCycles != nil {
			next.ScaleDownCycles = *a.ScaleDownCycles
		}
		if a.Cooldown != nil {
			next.Cooldown = sanitizeString(*a.Cooldown)
		}
		if a.CPUPerScanner != nil {
			next.CPUPerScanner = *a.CPUPerScanner
		}
		if a.MemPerScannerMB != nil {
			next.MemPerScannerMB = *a.MemPerScannerMB
		}
		// Clamp to the fleet replica cap before Validate, so an over-large max
		// is honoured at the cap instead of rejected. Min is clamped too: with
		// Max unset, EffectiveMax lifts the ceiling to Min, so an over-cap Min
		// would otherwise produce a band above the cap.
		replicaCap := cfg.MaxAgentReplicasCap()
		if next.Max > replicaCap {
			next.Max = replicaCap
		}
		if next.Min > replicaCap {
			next.Min = replicaCap
		}
		if err := next.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		// The two autoscale lanes must scale different agents or the reviewer
		// lane silently wins at ExpandAgentReplicas (ValidateAutoscaleLanes).
		// Stage the candidate and restore on refusal so a bad edit leaves the
		// live config untouched.
		cfg.Scanner.Autoscale = next
		if err := cfg.ValidateAutoscaleLanes(); err != nil {
			cfg.Scanner.Autoscale = prev
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	if body.ActOnDedupeFindings != nil {
		cfg.Scanner.ActOnDedupeFindings = body.ActOnDedupeFindings
	}
	if status, err := s.saveConfigStrict(); err != nil {
		cfg.Scanner.Autoscale = prev
		cfg.Scanner.ActOnDedupeFindings = prevDedupe
		s.logger.Error("failed to persist config after scanner update", "error", err)
		jsonError(w, err.Error(), status)
		return
	}
	s.auditFromRequest(r, "config_scanner", auditDetail("section", "scanner"), "")
	// Resolve the lane immediately so the status block reflects the new band
	// without waiting for the next eval cycle.
	s.refreshAndPersist()
	jsonResponse(w, scannerSectionResponse(cfg))
}
