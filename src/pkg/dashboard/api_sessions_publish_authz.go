package dashboard

import (
	"errors"

	"github.com/hivecommons/hive/pkg/config"
)

// Session publish authorization (#21730, part of #21597).
//
// A session holds no hive credential (crux/agent/usersession_workspace.go),
// so the only way its work reaches GitHub without the person's own login is
// the hive doing the write on the session's behalf. That is opt-in per hive
// (dashboard.sessions.publish, off by default) and narrow: push the
// session's own hive-session/<id> branch (never force) and file issues in the
// session's own workspace repository. authorizeSessionPublish is the one
// check every publish path (dashboard API, branch push, session entry point)
// must pass before any GitHub write. It is pure: it reads only its arguments,
// writes nothing and never hands a credential to the session.

// sessionPublishRequest is what a caller asks to publish. Repo and Branch
// are compared against hive-side values; they are never trusted on their own.
type sessionPublishRequest struct {
	// Repo is the target "org/repo". It must equal the session's own
	// workspace repository exactly.
	Repo string
	// Branch is the branch to push, or "" when no push is requested (issue
	// creation only). When set it must be exactly sessionBranch(session id).
	Branch string
	// Force asks for a force push. It is always refused.
	Force bool
}

// Refusal reasons, distinguishable with errors.Is so a caller can map them to
// an HTTP status. Messages name only hive-side facts, never request text.
var (
	errSessionPublishDisabled  = errors.New("publishing from a session is not enabled on this hive (dashboard.sessions.publish)")
	errSessionPublishNoSession = errors.New("session not found")
	errSessionPublishForbidden = errors.New("publishing from a session requires its owner or read-write role on it")
	errSessionPublishNoRepo    = errors.New("the session has no workspace repository to publish to")
	errSessionPublishWrongRepo = errors.New("a session may publish only to its own workspace repository")
	errSessionPublishBranch    = errors.New("a session may push only its own hive-session branch")
	errSessionPublishForce     = errors.New("a session may never force push")
)

// authorizeSessionPublish returns nil only when every condition holds:
//
//  1. the feature is enabled for this hive (cfg.SessionsPublishEnabled);
//  2. the session exists and the caller may use it with a write role, the
//     same share rule as POST /api/sessions/{id}/seed (owner, or read-write
//     as its creator or on a shared session);
//  3. req.Repo equals, byte for byte, the repository the session itself
//     opened in (rec.WorkspaceRepo), and that repository is still one the
//     hive offers sessions in (cfg.IsSessionsWorkspaceRepo: the configured
//     workspace repo or a managed project repository) — so a session in
//     any managed repo may publish there, while one whose repository the
//     hive no longer manages may not;
//  4. a requested branch is exactly sessionBranch(rec.ID) for a well-formed
//     session id, and no force push is asked for.
//
// Any other input is refused. A nil rec means the session does not exist.
func authorizeSessionPublish(cfg *config.Config, rec *sessionRecord, actor sessionActor, req sessionPublishRequest) error {
	if !cfg.SessionsPublishEnabled() {
		return errSessionPublishDisabled
	}
	if rec == nil || !validSessionRecordID(rec.ID) || !canViewSession(actor, *rec) {
		return errSessionPublishNoSession
	}
	if !actor.write || !canUseSession(actor, *rec) {
		return errSessionPublishForbidden
	}
	if rec.WorkspaceRepo == "" {
		return errSessionPublishNoRepo
	}
	if _, ok := cfg.NormalizeSessionsWorkspaceRepo(rec.WorkspaceRepo); !ok {
		if len(cfg.SessionsWorkspaceRepos()) == 0 {
			return errSessionPublishNoRepo
		}
		return errSessionPublishWrongRepo
	}
	if req.Repo != rec.WorkspaceRepo {
		return errSessionPublishWrongRepo
	}
	if req.Force {
		return errSessionPublishForce
	}
	if req.Branch != "" && req.Branch != sessionBranch(rec.ID) {
		return errSessionPublishBranch
	}
	return nil
}

// validSessionRecordID reports whether id has the exact shape
// sessionStore.newID mints: sessionIDRandomBytes of lower-case hex. A branch
// is only ever derived from such an id, so it cannot carry "..", "/" or a
// refs/ prefix.
func validSessionRecordID(id string) bool {
	if len(id) != 2*sessionIDRandomBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
