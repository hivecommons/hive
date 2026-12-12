package dashboard

import (
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	publishTestRepo      = "acme/widgets"
	publishTestSessionID = "0123456789ab"
	publishTestOtherID   = "ba9876543210"
)

// publishTestEnv clears the env overrides the check reads so only the config
// built by the test decides.
func publishTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv(config.EnvSessionsPublish, "")
	t.Setenv(config.EnvSessionsWorkspaceRepo, "")
}

func publishTestConfig(publish *bool) *config.Config {
	c := &config.Config{}
	c.Dashboard.Sessions.WorkspaceRepo = publishTestRepo
	c.Dashboard.Sessions.Publish = publish
	return c
}

func publishTestBool(v bool) *bool { return &v }

func publishTestRecord() *sessionRecord {
	return &sessionRecord{ID: publishTestSessionID, Creator: "alice", Status: sessionStatusRunning, WorkspaceRepo: publishTestRepo}
}

func publishTestOwner() sessionActor {
	return sessionActor{user: "olivia", owner: true, write: true}
}

func publishTestAllowed() sessionPublishRequest {
	return sessionPublishRequest{Repo: publishTestRepo, Branch: "hive-session/" + publishTestSessionID}
}

func TestAuthorizeSessionPublishAllowsOwnerOwnRepoOwnBranch(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	if err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), publishTestAllowed()); err != nil {
		t.Fatalf("owner, own repo, own branch refused: %v", err)
	}
	// Issue creation only: no branch requested.
	if err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), sessionPublishRequest{Repo: publishTestRepo}); err != nil {
		t.Fatalf("owner, own repo, no push refused: %v", err)
	}
	// The read-write creator of the session is allowed too (seed share rule).
	creator := sessionActor{user: "alice", write: true}
	if err := authorizeSessionPublish(cfg, publishTestRecord(), creator, publishTestAllowed()); err != nil {
		t.Fatalf("read-write creator refused: %v", err)
	}
}

func TestAuthorizeSessionPublishRefusesWhenDisabled(t *testing.T) {
	publishTestEnv(t)
	for name, cfg := range map[string]*config.Config{
		"unset":          publishTestConfig(nil),
		"explicit false": publishTestConfig(publishTestBool(false)),
		"nil config":     nil,
	} {
		err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), publishTestAllowed())
		if !errors.Is(err, errSessionPublishDisabled) {
			t.Errorf("%s: err = %v, want disabled", name, err)
		}
	}
	// The env override can turn it off even when config turns it on.
	t.Setenv(config.EnvSessionsPublish, "false")
	err := authorizeSessionPublish(publishTestConfig(publishTestBool(true)), publishTestRecord(), publishTestOwner(), publishTestAllowed())
	if !errors.Is(err, errSessionPublishDisabled) {
		t.Errorf("env false: err = %v, want disabled", err)
	}
}

func TestAuthorizeSessionPublishRefusesWrongRepo(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	for _, repo := range []string{
		"",
		"acme/other",
		"evil/widgets",
		"other-org/other-repo",
		"Acme/widgets",
		"acme/Widgets",
		"ACME/WIDGETS",
		" acme/widgets",
		"acme/widgets ",
		"acme/widgets\n",
		"acme /widgets",
		"acme/widgets.git",
		"https://github.com/acme/widgets",
		"acme/widgets/",
		"acme//widgets",
	} {
		req := publishTestAllowed()
		req.Repo = repo
		if err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), req); !errors.Is(err, errSessionPublishWrongRepo) {
			t.Errorf("repo %q: err = %v, want wrong repo", repo, err)
		}
	}
}

// The repository is decided hive-side: a session record from another repo
// (for example opened before the workspace repo changed) is refused even when
// the request names the configured repo, and a session without a workspace
// cannot publish at all.
func TestAuthorizeSessionPublishRepoIsHiveSide(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	rec := publishTestRecord()
	rec.WorkspaceRepo = "acme/other"
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), publishTestAllowed()); !errors.Is(err, errSessionPublishWrongRepo) {
		t.Errorf("session in another repo: err = %v, want wrong repo", err)
	}
	req := publishTestAllowed()
	req.Repo = "acme/other"
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), req); !errors.Is(err, errSessionPublishWrongRepo) {
		t.Errorf("request matching only the session record: err = %v, want wrong repo", err)
	}
	rec.WorkspaceRepo = ""
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), publishTestAllowed()); !errors.Is(err, errSessionPublishNoRepo) {
		t.Errorf("session without workspace: err = %v, want no repo", err)
	}
	noRepo := &config.Config{}
	noRepo.Dashboard.Sessions.Publish = publishTestBool(true)
	if err := authorizeSessionPublish(noRepo, publishTestRecord(), publishTestOwner(), publishTestAllowed()); !errors.Is(err, errSessionPublishNoRepo) {
		t.Errorf("hive without workspace repo: err = %v, want no repo", err)
	}
}

