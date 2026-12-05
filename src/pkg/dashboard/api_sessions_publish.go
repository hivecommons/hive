package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Session publish (hivecommons/hive#21727, part 1 of #21597). POST
// /api/sessions/{id}/publish files an Inception (spek) session's RFC issue
// and its child issues on GitHub for the person who owns the session. The
// hive performs every write with its OWN GitHub credential, here in the
// dashboard process: the session only hands over text, and no token of any
// kind ever enters the session's environment, HOME or workspace. That keeps
// the invariant of crux/agent/usersession_workspace.go ("no session ever
// holds a hive credential") intact; a short-lived credential inside the
// session was the rejected alternative.
//
// The boundary, checked in this order, every refusal before any GitHub call:
//   - the feature: dashboard.sessions.publish, off unless hive.yaml or
//     HIVE_SESSIONS_PUBLISH turns it on;
//   - CSRF: a cross-site request is refused and the body must be declared
//     application/json (githubTokenRequestAllowed);
//   - identity: a request without a real signed-in user (no X-Hive-User, or
//     a pseudo-user such as "local") is refused, fail closed;
//   - role and ownership: a write role, and the caller must be the session's
//     creator. Owning the hive is not owning the session, and sharing a
//     session never makes it someone else's to publish from;
//   - repository: always the session record's workspace_repo, which the hive
//     set from its own config when the session was created. A request that
//     names any other repository is refused; the request never chooses it;
//   - authorizeSessionPublish, the check every publish path must pass, which
//     also refuses a session whose repository is no longer the configured one;
//   - size: the body is capped (sessionPublishMaxRequestBytes), and so are
//     the child count, each title and each body;
//   - an operator pause of the repository, and one publish per session at a
//     time.
//
// Each issue the hive files carries a hive:dashboard-actor kind=publish note
// naming the person who asked (dashboard_actor_note.go), so GitHub shows the
// App as the author with a visible requested-by trail; an issue the exact-
// title dedupe reused gets the same note as an edited-in-place comment.
// Every publish that passes the ownership check is audited as
// session_publish with its outcome.
const (
	// sessionPublishMaxChildren bounds the child issues of one publish.
	sessionPublishMaxChildren = 20
	// sessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and CreateIssue prefixes the filer tag (`[dashboard] `).
	sessionPublishMaxTitleRunes = 200
	// sessionPublishMaxBodyBytes bounds one issue body before the hive adds
	// the requested-by note (GitHub allows 65536 characters).
	sessionPublishMaxBodyBytes = 48 << 10
	// sessionPublishMaxRequestBytes bounds the whole request body.
	sessionPublishMaxRequestBytes = 1 << 20
	// sessionPublishTimeout bounds every GitHub write of one publish. The
	// writes are not tied to the request, so a closed tab does not stop a
	// publish half way through.
	sessionPublishTimeout = 2 * time.Minute

	auditSessionPublish = "session_publish"

	sessionPublishOutcomePublished = "published"
	sessionPublishOutcomePartial   = "partial"
	sessionPublishOutcomeFailed    = "failed"
	sessionPublishOutcomeRefused   = "refused"
)

// sessionPublishClient is the GitHub writer of the publish action, satisfied
// by *github.Client (the hive's own credential). Tests substitute a fake.
type sessionPublishClient interface {
	CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error)
	AddSubIssue(ctx context.Context, repo string, parentNumber int, subIssueID int64) error
	EditOperatorMarkerComment(ctx context.Context, repo string, number int, marker string, render func(previous string) string) (github.IssueMarkerCommentResult, error)
}

// sessionPublishIssue is one issue of the request: a title and a markdown
// body.
type sessionPublishIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// sessionPublishBody is the body of POST /api/sessions/{id}/publish.
// Repo is optional and only ever checked: when set it must be the session's
// own workspace repository.
type sessionPublishBody struct {
	Repo     string                `json:"repo"`
	RFC      sessionPublishIssue   `json:"rfc"`
	Children []sessionPublishIssue `json:"children"`
}

