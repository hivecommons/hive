package dashboard

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The write side of the PR author record (hivecommons/hive#28260): what the
// hub logs when a relay's run opens or fixes a PR, and the call a person uses
// to say which model wrote a PR the hive did not launch.

const (
	prAuthorDeclaredAgentDefault = "local"
	prAuthorMaxBodyBytes         = 4 << 10
)

// prAuthorFieldRE is what a declared agent, backend, model or effort may be: a
// single token, so it can never read as another audit field.
var prAuthorFieldRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,127}$`)

// relayRunMeta snapshots the hub's own record of the connection's backend and
// model. Take it while the run is being completed: the connection moves on to
// its next task, and possibly another model, before the detached work runs.
func relayRunMeta(contributor *ContributorConnection) (meta ghpkg.InvocationMeta, username string) {
	contributor.mu.Lock()
	defer contributor.mu.Unlock()
	meta = ghpkg.InvocationMeta{
		Agent:         contributor.role,
		Backend:       contributor.cliBackend,
		Model:         ghpkg.RequestedModel(contributor.cliBackend, contributor.model),
		Effort:        contributor.reasoningEffort,
		FusionTier:    contributor.fusionTier,
		AdvisorModel:  contributor.advisorModel,
		AdvisorEffort: contributor.advisorEffort,
	}
	if contributor.capabilities != nil && contributor.capabilities.AgentCLIVersion != "" {
		meta.Tool = contributor.cliBackend
		meta.ToolVersion = contributor.capabilities.AgentCLIVersion
	}
	if contributor.profile != nil {
		username = contributor.profile.GitHubUsername
	}
	return meta, username
}

// recordRelayPRAuthor logs which backend and model wrote a verified relay PR
// and reports whether this run can have opened it. A relay under a person's
// login also reports PRs that person's own sessions opened; those must not be
// credited to the relay's model, in the log or in the PR's footer.
func (h *ContributeWSHub) recordRelayPRAuthor(prURL string, openedAt, runStart time.Time, meta ghpkg.InvocationMeta, username string) bool {
	opened := ghpkg.PROpenedByRun(openedAt, runStart)
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return opened
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil {
		return opened
	}
	h.server.deps.GHClient.RecordPRAuthor(ref.FullName(), ref.Number, meta, ghpkg.PRAuthorSourceRelay, opened, "login", username)
	return opened
}

// auditFixPushed logs one pr_fix_pushed entry per PR a fix run pushed to.
func (h *ContributeWSHub) auditFixPushed(rec TaskRunRecord) {
	if rec.FixPush != fixPushPushed || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return
	}
	meta := ghpkg.InvocationMeta{Agent: rec.Role, Backend: rec.Backend, Model: ghpkg.RequestedModel(rec.Backend, rec.Model), Effort: rec.Effort}
	for _, pr := range rec.FixPRs {
		repo, number := fixPRRefRepo(pr), fixPRRefNumber(pr)
		if repo == "" || number <= 0 {
			continue
		}
		h.server.deps.GHClient.RecordPRFixPushed(repo, number, meta, "login", rec.Username, "task", rec.TaskID)
	}
}

type prAuthorRequest struct {
	Agent   string `json:"agent"`
	Backend string `json:"backend"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
}

func (s *Server) registerPRAuthorRoutes() {
	s.mux.HandleFunc("POST /api/evidence/pr-author/{owner}/{repo}/{number}", s.handlePRAuthorRecord)
}

// handlePRAuthorRecord records which backend and model wrote a PR opened by a
// session the hive did not launch. Only the PR's own GitHub author, or an
// owner of the hive, may say so.
func (s *Server) handlePRAuthorRecord(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.PathValue("owner")) + "/" + strings.TrimSpace(r.PathValue("repo"))
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number <= 0 {
		jsonError(w, "number must be a positive integer", http.StatusBadRequest)
		return
	}
	caller, owner := s.claimCaller(r)
	if caller == "" {
		jsonError(w, "Sign in with GitHub (or use an owner token) to record a pull request's model.", http.StatusUnauthorized)
		return
	}
	var body prAuthorRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, prAuthorMaxBodyBytes)).Decode(&body); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if body.Agent == "" {
		body.Agent = prAuthorDeclaredAgentDefault
	}
	for _, f := range []struct {
		name, value string
		required    bool
	}{{"agent", body.Agent, true}, {"backend", body.Backend, true}, {"model", body.Model, true}, {"effort", body.Effort, false}} {
		if (f.value != "" || f.required) && !prAuthorFieldRE.MatchString(f.value) {
			jsonError(w, f.name+" must be one word such as claude or claude-opus-5", http.StatusBadRequest)
			return
		}
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "no GitHub client configured", http.StatusServiceUnavailable)
		return
	}
	url := "https://github.com/" + repo + "/pull/" + strconv.Itoa(number)
	pr := s.deps.GHClient.VerifyReportedPR(r.Context(), repo, url, caller)
	switch {
	case pr.Err != nil:
		jsonError(w, "the pull request could not be read from GitHub", http.StatusBadGateway)
		return
	case !pr.Verified && (!pr.AuthorMismatch || !owner):
		jsonError(w, "only the pull request's author or an owner of this hive can record its model", http.StatusForbidden)
		return
	}
	meta := ghpkg.InvocationMeta{Agent: body.Agent, Backend: body.Backend, Model: body.Model, Effort: body.Effort}
	s.deps.GHClient.RecordPRAuthor(repo, number, meta, ghpkg.PRAuthorSourceDeclared, true, "login", caller)
	jsonResponse(w, map[string]any{"repo": repo, "number": number, "agent": body.Agent, "backend": body.Backend, "model": body.Model, "effort": body.Effort, "recorded_by": caller})
}
