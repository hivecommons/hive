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

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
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
//   - repository: always the session record's workspace_repo, set by the
//     hive when the session was created (picked, seeded or configured).
//     A request that names any other repository is refused;
//     the request never chooses it;
//   - authorizeSessionPublish, the check every publish path must pass, which
//     also refuses a session whose repository is no longer one the hive
//     offers sessions in (the configured workspace or a managed repo);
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
//
// With "push": true (#21732) the same request, behind the same checks, also
// has the hive push the session's own hive-session/<id> branch, never forced,
// to that same repository (sessionBranchPusher, implemented by
// crux/agent.UserSessionRuntime). The branch is derived from the session id,
// never from the request, and authorizeSessionPublish checks it. The push
// runs before any issue is filed, so a failed push files nothing; a body may
// carry only "push" to push without filing issues.
//
// "labels" (#23564) are spektacular's configured publish.github.labels, for
// example a release-line label such as v6. Every newly filed issue, the RFC
// and each child, gets the ones the repository already has; the hive never
// creates a label here, and reports the others as labels_missing. A label the
// hive owns (github.SessionPublishLabelReserved) or a never-claim label
// (governor.claims.never_claim_labels, which would keep the children out of
// agent work; the RFC's spek:publish marker already keeps it out, #23565) is
// refused before any GitHub call.
const (
	// sessionPublishMaxChildren bounds the child issues of one publish.
	sessionPublishMaxChildren = crux.UserSessionPublishMaxChildren
	// sessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and CreateIssue prefixes the filer tag (`[dashboard] `).
	sessionPublishMaxTitleRunes = crux.UserSessionPublishMaxTitleRunes
	// sessionPublishMaxBodyBytes bounds one issue body before the hive adds
	// the requested-by note (GitHub allows 65536 characters).
	sessionPublishMaxBodyBytes = crux.UserSessionPublishMaxBodyBytes
	// sessionPublishMaxRFCWithPlanBytes bounds the combined RFC body and
	// embedded plan block before the hive adds the requested-by note.
	sessionPublishMaxRFCWithPlanBytes = 60 << 10
	// sessionPublishMaxRequestBytes bounds the whole request body.
	sessionPublishMaxRequestBytes = 1 << 20
	// sessionPublishTimeout bounds every GitHub write of one publish. The
	// writes are not tied to the request, so a closed tab does not stop a
	// publish half way through.
	sessionPublishTimeout = 2 * time.Minute
	// sessionPublishPushTimeout replaces it for a publish that also pushes
	// the session's branch (bundle, fetch and push of a whole branch).
	sessionPublishPushTimeout = 10 * time.Minute

	auditSessionPublish = "session_publish"

	sessionPublishOutcomePublished = "published"
	sessionPublishOutcomePartial   = "partial"
	sessionPublishOutcomeFailed    = "failed"
	sessionPublishOutcomeRefused   = "refused"
)

// errSessionPublishPlanNoUmbrella refuses a structured plan whose rfc.body
// lacks a GitHub umbrella spek:publish marker. The release sweep finds an
// approved RFC, and both kinds key their tasks, by that marker's artifact_id,
// so without it an RFC would be filed that can never be released
// (hivecommons/hive#23698).
var errSessionPublishPlanNoUmbrella = errors.New("rfc.body must keep the spec's spek:publish umbrella marker for GitHub when the request carries a plan, for example <!-- spek:publish name=widget-export artifact_id=hive/spec/widget-export target=github --> (no task=); without it the hive cannot release the plan")

// errSessionPublishIdentityConflict signals that the open issue a create
// reused by its exact title carries another Spek artifact or task
// (hivecommons/hive#23692).
var errSessionPublishIdentityConflict = errors.New("refused: an open issue with the same title belongs to another spec or task; rename the task or the feature and publish again")

// errSessionPublishPlanLocked signals that an RFC for the same artifact_id
// already has filed children and the re-published plan changed (RFC decision 4).
var errSessionPublishPlanLocked = errors.New("refused: never silently rewrite filed children")

