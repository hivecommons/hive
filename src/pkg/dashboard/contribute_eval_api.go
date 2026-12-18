package dashboard

// contribute_eval_api.go — the operator endpoint for the eval queue
// (hivecommons/hive#22339; the queue itself is contribute_eval.go).
//
//	POST /api/contribute/eval/tasks  queue issues as eval tasks
//	GET  /api/contribute/eval/tasks  list the queue
//
// Both are owner/read-write only, enforced IN-HANDLER with
// requireContributorWrite: the /api/contribute prefix is public at the auth
// layer (isPublicPath), so the gate cannot be left to the middleware. Queuing
// an entry writes nothing to GitHub; when the operator gives no base_sha the
// handler resolves one with read-only calls.

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// evalTaskRequest is one item of a POST body. Issue is "owner/repo#N".
type evalTaskRequest struct {
	Issue                string `json:"issue"`
	BaseSHA              string `json:"base_sha,omitempty"`
	WantedConfigurations int    `json:"wanted_configurations,omitempty"`
}

type evalTasksRequest struct {
	Tasks []evalTaskRequest `json:"tasks"`
}

var evalBaseSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// parseEvalIssueRef splits "owner/repo#N".
func parseEvalIssueRef(ref string) (string, int, bool) {
	repo, num, ok := strings.Cut(strings.TrimSpace(ref), "#")
	if !ok {
		return "", 0, false
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return repo, n, true
}

// evalServedRepo returns the canonical name of repo when this hive serves it.
func (h *ContributeWSHub) evalServedRepo(repo string) (string, bool) {
	if h == nil || h.server == nil {
		return "", false
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return "", false
	}
	for _, r := range status.Repos {
		if strings.EqualFold(r.Full, repo) {
			return r.Full, true
		}
	}
	return "", false
}

// evalResolver returns the base-commit resolver: the test hook when set,
// otherwise the read-only GitHub one.
func (s *Server) evalResolver() evalBaseResolver {
	if s.contributeHub != nil && s.contributeHub.evalBaseResolver != nil {
		return s.contributeHub.evalBaseResolver
	}
	if s.deps != nil && s.deps.GHClient != nil {
		return githubEvalBaseResolver{client: s.deps.GHClient.GoGitHub()}
	}
	return githubEvalBaseResolver{}
}

func (s *Server) handleContributeEvalTasks(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	hub := s.contributeHub
	if hub == nil {
		jsonError(w, "contribute hub unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		jsonResponse(w, map[string]any{"entries": hub.evalQueueStore().List()})
		return
	}

	var body evalTasksRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if len(body.Tasks) == 0 {
		jsonError(w, "tasks is empty: give at least one {\"issue\":\"owner/repo#N\"}", http.StatusBadRequest)
		return
	}
	if len(body.Tasks) > evalMaxQueueRequest {
		jsonError(w, "too many tasks in one request (max "+strconv.Itoa(evalMaxQueueRequest)+")", http.StatusBadRequest)
		return
	}

	// Validate everything before any lookup, so a bad item costs no API calls.
	entries := make([]EvalQueueEntry, 0, len(body.Tasks))
	for _, t := range body.Tasks {
		repo, number, ok := parseEvalIssueRef(t.Issue)
		if !ok {
			jsonError(w, "issue "+strconv.Quote(t.Issue)+" is not owner/repo#N", http.StatusBadRequest)
			return
		}
		canonical, served := hub.evalServedRepo(repo)
		if !served {
			jsonError(w, "repository "+repo+" is not served by this hive", http.StatusBadRequest)
			return
		}
		sha := strings.ToLower(strings.TrimSpace(t.BaseSHA))
		if sha != "" && !evalBaseSHAPattern.MatchString(sha) {
			jsonError(w, "base_sha for "+t.Issue+" is not a commit SHA", http.StatusBadRequest)
			return
		}
		if t.WantedConfigurations < 0 || t.WantedConfigurations > evalMaxWantedConfigurations {
			jsonError(w, "wanted_configurations must be between 1 and "+strconv.Itoa(evalMaxWantedConfigurations), http.StatusBadRequest)
			return
		}
		entries = append(entries, EvalQueueEntry{Repo: canonical, Number: number, BaseSHA: sha, WantedConfigurations: t.WantedConfigurations})
	}

	resolver := s.evalResolver()
	for i := range entries {
		if entries[i].BaseSHA != "" {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		sha, err := resolver.ResolveEvalBase(ctx, entries[i].Repo, entries[i].Number)
		cancel()
		if err != nil {
			jsonError(w, "could not resolve base_sha for "+entries[i].Repo+"#"+strconv.Itoa(entries[i].Number)+": "+err.Error(), http.StatusBadGateway)
			return
		}
		entries[i].BaseSHA = strings.ToLower(sha)
	}

	added, err := hub.evalQueueStore().Enqueue(entries, requestUser(r), time.Now())
	if err != nil {
		jsonError(w, "queued but could not persist the eval queue: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if added == nil {
		added = []EvalQueueEntry{}
	}
	s.auditFromRequest(r, "contribute_eval_queue", auditDetail("requested", strconv.Itoa(len(entries)), "added", strconv.Itoa(len(added))), "")
	jsonResponse(w, map[string]any{"added": added, "skipped_duplicates": len(entries) - len(added)})
}
