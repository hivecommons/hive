package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// forgejoContributorCheckTimeout bounds each request of the contributor
// credential check.
const forgejoContributorCheckTimeout = 15 * time.Second

// forgejoContributorMaxBody caps how much of a response the check reads.
const forgejoContributorMaxBody = 64 << 10

// ErrForgejoContributorIsHive means the contributor task credential acts as
// the hive's own Forgejo user, so contributor work would inherit hive-author
// trust (hivecommons/hive#20059).
var ErrForgejoContributorIsHive = errors.New("forgejo contributor credential acts as the hive's own Forgejo user")

// ErrForgejoContributorScope means the contributor task credential reached a
// repository outside the one it was minted for.
var ErrForgejoContributorScope = errors.New("forgejo contributor credential is not limited to its repository")

// ForgejoContributorCheck is the input of VerifyForgejoContributorCredential.
type ForgejoContributorCheck struct {
	// BaseURL is the Forgejo instance root (https, no path).
	BaseURL string
	// Token is the freshly minted contributor task credential.
	Token string
	// Repo is the owner/repo the credential was minted for.
	Repo string
	// HiveLogin is the hive's own Forgejo login, resolved through the
	// forgejo.login binding (GET /user with the hive's token). Required.
	HiveLogin string
	// ContributorLogin is the login Token must act as: the shared
	// forgejo.integration.contributor_login for a contributor with no
	// per-contributor identity, or that contributor's own Forgejo login from
	// forgejo.integration.contributor_identities (#20827). GET /user with
	// Token must answer this login.
	ContributorLogin string
	// ProbeRepos are other repositories the credential must not reach.
	ProbeRepos []string
	// HTTP overrides the client (tests). It must not follow redirects.
	HTTP *http.Client
}

