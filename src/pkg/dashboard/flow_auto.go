package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// Auto, the Flow panel's third switch position (hivecommons/hive#28692, plan
// step 3). The rules stay AdviseFlow's; when the switch is on Auto and every
// watched repository runs at ACMM level 5 or 6, the hive applies the advice
// itself where the owner's click did: the same cadence steps, clipped to the
// bounds (governor.flow_balance.bounds), recorded in the change log as the
// flow controller and undone the same way. It never approves, merges,
// labels, pauses the hub or changes autonomy — it moves cadences only, one
// step at a time.

// flowAutoWho is who the change log and the audit name for a change Auto
// made by itself, where a person's click names the person.
const flowAutoWho = "flow controller"

// flowAutoLevel is the lowest ACMM level in force on any watched repository:
// the number that decides whether Auto may act. With no repositories it is
// the hive's own level. A level not set reads as 1, like the level chip.
func flowAutoLevel(cfg *config.Config, status *StatusPayload) int {
	if cfg == nil {
		return 0
	}
	level := detectACMMLevel(cfg)
	if status != nil {
		for _, repo := range status.Repos {
			lvl := cfg.EffectiveACMMLevelForRepo(overviewRepoName(repo))
			if lvl <= 0 {
				lvl = detectACMMLevel(cfg)
			}
			if lvl < level {
				level = lvl
			}
		}
	}
	return level
}

// flowAutoHeld says why Auto reads as Advise now, or "" when it may act.
// The switch keeps showing what the owner set; this is the panel's
// explanation, not a second setting.
func flowAutoHeld(cfg *config.Config, status *StatusPayload) string {
	level := flowAutoLevel(cfg, status)
	if level >= config.FlowAutoLevel {
		return ""
	}
	return fmt.Sprintf("Auto is held to Advise: the lowest level in force on the watched repositories is %d, and Auto needs %d.", level, config.FlowAutoLevel)
}

// flowAutoOn reports whether the hive applies the advice itself: the switch
// is on Auto and no level holds it to Advise.
func flowAutoOn(cfg *config.Config, status *StatusPayload) bool {
	return cfg != nil && cfg.Governor.FlowMode() == config.FlowModeAuto && flowAutoHeld(cfg, status) == ""
}

// autoBegin reports whether this plan is Auto's to apply now: not one it
// already dealt with, and no other apply is running. It marks the apply busy
// until autoEnd. The state it guards is flowBalanceState's (flow_balance.go);
// the guards live here, with Auto.
func (st *flowBalanceState) autoBegin(key string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.autoBusy || st.autoDoneKey == key {
		return false
	}
	st.autoBusy = true
	return true
}

// autoEnd ends the apply autoBegin marked busy and remembers the plan as
// dealt with, whatever happened: a plan whose save failed is not retried on
// every board build — the panel keeps showing it, and the owner's Apply
// button still stands.
func (st *flowBalanceState) autoEnd(key string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.autoBusy = false
	st.autoDoneKey = key
}

// flowAutoBoundsText is Auto's bounds in one audit value.
func flowAutoBoundsText(b config.FlowAutoBoundsConfig) string {
	return fmt.Sprintf("producers %s; cadence %d to %d seconds; wait %d seconds; reviewers %t", strings.Join(b.Producers, ","), b.CadenceMinS, b.CadenceMaxS, b.WaitAfterChangeS, b.Reviewers)
}

// flowAutoConsider applies the advice when Auto is on. It runs on every
// board build, so it is quiet by its own guards: a plan the hive already
// applied is not applied again, and the cool-down its own change started
// holds the advice, as it does a change made by hand. The bounds are part of
// what it remembers, so a plan clipped away by bounds the owner has since
// widened is tried again.
func (s *Server) flowAutoConsider(advice *autobalance.FlowAdvice, now time.Time) {
	if advice == nil || advice.ID == "" || len(advice.Changes) == 0 {
		return
	}
	bounds := s.deps.Config.Governor.FlowAutoBounds()
	key := advice.ID + "/" + fmt.Sprintf("%d-%d-%v", bounds.CadenceMinS, bounds.CadenceMaxS, bounds.Producers)
	if !s.flowBalance.autoBegin(key) {
		return
	}
	defer s.flowBalance.autoEnd(key)
	s.flowAutoApply(advice.ID, now)
}

// flowAutoApply applies one advice the hive still stands behind, clipped to
// Auto's bounds. It mirrors the owner's Apply (flow_apply.go) — the same
// cadence write (writeCadenceChanges, with its From re-stamp), the same
// hourly record, change log and audit, recording only the changes it actually
// wrote — with two differences: who is the flow controller, and a plan whose
// bounds leave nothing is recorded as done rather than retried on every board
// build.
func (s *Server) flowAutoApply(id string, now time.Time) {
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	advice := s.flowBalance.adviceByID(id)
	if advice == nil {
		// The board no longer stands behind this plan; the next one carries
		// its own id.
		return
	}
	bounds := s.deps.Config.Governor.FlowAutoBounds()
	producers := map[string]bool{}
	for _, p := range bounds.Producers {
		producers[p] = true
	}
	changes := autobalance.BoundFlowChanges(advice.Changes, autobalance.FlowAutoBounds{
		Producers: producers, Min: time.Duration(bounds.CadenceMinS) * time.Second, Max: time.Duration(bounds.CadenceMaxS) * time.Second,
	})

	gov := &s.deps.Config.Governor
	if len(changes) == 0 {
		// The bounds leave nothing to move for this plan: say so in the log
		// only. The plan is remembered as dealt with (against these bounds),
		// and the advice keeps standing for the panel and the owner's Apply
		// button.
		if s.logger != nil {
			s.logger.Info("flow auto plan clipped to nothing by the bounds", "id", id)
		}
		return
	}
	prevCadences := deepCopyCadences(gov)
	applied := writeCadenceChanges(gov, changes)
	if len(applied) == 0 {
		// No governor mode is in force for what the bounds left — the owner
		// removed it after the board that remembered the plan — so nothing
		// was written, and nothing is recorded: an entry would claim a move
		// that did not happen, and its Undo would be refused. Like a plan
		// the bounds clip to nothing, this one is dealt with.
		if s.logger != nil {
			s.logger.Info("flow auto plan had no governor mode in force, nothing written", "id", id)
		}
		return
	}
	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		if s.logger != nil {
			s.logger.Error("flow auto could not persist cadence changes", "error", err, "id", id)
		}
		return
	}

	at := now.UTC()
	// The hourly record (hivecommons/hive#28750): the hive moved these itself.
	// A change that moved nothing records nothing, like the owner's Apply.
	for _, c := range applied {
		if c.From != c.To {
			s.flowHistory().NoteChange(autobalance.FlowChange{What: c.Agent, From: c.From, To: c.To, By: autobalance.FlowChangeByHive}, at)
		}
	}
	entry := autobalance.FlowChangeEntry{
		ID: advice.ID + "." + fmt.Sprintf("%d", at.Unix()), At: at, Who: flowAutoWho, Why: advice.Line, Changes: applied,
	}
	s.flow.changes.Record(entry)
	s.AuditLog(flowAutoWho, "flow_auto_apply", auditDetail(
		"advice", advice.ID,
		"changes", fmt.Sprintf("%d", len(applied)),
		"actors", cadenceActors(applied),
	), "")
	// The plan was applied: forget it, so the next board build does not
	// apply it again, and the cool-down the audit started holds the advice
	// until the effect shows.
	s.flowBalance.rememberAdvice(nil)
	s.refreshAndPersist()
}
