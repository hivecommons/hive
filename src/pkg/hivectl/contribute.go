package hivectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The contributor-hub half of the named hive profiles (#8097).
//
// profiles.go owns the FILE; this file owns the two things a surface has to do
// to the hub itself — register with one, and ask whether one is answering —
// plus the `gh` lookup that names the contributor.
//
// They live in pkg/hivectl rather than in pkg/hivectl/commands because there
// are now TWO surfaces over the same operations: `hivectl hives` and the TUI's
// Hives pane (#8128). pkg/tui cannot import pkg/hivectl/commands — commands
// imports pkg/tui for the `tui` subcommand — so anything both surfaces need has
// to sit here, which is also the only way "no second implementation" is a
// property of the code rather than a promise in a review comment.

// Registration is a contributor hub's answer to a register call.
type Registration struct {
	RegistrationToken string `json:"registration_token"`
	ContributorID     string `json:"contributor_id"`
	Message           string `json:"message"`
}

// RegistrationClient names the tool a registration is made through
// (hivecommons/hive#24544). The hub stores the first registration's client on
// the contributor record and shows the hive owner a count per client. It is
// self-reported and only a measurement: it changes no trust or admission
// decision, and a hub stores a malformed value as "unknown" rather than
// refusing the registration.
type RegistrationClient struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// registrationRequest is the body hivectl POSTs to /api/contribute/register.
// It mirrors the hub-side decode (dashboard's contributeRegisterRequest); the
// wire-mirror parity gate holds the two in step. The hub accepts two fields
// hivectl never sends (force, invite), which the gate's baseline records.
type registrationRequest struct {
	GitHubUsername string             `json:"github_username"`
	Client         RegistrationClient `json:"client"`
}

// Registration client names the hive's own surfaces send.
const (
	ClientHivectl    = "hivectl"
	ClientTerminalUI = "terminal-ui"
	ClientWeb        = "web"
)

// Environment variables an outside tool driving hivectl sets to name itself
// instead of hivectl. A --client-name / --client-version flag wins over them.
const (
	ClientNameEnv    = "HIVE_CLIENT_NAME"
	ClientVersionEnv = "HIVE_CLIENT_VERSION"
)

// ResolveRegistrationClient picks the client a registration names: the
// explicit name/version (flags) first, then HIVE_CLIENT_NAME /
// HIVE_CLIENT_VERSION, then fallback for the name. Each field resolves on its
// own; the version stays empty when neither source sets it.
func ResolveRegistrationClient(name, version, fallback string) RegistrationClient {
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSpace(os.Getenv(ClientNameEnv))
	}
	if name == "" {
		name = fallback
	}
	version = strings.TrimSpace(version)
	if version == "" {
		version = strings.TrimSpace(os.Getenv(ClientVersionEnv))
	}
	return RegistrationClient{Name: name, Version: version}
}

// ErrContributorNotRegistered is returned by Reissue when the authenticated
// GitHub identity does not have a contributor profile on that hub.
var ErrContributorNotRegistered = errors.New("not registered as a contributor")

// defaultRegisterTimeout bounds a registration POST when the caller has no
// timeout of its own.
const defaultRegisterTimeout = 15 * time.Second

// defaultProbeTimeout bounds a reachability probe when the caller has no
// timeout of its own.
const defaultProbeTimeout = 10 * time.Second

