package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/crux"
)

// Session publish request (hivecommons/hive#21786, part of #21776). POST
// /api/sessions/{id}/publish-request files the RFC and child issues a
// session handed over as <cwd>/.hive/outbound/publish-NAME.json
// (agent.UserSessionRuntime.ReadPublishRequest). It is a trigger, not a poll:
// the person clicks Publish in the dashboard and separately confirms any
// Workflows-tier changes (#27675).
//
// It enforces the same boundary as handleSessionPublish, in the same order,
// and files through the same publishSessionIssues path: the feature gate,
// CSRF, a signed-in user, a write role, the session's creator, the repository
// from the session record, authorizeSessionPublish, validateSessionPublish,
// the repository pause and one publish at a time, audited as session_publish.
// The file is data only (strict decoding refuses a repo, branch or requester
// field), so the repository and the requester always come from the record and
// the request. The hive reads the file as the session's uid and no credential
// is involved on the session side.
//
// Like /api/sessions/{id}/publish with "push": true (#21732), the route also
// pushes the session's own hive-session/<id> branch before it files anything
// (#21787): the branch comes from the session id through sessionBranch, never
// from the file or the body, and authorizeSessionPublish checks it. A failed
// push files no issue.

// sessionPublishRequestReader is the optional runtime interface that reads a
// session's handed-over publish request. It is separate from SessionRuntime so
// the existing fakes do not change; *agent.UserSessionRuntime satisfies it.
type sessionPublishRequestReader interface {
	ReadPublishRequest(id, workspace, name string) (*crux.UserSessionPublishRequest, error)
}

// sessionPublishRequestLister is the optional runtime interface that lists a
// session's handed-over publish requests, so the dashboard can offer the
// names the session actually wrote instead of asking for a free-text name
// (#23442). *agent.UserSessionRuntime satisfies it.
type sessionPublishRequestLister interface {
	ListPublishRequests(id, workspace string) ([]string, error)
}

// sessionPublishRequestBody is the body of POST
// /api/sessions/{id}/publish-request. Only the HTTP caller can confirm
// workflow changes, never the handed-over file.
type sessionPublishRequestBody struct {
	Name             string                                `json:"name"`
	ConfirmWorkflows *crux.UserSessionWorkflowConfirmation `json:"confirm_workflows,omitempty"`
	// Kind (optional) overrides the kind in the handed-over file, so the
	// person can change a session's output in the Publish spec… dialog
	// (hivecommons/hive#23580). Empty keeps the file's kind.
	Kind string `json:"kind"`
	// Attempt (optional) is a client-generated id for this click
	// (hivecommons/hive#23691). The hive records the attempt's outcome under
	// it, so a client whose response was lost reads it from
	// GET .../publish-attempts/{attempt} instead of publishing again; a
	// reused id is refused.
	Attempt string `json:"attempt"`
	// ImmediateIssues is the count the dashboard showed before publishing.
	ImmediateIssues *int `json:"immediate_issues"`
}

