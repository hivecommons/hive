package hub

// Self-service ownership through the hub's GitHub App (#21468).
//
// The hub signs users in with no GitHub scope, so for a private or
// org-restricted repo GitHub hides the user's role from the stored sign-in
// token (selfServiceStoredTokenRefusal) and an org owner could not register a
// hive for their own private repo. When that happens and a GitHub App whose key
// this hub holds is installed on the repo, the hub asks GitHub for the
// signed-in account's permission on the repo through that installation:
//
//	GET  /user                                          stored sign-in token: whose account this is
//	GET  /repos/{owner}/{repo}/installation             App JWT
//	POST /app/installations/{id}/access_tokens          App JWT; this repo only, metadata:read
//	GET  /repos/{owner}/{repo}/collaborators/{login}/permission   installation token
//
// Invariants:
//   - The account checked is the one GitHub says owns the stored sign-in
//     token, never a login from the request or the profile. The App only
//     answers which role that account holds; it proves nothing on its own.
//   - Only the "admin" permission passes. A role with access but without
//     admin is a refusal; no access leaves the stored-token refusal unchanged.
//   - The installation token is minted for the one repo with metadata:read,
//     used for the one read and dropped: never stored, logged or returned.
//   - Read-only. Nothing writes to GitHub.
//   - No App key on this hub, no installation on the repo, or any failure on
//     this path leaves the stored-token refusal ("could not verify") as it was.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	ghauth "github.com/hivecommons/hive/pkg/github"
)

// selfServiceAppPermissionAdmin is the base role the collaborator-permission
// endpoint reports for a repo admin, org owners included.
const selfServiceAppPermissionAdmin = "admin"

// selfServiceAppVerdict is what the App path learned about one repo.
type selfServiceAppVerdict int

const (
	// selfServiceAppNoVerdict: no App of this hub covers the repo, or the
	// check failed; the stored-token refusal stands.
	selfServiceAppNoVerdict selfServiceAppVerdict = iota
	selfServiceAppAdmin
	selfServiceAppNotAdmin
)

// selfServiceAppProof checks admin roles through the hub's App installations
// for one request. The signed-in account is resolved once, on first use.
type selfServiceAppProof struct {
	s       *HubServer
	checker *selfServiceOwnershipChecker
	token   string // the stored sign-in token, used only for GET /user
	keys    []fleetAppKey

	resolved bool
	login    string
}

// newSelfServiceAppProof returns nil when this hub holds no github.com App
// key, so a hub without one makes no extra GitHub call.
func (s *HubServer) newSelfServiceAppProof(checker *selfServiceOwnershipChecker, token string) *selfServiceAppProof {
	keys := s.selfServiceAppKeys()
	if len(keys) == 0 {
		return nil
	}
	return &selfServiceAppProof{s: s, checker: checker, token: token, keys: keys}
}

// selfServiceAppKeys is the App keys of this hub's github.com clusters, in
// app ID order. The ownership proof only talks to github.com, so an App
// declared for a GitHub Enterprise host is never tried.
func (s *HubServer) selfServiceAppKeys() []fleetAppKey {
	if s == nil {
		return nil
	}
	ids := make(map[int64]bool)
	for _, c := range s.clusters {
		if c.GitHubAppID == 0 || c.GitHubAppID == config.EnterpriseGitHubAppID {
			continue
		}
		if api := strings.TrimSpace(c.GitHubAPIURL); api != "" && strings.TrimSuffix(api, "/") != config.DefaultGitHubAPIURL {
			continue
		}
		ids[c.GitHubAppID] = true
	}
	if len(ids) == 0 {
		return nil
	}
	var keys []fleetAppKey
	for appID, key := range s.appKeysByAppID() {
		if ids[appID] {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b fleetAppKey) int { return cmp.Compare(a.AppID, b.AppID) })
	return keys
}

// repoAdmin asks whether the signed-in account administers owner/repo.
func (p *selfServiceAppProof) repoAdmin(ctx context.Context, owner, repo string) (selfServiceAppVerdict, int64, error) {
	login, err := p.signedInLogin(ctx)
	if err != nil {
		return selfServiceAppNoVerdict, 0, err
	}
	var lastErr error
	var lastAppID int64
	for _, key := range p.keys {
		app, err := ghauth.NewAppAuthFromPEM(key.AppID, 0, []byte(key.PrivateKey), p.s.logger, p.checker.apiBase)
		if err != nil {
			p.s.logger.Warn("self-service registration: hub GitHub App key unusable", "app_id", key.AppID, "error", err)
			continue
		}
		installationID, err := app.RepositoryInstallationIDFresh(ctx, owner, repo)
		if errors.Is(err, ghauth.ErrNoInstallationForOrg) {
			continue
		}
		if err != nil {
			lastErr, lastAppID = err, key.AppID
			continue
		}
		app.AdoptInstallationID(installationID)
		instToken, _, err := app.MintInstallationToken(ctx, &gh.InstallationTokenOptions{
			Repositories: []string{repo},
			Permissions:  &gh.InstallationPermissions{Metadata: gh.Ptr("read")},
		})
		if err != nil {
			return selfServiceAppNoVerdict, key.AppID, err
		}
		permission, err := p.checker.collaboratorPermission(ctx, instToken, owner, repo, login)
		if err != nil {
			return selfServiceAppNoVerdict, key.AppID, err
		}
		if permission == selfServiceAppPermissionAdmin {
			return selfServiceAppAdmin, key.AppID, nil
		}
		if permission == "none" || permission == "" {
			// Do not reveal whether an inaccessible private repo has the App.
			return selfServiceAppNoVerdict, key.AppID, nil
		}
		return selfServiceAppNotAdmin, key.AppID, nil
	}
	return selfServiceAppNoVerdict, lastAppID, lastErr
}

// signedInLogin is the GitHub login the stored sign-in token belongs to. A
// scopeless token can always read GET /user.
func (p *selfServiceAppProof) signedInLogin(ctx context.Context) (string, error) {
	if p.resolved {
		if p.login == "" {
			return "", errors.New("GitHub did not name the account of the stored sign-in token")
		}
		return p.login, nil
	}
	p.resolved = true
	who, err := p.checker.tokenUser(ctx, p.token)
	if err != nil {
		return "", err
	}
	if who.status != http.StatusOK || who.login == "" {
		return "", fmt.Errorf("GitHub did not name the account of the stored sign-in token (HTTP %d)", who.status)
	}
	p.login = who.login
	return p.login, nil
}

// collaboratorPermission reads login's base role on owner/repo
// (GET /repos/{owner}/{repo}/collaborators/{login}/permission) with an App
// installation token. Anything but a 200 naming login is an error: the App
// path then has no verdict and the stored-token refusal stands.
func (c *selfServiceOwnershipChecker) collaboratorPermission(ctx context.Context, token, owner, repo, login string) (string, error) {
	u, err := url.JoinPath(c.apiBase, "repos", owner, repo, "collaborators", login, "permission")
	if err != nil {
		return "", fmt.Errorf("build GitHub permission URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", fmt.Errorf("build GitHub permission check: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub permission check failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, selfServiceOwnershipErrorBodyLimit))
		return "", fmt.Errorf("GitHub permission check returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Permission string `json:"permission"`
		User       struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode GitHub permission check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(payload.User.Login), login) {
		return "", errors.New("GitHub permission check answered for another account")
	}
	return strings.TrimSpace(payload.Permission), nil
}
