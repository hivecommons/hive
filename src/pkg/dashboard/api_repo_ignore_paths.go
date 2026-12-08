package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// repoIgnorePathsRequestMaxBytes bounds POST /api/repos/ignore-paths. A
// GitOps monorepo ignore list is tens of lines, not a payload.
const repoIgnorePathsRequestMaxBytes = 32 << 10

// repoIgnorePathsRequest is the body of POST /api/repos/ignore-paths: the
// repo and its complete new list. The list is replaced, not merged, so
// removing the last line clears the feature for that repo.
type repoIgnorePathsRequest struct {
	Repo  string   `json:"repo"`
	Paths []string `json:"paths"`
}

// handleRepoIgnorePaths replaces one repo's out-of-scope path list
// (project.repo_policies[].ignore_paths, hivecommons/hive#21574).
//
// The list only NARROWS what lanes work on, so the pause tier - owner or
// repo write - may edit it. It cannot narrow review: a mixed PR's full
// changed-file list stays visible to the reviewer, with ignored files
// marked (#22244), so an edit here never hides a file from security review.
// Validation happens in the setter under the config lock: an overbroad
// pattern ("**"), a negation, or anything that would match ".github/**" or
// root metadata is refused and nothing is written.
func (s *Server) handleRepoIgnorePaths(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body repoIgnorePathsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, repoIgnorePathsRequestMaxBytes)).Decode(&body); err != nil {
		jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	body.Repo = strings.TrimSpace(body.Repo)
	if body.Repo == "" {
		jsonError(w, "repo is required", http.StatusBadRequest)
		return
	}
	if !s.requireRepoPausePermission(w, r, body.Repo) {
		return
	}
	if !s.watchesRepo(body.Repo) {
		jsonError(w, "repo "+body.Repo+" is not in project.repos - nothing would be updated", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	changed, err := cfg.SetRepoIgnorePathsForRepoAndSave(body.Repo, body.Paths)
	if err != nil {
		// A validation error is the operator's to fix and is shown as-is.
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if changed {
		s.auditFromRequest(r, "repo_ignore_paths",
			auditDetail("repo", body.Repo, "patterns", strings.Join(cfg.RepoIgnorePaths(body.Repo), ", ")), "")
	}
	floor := s.refreshAndPersistSeq()
	repo := body.Repo
	if normalized, ok := config.NormalizeRepoForOrg(cfg.Project.Org, body.Repo); ok {
		repo = normalized
	}
	jsonResponse(w, map[string]any{
		"ok":           true,
		"repo":         repo,
		"patterns":     cfg.RepoIgnorePaths(body.Repo),
		"filePatterns": nonNilPatterns(cfg.RepoIgnoreFilePaths(body.Repo)),
		"changed":      changed,
		"persisted":    err == nil,
		"minStatusSeq": floor,
	})
}

// repoIgnorePathsPayload is one repo's entry on GET /api/config/governor
// (Settings → Repos). patterns is the editable operator list; filePatterns
// is what the repo's committed .hiveignore adds (#22189), shown read-only
// because it is changed by a commit to the repo, not here. Both are always
// arrays, never null, so the editor's empty state is the absence of lines
// rather than an absent field.
func repoIgnorePathsPayload(cfg *config.Config, repo string) map[string]any {
	return map[string]any{
		"patterns":     nonNilPatterns(cfg.RepoIgnorePaths(repo)),
		"filePatterns": nonNilPatterns(cfg.RepoIgnoreFilePaths(repo)),
	}
}

func nonNilPatterns(patterns []string) []string {
	if patterns == nil {
		return []string{}
	}
	return patterns
}