// sessionPublishTarget enforces the shared boundary for listing, publishing or
// sending hand-off guidance for a session's publish requests: sessions enabled,
// dashboard.sessions.publish enabled, optional JSON/CSRF check, a signed-in
// user with a write role, a visible session owned by the caller, and a
// workspace repository.
func (s *Server) sessionPublishTarget(w http.ResponseWriter, r *http.Request, verb, creatorErr string, requireJSON bool) (SessionRuntime, *sessionStore, sessionRecord, sessionActor, string, bool) {
	rt, st, ok := s.sessionsGate(w)
	if !ok {
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	// The feature gate comes first: with it off nothing is read or queued.
	if !s.sessionPublishEnabled() {
		jsonError(w, "publishing from a session is turned off on this hive (dashboard.sessions.publish)", http.StatusForbidden)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	if requireJSON && !githubTokenRequestAllowed(w, r) {
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if auditPseudoUsers[user] {
		jsonError(w, verb+" needs a signed-in user", http.StatusUnauthorized)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	actor := s.sessionActorOf(r)
	if !actor.write {
		jsonError(w, verb+" requires owner or read-write role", http.StatusForbidden)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	rec, found := st.get(r.PathValue("id"))
	if !found || !canViewSession(actor, rec) {
		jsonError(w, "session not found", http.StatusNotFound)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	if rec.Creator == "" || rec.Creator != user {
		jsonError(w, creatorErr, http.StatusForbidden)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	if strings.TrimSpace(rec.WorkspaceRepo) == "" {
		jsonError(w, "this session has no workspace repository to publish to", http.StatusConflict)
		return nil, nil, sessionRecord{}, sessionActor{}, "", false
	}
	return rt, st, rec, actor, user, true
}

// handleSessionPublishRequests is
// GET /api/sessions/{id}/publish-requests: the names of the requests the
// session has handed over, read as the session's uid. It enforces the same
// boundary as the publish route for reading the hand-over (feature gate,
// signed-in user, write role, the session's creator, a workspace
// repository) but files and pushes nothing, so it does not run
// authorizeSessionPublish; the POST route re-enforces everything when it
// acts. An empty list is a 200, not an error: the dashboard says plainly
// that the session has handed nothing over yet (#23442).
func (s *Server) handleSessionPublishRequests(w http.ResponseWriter, r *http.Request) {
	rt, _, rec, _, _, ok := s.sessionPublishTarget(w, r, "listing a session's publish requests", "only the session's creator may list its publish requests", false)
	if !ok {
		return
	}
	lister, ok := rt.(sessionPublishRequestLister)
	if !ok {
		jsonError(w, "this hive cannot list a session's publish requests", http.StatusNotImplemented)
		return
	}
	names, err := lister.ListPublishRequests(rec.ID, rec.Workspace)
	if err != nil {
		if errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
			jsonError(w, err.Error(), http.StatusConflict)
			return
		}
		jsonError(w, redactTokens(err.Error()), http.StatusBadRequest)
		return
	}
	if names == nil {
		names = []string{}
	}
	// titles maps each readable name to its rfc.title so the dialog can show
	// what will be filed (#23881). A file that cannot be read or has no
	// title is left out and the dashboard falls back to the bare name.
	titles := map[string]string{}
	type preview struct {
		Children int `json:"children"`
		Tasks    int `json:"tasks"`
	}
	previews := map[string]preview{}
	if reader, ok := rt.(sessionPublishRequestReader); ok {
		for _, n := range names {
			if req, err := reader.ReadPublishRequest(rec.ID, rec.Workspace, n); err == nil && req != nil {
				previews[n] = preview{Children: len(req.Children), Tasks: len(req.Plan)}
				if t := collapseSessionPublishTitle(req.RFC.Title); t != "" {
					titles[n] = t
				}
			}
		}
	}
	jsonStatusResponse(w, http.StatusOK, map[string]any{"ok": true, "requests": names, "titles": titles, "previews": previews})
}

// handleSessionPublishGuidance is POST /api/sessions/{id}/publish-guidance:
// queues sessionGuidancePublishOn for a running session through the ordinary
// queued-Send path (delivered when idle, audited as session_input, cancellable
// in the queue), so sessions created before publishing was enabled can receive
// the hand-over file format without retyping it (#23544).
func (s *Server) handleSessionPublishGuidance(w http.ResponseWriter, r *http.Request) {
	rt, st, rec, actor, _, ok := s.sessionPublishTarget(w, r, "sending hand-off instructions", "only the session's creator may send hand-off instructions to it", true)
	if !ok {
		return
	}
	if rec.Status != sessionStatusRunning {
		jsonError(w, "session is not running", http.StatusConflict)
		return
	}
	s.sessionsMu.Lock()
	cur, found := st.get(rec.ID)
	if !found || !canViewSession(actor, cur) {
		s.sessionsMu.Unlock()
		jsonError(w, "session not found", http.StatusNotFound)
		return
	}
	if cur.Status != sessionStatusRunning {
		s.sessionsMu.Unlock()
		jsonError(w, "session is not running", http.StatusConflict)
		return
	}
	if st.closing[rec.ID] {
		s.sessionsMu.Unlock()
		jsonError(w, "the session is already closing; try again", http.StatusConflict)
		return
	}
	text := strings.TrimSpace(sessionGuidancePublishOn)
	item, pos, ok := s.enqueueSessionInput(rec.ID, sessionQueueItem{User: actor.user, Text: text, Submit: true, StartupReady: true})
	s.sessionsMu.Unlock()
	if !ok {
		jsonError(w, fmt.Sprintf("this session already has %d queued sends; wait for some to be delivered", sessionQueueMaxItems), http.StatusTooManyRequests)
		return
	}
	s.ensureSessionQueueWorker(rt, st, rec.ID)
	jsonStatusResponse(w, http.StatusAccepted, map[string]any{
		"ok":     true,
		"queued": map[string]any{"id": item.ID, "position": pos},
		"queue":  s.sessionQueueSnapshot(rec.ID, actor.user),
	})
}

// handleSessionPublishRequest is POST /api/sessions/{id}/publish-request.
func (s *Server) handleSessionPublishRequest(w http.ResponseWriter, r *http.Request) {
	rt, st, rec, actor, user, ok := s.sessionPublishTarget(w, r, "publishing from a session", "only the session's creator may publish from it", true)
	if !ok {
		return
	}
	// The repository comes from the server-side record, never the request or
	// the file.
	repo := strings.TrimSpace(rec.WorkspaceRepo)
	var body sessionPublishRequestBody
	if !readSessionPublishJSON(w, r, &body) {
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		jsonError(w, "name is required", http.StatusBadRequest)
		return
	}
	attempt := strings.TrimSpace(body.Attempt)
	if attempt != "" && !validSessionPublishAttemptID(attempt) {
		jsonError(w, "invalid publish attempt id", http.StatusBadRequest)
		return
	}
	if err := authorizeSessionPublish(s.deps.Config, &rec, actor, sessionPublishRequest{Repo: repo, Branch: sessionBranch(rec.ID)}); err != nil {
		s.auditSession(user, auditSessionPublish, auditDetail("session", rec.ID, "repo", repo, "outcome", sessionPublishOutcomeRefused))
		jsonError(w, err.Error(), http.StatusForbidden)
		return
	}
	reader, ok := rt.(sessionPublishRequestReader)
	if !ok {
		jsonError(w, "this hive cannot read a session's publish request", http.StatusNotImplemented)
		return
	}
	req, err := reader.ReadPublishRequest(rec.ID, rec.Workspace, name)
	if err != nil {
		if errors.Is(err, crux.ErrUserSessionOutboundSymlink) {
			s.auditSession(user, auditSessionPublish, auditDetail("session", rec.ID, "repo", repo, "outcome", sessionPublishOutcomeRefused))
			jsonError(w, err.Error(), http.StatusConflict)
			return
		}
		jsonError(w, redactTokens(err.Error()), http.StatusBadRequest)
		return
	}
	kind := req.Kind
	if strings.TrimSpace(body.Kind) != "" {
		kind = body.Kind
	}
	pub := sessionPublishBody{
		Kind:   kind,
		RFC:    sessionPublishIssue(req.RFC),
		Plan:   req.Plan,
		Labels: req.Labels,
	}
	for _, c := range req.Children {
		pub.Children = append(pub.Children, sessionPublishIssue(c))
	}
	plan, err := validateSessionPublish(pub, s.sessionPublishLabelRefusal)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	immediate := 1 + len(plan.Children)
	if plan.Kind == crux.UserSessionPublishKindFeature && len(plan.Tasks) > 1 {
		immediate += len(plan.Tasks)
	}
	if body.ImmediateIssues != nil && *body.ImmediateIssues != immediate {
		jsonError(w, "the issue count changed; open Publish spec again to review it", http.StatusConflict)
		return
	}
	if detail, paused := s.repoWritesPaused(repo); paused {
		jsonError(w, "publishing refused: repo paused: "+detail, http.StatusConflict)
		return
	}
	gh := s.sessionPublishClientOrNil()
	if gh == nil {
		jsonError(w, "this hive has no GitHub client to publish with", http.StatusServiceUnavailable)
		return
	}
	pusher, ok := rt.(sessionBranchPusher)
	if !ok {
		jsonError(w, "this hive cannot push a session's branch", http.StatusServiceUnavailable)
		return
	}
	if !s.beginSessionPublish(rec.ID) {
		jsonError(w, "a publish from this session is already running", http.StatusConflict)
		return
	}
	defer s.endSessionPublish(rec.ID)
	if attempt != "" && !s.startSessionPublishAttempt(rec.ID, attempt) {
		jsonError(w, "this publish attempt already ran; read its outcome from publish-attempts", http.StatusConflict)
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), sessionPublishPushTimeout)
	defer cancel()
	res := sessionPublishResult{Repo: repo, Children: []sessionPublishedIssue{}}
	branch := sessionBranch(rec.ID)
	commit, tier, err := pusher.PushSessionBranch(ctx, rec.ID, repo, func() bool { return sessionMayPushWorkflows(actor, rec, st.clones) }, body.ConfirmWorkflows)
	if err != nil {
		err = fmt.Errorf("pushing %s: %w", branch, err)
	} else {
		res.Push = &sessionPushedBranch{Branch: branch, Commit: commit, Tier: tier}
		pushed := res.Push
		res, err = s.publishSessionIssues(ctx, gh, repo, sessionPublishLinkRef(rec.ID, pushed), rec.ID, s.dashboardActorFromRequest(r), plan)
		res.Push = pushed
	}
	s.auditSessionPublishResult(user, rec.ID, res, err)
	if attempt != "" {
		s.finishSessionPublishAttempt(rec.ID, attempt, res, err)
	}
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("sessions: publish request failed", "id", rec.ID, "repo", repo, "error", err)
		}
		writeSessionPublishError(w, res, err)
		return
	}
	jsonStatusResponse(w, http.StatusCreated, map[string]any{"ok": true, "publish": res})
}