// sessionPublishedIssue is one issue the publish filed (or reused).
type sessionPublishedIssue struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	// Existed is true when an open issue with the same title was reused
	// instead of filing a duplicate.
	Existed bool `json:"existed"`
	// Linked (children only) is true when the issue was linked as a GitHub
	// sub-issue of the RFC; LinkError says why it was not.
	Linked    bool   `json:"linked,omitempty"`
	LinkError string `json:"link_error,omitempty"`
	// id is the issue's database id, which the sub-issues API takes.
	id int64
}

// sessionPublishResult is what one publish filed.
type sessionPublishResult struct {
	Repo     string                  `json:"repo"`
	RFC      *sessionPublishedIssue  `json:"rfc,omitempty"`
	Children []sessionPublishedIssue `json:"children"`
}

// sessionPublishClientOrNil is the hive's GitHub writer, nil when the hive
// has none.
func (s *Server) sessionPublishClientOrNil() sessionPublishClient {
	if s.sessionPublishGH != nil {
		return s.sessionPublishGH
	}
	if s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	return s.deps.GHClient
}

// sessionPublishEnabled reads dashboard.sessions.publish.
func (s *Server) sessionPublishEnabled() bool {
	return s.deps != nil && s.deps.Config != nil && s.deps.Config.SessionsPublishEnabled()
}

// handleSessionPublish is POST /api/sessions/{id}/publish (see the top of
// this file for the boundary it enforces).
func (s *Server) handleSessionPublish(w http.ResponseWriter, r *http.Request) {
	_, st, ok := s.sessionsGate(w)
	if !ok {
		return
	}
	if !s.sessionPublishEnabled() {
		jsonError(w, "publishing from a session is turned off on this hive (dashboard.sessions.publish)", http.StatusForbidden)
		return
	}
	if !githubTokenRequestAllowed(w, r) {
		return
	}
	// Fail closed on identity: requestUser falls back to "local" for a
	// request without X-Hive-User, which must never act as a person here.
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if auditPseudoUsers[user] {
		jsonError(w, "publishing from a session needs a signed-in user", http.StatusUnauthorized)
		return
	}
	actor := s.sessionActorOf(r)
	if !actor.write {
		jsonError(w, "publishing from a session requires owner or read-write role", http.StatusForbidden)
		return
	}
	rec, found := st.get(r.PathValue("id"))
	if !found || !canViewSession(actor, rec) {
		jsonError(w, "session not found", http.StatusNotFound)
		return
	}
	if rec.Creator == "" || rec.Creator != user {
		jsonError(w, "only the session's creator may publish from it", http.StatusForbidden)
		return
	}
	// The repository comes from the server-side record, never the request.
	repo := strings.TrimSpace(rec.WorkspaceRepo)
	if repo == "" {
		jsonError(w, "this session has no workspace repository to publish to", http.StatusConflict)
		return
	}
	var body sessionPublishBody
	if !readSessionPublishJSON(w, r, &body) {
		return
	}
	if named := strings.TrimSpace(body.Repo); named != "" && !strings.EqualFold(named, repo) {
		s.auditSession(user, auditSessionPublish, auditDetail("session", rec.ID, "repo", repo, "requested_repo", named, "outcome", sessionPublishOutcomeRefused))
		jsonError(w, "a session publishes only to its own repository ("+repo+")", http.StatusForbidden)
		return
	}
	if err := authorizeSessionPublish(s.deps.Config, &rec, actor, sessionPublishRequest{Repo: repo}); err != nil {
		s.auditSession(user, auditSessionPublish, auditDetail("session", rec.ID, "repo", repo, "outcome", sessionPublishOutcomeRefused))
		jsonError(w, err.Error(), http.StatusForbidden)
		return
	}
	rfc, children, err := validateSessionPublish(body)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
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
	if !s.beginSessionPublish(rec.ID) {
		jsonError(w, "a publish from this session is already running", http.StatusConflict)
		return
	}
	defer s.endSessionPublish(rec.ID)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), sessionPublishTimeout)
	defer cancel()
	res, err := s.publishSessionIssues(ctx, gh, repo, rec.ID, s.dashboardActorFromRequest(r), rfc, children)
	s.auditSessionPublishResult(user, rec.ID, res, err)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("sessions: publish failed", "id", rec.ID, "repo", repo, "error", err)
		}
		jsonStatusResponse(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "publishing failed: " + redactTokens(err.Error()), "publish": res})
		return
	}
	jsonStatusResponse(w, http.StatusCreated, map[string]any{"ok": true, "publish": res})
}