// A session opened in any repository the hive still offers sessions in
// (the configured default or a managed project repo) may publish there;
// a session whose repository left that set, or a request naming any
// other repository, may not (#23446).
func TestAuthorizeSessionPublishManagedRepo(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets", "other"}

	rec := publishTestRecord()
	rec.WorkspaceRepo = "acme/other"
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), sessionPublishRequest{Repo: "acme/other", Branch: "hive-session/" + publishTestSessionID}); err != nil {
		t.Fatalf("session in a managed non-default repo refused: %v", err)
	}
	// The request must still name the session's own repo byte for byte.
	for _, repo := range []string{"acme/widgets", "ACME/OTHER", "acme/other "} {
		if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), sessionPublishRequest{Repo: repo}); !errors.Is(err, errSessionPublishWrongRepo) {
			t.Errorf("session in acme/other publishing to %q: err = %v, want wrong repo", repo, err)
		}
	}
	// A repository the hive no longer manages refuses even a request that
	// matches the record exactly.
	rec.WorkspaceRepo = "acme/gone"
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), sessionPublishRequest{Repo: "acme/gone"}); !errors.Is(err, errSessionPublishWrongRepo) {
		t.Errorf("session in an unmanaged repo: err = %v, want wrong repo", err)
	}
	// Dropping the repo from project.repos revokes publish for its sessions.
	cfg.Project.Repos = []string{"widgets"}
	rec.WorkspaceRepo = "acme/other"
	if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), sessionPublishRequest{Repo: "acme/other"}); !errors.Is(err, errSessionPublishWrongRepo) {
		t.Errorf("session in a repo dropped from project.repos: err = %v, want wrong repo", err)
	}
}

func TestAuthorizeSessionPublishRefusesWrongBranch(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	for _, branch := range []string{
		"hive-session/" + publishTestOtherID,
		"main",
		"v5",
		"hive-session",
		"hive-session/",
		"hive-session/*",
		"refs/heads/hive-session/" + publishTestSessionID,
		"refs/heads/main",
		"hive-session/" + publishTestSessionID + "/..",
		"hive-session/../main",
		"hive-session/" + publishTestSessionID + "..main",
		"hive-session/" + publishTestSessionID + " ",
		" hive-session/" + publishTestSessionID,
		"Hive-Session/" + publishTestSessionID,
		"hive-session/0123456789AB",
		"hive-session/" + publishTestSessionID + ":main",
		"+hive-session/" + publishTestSessionID,
	} {
		req := publishTestAllowed()
		req.Branch = branch
		if err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), req); !errors.Is(err, errSessionPublishBranch) {
			t.Errorf("branch %q: err = %v, want wrong branch", branch, err)
		}
	}
	req := publishTestAllowed()
	req.Force = true
	if err := authorizeSessionPublish(cfg, publishTestRecord(), publishTestOwner(), req); !errors.Is(err, errSessionPublishForce) {
		t.Errorf("force push: err = %v, want force refused", err)
	}
}

// A malformed stored id never yields a branch: the record is treated as
// missing, so "hive-session/<id>" cannot smuggle a path or ref.
func TestAuthorizeSessionPublishRefusesMalformedSessionID(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))
	for _, id := range []string{"", "../main", "0123456789AB", "0123456789a", "0123456789abc", "0123456789a/"} {
		rec := publishTestRecord()
		rec.ID = id
		req := sessionPublishRequest{Repo: publishTestRepo, Branch: "hive-session/" + id}
		if err := authorizeSessionPublish(cfg, rec, publishTestOwner(), req); !errors.Is(err, errSessionPublishNoSession) {
			t.Errorf("id %q: err = %v, want session not found", id, err)
		}
	}
	if err := authorizeSessionPublish(cfg, nil, publishTestOwner(), publishTestAllowed()); !errors.Is(err, errSessionPublishNoSession) {
		t.Errorf("nil session: err = %v, want session not found", err)
	}
}

func TestAuthorizeSessionPublishRefusesCallerWithoutRole(t *testing.T) {
	publishTestEnv(t)
	cfg := publishTestConfig(publishTestBool(true))

	// Read role on a shared session: may watch, never publish.
	shared := publishTestRecord()
	shared.Shared = true
	reader := sessionActor{user: "rita"}
	if err := authorizeSessionPublish(cfg, shared, reader, publishTestAllowed()); !errors.Is(err, errSessionPublishForbidden) {
		t.Errorf("read role on shared session: err = %v, want forbidden", err)
	}
	// The creator downgraded to read is refused too.
	creatorReader := sessionActor{user: "alice"}
	if err := authorizeSessionPublish(cfg, publishTestRecord(), creatorReader, publishTestAllowed()); !errors.Is(err, errSessionPublishForbidden) {
		t.Errorf("read-only creator: err = %v, want forbidden", err)
	}
	// Read-write on someone else's private session: not visible at all.
	writer := sessionActor{user: "walter", write: true}
	if err := authorizeSessionPublish(cfg, publishTestRecord(), writer, publishTestAllowed()); !errors.Is(err, errSessionPublishNoSession) {
		t.Errorf("read-write on another's private session: err = %v, want session not found", err)
	}
	// Anonymous caller.
	if err := authorizeSessionPublish(cfg, publishTestRecord(), sessionActor{}, publishTestAllowed()); err == nil {
		t.Error("anonymous caller allowed")
	}
	// Read-write on a shared session is the seed share rule's allowed case.
	if err := authorizeSessionPublish(cfg, shared, writer, publishTestAllowed()); err != nil {
		t.Errorf("read-write on shared session refused: %v", err)
	}
}
