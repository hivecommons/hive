package dashboard

import "github.com/hivecommons/hive/pkg/github"

// Keys of the two /api/health blocks that say why the hive's GitHub output is
// slow, when it is (hivecommons/hive#26208).
const (
	// healthKeyGitHubPacing is the request pacer's state: mode, the limit
	// that engaged a caution window, when it ends, the queue depth.
	healthKeyGitHubPacing = "github_pacing"
	// healthKeyMutationLedger is the mutation claim ledger's load: entries,
	// callers waiting, the last and the longest call. Every external write
	// goes through it.
	healthKeyMutationLedger = "mutation_ledger"
)

// SetMutationLedgerStats wires the mutation claim ledger's load into
// /api/health. Nil, or a func that returns nil, omits the block.
func (s *Server) SetMutationLedgerStats(stats func() any) {
	if s == nil {
		return
	}
	s.mutationLedgerStats = stats
}

// addGitHubWriteHealth adds the pacer and ledger blocks to a health body.
// Both are counts and durations only: /api/health is a public path.
func (s *Server) addGitHubWriteHealth(body map[string]any) {
	body[healthKeyGitHubPacing] = github.PacingHealthSnapshot()
	if s == nil || s.mutationLedgerStats == nil {
		return
	}
	if stats := s.mutationLedgerStats(); stats != nil {
		body[healthKeyMutationLedger] = stats
	}
}
