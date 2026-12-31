package dashboard

import (
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// modelPreferenceRecentMax bounds the remembered hand-outs.
const modelPreferenceRecentMax = 50

// modelPreferenceHandOut is one item handed out while a model preference was
// set. Group is 1 for the most preferred group and 0 for a model in no group.
type modelPreferenceHandOut struct {
	At     string `json:"at"`
	Role   string `json:"role"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Login  string `json:"login"`
	Model  string `json:"model"`
	Group  int    `json:"group"`
}

// modelPreferenceWaiting is one worker that asked for work inside the turn
// bound and was given nothing.
type modelPreferenceWaiting struct {
	Role    string `json:"role"`
	Login   string `json:"login"`
	Model   string `json:"model"`
	Group   int    `json:"group"`
	AskedAt string `json:"asked_at"`
}

// modelPreferenceKept is one item kept for a waiting worker. Reason is why:
// model_preference, contributor_turn or contributor_continuity.
type modelPreferenceKept struct {
	Role   string `json:"role"`
	Item   string `json:"item"`
	Login  string `json:"login"`
	Group  int    `json:"group"`
	Reason string `json:"reason"`
	Until  string `json:"until"`
}

// modelPreferenceView is the GET /api/config/model-preference answer.
type modelPreferenceView struct {
	Groups         []string                 `json:"groups"`
	TurnPassAfterS int                      `json:"turn_pass_after_s"`
	Waiting        []modelPreferenceWaiting `json:"waiting"`
	Kept           []modelPreferenceKept    `json:"kept"`
	// Recent is newest first, since the hive started.
	Recent []modelPreferenceHandOut `json:"recent"`
}

// modelPreferenceGroup turns a rank (config.ModelPreferenceRank) into the
// group number people read.
func modelPreferenceGroup(rank, groups int) int {
	if rank >= groups {
		return 0
	}
	return rank + 1
}

// modelPreferenceGroupForLane is modelPreferenceGroup for one lane's rows.
// The reviewer lane's workers are recorded with no model, and reviews are
// not affected by the preference, so that lane reads as group 0 — outside
// the preference — however its workers are ranked inside the rotation.
func modelPreferenceGroupForLane(role string, reviewLane map[string]bool, rank, groups int) int {
	if reviewLane[role] {
		return 0
	}
	return modelPreferenceGroup(rank, groups)
}

func (r *contributorRotation) noteHandOut(h modelPreferenceHandOut) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recent = append(r.recent, h)
	if extra := len(r.recent) - modelPreferenceRecentMax; extra > 0 {
		r.recent = slices.Delete(r.recent, 0, extra)
	}
}

// preferenceActivity reads who waits, what is kept and who got work.
// reviewLane is the set of roles whose work lane is the review queue
// (Server.reviewLaneRoles): their rows read as outside the groups.
func (r *contributorRotation) preferenceActivity(cfg rotationSettings, reviewLane map[string]bool, now time.Time) modelPreferenceView {
	view := modelPreferenceView{
		Groups:         append([]string{}, cfg.ModelPreference...),
		TurnPassAfterS: int(cfg.TurnPassAfter / time.Second),
		Waiting:        []modelPreferenceWaiting{},
		Kept:           []modelPreferenceKept{},
		Recent:         []modelPreferenceHandOut{},
	}
	if r == nil {
		return view
	}
	groups := len(cfg.ModelPreference)
	r.mu.Lock()
	defer r.mu.Unlock()
	for role, lane := range r.lanes {
		for _, w := range lane.workers {
			if now.Sub(w.at) <= cfg.TurnPassAfter {
				view.Waiting = append(view.Waiting, modelPreferenceWaiting{
					Role: role, Login: w.login, Model: w.model, Group: modelPreferenceGroupForLane(role, reviewLane, w.rank, groups),
					AskedAt: w.at.UTC().Format(time.RFC3339),
				})
			}
		}
		for key, res := range lane.reserved {
			if now.Before(res.until) {
				view.Kept = append(view.Kept, modelPreferenceKept{
					Role: role, Item: key, Login: res.login, Group: modelPreferenceGroupForLane(role, reviewLane, res.rank, groups),
					Reason: res.verdict().Reason, Until: res.until.UTC().Format(time.RFC3339),
				})
			}
		}
	}
	sort.Slice(view.Waiting, func(i, j int) bool {
		a, b := view.Waiting[i], view.Waiting[j]
		if a.Role != b.Role {
			return a.Role < b.Role
		}
		if a.Login != b.Login {
			return a.Login < b.Login
		}
		return a.Model < b.Model
	})
	sort.Slice(view.Kept, func(i, j int) bool { return view.Kept[i].Item < view.Kept[j].Item })
	view.Recent = append(view.Recent, r.recent...)
	slices.Reverse(view.Recent)
	return view
}

// handleModelPreferenceGet serves the model preference and what it did.
func (s *Server) handleModelPreferenceGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	cfg, _ := s.rotationConfig()
	jsonResponse(w, s.contributorRotationStore().preferenceActivity(cfg, s.reviewLaneRoles(), time.Now()))
}

// reviewLaneRoles is the set of agent roles whose work lane is the review
// queue. laneReviewRotationAsk records those lanes' workers with no model
// and rank 0 so the review round-robin works while a preference is set, and
// reviews are not affected by the preference, so its view reports the whole
// lane as outside the groups instead of their most preferred one.
func (s *Server) reviewLaneRoles() map[string]bool {
	cfg := s.laneConfig()
	if cfg == nil {
		return nil
	}
	roles := map[string]bool{}
	for role := range cfg.Agents {
		if resolveClankerLane(cfg, role).Kind == clankerLaneReviewQueue {
			roles[normalizeAgentRole(role)] = true
		}
	}
	return roles
}

// modelPreferenceRank is model's place in the hive's model preference.
func (s *Server) modelPreferenceRank(model string) int {
	cfg, _ := s.rotationConfig()
	return config.ModelPreferenceRank(model, cfg.ModelPreference)
}

// logPreferredHandOut records which model got an item while a model preference
// is set, in the log and for GET /api/config/model-preference. rank counts from 0, the most preferred group.
func (s *Server) logPreferredHandOut(role, repo string, number int, login, model string, rank int) {
	s.logger.Info("[contribute] work handed out by model preference",
		"role", role, "repo", repo, "number", number, "login", login, "model", model, "rank", rank)
	cfg, _ := s.rotationConfig()
	s.contributorRotationStore().noteHandOut(modelPreferenceHandOut{
		At: time.Now().UTC().Format(time.RFC3339), Role: role, Repo: repo, Number: number, Login: login,
		Model: model, Group: modelPreferenceGroup(rank, len(cfg.ModelPreference)),
	})
}