// Register performs the registration half of `just contribute-setup`:
// POST <hubHTTPBase>/api/contribute/register with a GitHub username and the
// client the registration is made through (a zero client sends "hivectl").
//
// SECURITY (#4408, H7/CWE-522): no Authorization header and no GitHub PAT is
// sent. The hub URL can come from a registry entry, so forwarding a token here
// would let a poisoned registry harvest it. The endpoint identifies the
// contributor by github_username alone and ignores bearer credentials — the
// same contract `just contribute-setup` relies on.
//
// An empty RegistrationToken in a 2xx answer is the "already registered"
// case, which is correct and deliberate on the hub's side: register is
// unauthenticated, so it must never hand an existing contributor's token to
// whoever POSTs their username. Callers turn that into guidance; it is not an
// error here because the hub's own message is part of the answer.
func Register(ctx context.Context, hubHTTPBase, githubUser string, client RegistrationClient, timeout time.Duration) (Registration, error) {
	if timeout <= 0 {
		timeout = defaultRegisterTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if strings.TrimSpace(client.Name) == "" {
		client.Name = ClientHivectl
	}
	body, err := json.Marshal(registrationRequest{GitHubUsername: githubUser, Client: client})
	if err != nil {
		return Registration{}, fmt.Errorf("encode registration request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubHTTPBase+"/api/contribute/register", bytes.NewReader(body))
	if err != nil {
		return Registration{}, fmt.Errorf("build registration request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Registration{}, fmt.Errorf("register with %s failed: %w\n  is the hub reachable? try: curl -sf %s/api/contribute/status", hubHTTPBase, err, hubHTTPBase)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Registration{}, fmt.Errorf("read registration response from %s: %w", hubHTTPBase, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Registration{}, fmt.Errorf("register with %s returned HTTP %d: %s", hubHTTPBase, resp.StatusCode, truncateForMessage(string(payload)))
	}
	var reg Registration
	if err := json.Unmarshal(payload, &reg); err != nil {
		return Registration{}, fmt.Errorf("hub %s returned a non-JSON registration response: %s", hubHTTPBase, truncateForMessage(string(payload)))
	}
	return reg, nil
}

// Reissue asks a contributor hub to rotate the caller's registration token.
//
// Unlike Register, this endpoint intentionally sends a GitHub token: the hub
// validates it with GitHub and only reissues for the matching contributor.
func Reissue(ctx context.Context, hubHTTPBase, githubToken string, timeout time.Duration) (Registration, error) {
	if timeout <= 0 {
		timeout = defaultRegisterTimeout
	}
	token := strings.TrimSpace(githubToken)
	if token == "" {
		return Registration{}, errors.New("GitHub token is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubHTTPBase+"/api/contribute/reissue-token", nil)
	if err != nil {
		return Registration{}, fmt.Errorf("build token reissue request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Registration{}, fmt.Errorf("reissue token with %s failed: %w\n  is the hub reachable? try: curl -sf %s/api/contribute/status", hubHTTPBase, err, hubHTTPBase)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Registration{}, fmt.Errorf("read token reissue response from %s: %w", hubHTTPBase, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return Registration{}, fmt.Errorf("%w on %s: %s", ErrContributorNotRegistered, hubHTTPBase, truncateForMessage(string(payload)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Registration{}, fmt.Errorf("reissue token with %s returned HTTP %d: %s", hubHTTPBase, resp.StatusCode, truncateForMessage(string(payload)))
	}
	var reg Registration
	if err := json.Unmarshal(payload, &reg); err != nil {
		return Registration{}, fmt.Errorf("hub %s returned a non-JSON token reissue response: %s", hubHTTPBase, truncateForMessage(string(payload)))
	}
	if strings.TrimSpace(reg.RegistrationToken) == "" {
		return Registration{}, fmt.Errorf("hub %s returned no registration token while reissuing", hubHTTPBase)
	}
	return reg, nil
}

// ProbeHub reports whether the hub answered its contributor status endpoint.
//
// Any failure — DNS, TLS, timeout, non-2xx — is "not reachable". This is a
// convenience column, not a diagnostic: the operator's next step is the same
// either way, and collapsing every failure into one boolean is what lets a
// caller render the column without deciding which failures deserve their own
// word.
func ProbeHub(ctx context.Context, hub string, timeout time.Duration) bool {
	base, err := HubHTTPBase(hub)
	if err != nil {
		return false
	}
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/contribute/status", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// RunGH executes the `gh` CLI and returns its combined output.
//
// It is a package VAR so tests can replace the subprocess. Production callers
// never reassign it.
var RunGH = func(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = withoutGitHubToken(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// withoutGitHubToken strips GITHUB_TOKEN and GH_TOKEN from an environment.
//
// `gh` prefers those variables over its own stored credential, so inheriting
// one from the calling shell would silently act as a DIFFERENT identity than
// the one the contributor signed in as — and, on a CI runner, as the workflow's
// ambient token. Stripping them makes `gh auth` the single source of who we
// are.
func withoutGitHubToken(env []string) []string {
	out := env[:0]
	for _, kv := range env {
		if strings.HasPrefix(kv, "GITHUB_TOKEN=") || strings.HasPrefix(kv, "GH_TOKEN=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// GitHubLogin names the signed-in GitHub user.
//
// A sign-in stored by `hivectl contribute github-sign-in` (#24539) wins and is
// re-verified with GitHub, so an expired or revoked one surfaces here as the
// GitHub login hold rather than later as a confusing hub error. Without one,
// it asks the already-installed gh CLI, as contribute-setup does. Every
// failure path names the way forward, because "could not determine your
// GitHub login" on its own leaves an operator with nothing to do about it.
func GitHubLogin(ctx context.Context) (string, error) {
	stored, err := storedGitHubSignIn()
	if err != nil {
		return "", err
	}
	if stored != nil {
		signIn, err := VerifyGitHubToken(ctx, stored.Token)
		if errors.Is(err, ErrGitHubSignInRejected) {
			return "", githubSignInHold(err)
		}
		if err != nil {
			return "", err
		}
		return signIn.Login, nil
	}
	out, err := RunGH(ctx, "api", "user", "--jq", ".login")
	if err != nil {
		return "", fmt.Errorf("could not determine your GitHub login from 'gh' (%w)\n  pass --github-user <login>, or sign in with: gh auth login --web --scopes repo,read:org", err)
	}
	user := strings.TrimSpace(out)
	if user == "" {
		return "", errors.New("'gh api user' returned no login; pass --github-user <login>")
	}
	return user, nil
}

// GitHubToken returns the operator's GitHub token: the stored sign-in when
// there is one, else gh's — the same identity source as GitHubLogin.
func GitHubToken(ctx context.Context) (string, error) {
	stored, err := storedGitHubSignIn()
	if err != nil {
		return "", err
	}
	if stored != nil {
		return stored.Token, nil
	}
	out, err := RunGH(ctx, "auth", "token")
	if err != nil {
		return "", fmt.Errorf("could not read your GitHub token from 'gh' (%w)\n  sign in with: gh auth login --web --scopes repo,read:org", err)
	}
	token := strings.TrimSpace(out)
	if token == "" {
		return "", errors.New("'gh auth token' returned no token; sign in with: gh auth login --web --scopes repo,read:org")
	}
	return token, nil
}

func truncateForMessage(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
