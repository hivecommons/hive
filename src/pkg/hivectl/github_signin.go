package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// A GitHub sign-in handed to hivectl by another client (#24539).
//
// The contributor flow used to take its GitHub identity and token only from
// the `gh` CLI. A desktop client can run GitHub's browser sign-in itself, but
// writing the result into gh's own config would make it a second writer of
// another tool's files. Instead it pipes the token to `hivectl contribute
// github-sign-in --stdin`, and hivectl stores it in hive's own config
// directory, in the two forms the relay launch already consumes:
//
//   - gh/hosts.yml — a gh-format credential file the launcher mounts as the
//     container's ~/.config/gh in place of the host's, so the in-container gh
//     finds it unchanged;
//   - gh-auth.env — GH_TOKEN=<token>, the file contribute-setup writes from gh
//     and every launcher sources.
//
// GitHubLogin and GitHubToken prefer this stored sign-in and fall back to gh
// when there is none, so a machine with gh and no stored sign-in behaves
// exactly as before.

const (
	githubSignInDirName   = "gh"
	githubHostsFileName   = "hosts.yml"
	githubAuthEnvFileName = "gh-auth.env"
	githubAuthEnvBackup   = "gh-auth.env.pre-signin"
	githubHost            = "github.com"
)

// GitHubAPIBase is the GitHub REST API a sign-in is verified against. It is a
// package VAR so tests can point it at a fake server; production callers
// never reassign it.
var GitHubAPIBase = "https://api.github.com"

// RequiredGitHubScopes are the OAuth scopes the contributor flow needs: the
// ones `gh auth login --web --scopes repo,read:org` requests.
var RequiredGitHubScopes = []string{"repo", "read:org"}

// ErrGitHubSignInRejected reports that GitHub refused the token: it is
// malformed, expired or revoked. For a stored sign-in this is the GitHub login
// hold — the contributor has to sign in again.
var ErrGitHubSignInRejected = errors.New("GitHub rejected the token (it is invalid, expired or revoked)")

// defaultGitHubVerifyTimeout bounds the GET /user verification when the
// caller's context has no deadline of its own.
const defaultGitHubVerifyTimeout = 15 * time.Second

// GitHubSignIn is a verified GitHub user token's identity. It never carries
// the token, so it is safe to print in any output format.
type GitHubSignIn struct {
	OK        bool       `json:"ok" yaml:"ok"`
	Login     string     `json:"login" yaml:"login"`
	Scopes    []string   `json:"scopes" yaml:"scopes"`
	ExpiresAt *time.Time `json:"expires_at" yaml:"expires_at"`
}

// MissingGitHubScopesError reports a token that authenticates but lacks a
// scope the contributor flow needs.
type MissingGitHubScopesError struct {
	Login   string
	Missing []string
	Granted []string
}

func (e *MissingGitHubScopesError) Error() string {
	granted := "none"
	if len(e.Granted) > 0 {
		granted = strings.Join(e.Granted, ", ")
	}
	return fmt.Sprintf("the GitHub token for %s is missing the scope(s) %s (granted: %s); sign in again requesting the scopes %s",
		e.Login, strings.Join(e.Missing, ", "), granted, strings.Join(RequiredGitHubScopes, ","))
}

// VerifyGitHubToken asks GitHub who the token belongs to and checks it carries
// RequiredGitHubScopes. A 401 is ErrGitHubSignInRejected. The token is sent
// only to GitHubAPIBase and never appears in a returned error.
func VerifyGitHubToken(ctx context.Context, token string) (GitHubSignIn, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultGitHubVerifyTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(GitHubAPIBase, "/")+"/user", nil)
	if err != nil {
		return GitHubSignIn{}, fmt.Errorf("build the GitHub verification request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	client := &http.Client{
		// The token goes to GitHubAPIBase or nowhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return GitHubSignIn{}, fmt.Errorf("could not reach GitHub to verify the sign-in: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return GitHubSignIn{}, ErrGitHubSignInRejected
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return GitHubSignIn{}, fmt.Errorf("GitHub answered %d to the sign-in check: %s", resp.StatusCode, truncateForMessage(strings.ReplaceAll(string(body), token, "[REDACTED]")))
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &user); err != nil || strings.TrimSpace(user.Login) == "" {
		return GitHubSignIn{}, errors.New("GitHub's answer to the sign-in check named no login")
	}
	result := GitHubSignIn{
		OK:     true,
		Login:  strings.TrimSpace(user.Login),
		Scopes: parseOAuthScopes(resp.Header.Get("X-OAuth-Scopes")),
	}
	if raw := strings.TrimSpace(resp.Header.Get("GitHub-Authentication-Token-Expiration")); raw != "" {
		if at, err := time.Parse("2006-01-02 15:04:05 MST", raw); err == nil {
			at = at.UTC()
			result.ExpiresAt = &at
		}
	}
	if missing := missingGitHubScopes(result.Scopes); len(missing) > 0 {
		return GitHubSignIn{}, &MissingGitHubScopesError{Login: result.Login, Missing: missing, Granted: result.Scopes}
	}
	return result, nil
}

