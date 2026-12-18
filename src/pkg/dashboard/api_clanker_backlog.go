package dashboard

import (
	"errors"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

var errNoGitHubClient = errors.New("github client unavailable")

// Owner-only backlog close endpoints for the clanker-requested policy
// (hivecommons/hive#23935). The preview lists the PRs the backlog would close
// and their fingerprint; the confirm is refused when the list changed since it
// was shown, so nothing is closed that the operator did not see.

func (s *Server) clankerBacklogItems(r *http.Request, repo string) ([]github.ClankerBacklogItem, string, error) {
	if s.deps == nil || s.deps.GHClient == nil {
		return nil, "", errNoGitHubClient
	}
	items, err := s.deps.GHClient.ListClankerBacklog(r.Context(), repo)
	if err != nil {
		return nil, "", err
	}
	return items, github.ClankerBacklogFingerprint(items), nil
}

// handleClankerBacklogPreview returns the eligible PRs and their fingerprint.
func (s *Server) handleClankerBacklogPreview(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		Repo string `json:"repo"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	repo := strings.TrimSpace(body.Repo)
	if repo == "" {
		jsonError(w, "repo is required", http.StatusBadRequest)
		return
	}
	items, fingerprint, err := s.clankerBacklogItems(r, repo)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	jsonResponse(w, map[string]any{"prs": items, "fingerprint": fingerprint})
}

// handleClankerBacklogConfirm queues the confirmed list. A stale fingerprint
// returns 409 with the new list, and nothing is closed.
func (s *Server) handleClankerBacklogConfirm(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		Repo        string `json:"repo"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	repo := strings.TrimSpace(body.Repo)
	if repo == "" || strings.TrimSpace(body.Fingerprint) == "" {
		jsonError(w, "repo and fingerprint are required", http.StatusBadRequest)
		return
	}
	items, fingerprint, err := s.clankerBacklogItems(r, repo)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if fingerprint != strings.TrimSpace(body.Fingerprint) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		jsonResponse(w, map[string]any{"error": "the backlog list changed; review the new list before confirming", "prs": items, "fingerprint": fingerprint})
		return
	}
	numbers := make([]int, 0, len(items))
	for _, it := range items {
		numbers = append(numbers, it.Number)
	}
	actor := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	s.deps.GHClient.QueueClankerBacklog(repo, numbers, actor)
	jsonResponse(w, map[string]any{"queued": len(numbers), "fingerprint": fingerprint})
}
