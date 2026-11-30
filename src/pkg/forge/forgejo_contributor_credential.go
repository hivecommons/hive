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
	// ContributorLogin is forgejo.integration.contributor_login. GET /user
	// with Token must answer this login.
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
//     so each probe repository gets a write request with an empty body
//     (POST /repos/{probe}/pulls with {}). Forgejo checks repository access
//     before it validates the body, so a credential limited to Repo is
//     refused (401, 403 or 404) and nothing is created either way. Any other
//     answer means the credential reached the probe repository. The same
//     write to Repo must answer 422 first, so the probes are meaningful.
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

	login := want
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

	// Positive control: the same body-less write to the credential's own
	// repository must get past Forgejo's access check (a 422 for the empty
	// body), or a refusal from the probes below proves nothing.
	own, err := forgejoContributorRepoPath(c.Repo)
	if err != nil {
		return "", err
	}
	status, _, err = forgejoContributorRequest(ctx, client, http.MethodPost, base+"/api/v1"+own+"/pulls", c.Token, []byte("{}"))
	if err != nil {
		return "", fmt.Errorf("forgejo contributor credential: control write to %s: %w", c.Repo, err)
	}
	if status != http.StatusUnprocessableEntity {
		return "", fmt.Errorf("forgejo contributor credential: a body-less write to its own repository %s answered %d, not 422, so the scope probes cannot be trusted", c.Repo, status)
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
		status, _, err := forgejoContributorRequest(ctx, client, http.MethodPost, base+"/api/v1"+path+"/pulls", c.Token, []byte("{}"))
		if err != nil {
			return "", fmt.Errorf("forgejo contributor credential: scope probe %s: %w", probe, err)
		}
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		default:
			return "", fmt.Errorf("%w: a write to %s answered %d", ErrForgejoContributorScope, probe, status)
		}
	}
	if probes == 0 {
		return "", fmt.Errorf("forgejo contributor credential for %s: no other repository to verify its scope against; set forgejo.integration.contributor_scope_probe_repos", c.Repo)
	}
	return login, nil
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
