package dashboard

import (
	"fmt"
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
)

// scanner.autoscale settings surface (hivecommons/hive#21296). The scanner
// lane autoscaler (#21236) shipped config-only; these endpoints expose the
// same knobs the Review Gate exposes for review.reviewers.autoscale. They only
// edit config: the controller's decisions, guards and drain semantics are
// untouched and pick the new band up on their next cycle.

// registerScannerConfigRoutes wires GET/PUT /api/config/scanner.
func (s *Server) registerScannerConfigRoutes() {
	s.mux.HandleFunc("GET /api/config/scanner", s.handleScannerConfigGet)
	s.mux.HandleFunc("PUT /api/config/scanner", s.handleScannerConfigPut)
}

// scannerSection is the GET body and each half of the PUT before/after.
type scannerSection struct {
	// Autoscale is scanner.autoscale as configured; zero fields mean "use the
	// default" exactly as the loader reads them.
	Autoscale config.ScannerAutoscaleConfig `json:"autoscale"`
	// Agent is the base agent the lane scales (read-only, resolved by
	// Config.ScannerAutoscaleAgent). Empty when no scanner agent qualifies.
	Agent string `json:"agent"`
	// ReplicaCap is the fleet-wide replica ceiling max is clamped to.
	ReplicaCap int `json:"replica_cap"`
}

func scannerSectionResponse(cfg *config.Config) scannerSection {
	if cfg == nil {
		return scannerSection{ReplicaCap: config.MaxAgentReplicas}
	}
	return scannerSection{
		Autoscale:  cfg.Scanner.Autoscale,
		Agent:      cfg.ScannerAutoscaleAgent(),
		ReplicaCap: config.MaxAgentReplicas,
	}
}

// handleScannerConfigGet returns the scanner.autoscale block. Like GET
// /api/config/review it is secret-free and readable by any dashboard user;
// the Settings control renders read-only for non-owners.
func (s *Server) handleScannerConfigGet(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, scannerSectionResponse(s.deps.Config))
}

// scannerConfigPutBody is the PUT /api/config/scanner request. Pointer fields
// keep "absent means unchanged", the reviewer_autoscale contract.
type scannerConfigPutBody struct {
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
}

// handleScannerConfigPut updates scanner.autoscale.
//
// OWNER-ONLY, like the reviewer autoscale control: the band decides how many
// agent processes the pod runs. The band is staged on a copy and validated
// with the loader's Validate before anything is mutated, so a bad request is
// a 400 naming the field and the live config is unchanged. A max above the
// fleet replica cap is clamped to the cap rather than refused; the response
// says so through clamped_max.
func (s *Server) handleScannerConfigPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body scannerConfigPutBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	cfg := s.deps.Config
	before := scannerSectionResponse(cfg)
	staged := cfg.Scanner.Autoscale
	clamped := false
	if a := body.Autoscale; a != nil {
		if a.Enabled != nil {
			staged.Enabled = *a.Enabled
		}
		if a.Min != nil {
			staged.Min = *a.Min
		}
		if a.Max != nil {
			staged.Max = *a.Max
		}
		if a.TargetBacklogPerScanner != nil {
			staged.TargetBacklogPerScanner = *a.TargetBacklogPerScanner
		}
		if a.ScaleUpCycles != nil {
			staged.ScaleUpCycles = *a.ScaleUpCycles
		}
		if a.ScaleDownCycles != nil {
			staged.ScaleDownCycles = *a.ScaleDownCycles
		}
		if a.Cooldown != nil {
			staged.Cooldown = sanitizeString(*a.Cooldown)
		}
		if a.CPUPerScanner != nil {
			staged.CPUPerScanner = *a.CPUPerScanner
		}
		if a.MemPerScannerMB != nil {
			staged.MemPerScannerMB = *a.MemPerScannerMB
		}
	}
	if err := validateScannerAutoscaleStaged(cfg, &staged, &clamped); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	cfg.Scanner.Autoscale = staged
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after scanner update", "error", err)
	}
	s.auditFromRequest(r, "config_scanner", auditDetail("section", "scanner",
		"autoscale", auditChange(fmt.Sprint(before.Autoscale.Enabled), fmt.Sprint(staged.Enabled))), "")
	s.refreshAndPersist()
	resp := map[string]interface{}{
		"status": "updated",
		"before": before,
		"after":  scannerSectionResponse(cfg),
	}
	if clamped {
		resp["clamped_max"] = true
	}
	jsonResponse(w, resp)
}

// validateScannerAutoscaleStaged clamps max to the replica cap and applies
// the loader's checks to a staged band. clamped reports whether max moved.
func validateScannerAutoscaleStaged(cfg *config.Config, a *config.ScannerAutoscaleConfig, clamped *bool) error {
	if a.Max > config.MaxAgentReplicas {
		a.Max = config.MaxAgentReplicas
		*clamped = true
	}
	if a.Enabled && a.Min > config.MaxAgentReplicas {
		return fmt.Errorf("scanner.autoscale: min %d exceeds the replica cap %d", a.Min, config.MaxAgentReplicas)
	}
	if err := a.Validate(); err != nil {
		return err
	}
	if a.Enabled && cfg.Review.Reviewers.Autoscale.Enabled {
		if rl, sl := cfg.ReviewerAutoscaleAgent(), cfg.ScannerAutoscaleAgent(); rl != "" && rl == sl {
			return fmt.Errorf("scanner.autoscale: lane agent %q is already the reviewer autoscale lane; the two lanes must scale different agents", sl)
		}
	}
	return nil
}