// readSessionPublishJSON decodes the bounded body: 413 past the cap, 400 for
// anything malformed or carrying an unknown field.
func readSessionPublishJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, sessionPublishMaxRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonError(w, fmt.Sprintf("request body is larger than %d bytes", sessionPublishMaxRequestBytes), http.StatusRequestEntityTooLarge)
			return false
		}
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

// validateSessionPublish checks and normalises the request's issues: an RFC
// with a title and a body, at most sessionPublishMaxChildren children, each
// title one line within sessionPublishMaxTitleRunes, each body valid UTF-8
// within sessionPublishMaxBodyBytes, and no two titles the same.
func validateSessionPublish(body sessionPublishBody) (sessionPublishIssue, []sessionPublishIssue, error) {
	if len(body.Children) > sessionPublishMaxChildren {
		return sessionPublishIssue{}, nil, fmt.Errorf("at most %d child issues can be published at once", sessionPublishMaxChildren)
	}
	rfc, err := normaliseSessionPublishIssue(body.RFC, "rfc")
	if err != nil {
		return sessionPublishIssue{}, nil, err
	}
	seen := map[string]bool{strings.ToLower(rfc.Title): true}
	children := make([]sessionPublishIssue, 0, len(body.Children))
	for i, c := range body.Children {
		child, err := normaliseSessionPublishIssue(c, "children["+strconv.Itoa(i)+"]")
		if err != nil {
			return sessionPublishIssue{}, nil, err
		}
		key := strings.ToLower(child.Title)
		if seen[key] {
			return sessionPublishIssue{}, nil, fmt.Errorf("children[%d]: the title %q is used twice", i, child.Title)
		}
		seen[key] = true
		children = append(children, child)
	}
	return rfc, children, nil
}