// parseOAuthScopes splits GitHub's comma-separated X-OAuth-Scopes header into
// a sorted list. An absent header (a token without classic OAuth scopes) is an
// empty, non-nil list so JSON shows [] rather than null.
func parseOAuthScopes(header string) []string {
	scopes := []string{}
	for _, s := range strings.Split(header, ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	sort.Strings(scopes)
	return scopes
}

// missingGitHubScopes lists the RequiredGitHubScopes not covered by granted.
// GitHub's scope hierarchy applies: write:org and admin:org include read:org.
func missingGitHubScopes(granted []string) []string {
	have := map[string]bool{}
	for _, s := range granted {
		have[s] = true
	}
	if have["write:org"] || have["admin:org"] {
		have["read:org"] = true
	}
	var missing []string
	for _, s := range RequiredGitHubScopes {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

// ghHostsFile is the subset of gh's hosts.yml that a token-only sign-in
// needs. Both the legacy top-level fields and the multi-account users map are
// written, matching what `gh auth login --insecure-storage` produces, so old
// and new gh releases in the container read it.
type ghHostsFile map[string]ghHostEntry

type ghHostEntry struct {
	Users       map[string]ghHostUser `yaml:"users,omitempty"`
	OAuthToken  string                `yaml:"oauth_token"`
	User        string                `yaml:"user"`
	GitProtocol string                `yaml:"git_protocol,omitempty"`
}

type ghHostUser struct {
	OAuthToken string `yaml:"oauth_token"`
}

// GitHubSignInDir is the hive-owned gh config directory holding a stored
// sign-in's hosts.yml.
func (s *ProfileStore) GitHubSignInDir() string { return filepath.Join(s.dir, githubSignInDirName) }

func (s *ProfileStore) githubHostsPath() string {
	return filepath.Join(s.GitHubSignInDir(), githubHostsFileName)
}

// GitHubAuthEnvPath is gh-auth.env, the GH_TOKEN file the relay launchers
// source.
func (s *ProfileStore) GitHubAuthEnvPath() string { return filepath.Join(s.dir, githubAuthEnvFileName) }

// SaveGitHubSignIn stores a verified token owner-only (0600 files in a 0700
// directory): gh/hosts.yml for the container's gh, and gh-auth.env for the
// launchers. Verification is the caller's job — see VerifyGitHubToken.
func (s *ProfileStore) SaveGitHubSignIn(login, token string) error {
	// The launcher sources gh-auth.env as shell code. Only allow literal,
	// unquoted assignment characters; never include the token in the error.
	if token == "" || strings.ContainsFunc(token, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.')
	}) {
		return ErrGitHubSignInRejected
	}
	// Both credential files change together, so hold the profile lock to keep
	// a concurrent sign-in or sign-out from interleaving between them.
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	dir := s.GitHubSignInDir()
	if err := os.MkdirAll(dir, profilesDirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, profilesDirMode); err != nil {
		return fmt.Errorf("restrict permissions on %s: %w", dir, err)
	}
	hosts, err := yaml.Marshal(ghHostsFile{githubHost: {
		Users:       map[string]ghHostUser{login: {OAuthToken: token}},
		OAuthToken:  token,
		User:        login,
		GitProtocol: "https",
	}})
	if err != nil {
		return fmt.Errorf("encode %s: %w", s.githubHostsPath(), err)
	}
	env, err := os.ReadFile(s.GitHubAuthEnvPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", s.GitHubAuthEnvPath(), err)
	}
	// A replacement sign-in must not back up its predecessor's token.
	// If hosts.yml is unreadable, leave any existing backup intact.
	if err == nil {
		stored, loadErr := s.LoadGitHubSignIn()
		if loadErr == nil && (stored == nil || strings.TrimSpace(string(env)) != "GH_TOKEN="+stored.Token) {
			if err := s.writeFile(filepath.Join(dir, githubAuthEnvBackup), "gh-auth-backup-*.tmp", env); err != nil {
				return err
			}
		}
	}
	if err := s.writeFile(s.githubHostsPath(), "gh-hosts-*.yml.tmp", hosts); err != nil {
		return err
	}
	return s.writeFile(s.GitHubAuthEnvPath(), "gh-auth-*.env.tmp", []byte("GH_TOKEN="+token+"\n"))
}

// StoredGitHubSignIn is a sign-in read back from gh/hosts.yml.
type StoredGitHubSignIn struct {
	Login string
	Token string
}

// LoadGitHubSignIn reads the stored sign-in. It returns nil, nil when there is
// none, which is the "use gh" case.
func (s *ProfileStore) LoadGitHubSignIn() (*StoredGitHubSignIn, error) {
	data, err := os.ReadFile(s.githubHostsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the stored GitHub sign-in %s: %w", s.githubHostsPath(), err)
	}
	var hosts ghHostsFile
	if err := yaml.Unmarshal(data, &hosts); err != nil {
		return nil, fmt.Errorf("the stored GitHub sign-in %s is not valid YAML; sign in again or remove it with 'hivectl contribute github-sign-out'", s.githubHostsPath())
	}
	entry := hosts[githubHost]
	token := strings.TrimSpace(entry.OAuthToken)
	if token == "" {
		if u, ok := entry.Users[entry.User]; ok {
			token = strings.TrimSpace(u.OAuthToken)
		}
	}
	if token == "" {
		return nil, fmt.Errorf("the stored GitHub sign-in %s holds no token; sign in again or remove it with 'hivectl contribute github-sign-out'", s.githubHostsPath())
	}
	return &StoredGitHubSignIn{Login: strings.TrimSpace(entry.User), Token: token}, nil
}

// RemoveGitHubSignIn deletes the stored sign-in. If gh-auth.env still holds
// its token, restore the previous launcher credentials or remove the file
// when there was no backup. A file replaced by contribute-setup is left alone.
func (s *ProfileStore) RemoveGitHubSignIn() (bool, error) {
	unlock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	stored, loadErr := s.LoadGitHubSignIn()
	if stored == nil && loadErr == nil {
		return false, nil
	}
	backupPath := filepath.Join(s.GitHubSignInDir(), githubAuthEnvBackup)
	if stored != nil {
		data, err := os.ReadFile(s.GitHubAuthEnvPath())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("read %s: %w", s.GitHubAuthEnvPath(), err)
		}
		if err == nil && strings.TrimSpace(string(data)) == "GH_TOKEN="+stored.Token {
			if err := os.Rename(backupPath, s.GitHubAuthEnvPath()); errors.Is(err, os.ErrNotExist) {
				if err := os.Remove(s.GitHubAuthEnvPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
					return false, fmt.Errorf("remove %s: %w", s.GitHubAuthEnvPath(), err)
				}
			} else if err != nil {
				return false, fmt.Errorf("restore %s: %w", s.GitHubAuthEnvPath(), err)
			}
		}
	}
	if err := os.Remove(backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove %s: %w", backupPath, err)
	}
	if err := os.Remove(s.githubHostsPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove %s: %w", s.githubHostsPath(), err)
	}
	// The directory is hive's own; drop it when the sign-in was all it held.
	_ = os.Remove(s.GitHubSignInDir())
	return true, nil
}

// storedGitHubSignIn loads the sign-in from the default contributor config
// directory. No resolvable directory means no stored sign-in.
func storedGitHubSignIn() (*StoredGitHubSignIn, error) {
	store, err := DefaultProfileStore()
	if err != nil {
		return nil, nil
	}
	return store.LoadGitHubSignIn()
}

// githubSignInHold wraps a rejected stored sign-in into the GitHub login hold:
// the error names both ways forward.
func githubSignInHold(err error) error {
	return fmt.Errorf("GitHub login hold: your stored GitHub sign-in no longer works (%w)\n  sign in again with: hivectl contribute github-sign-in --stdin\n  or remove it to use gh instead: hivectl contribute github-sign-out", err)
}
