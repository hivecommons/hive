package dashboard

import "github.com/hivecommons/hive/pkg/github"

// logCommitBehindFailure logs a failed commits-behind-stable-tip compare and
// returns the "unknown" answer. A sha GitHub does not know (e.g. a locally
// built commit) is an expected outcome for a cosmetic badge, not a fault, so
// it is logged at debug level only (#29593).
func (s *Server) logCommitBehindFailure(base, head string, err error) (int, bool) {
	if github.IsNotFound(err) {
		s.logger.Debug("compare commits behind stable tip: commit not found on GitHub; not retrying for a while", "base", base, "head", head, "retry_after", commitBehindRetryAfter.String(), "error", err)
		return 0, false
	}
	s.logger.Warn("failed to compare commits behind stable tip; not retrying for a while", "base", base, "head", head, "retry_after", commitBehindRetryAfter.String(), "error", err)
	return 0, false
}
