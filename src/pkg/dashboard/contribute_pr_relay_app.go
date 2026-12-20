package dashboard

import (
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// acceptRelayAppTokenPR is a stub for the test-only commit (#25717).
func (h *ContributeWSHub) acceptRelayAppTokenPR(task *WSTaskAssign, pr ghpkg.PRVerification, prURL string, assignedAt time.Time) ghpkg.PRVerification {
	return pr
}
