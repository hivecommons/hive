package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// governorMergeTrainBody is the partial governor edit the Settings modal's
// governor section sends (PATCH /api/config/governor): the merge-train stall
// warning and the Prow merge-gate self-satisfaction knobs
// (governor.merge_gate_self_satisfy_*, hivecommons/hive#24363). Every field
// is optional; an absent one is left alone. The knobs are read on every
// sweep, so a change applies on the next pass without a restart.
type governorMergeTrainBody struct {
	StallWarnS *int `json:"merge_train_stall_warn_s"`
	// SelfSatisfySoakS is governor.merge_gate_self_satisfy_soak in seconds,
	// matching the stall warning field beside it; 0 disables the pass.
	SelfSatisfyEnabled    *bool `json:"merge_gate_self_satisfy_enabled"`
	SelfSatisfyStage050   *bool `json:"merge_gate_self_satisfy_stage_050"`
	SelfSatisfySoakS      *int  `json:"merge_gate_self_satisfy_soak_s"`
	SelfSatisfyMaxPerPass *int  `json:"merge_gate_self_satisfy_max_per_pass"`
}

// handleGovernorMergeTrainPatch edits those governor settings without
// changing any others.
func (s *Server) handleGovernorMergeTrainPatch(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body governorMergeTrainBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if body.StallWarnS != nil && (*body.StallWarnS < 0 || int64(*body.StallWarnS) > int64((1<<63-1)/time.Second)) {
		jsonError(w, "merge_train_stall_warn_s must be non-negative seconds within the supported duration range", http.StatusBadRequest)
		return
	}
	if body.SelfSatisfySoakS != nil && (*body.SelfSatisfySoakS < 0 || int64(*body.SelfSatisfySoakS) > int64((1<<63-1)/time.Second)) {
		jsonError(w, "merge_gate_self_satisfy_soak_s must be non-negative seconds within the supported duration range", http.StatusBadRequest)
		return
	}
	if body.SelfSatisfyMaxPerPass != nil && *body.SelfSatisfyMaxPerPass < 0 {
		jsonError(w, "merge_gate_self_satisfy_max_per_pass must be at least 0", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	previous := cfg.Governor
	if body.StallWarnS != nil {
		cfg.SetMergeTrainStallWarnS(*body.StallWarnS)
	}
	if body.SelfSatisfyEnabled != nil {
		cfg.SetMergeGateSelfSatisfyEnabled(*body.SelfSatisfyEnabled)
	}
	if body.SelfSatisfyStage050 != nil {
		cfg.SetMergeGateSelfSatisfyStage050(*body.SelfSatisfyStage050)
	}
	if body.SelfSatisfySoakS != nil {
		cfg.SetMergeGateSelfSatisfySoak(time.Duration(*body.SelfSatisfySoakS) * time.Second)
	}
	if body.SelfSatisfyMaxPerPass != nil {
		cfg.SetMergeGateSelfSatisfyMaxPerPass(*body.SelfSatisfyMaxPerPass)
	}
	if err := s.saveConfig(); err != nil {
		cfg.Governor = previous
		s.logger.Error("failed to persist governor merge-gate settings", "error", err)
		jsonError(w, "failed to persist governor settings", http.StatusInternalServerError)
		return
	}
	watchedRepos := selfSatisfyWatchedRepos(cfg)
	s.auditFromRequest(r, "config_governor", auditDetail("section", "governor", "changes", strings.Join(governorMergeTrainChanges(&body), "; "), "repos", strings.Join(watchedRepos, " ")), "")
	s.refreshAndPersist()
	_, soak, maxPerPass := cfg.MergeGateSelfSatisfy()
	jsonResponse(w, map[string]interface{}{
		"merge_train_stall_warn_s":             int(cfg.MergeTrainStallWarn() / time.Second),
		"merge_gate_self_satisfy_enabled":      cfg.Governor.MergeGateSelfSatisfyEnabled == nil || *cfg.Governor.MergeGateSelfSatisfyEnabled,
		"merge_gate_self_satisfy_stage_050":    cfg.MergeGateSelfSatisfyStage050(),
		"merge_gate_self_satisfy_soak_s":       int(soak / time.Second),
		"merge_gate_self_satisfy_max_per_pass": maxPerPass,
		// The self-satisfy knobs only act on PRs in the repositories this hive
		// watches, so the readback names them: a knob aimed at a repository
		// this hive does not watch is visible the moment it is saved
		// (hivecommons/hive#24861).
		"repos": watchedRepos,
	})
}

// selfSatisfyWatchedRepos lists the full org/repo paths this hive watches,
// the same shape the governor GET's "repos" field carries.
func selfSatisfyWatchedRepos(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	org := cfg.Project.Org
	repos := make([]string, 0, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		if strings.Contains(repo, "/") {
			repos = append(repos, repo)
		} else {
			repos = append(repos, org+"/"+repo)
		}
	}
	return repos
}

// governorMergeTrainChanges lists what the body asks to change, for the
// audit row.
func governorMergeTrainChanges(body *governorMergeTrainBody) []string {
	var out []string
	if body.StallWarnS != nil {
		out = append(out, "merge_train_stall_warn_s: "+fmt.Sprint(*body.StallWarnS))
	}
	if body.SelfSatisfyEnabled != nil {
		out = append(out, "merge_gate_self_satisfy_enabled: "+fmt.Sprint(*body.SelfSatisfyEnabled))
	}
	if body.SelfSatisfyStage050 != nil {
		out = append(out, "merge_gate_self_satisfy_stage_050: "+fmt.Sprint(*body.SelfSatisfyStage050))
	}
	if body.SelfSatisfySoakS != nil {
		out = append(out, "merge_gate_self_satisfy_soak_s: "+fmt.Sprint(*body.SelfSatisfySoakS))
	}
	if body.SelfSatisfyMaxPerPass != nil {
		out = append(out, "merge_gate_self_satisfy_max_per_pass: "+fmt.Sprint(*body.SelfSatisfyMaxPerPass))
	}
	return out
}
