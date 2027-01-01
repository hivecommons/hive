package dashboard

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The Flow panel's two HTTP routes (hivecommons/hive#28692): the reader of
// the outstanding suggestion and the settings PUT that stores what the
// panel's controls set, with the helpers that turn one targets save into the
// change log's rows. They sat in flow_balance.go until its controller grew
// past the 800-line limit (hivecommons/hive#29302); they follow
// api_flow_base_red.go beside flow_base_red.go. The rules stay in
// pkg/autobalance; this file is wiring only.

// handleFlowBalanceGet returns the outstanding suggestion, or {"none":true}.
func (s *Server) handleFlowBalanceGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	cur := s.flowBalance.currentSuggestion()
	if cur == nil {
		jsonResponse(w, map[string]bool{"none": true})
		return
	}
	jsonResponse(w, cur)
}

// handleFlowBalanceSettingsPut stores what the Flow panel's controls set:
// governor.flow_balance.enabled, governor.flow_balance.mode (the switch's
// off/advise/auto, hivecommons/hive#28692 plan step 3), the Auto bounds
// governor.flow_balance.bounds.producers[],
// governor.flow_balance.bounds.cadence_min_s,
// governor.flow_balance.bounds.cadence_max_s and
// governor.flow_balance.bounds.wait_after_change_s and
// governor.flow_balance.bounds.reviewers (what Auto may change; the last
// lets it move review.reviewers.autoscale.flow_added, flow_auto_reviewers.go),
// governor.flow_balance.average_since and
// governor.flow_balance.targets.merges_per_hour_min,
// governor.flow_balance.targets.merges_per_hour_max,
// governor.flow_balance.targets.in_work_max and
// governor.flow_balance.targets.waiting_for_person_max. A key that is absent
// is left alone; targets and bounds are replaced as a block; an empty
// average_since goes back to the default window. The mode carries the
// switch's whole position: off also clears enabled, and advise and auto also
// set it, because the radio sends the mode alone.
func (s *Server) handleFlowBalanceSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Enabled      *bool                        `json:"enabled"`
		Mode         *string                      `json:"mode"`
		Bounds       *config.FlowAutoBoundsConfig `json:"bounds"`
		Targets      *config.FlowTargetsConfig    `json:"targets"`
		AverageSince *string                      `json:"average_since"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	fb := &s.deps.Config.Governor.FlowBalance
	next, detail := *fb, []string{"section", "flow_balance"}
	if body.Enabled != nil {
		next.Enabled = body.Enabled
		detail = append(detail, "enabled", fmt.Sprintf("%t", *body.Enabled))
	}
	if body.Mode != nil {
		// The switch's three positions: "off" is enabled=false, "advise" the
		// default and "auto" the hive applying the advice itself
		// (hivecommons/hive#28692, plan step 3). The radio sends the mode
		// alone, so every position sets Enabled itself: picking advise or auto
		// with the panel off switches it on, as picking off switches it off —
		// an owner whose pick left the panel off would see the radio hold it
		// while nothing runs.
		switch mode := strings.TrimSpace(*body.Mode); mode {
		case "off":
			off := false
			next.Enabled = &off
		case config.FlowModeAdvise:
			on := true
			next.Enabled = &on
			next.Mode = ""
		case config.FlowModeAuto:
			on := true
			next.Enabled = &on
			next.Mode = config.FlowModeAuto
		default:
			jsonError(w, "mode must be one of off, advise or auto", http.StatusBadRequest)
			return
		}
		detail = append(detail, "mode", strings.TrimSpace(*body.Mode))
	}
	if body.Bounds != nil {
		if err := body.Bounds.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		detail = append(detail, "bounds", auditChange(flowAutoBoundsText(fb.Bounds), flowAutoBoundsText(*body.Bounds)))
		next.Bounds = *body.Bounds
	}
	if body.Targets != nil {
		if err := body.Targets.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		detail = append(detail, "targets", auditChange(flowTargetsText(fb.Targets), flowTargetsText(*body.Targets)))
		next.Targets = *body.Targets
	}
	if body.AverageSince != nil {
		next.AverageSince = nil
		if raw := strings.TrimSpace(*body.AverageSince); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil || at.After(time.Now()) || time.Since(at) > config.FlowAverageMaxAge {
				jsonError(w, "average_since must be a time in the last 90 days, such as 2026-12-30T14:00:00Z", http.StatusBadRequest)
				return
			}
			at = at.UTC()
			next.AverageSince = &at
		}
		detail = append(detail, "average_since", strings.TrimSpace(*body.AverageSince))
	}
	prev := *fb
	*fb = next
	if status, err := s.saveConfigStrict(); err != nil {
		*fb = prev
		s.logger.Error("failed to persist config after flow targets update", "error", err)
		jsonError(w, "flow settings not saved: "+err.Error(), status)
		return
	}
	for _, c := range flowTargetChanges(prev.Targets, next.Targets) {
		s.flowHistory().NoteChange(c, time.Now().UTC())
	}
	s.auditFromRequest(r, "config_flow_balance", auditDetail(detail...), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "enabled": s.deps.Config.Governor.FlowBalanceEnabled(), "mode": s.deps.Config.Governor.FlowMode(), "targets": fb.Targets, "average_since": fb.AverageSince, "bounds": fb.Bounds})
}

// flowTargetsText is the targets in one audit value, 0 for one not set.
func flowTargetsText(t config.FlowTargetsConfig) string {
	return fmt.Sprintf("merges %d to %d per hour; in work %d; waiting for a person %d", t.MergesPerHourMin, t.MergesPerHourMax, t.InWorkMax, t.WaitingForPersonMax)
}

// flowTargetChanges lists what one targets save changed, in a fixed order, as
// the hourly record of what changed keeps it (hivecommons/hive#28750).
func flowTargetChanges(prev, next config.FlowTargetsConfig) []autobalance.FlowChange {
	rows := []struct {
		what     string
		from, to int
	}{
		{"minimum merges per hour", prev.MergesPerHourMin, next.MergesPerHourMin},
		{"maximum merges per hour", prev.MergesPerHourMax, next.MergesPerHourMax},
		{"maximum in work", prev.InWorkMax, next.InWorkMax},
		{"maximum waiting for a person", prev.WaitingForPersonMax, next.WaitingForPersonMax},
	}
	var out []autobalance.FlowChange
	for _, r := range rows {
		if r.from == r.to {
			continue
		}
		out = append(out, autobalance.FlowChange{What: r.what, From: flowTargetValue(r.from), To: flowTargetValue(r.to), By: autobalance.FlowChangeByOwner})
	}
	return out
}

// flowTargetValue is one target's value as the change log says it, "none" for
// one not set.
func flowTargetValue(n int) string {
	if n == 0 {
		return "none"
	}
	return strconv.Itoa(n)
}