func normaliseSessionPublishIssue(in sessionPublishIssue, field string) (sessionPublishIssue, error) {
	if !utf8.ValidString(in.Title) || !utf8.ValidString(in.Body) {
		return sessionPublishIssue{}, fmt.Errorf("%s: title and body must be valid UTF-8", field)
	}
	title := strings.Join(strings.FieldsFunc(in.Title, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	switch {
	case title == "":
		return sessionPublishIssue{}, fmt.Errorf("%s.title is required", field)
	case utf8.RuneCountInString(title) > sessionPublishMaxTitleRunes:
		return sessionPublishIssue{}, fmt.Errorf("%s.title is longer than %d characters", field, sessionPublishMaxTitleRunes)
	}
	body := strings.TrimSpace(in.Body)
	switch {
	case body == "":
		return sessionPublishIssue{}, fmt.Errorf("%s.body is required", field)
	case len(body) > sessionPublishMaxBodyBytes:
		return sessionPublishIssue{}, fmt.Errorf("%s.body is larger than %d bytes", field, sessionPublishMaxBodyBytes)
	}
	return sessionPublishIssue{Title: title, Body: neutraliseSessionPublishMarkers(body)}, nil
}

// neutraliseSessionPublishMarkers escapes every HTML comment opener in text
// the session wrote. The hive reads hidden `<!-- hive:... -->` markers from
// issues its own App authored, and these issues are App-authored, so text
// from a session must not be able to plant one.
func neutraliseSessionPublishMarkers(text string) string {
	return strings.ReplaceAll(text, "<!--", "&lt;!--")
}

// beginSessionPublish marks a publish of id in flight; false when one is
// already running.
func (s *Server) beginSessionPublish(id string) bool {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if s.sessionPublishing[id] {
		return false
	}
	if s.sessionPublishing == nil {
		s.sessionPublishing = map[string]bool{}
	}
	s.sessionPublishing[id] = true
	return true
}

func (s *Server) endSessionPublish(id string) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	delete(s.sessionPublishing, id)
}

// publishSessionIssues files the RFC in repo and then each child, linking
// each new child as a sub-issue of the RFC. It stops at the first create
// that fails and returns what was filed so far with the error. A failed
// sub-issue link is reported on the child and does not stop the publish.
func (s *Server) publishSessionIssues(ctx context.Context, gh sessionPublishClient, repo, sessionID string, actor dashboardActor, rfc sessionPublishIssue, children []sessionPublishIssue) (sessionPublishResult, error) {
	res := sessionPublishResult{Repo: repo, Children: []sessionPublishedIssue{}}
	entry := dashboardActorEntry("Filed for Inception (spek) session `"+sessionID+"`", actor, "", time.Now())
	marker := dashboardActorNoteMarker(dashboardActorKindPublish)
	note := renderDashboardActorNoteWithHeader(marker, dashboardActorPublishHeader, "", entry)

	parent, err := s.publishSessionIssue(ctx, gh, repo, rfc.Title, rfc.Body+"\n\n---\n"+note, entry)
	if err != nil {
		return res, fmt.Errorf("filing the RFC issue: %w", err)
	}
	res.RFC = &parent
	for i, c := range children {
		body := c.Body + "\n\nPart of #" + strconv.Itoa(parent.Number) + ".\n\n---\n" + note
		child, err := s.publishSessionIssue(ctx, gh, repo, c.Title, body, entry)
		if err != nil {
			return res, fmt.Errorf("filing child issue %d of %d: %w", i+1, len(children), err)
		}
		switch {
		case child.Existed:
			child.LinkError = "an open issue with this title already existed; it was not linked"
		case child.id <= 0:
			child.LinkError = "GitHub returned no issue id to link"
		default:
			if err := gh.AddSubIssue(ctx, repo, parent.Number, child.id); err != nil {
				child.LinkError = redactTokens(err.Error())
			} else {
				child.Linked = true
			}
		}
		res.Children = append(res.Children, child)
	}
	return res, nil
}

// publishSessionIssue files one issue (or reuses an open one with the same
// title, which then gets the requested-by note as a comment).
func (s *Server) publishSessionIssue(ctx context.Context, gh sessionPublishClient, repo, title, body, entry string) (sessionPublishedIssue, error) {
	// SkipSharedPathFold keeps the dedupe to the exact title: sibling
	// children share a title stem and paths, and a fold would leave one
	// unfiled while the publish reported success.
	created, err := gh.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:solicited the session creator asked to publish these issues from the dashboard
		Repo: repo, Title: title, Body: body, Origin: config.OriginSourceDashboard,
		SkipSharedPathFold: true,
	})
	if err != nil {
		return sessionPublishedIssue{}, err
	}
	if created.RejectedTwin {
		return sessionPublishedIssue{}, fmt.Errorf("a maintainer closed an earlier issue like this one as %s (#%d)", created.RejectedReason, created.Number)
	}
	out := sessionPublishedIssue{Number: created.Number, URL: created.URL, Existed: created.AlreadyExisted, id: created.ID}
	if created.AlreadyExisted {
		marker := dashboardActorNoteMarker(dashboardActorKindPublish)
		if _, err := gh.EditOperatorMarkerComment(ctx, repo, created.Number, marker, func(previous string) string {
			return renderDashboardActorNoteWithHeader(marker, dashboardActorPublishHeader, previous, entry)
		}); err != nil && s.logger != nil {
			s.logger.Warn("sessions: publish note on a reused issue not posted; the audit log still names the user", "repo", repo, "number", created.Number, "error", err)
		}
	}
	return out, nil
}

// auditSessionPublishResult writes the session_publish entry of a publish
// that ran: the repository, the issues filed and the outcome (published,
// partial when the RFC or some children were filed before an error, failed
// when nothing was).
func (s *Server) auditSessionPublishResult(user, sessionID string, res sessionPublishResult, err error) {
	rfc := ""
	if res.RFC != nil {
		rfc = strconv.Itoa(res.RFC.Number)
	}
	nums := make([]string, 0, len(res.Children))
	for _, c := range res.Children {
		nums = append(nums, strconv.Itoa(c.Number))
	}
	outcome := sessionPublishOutcomePublished
	detail := []string{"session", sessionID, "repo", res.Repo, "rfc", rfc, "children", strings.Join(nums, " ")}
	if err != nil {
		outcome = sessionPublishOutcomeFailed
		if res.RFC != nil {
			outcome = sessionPublishOutcomePartial
		}
		detail = append(detail, "error", redactTokens(err.Error()))
	}
	s.auditSession(user, auditSessionPublish, auditDetail(append(detail, "outcome", outcome)...))
}
