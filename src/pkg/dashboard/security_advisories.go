package dashboard

import (
	"context"
	"net/http"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// handleSecurityAdvisories serves GET /api/security-advisories: the number of
// repository security advisories per state for every managed repo
// (hivecommons/hive#24076). Counts only, never advisory fields, so the menu
// item that shows it needs no role gate: the details stay on GitHub.
//
// The read is detached from the request so a closed tab does not cut a
// refresh short; the client bounds it and caches it for a quarter hour.
func (s *Server) handleSecurityAdvisories(w http.ResponseWriter, r *http.Request) {
	var client *ghpkg.Client
	if s.deps != nil {
		client = s.deps.GHClient
	}
	jsonResponse(w, client.SecurityAdvisoryCounts(context.WithoutCancel(r.Context()), time.Now()))
}
