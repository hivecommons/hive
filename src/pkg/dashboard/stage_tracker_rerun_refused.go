package dashboard

import (
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// A head that needs only a re-run the hive may not start
// (hivecommons/hive#27866).
//
// Without Actions write GitHub answers the hive's re-run with 403.
// hivecommons/hive#27825 failed on one test its change does not touch, and was
// handed to five workers in a row, none of which could make it green; then the
// row asked for a decision on the code. No worker's turn helps such a head, so
// none is given, and the row says the one thing a person can do.

// rerunRefusedStep is that one thing, as the row says it after "Waiting for you".
const rerunRefusedStep = "CI needs a re-run the hive is not allowed to start"

// withheldReasonRerunRefused is why no worker is offered such a head.
const withheldReasonRerunRefused = "ci_rerun_refused"

// rerunRefusedOnHead reports a pull request whose current head is red, owes
// nothing else, and needs a re-run GitHub refused the hive.
func (s *Server) rerunRefusedOnHead(it StageTrackerItem) bool {
	if it.Kind != "pr" || !stageTrackerRedOnHead(it) {
		return false
	}
	if d := stageTrackerReworkDefects(it); d.Conflicting || d.ChangesRequested {
		return false
	}
	if !it.reasonOnOtherHead && it.Reason == prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI {
		return true
	}
	return ghpkg.CIRerunRefusedAt(s.canonicalLaneRepo(it.Repo), it.Number, it.Head)
}