// sessionPublishClient is the GitHub writer of the publish action, satisfied
// by *github.Client (the hive's own credential). Tests substitute a fake.
type sessionPublishClient interface {
	CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error)
	AddSubIssue(ctx context.Context, repo string, parentNumber int, subIssueID int64) error
	AddBlockedBy(ctx context.Context, repo string, issueNumber int, blockerID int64) error
	EditOperatorMarkerComment(ctx context.Context, repo string, number int, marker string, render func(previous string) string) (github.IssueMarkerCommentResult, error)
	RepoLabelNames(ctx context.Context, repo string) ([]string, error)
	FindSpekRFCByArtifactID(ctx context.Context, repo, artifactID string) (github.SpekRFCState, bool, error)
	EditSessionPublishRFC(ctx context.Context, repo string, number int, title, body string) error
	ReadIssueSnapshot(ctx context.Context, repo string, number int) (github.IssueSnapshot, error)
	RemoveLabel(ctx context.Context, repo string, number int, label string) error
	IssueBlockedByNumbers(ctx context.Context, repo string, number int) ([]int, error)
	PathExistsAtRef(ctx context.Context, owner, repo, path, ref string) (bool, error)
}

// sessionBranchPusher pushes session id's own hive-session/<id> branch of
// its workspace clone to repo with a short-lived hive token that never
// reaches the session, and returns the commit pushed and the token tier the
// push used (crux.UserSessionPushTierWorkflows or
// crux.UserSessionPushTierContributor). The SessionRuntime implements it
// when the hive can push (crux/agent.UserSessionRuntime).
type sessionBranchPusher interface {
	// workflows is asked once the hive holds the commit it will push, so a
	// share that lands while the push is under way still counts.
	PushSessionBranch(ctx context.Context, id, repo string, workflows func() bool, confirmed *crux.UserSessionWorkflowConfirmation) (commit, tier string, err error)
}

// sessionMayPushWorkflows reports whether a publish may push changes under
// .github/workflows/: only when a hive owner publishes a session that was
// never shared. Every read-write user may type into a shared session, so its
// branch is not the owner's word alone, and unsharing it does not change what
// could have been written while it was (#26983). A record from before
// NeverShared was kept has no sharing history, so it is refused too. Any
// session on the hive can also write the clone's branches, so the clone ledger
// must show no session but owners' (api_sessions_clones.go). rec may be older
// than a share; the ledger is not, because a share is recorded there first.
func sessionMayPushWorkflows(actor sessionActor, rec sessionRecord, clones *sessionCloneLedger) bool {
	return actor.owner && !rec.Shared && rec.NeverShared && clones.ownersOnly(rec.WorkspaceRepo, rec.ID)
}

// sessionPushedBranch is the branch a publish pushed. Tier names the token
// the push went out with (crux.UserSessionPushTierWorkflows or
// ...Contributor), so a push that changed workflow files can be found
// afterwards (#26983); it is empty for a pusher that does not say.
type sessionPushedBranch struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
	Tier   string `json:"tier,omitempty"`
}

// sessionPublishIssue is one issue of the request: a title, a markdown body,
// and (for children) optional 0-based indexes into children that block it.
type sessionPublishIssue struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	BlockedBy []int  `json:"blocked_by,omitempty"`
}

// sessionPublishBody is the body of POST /api/sessions/{id}/publish.
// Repo is optional and only ever checked: when set it must be the session's
// own workspace repository. Push asks the hive to push the session's own
// branch too; the request cannot name the branch. Labels go on every issue
// filed.
type sessionPublishBody struct {
	ConfirmWorkflows *crux.UserSessionWorkflowConfirmation `json:"confirm_workflows,omitempty"`
	Repo             string                                `json:"repo"`
	Push             bool                                  `json:"push"`
	Kind             string                                `json:"kind"`
	RFC              sessionPublishIssue                   `json:"rfc"`
	Children         []sessionPublishIssue                 `json:"children"`
	Plan             []crux.UserSessionPublishPlanTask     `json:"plan"`
	Labels           []string                              `json:"labels,omitempty"`
}

// sessionPublishPlan is a validated request: the chosen kind, the RFC, either
// its children or its structured plan tasks (a plan is filed as the RFC alone
// for kind rfc, or released with its ordered children for kind feature), and
// the labels every issue is filed with.
type sessionPublishPlan struct {
	Kind     string
	RFC      sessionPublishIssue
	Children []sessionPublishIssue
	Tasks    []spekmarker.PlanTask
	Labels   []string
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
	// BlockedByLinked (children only) lists the blocker issue numbers that
	// were recorded as GitHub "blocked by" dependencies of this child;
	// BlockedByErrors records any blocker link that failed.
	BlockedByLinked []int    `json:"blocked_by_linked,omitempty"`
	BlockedByErrors []string `json:"blocked_by_errors,omitempty"`
	// Held (feature children with dependencies only) is true when the child
	// still wears a hold label: a new child keeps the `hold` it was filed
	// with until every blocked-by link exists, so it is never offered
	// before its blockers (hivecommons/hive#23694); a reused child keeps
	// whatever labels it has.
	Held bool `json:"held,omitempty"`
	// id is the issue's database id, which the sub-issues and blocked-by
	// APIs take.
	id int64
	// labels are a reused issue's labels when they were read.
	labels []string
}

