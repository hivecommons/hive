package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// The live state of the train pull request, for Settings
// (hivecommons/hive#27656). A saved switch says what was asked for; whether
// the merge engine acts on it is the engine's to say, and it says so on
// every lane pass (github.Client.TrainLiveAll). Settings prints this beside
// the toggle, so "on" is never said of a setting the engine has not picked
// up.
const (
	trainPullRequestLiveOff      = "off"
	trainPullRequestLiveOn       = "on"
	trainPullRequestLivePending  = "pending"
	trainPullRequestLiveNotLive  = "not-active"
	trainPullRequestLiveStillOn  = "still-on"
	trainPullRequestLiveTextOff  = "off"
	trainPullRequestLiveTextWait = "on, not yet picked up by the merge engine (it applies on the next merge pass)"
	// trainPullRequestNotListedPrefix starts the engine's reason for a base
	// the setting does not cover; such a base is not a refusal worth naming.
	trainPullRequestNotListedPrefix = "not in "
)

// trainPullRequestLiveResponse is the state Settings prints beside the train
// pull request toggle: the saved switch against what the merge engine last
// reported, so "on" is only said of an engine that acts on it.
func trainPullRequestLiveResponse(enabled bool, reports []github.TrainLive) map[string]interface{} {
	var active, refused []string
	for _, r := range reports {
		where := r.Repo + " " + r.Base
		switch {
		case r.Train > 0:
			active = append(active, fmt.Sprintf("%s (testing #%d now)", where, r.Train))
		case r.Reported && r.Served:
			active = append(active, where)
		case r.Reported && enabled && r.NotServedWhy != "" && !strings.HasPrefix(r.NotServedWhy, trainPullRequestNotListedPrefix):
			refused = append(refused, where+": "+r.NotServedWhy)
		}
	}
	state, text := trainPullRequestLiveOff, trainPullRequestLiveTextOff
	switch {
	case enabled && len(active) > 0:
		state, text = trainPullRequestLiveOn, "on, active for "+strings.Join(active, ", ")
	case enabled && len(refused) > 0:
		state, text = trainPullRequestLiveNotLive, "on, not active for "+strings.Join(refused, "; ")
	case enabled:
		state, text = trainPullRequestLivePending, trainPullRequestLiveTextWait
	case len(active) > 0:
		state, text = trainPullRequestLiveStillOn, "off, the merge engine still serves "+strings.Join(active, ", ")+" until its next merge pass"
	}
	return map[string]interface{}{"state": state, "text": text}
}

// trainPullRequestLive reads the engine's reports for the Settings response.
func (s *Server) trainPullRequestLive(enabled bool) map[string]interface{} {
	var reports []github.TrainLive
	if s != nil && s.deps != nil && s.deps.GHClient != nil {
		reports = s.deps.GHClient.TrainLiveAll()
	}
	return trainPullRequestLiveResponse(enabled, reports)
}