// VerifyForgejoContributorCredential checks a contributor task credential
// before it leaves the hive, and returns the Forgejo login it acts as.
//
//   - Identity: GET /user with the credential must answer, and its user
//     must be contributor_login and not the hive's own user. Forgejo acts on an integration JWT as the
//     integration's user, so a credential acting as the hive would make
//     contributor work look hive-authored.
//   - Scope: Forgejo has no API that reports an integration's repositories,
//     so the check reads each probe repository with the credential
//     (GET /repos/{probe}). A credential limited to Repo is refused there
//     (401, 403 or 404). A 200 is accepted only for a public repository on
//     which Forgejo reports neither push nor admin permission, which any
//     credential can read; push or admin, a private or internal repository,
//     or a missing permissions object refuses the credential. A write
//     attempt is not used, because opening a pull request needs only read
//     access and a repository with pull requests turned off answers 404 to
//     it even for a token that can push there.
//   - Positive control: the same read of Repo must answer 200 with push
//     permission, so a refusal from the probes is meaningful and Forgejo is
//     reporting permissions at all.
//
// Every failure, including a transport error, refuses the credential.
func VerifyForgejoContributorCredential(ctx context.Context, c ForgejoContributorCheck) (string, error) {
	base, err := forgejoContributorBase(c.BaseURL)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(c.Token) == "" {
		return "", errors.New("forgejo contributor credential is empty")
	}
	hive := strings.TrimSpace(c.HiveLogin)
	if hive == "" {
		return "", errors.New("forgejo contributor credential: the hive's own Forgejo login is unknown, so the credential's identity cannot be checked")
	}
	want := strings.TrimSpace(c.ContributorLogin)
	if want == "" {
		return "", errors.New("forgejo contributor credential: forgejo.integration.contributor_login is not set")
	}
	if strings.EqualFold(want, hive) {
		return "", fmt.Errorf("%w: contributor_login %q is the hive's login", ErrForgejoContributorIsHive, want)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{
			Timeout:       forgejoContributorCheckTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	var login string
	status, body, err := forgejoContributorRequest(ctx, client, http.MethodGet, base+"/api/v1/user", c.Token, nil)
	switch {
	case err != nil:
		return "", fmt.Errorf("forgejo contributor credential: read token user: %w", err)
	case status == http.StatusOK:
		var u struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(body, &u) != nil || strings.TrimSpace(u.Login) == "" {
			return "", errors.New("forgejo contributor credential: token user has no login")
		}
		login = strings.TrimSpace(u.Login)
		if strings.EqualFold(login, hive) {
			return "", fmt.Errorf("%w (%s)", ErrForgejoContributorIsHive, login)
		}
		if !strings.EqualFold(login, want) {
			return "", fmt.Errorf("forgejo contributor credential acts as %q, not contributor_login %q", login, want)
		}
	default:
		// No fallback to contributor_login: a credential that cannot name
		// its user could be acting as the hive's (an integration created
		// for the hive's user without read:user), which is the case this
		// check exists to catch.
		return "", fmt.Errorf("forgejo contributor credential: read token user: status %d", status)
	}

	// Positive control: the same read of the credential's own repository
	// must answer 200 with push permission, or a refusal from the probes
	// below proves nothing.
	own, err := forgejoContributorRepoPath(c.Repo)
	if err != nil {
		return "", err
	}
	status, body, err = forgejoContributorRequest(ctx, client, http.MethodGet, base+"/api/v1"+own, c.Token, nil)
	if err != nil {
		return "", fmt.Errorf("forgejo contributor credential: control read of %s: %w", c.Repo, err)
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("forgejo contributor credential: a read of its own repository %s answered %d, not 200, so the scope probes cannot be trusted", c.Repo, status)
	}
	ownAccess, err := parseForgejoRepoAccess(body)
	if err != nil {
		return "", fmt.Errorf("forgejo contributor credential: own repository %s: %w", c.Repo, err)
	}
	if !ownAccess.canWrite() {
		return "", fmt.Errorf("forgejo contributor credential: Forgejo reports no push permission on its own repository %s, so the scope probes cannot be trusted", c.Repo)
	}
	// Admin on its own repository would let a contributor's agent remove the
	// branch protection that keeps contributor_login to hive-task/* branches,
	// add keys or collaborators, or delete the repository.
	if ownAccess.Permissions.Admin {
		return "", fmt.Errorf("%w: Forgejo reports admin permission on its own repository %s; contributor_login needs push only", ErrForgejoContributorScope, c.Repo)
	}

	probes := 0
	for _, probe := range c.ProbeRepos {
		probe = strings.TrimSpace(probe)
		if probe == "" || strings.EqualFold(probe, c.Repo) {
			continue
		}
		path, err := forgejoContributorRepoPath(probe)
		if err != nil {
			return "", err
		}
		probes++
		status, body, err := forgejoContributorRequest(ctx, client, http.MethodGet, base+"/api/v1"+path, c.Token, nil)
		if err != nil {
			return "", fmt.Errorf("forgejo contributor credential: scope probe %s: %w", probe, err)
		}
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		case http.StatusOK:
			access, err := parseForgejoRepoAccess(body)
			if err != nil {
				return "", fmt.Errorf("%w: scope probe %s: %v", ErrForgejoContributorScope, probe, err)
			}
			switch {
			case access.canWrite():
				return "", fmt.Errorf("%w: Forgejo reports push or admin permission on %s", ErrForgejoContributorScope, probe)
			case access.Private || access.Internal:
				return "", fmt.Errorf("%w: the credential can read the non-public repository %s", ErrForgejoContributorScope, probe)
			}
		default:
			return "", fmt.Errorf("%w: a read of %s answered %d", ErrForgejoContributorScope, probe, status)
		}
	}
	if probes == 0 {
		return "", fmt.Errorf("forgejo contributor credential for %s: no other repository to verify its scope against; set forgejo.integration.contributor_scope_probe_repos", c.Repo)
	}
	return login, nil
}

// forgejoRepoAccess is the part of Forgejo's repository object the scope
// check reads: its visibility and the caller's permissions on it.
type forgejoRepoAccess struct {
	Private     bool `json:"private"`
	Internal    bool `json:"internal"`
	Permissions *struct {
		Admin bool `json:"admin"`
		Push  bool `json:"push"`
	} `json:"permissions"`
}

func (a forgejoRepoAccess) canWrite() bool {
	return a.Permissions != nil && (a.Permissions.Admin || a.Permissions.Push)
}

// parseForgejoRepoAccess reads a GET /repos/{owner}/{repo} answer. A body
// without a permissions object is an error, so a Forgejo that does not
// report the caller's permissions fails the check closed.
func parseForgejoRepoAccess(body []byte) (forgejoRepoAccess, error) {
	var a forgejoRepoAccess
	if err := json.Unmarshal(body, &a); err != nil {
		return a, fmt.Errorf("unreadable repository answer: %w", err)
	}
	if a.Permissions == nil {
		return a, errors.New("the repository answer carries no permissions")
	}
	return a, nil
}

func forgejoContributorBase(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("forgejo contributor credential: forge URL must be https://host with no path")
	}
	return "https://" + u.Host, nil
}

func forgejoContributorRepoPath(repo string) (string, error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return "", fmt.Errorf("forgejo contributor credential: invalid probe repository %q", repo)
	}
	return "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), nil
}

func forgejoContributorRequest(ctx context.Context, client *http.Client, method, target, token string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		// The URL holds no secret; the token is only in the header.
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, forgejoContributorMaxBody))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, data, nil
}