// sessionPublishResult is what one publish filed. Labels are the requested
// labels the newly filed issues got (spelled as the repository spells them);
// LabelsMissing are those the repository does not have, left off. A reused
// issue keeps its own labels.
type sessionPublishResult struct {
	Repo          string                  `json:"repo"`
	Kind          string                  `json:"kind,omitempty"`
	Push          *sessionPushedBranch    `json:"push,omitempty"`
	RFC           *sessionPublishedIssue  `json:"rfc,omitempty"`
	Children      []sessionPublishedIssue `json:"children"`
	Labels        []string                `json:"labels,omitempty"`
	LabelsMissing []string                `json:"labels_missing,omitempty"`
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

// sessionPublishLabelRefusal says why a publish may not put label on the
// issues it files, or "" when it may: a label the hive owns, or a never-claim
// label (governor.claims.never_claim_labels, `epic` by default).
func (s *Server) sessionPublishLabelRefusal(label string) string {
	autoMerge := ""
	var neverClaim, holds []string // nil neverClaim: claims.DefaultNeverClaimLabels
	if s.deps != nil && s.deps.Config != nil {
		autoMerge = s.deps.Config.Governor.Labels.AutoMerge
		neverClaim = s.deps.Config.Governor.Claims.EffectiveNeverClaimLabels()
		holds = s.deps.Config.ConfiguredHoldLabels()
	}
	if github.SessionPublishLabelReserved(label, autoMerge, holds) {
		return "is a label the hive sets itself, so a publish cannot set it"
	}
	if claims.NeverClaimLabel([]string{label}, neverClaim) != "" {
		return "is a never-claim label (governor.claims.never_claim_labels), which would keep the published issues out of agent work"
	}
	return ""
}

// handleSessionPublish is POST /api/sessions/{id}/publish (see the top of
// this file for the boundary it enforces).
func (s *Server) handleSessionPublish(w http.ResponseWriter, r *http.Request) {
	rt, st, ok := s.sessionsGate(w)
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
	req := sessionPublishRequest{Repo: repo}
	if body.Push {
		req.Branch = sessionBranch(rec.ID)
	}
	if err := authorizeSessionPublish(s.deps.Config, &rec, actor, req); err != nil {
		s.auditSession(user, auditSessionPublish, auditDetail("session", rec.ID, "repo", repo, "outcome", sessionPublishOutcomeRefused))
		jsonError(w, err.Error(), http.StatusForbidden)
		return
	}
	// A body with only "push" pushes the branch and files no issue.
	fileIssues := !body.Push || body.RFC.Title != "" || body.RFC.Body != "" || len(body.RFC.BlockedBy) > 0 || len(body.Children) > 0 || len(body.Plan) > 0 || len(body.Labels) > 0
	var plan sessionPublishPlan
	if fileIssues {
		var err error
		if plan, err = validateSessionPublish(body, s.sessionPublishLabelRefusal); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if detail, paused := s.repoWritesPaused(repo); paused {
		jsonError(w, "publishing refused: repo paused: "+detail, http.StatusConflict)
		return
	}
	var pusher sessionBranchPusher
	if body.Push {
		if pusher, ok = rt.(sessionBranchPusher); !ok {
			jsonError(w, "this hive cannot push a session's branch", http.StatusServiceUnavailable)
			return
		}
	}
	var gh sessionPublishClient
	if fileIssues {
		if gh = s.sessionPublishClientOrNil(); gh == nil {
			jsonError(w, "this hive has no GitHub client to publish with", http.StatusServiceUnavailable)
			return
		}
	}
	if !s.beginSessionPublish(rec.ID) {
		jsonError(w, "a publish from this session is already running", http.StatusConflict)
		return
	}
	defer s.endSessionPublish(rec.ID)

	timeout := sessionPublishTimeout
	if body.Push {
		timeout = sessionPublishPushTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
	defer cancel()
	res := sessionPublishResult{Repo: repo, Children: []sessionPublishedIssue{}}
	var err error
	if body.Push {
		branch := sessionBranch(rec.ID)
		var commit, tier string
		if commit, tier, err = pusher.PushSessionBranch(ctx, rec.ID, repo, func() bool { return sessionMayPushWorkflows(actor, rec, st.clones) }, body.ConfirmWorkflows); err == nil {
			res.Push = &sessionPushedBranch{Branch: branch, Commit: commit, Tier: tier}
		} else {
			err = fmt.Errorf("pushing %s: %w", branch, err)
		}
	}
	if err == nil && fileIssues {
		pushed := res.Push
		res, err = s.publishSessionIssues(ctx, gh, repo, sessionPublishLinkRef(rec.ID, pushed), rec.ID, s.dashboardActorFromRequest(r), plan)
		res.Push = pushed
	}
	s.auditSessionPublishResult(user, rec.ID, res, err)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("sessions: publish failed", "id", rec.ID, "repo", repo, "error", err)
		}
		writeSessionPublishError(w, res, err)
		return
	}
	jsonStatusResponse(w, http.StatusCreated, map[string]any{"ok": true, "publish": res})
}

func writeSessionPublishError(w http.ResponseWriter, res sessionPublishResult, err error) {
	status, msg, changes := sessionPublishErrorStatus(err)
	response := map[string]any{"ok": false, "error": msg, "publish": res}
	if changes != nil {
		response["workflow_confirmation"] = changes
	}
	jsonStatusResponse(w, status, response)
}

// sessionPublishErrorStatus supplies the same message and optional approval
// request in the POST response and the attempt receipt.
func sessionPublishErrorStatus(err error) (int, string, *crux.UserSessionWorkflowConfirmation) {
	var changes *crux.UserSessionWorkflowConfirmation
	if errors.As(err, &changes) {
		return http.StatusConflict, changes.Error(), changes
	}
	if errors.Is(err, errSessionPublishPlanLocked) || errors.Is(err, errSessionPublishIdentityConflict) {
		return http.StatusConflict, redactTokens(err.Error()), nil
	}
	return http.StatusBadGateway, "publishing failed: " + redactTokens(err.Error()), nil
}

// sessionPublishOutcome classifies a finished publish: published, partial
// (something was pushed or filed before err) or failed.
func sessionPublishOutcome(res sessionPublishResult, err error) string {
	if err == nil {
		return sessionPublishOutcomePublished
	}
	if res.RFC != nil || res.Push != nil {
		return sessionPublishOutcomePartial
	}
	return sessionPublishOutcomeFailed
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

// validateSessionPublish checks and normalises the request: an RFC with a
// title and a body, either at most sessionPublishMaxChildren children OR a
// structured plan (never both), each title one line within
// sessionPublishMaxTitleRunes, each body valid UTF-8 within
// sessionPublishMaxBodyBytes, no two titles the same, valid blocked_by, and
// labels within crux's limits that refuseLabel (the reason a label may not be
// set, "" when it may) accepts.
func validateSessionPublish(body sessionPublishBody, refuseLabel func(string) string) (sessionPublishPlan, error) {
	kind, err := crux.NormaliseUserSessionPublishKind(body.Kind)
	if err != nil {
		return sessionPublishPlan{}, err
	}
	if kind == crux.UserSessionPublishKindFeature && len(body.Children) > 0 {
		return sessionPublishPlan{}, errors.New("a feature publish carries a plan, not children")
	}
	if len(body.Children) > 0 && len(body.Plan) > 0 {
		return sessionPublishPlan{}, errors.New("publish request cannot carry both children and plan")
	}
	if len(body.Children) > sessionPublishMaxChildren {
		return sessionPublishPlan{}, fmt.Errorf("at most %d child issues can be published at once", sessionPublishMaxChildren)
	}
	rfc, err := normaliseSessionPublishIssue(body.RFC, "rfc")
	if err != nil {
		return sessionPublishPlan{}, err
	}
	labels, err := crux.NormaliseUserSessionPublishLabels(body.Labels)
	if err != nil {
		return sessionPublishPlan{}, err
	}
	for _, label := range labels {
		if reason := refuseLabel(label); reason != "" {
			return sessionPublishPlan{}, fmt.Errorf("labels: %q %s", label, reason)
		}
	}
	seen := map[string]bool{strings.ToLower(rfc.Title): true}
	if len(body.Plan) > 0 {
		if len(rfc.BlockedBy) > 0 {
			return sessionPublishPlan{}, errors.New("rfc cannot have blocked_by")
		}
		planSeen := seen
		if kind == crux.UserSessionPublishKindFeature && len(body.Plan) == 1 {
			// A one-task feature is worked on the feature issue itself
			// (hivecommons/hive#23581): no second issue is filed, so its
			// only task may carry the feature's own title (#23700).
			planSeen = map[string]bool{}
		}
		tasks, err := normaliseSessionPublishPlan(rfc.Body, body.Plan, planSeen)
		if err != nil {
			return sessionPublishPlan{}, err
		}
		if m, ok := spekmarker.Parse(rfc.Body); !ok || !m.IsUmbrella() || m.Target != spekmarker.TargetGitHub {
			return sessionPublishPlan{}, errSessionPublishPlanNoUmbrella
		}
		return sessionPublishPlan{Kind: kind, RFC: rfc, Tasks: tasks, Labels: labels}, nil
	}
	children := make([]sessionPublishIssue, 0, len(body.Children))
	for i, c := range body.Children {
		child, err := normaliseSessionPublishIssue(c, "children["+strconv.Itoa(i)+"]")
		if err != nil {
			return sessionPublishPlan{}, err
		}
		key := strings.ToLower(child.Title)
		if seen[key] {
			return sessionPublishPlan{}, fmt.Errorf("children[%d]: the title %q is used twice", i, child.Title)
		}
		seen[key] = true
		children = append(children, child)
	}
	childBlockedBy := make([][]int, len(children))
	for i, c := range children {
		childBlockedBy[i] = c.BlockedBy
	}
	deduped, err := crux.ValidateUserSessionPublishBlockedBy(rfc.BlockedBy, childBlockedBy)
	if err != nil {
		return sessionPublishPlan{}, err
	}
	for i := range children {
		children[i].BlockedBy = deduped[i]
	}
	return sessionPublishPlan{Kind: kind, RFC: rfc, Children: children, Labels: labels}, nil
}

func normaliseSessionPublishPlan(rfcBody string, raw []crux.UserSessionPublishPlanTask, seen map[string]bool) ([]spekmarker.PlanTask, error) {
	if err := crux.ValidateUserSessionPublishPlan(raw); err != nil {
		return nil, err
	}
	plan := make([]spekmarker.PlanTask, 0, len(raw))
	for i, t := range raw {
		title := collapseSessionPublishTitle(t.Title)
		if title == "" {
			return nil, fmt.Errorf("plan[%d].title is required", i)
		}
		if utf8.RuneCountInString(title) > sessionPublishMaxTitleRunes {
			return nil, fmt.Errorf("plan[%d].title is longer than %d characters", i, sessionPublishMaxTitleRunes)
		}
		key := strings.ToLower(title)
		if seen[key] {
			return nil, fmt.Errorf("plan[%d]: the title %q is used twice", i, title)
		}
		seen[key] = true

		var deps []string
		if len(t.DependsOn) > 0 {
			deps = append([]string(nil), t.DependsOn...)
		}
		var acc []string
		if len(t.Acceptance) > 0 {
			acc = make([]string, 0, len(t.Acceptance))
			for _, a := range t.Acceptance {
				trimmed := escapeSessionCommentOpeners(strings.TrimSpace(a))
				if trimmed != "" {
					acc = append(acc, trimmed)
				}
			}
		}
		plan = append(plan, spekmarker.PlanTask{
			ID:         t.ID,
			Title:      title,
			Body:       escapeSessionCommentOpeners(strings.TrimSpace(t.Body)),
			DependsOn:  deps,
			Acceptance: acc,
		})
	}
	block, err := spekmarker.FormatPlan(plan)
	if err != nil {
		return nil, err
	}
	if total := len(rfcBody) + 2 + len(block); total > sessionPublishMaxRFCWithPlanBytes {
		kib := func(n int) float64 { return float64(n) / 1024 }
		return nil, fmt.Errorf("rfc.body (%.1f KiB) plus plan (%.1f KiB) is %.1f KiB, over the %d KiB limit; shorten by %.1f KiB",
			kib(len(rfcBody)), kib(len(block)+2), kib(total), sessionPublishMaxRFCWithPlanBytes>>10, kib(total-sessionPublishMaxRFCWithPlanBytes))
	}
	return plan, nil
}

func collapseSessionPublishTitle(title string) string {
	return strings.Join(strings.FieldsFunc(title, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

func normaliseSessionPublishIssue(in sessionPublishIssue, field string) (sessionPublishIssue, error) {
	if !utf8.ValidString(in.Title) || !utf8.ValidString(in.Body) {
		return sessionPublishIssue{}, fmt.Errorf("%s: title and body must be valid UTF-8", field)
	}
	title := collapseSessionPublishTitle(in.Title)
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
	var blockedBy []int
	if len(in.BlockedBy) > 0 {
		blockedBy = append([]int(nil), in.BlockedBy...)
	}
	return sessionPublishIssue{Title: title, Body: neutraliseSessionPublishMarkers(body), BlockedBy: blockedBy}, nil
}

// neutraliseSessionPublishMarkers escapes every HTML comment opener in text
// the session wrote. The hive reads hidden `<!-- hive:... -->` markers from
// issues its own App authored, and these issues are App-authored, so text
// from a session must not be able to plant one. The one exception is a
// single spek:publish marker, re-rendered by the hive (keepSessionSpekMarker).
func neutraliseSessionPublishMarkers(text string) string {
	return keepSessionSpekMarker(text)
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

// sessionPublishLinkRef is the ref a publish links the session's files at
// (hivecommons/hive#23936): the commit it pushed, else the session branch.
func sessionPublishLinkRef(sessionID string, pushed *sessionPushedBranch) sessionFileRef {
	if pushed != nil && pushed.Commit != "" {
		return sessionFileRef(pushed.Commit)
	}
	return sessionFileRef(sessionBranch(sessionID))
}

// publishSessionIssues files the plan's RFC in repo and then each child, all
// with the plan's labels the repository has, linking each new child as a
// sub-issue of the RFC, and after every child exists, linking any declared
// blocked-by dependencies between children. When the plan carries structured
// tasks it files only the RFC, carrying them. It stops at the first create that
// fails (or, before filing anything, when the repository's labels cannot be
// read) and returns what was filed so far with the error. Failed sub-issue or
// blocked-by links are reported on the child and do not stop the publish.
// Paths of the session's files that exist in repo at ref become links to
// them first (api_sessions_publish_links.go).
func (s *Server) publishSessionIssues(ctx context.Context, gh sessionPublishClient, repo string, ref sessionFileRef, sessionID string, actor dashboardActor, plan sessionPublishPlan) (sessionPublishResult, error) {
	res := sessionPublishResult{Repo: repo, Kind: plan.Kind, Children: []sessionPublishedIssue{}}
	labels, missing, err := sessionPublishRepoLabels(ctx, gh, repo, plan.Labels)
	if err != nil {
		return res, fmt.Errorf("reading the labels of %s: %w", repo, err)
	}
	plan = s.newSessionFileLinker(ctx, gh, repo, ref, sessionPublishLinkTexts(plan)).linkPlan(plan)
	res.Labels, res.LabelsMissing = labels, missing
	entry := dashboardActorEntry("Filed for Inception (spek) session `"+sessionID+"`", actor, "", time.Now())
	marker := dashboardActorNoteMarker(dashboardActorKindPublish)
	note := renderDashboardActorNoteWithHeader(marker, dashboardActorPublishHeader, "", entry)

	rfc, children := plan.RFC, plan.Children
	if plan.Kind == crux.UserSessionPublishKindFeature {
		return s.publishSessionFeature(ctx, gh, repo, res, plan, labels, entry, note)
	}
	if len(plan.Tasks) > 0 {
		return s.publishSessionRFCWithPlan(ctx, gh, res, rfc, plan.Tasks, labels, entry, marker, note)
	}

	parent, err := s.publishSessionIssue(ctx, gh, repo, spekRFCIssueTitle(rfc.Title), rfc.Body+"\n\n---\n"+note, entry, labels)
	if err != nil {
		return res, fmt.Errorf("filing the RFC issue: %w", err)
	}
	res.RFC = &parent
	for i, c := range children {
		body := c.Body + "\n\nPart of #" + strconv.Itoa(parent.Number) + ".\n\n---\n" + note
		child, err := s.publishSessionIssue(ctx, gh, repo, spekmarker.IssueTitle(c.Title), body, entry, labels)
		if err != nil {
			return res, fmt.Errorf("filing child issue %d of %d: %w", i+1, len(children), err)
		}
		child = s.linkSessionChild(ctx, gh, repo, parent.Number, child)
		res.Children = append(res.Children, child)
	}
	s.linkSessionBlockedBy(ctx, gh, repo, children, res.Children)
	return res, nil
}

// sessionPublishRepoLabels splits want into the labels repo already has,
// spelled as the repository spells them, and those it lacks. A publish
// applies only the first, like `spektacular publish`: CreateIssue would
// otherwise create a missing label. No labels makes no GitHub call.
func sessionPublishRepoLabels(ctx context.Context, gh sessionPublishClient, repo string, want []string) (have, missing []string, err error) {
	if len(want) == 0 {
		return nil, nil, nil
	}
	names, err := gh.RepoLabelNames(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	byKey := make(map[string]string, len(names))
	for _, name := range names {
		byKey[strings.ToLower(strings.TrimSpace(name))] = name
	}
	for _, label := range want {
		if name, ok := byKey[strings.ToLower(label)]; ok {
			have = append(have, name)
		} else {
			missing = append(missing, label)
		}
	}
	return have, missing, nil
}

// publishSessionRFCWithPlan files only the RFC carrying the structured plan,
// with labels (the repository's spelling) when it is new, keeping
// re-publishing an unchanged plan for the same artifact_id idempotent and
// refusing a changed plan once the RFC has filed children. res is the result
// so far (repository and labels); a reused RFC keeps its own labels.
func (s *Server) publishSessionRFCWithPlan(ctx context.Context, gh sessionPublishClient, res sessionPublishResult, rfc sessionPublishIssue, plan []spekmarker.PlanTask, labels []string, entry, marker, note string) (sessionPublishResult, error) {
	repo := res.Repo
	planBlock, err := spekmarker.FormatPlan(plan)
	if err != nil {
		return res, fmt.Errorf("formatting the plan: %w", err)
	}
	// The release files the plan's tasks later; it gives them these labels,
	// not the RFC's live ones (hivecommons/hive#23699).
	labelsBlock, err := spekmarker.FormatLabels(labels)
	if err != nil {
		return res, fmt.Errorf("formatting the labels: %w", err)
	}
	if labelsBlock != "" {
		planBlock += "\n\n" + labelsBlock
	}
	fullBody := rfc.Body + "\n\n" + planBlock + "\n\n---\n" + note
	title := spekRFCIssueTitle(rfc.Title)
	if m, ok := spekmarker.Parse(rfc.Body); ok && m.IsUmbrella() {
		existing, found, err := gh.FindSpekRFCByArtifactID(ctx, repo, m.ArtifactID)
		if err != nil {
			return res, fmt.Errorf("checking existing RFC for artifact %s: %w", m.ArtifactID, err)
		}
		if found {
			existingPlan, hasPlan, parseErr := spekmarker.ParsePlan(existing.Body)
			if parseErr == nil && hasPlan && sessionPlansEqual(existingPlan, plan, repo) {
				s.postSessionPublishNote(ctx, gh, repo, existing.Number, marker, entry)
				res.RFC = &sessionPublishedIssue{Number: existing.Number, URL: existing.URL, Existed: true, id: existing.ID}
				return res, nil
			}
			if existing.HasFiledChildren {
				return res, fmt.Errorf("%w: RFC #%d already has filed children and the plan has changed", errSessionPublishPlanLocked, existing.Number)
			}
			if err := gh.EditSessionPublishRFC(ctx, repo, existing.Number, title, fullBody); err != nil {
				return res, fmt.Errorf("updating RFC #%d: %w", existing.Number, err)
			}
			s.postSessionPublishNote(ctx, gh, repo, existing.Number, marker, entry)
			res.RFC = &sessionPublishedIssue{Number: existing.Number, URL: existing.URL, Existed: true, id: existing.ID}
			return res, nil
		}
	}
	parent, err := s.publishSessionIssue(ctx, gh, repo, title, fullBody, entry, labels)
	if err != nil {
		return res, fmt.Errorf("filing the RFC issue: %w", err)
	}
	res.RFC = &parent
	return res, nil
}

// publishSessionIssue files one issue with labels (or reuses an open one with
// the same title, which keeps its labels and gets the requested-by note as a
// comment). Callers pass a title spekmarker.IssueTitle already tagged
// `[spektacular]`, which CreateIssue keeps instead of adding `[dashboard]`.
func (s *Server) publishSessionIssue(ctx context.Context, gh sessionPublishClient, repo, title, body, entry string, labels []string) (sessionPublishedIssue, error) {
	// SkipSharedPathFold keeps the dedupe to the exact title: sibling
	// children share a title stem and paths, and a fold would leave one
	// unfiled while the publish reported success. Labels is a fresh copy
	// per issue: CreateIssue appends the origin label to it.
	created, err := gh.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:solicited the session creator asked to publish these issues from the dashboard
		Repo: repo, Title: title, Body: body, Labels: append([]string(nil), labels...), Origin: config.OriginSourceDashboard,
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
		reusedLabels, err := checkSessionPublishReuse(ctx, gh, repo, created.Number, body)
		if err != nil {
			return sessionPublishedIssue{}, err
		}
		out.labels = reusedLabels
		s.postSessionPublishNote(ctx, gh, repo, created.Number, dashboardActorNoteMarker(dashboardActorKindPublish), entry)
	}
	return out, nil
}

// checkSessionPublishReuse refuses to reuse open issue #number, which a
// create returned for its exact title, unless it is the same Spek work as
// body: the same artifact for an umbrella, the same artifact and task for a
// child. Titles drop task-id tags (spekmarker.IssueTitle), so two specs can
// render the same title; reusing the other spec's issue would note, link and
// block against work this publish never filed (hivecommons/hive#23692). A
// body with no spek:publish marker keeps the plain title reuse. It returns
// the reused issue's labels when it read them.
func checkSessionPublishReuse(ctx context.Context, gh sessionPublishClient, repo string, number int, body string) ([]string, error) {
	want, ok := spekmarker.Parse(body)
	if !ok {
		return nil, nil
	}
	existing, err := gh.ReadIssueSnapshot(ctx, repo, number)
	if err != nil {
		return nil, fmt.Errorf("reading #%d, an open issue with the same title: %w", number, err)
	}
	got, ok := spekmarker.Parse(existing.Body)
	if !ok || got.ArtifactID != want.ArtifactID || got.Task != want.Task {
		return nil, fmt.Errorf("%w (#%d)", errSessionPublishIdentityConflict, number)
	}
	return existing.Labels, nil
}

func (s *Server) postSessionPublishNote(ctx context.Context, gh sessionPublishClient, repo string, number int, marker, entry string) {
	if _, err := gh.EditOperatorMarkerComment(ctx, repo, number, marker, func(previous string) string {
		return renderDashboardActorNoteWithHeader(marker, dashboardActorPublishHeader, previous, entry)
	}); err != nil && s.logger != nil {
		s.logger.Warn("sessions: publish note on a reused issue not posted; the audit log still names the user", "repo", repo, "number", number, "error", err)
	}
}

// auditSessionPublishResult writes the session_publish entry of a publish
// that ran: the repository, the branch, commit and token tier pushed, the
// issues filed and the outcome (published, partial when the branch, the RFC
// or some children were published before an error, failed when nothing was).
func (s *Server) auditSessionPublishResult(user, sessionID string, res sessionPublishResult, err error) {
	rfc := ""
	if res.RFC != nil {
		rfc = strconv.Itoa(res.RFC.Number)
	}
	nums := make([]string, 0, len(res.Children))
	for _, c := range res.Children {
		nums = append(nums, strconv.Itoa(c.Number))
	}
	detail := []string{"session", sessionID, "repo", res.Repo}
	if res.Kind != "" {
		detail = append(detail, "kind", res.Kind)
	}
	detail = append(detail, "rfc", rfc, "children", strings.Join(nums, " "))
	if len(res.Labels) > 0 {
		detail = append(detail, "labels", strings.Join(res.Labels, ","))
	}
	if res.Push != nil {
		detail = append(detail, "branch", res.Push.Branch, "commit", res.Push.Commit)
		if res.Push.Tier != "" {
			detail = append(detail, "tier", res.Push.Tier)
		}
	}
	if err != nil {
		detail = append(detail, "error", redactTokens(err.Error()))
	}
	s.auditSession(user, auditSessionPublish, auditDetail(append(detail, "outcome", sessionPublishOutcome(res, err))...))
}
