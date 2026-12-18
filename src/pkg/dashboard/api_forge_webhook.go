package dashboard

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// GitLab and Gitea webhook receivers (hivecommons/hive#22087), the
// non-GitHub analogue of api_github_webhook.go. A verified delivery for a
// repo this hive manages wakes the governor cycle through the same
// debounced WebhookWake hook the GitHub receiver uses, so a GitLab or Gitea
// hive reacts to a pushed fix or a new merge request within the wake
// debounce instead of waiting for the full poll interval.
//
// The receivers are deliberately smaller than the GitHub one: the PR-cache
// invalidation, claim ledger and tracker refresh the GitHub receiver drives
// are GitHub-client machinery, and a forge-only hive enumerates through the
// pkg/forge adapters each cycle anyway. What a wake needs is exactly what is
// implemented here: fail-closed secret verification, then the wake.
//
// Secrets are env vars named by config, never values in hive.yaml:
//
//	gitlab.webhook_secret_env  (default GITLAB_WEBHOOK_SECRET)  - the shared
//	    secret GitLab sends back in X-Gitlab-Token on every delivery
//	gitea.webhook_secret_env   (default GITEA_WEBHOOK_SECRET)   - the secret
//	    Gitea HMAC-signs each delivery with (X-Gitea-Signature)
const (
	// gitlabWebhookPath is the PUBLIC path GitLab posts webhook deliveries
	// to. Not actually open: the handler fails closed without
	// gitlab.webhook_secret_env's env var and verifies the X-Gitlab-Token
	// header against it.
	gitlabWebhookPath = "/api/webhook/gitlab"
	// giteaWebhookPath is the PUBLIC path Gitea posts webhook deliveries
	// to. Not actually open: the handler fails closed without
	// gitea.webhook_secret_env's env var and verifies the HMAC
	// X-Gitea-Signature over the raw body against it.
	giteaWebhookPath = "/api/webhook/gitea"

	// gitlabTokenHeader carries the configured shared secret on every
	// GitLab webhook delivery. GitLab sends the secret verbatim rather than
	// signing the body, so the check is a constant-time equality.
	gitlabTokenHeader = "X-Gitlab-Token" // #nosec G101 -- an HTTP header name, not a credential.
	// gitlabEventHeader names the delivery kind, e.g. "Merge Request Hook".
	gitlabEventHeader = "X-Gitlab-Event"
	// giteaSignatureHeader carries the hex HMAC-SHA256 of the raw body.
	giteaSignatureHeader = "X-Gitea-Signature"
	// giteaEventHeader names the delivery kind, e.g. "pull_request".
	giteaEventHeader = "X-Gitea-Event"

	// forgeWebhookMaxBodyBytes bounds a delivery body, like the GitHub
	// receiver's githubWebhookMaxBodyBytes.
	forgeWebhookMaxBodyBytes = 1 << 20
)

// gitlabWakeKinds are the payload object_kind values that change work state
// the next eval cycle should see: a new or updated issue or merge request, a
// comment (a review, a needs-human report), or a push to a watched branch.
// Anything else (member, group, system hooks) leaves the cycle paced as it
// was.
var gitlabWakeKinds = map[string]bool{
	"issue":         true,
	"merge_request": true,
	"note":          true,
	"push":          true,
}

// giteaWakeEvents are the X-Gitea-Event values that change work state, the
// Gitea spelling of gitlabWakeKinds.
var giteaWakeEvents = map[string]bool{
	"issues":        true,
	"pull_request":  true,
	"issue_comment": true,
	"push":          true,
}

func (s *Server) registerForgeWebhookRoutes() {
	s.mux.HandleFunc("POST "+gitlabWebhookPath, s.handleGitLabWebhook)
	s.mux.HandleFunc("POST "+giteaWebhookPath, s.handleGiteaWebhook)
}

// forgeWebhookSecret returns the configured webhook secret for kind, or ""
// when no config or no secret is set. Both receivers fail closed on "".
func (s *Server) forgeWebhookSecret(kind string) string {
	if s.deps == nil || s.deps.Config == nil {
		return ""
	}
	switch kind {
	case config.ForgeGitLab:
		return s.deps.Config.GitLab.WebhookSecret()
	case config.ForgeGitea:
		return s.deps.Config.Gitea.WebhookSecret()
	}
	return ""
}

// handleGitLabWebhook verifies a GitLab webhook delivery and wakes the
// governor when it changed work state on a managed repo. Deliveries for
// repositories this hive does not manage are ignored, like the GitHub
// receiver's unknown-repository path.
func (s *Server) handleGitLabWebhook(w http.ResponseWriter, r *http.Request) {
	body, ok := s.readForgeWebhookBody(w, r)
	if !ok {
		return
	}
	secret := s.forgeWebhookSecret(config.ForgeGitLab)
	if secret == "" {
		s.forgeWebhookNoSecret(gitlabWebhookPath, "gitlab.webhook_secret_env (default "+config.DefaultGitLabWebhookSecretEnv+")")
		jsonError(w, "webhooks disabled: no secret configured", http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(gitlabTokenHeader)), []byte(secret)) != 1 {
		s.webhookLogger().Warn("gitlab webhook token verification failed", "event", r.Header.Get(gitlabEventHeader))
		jsonError(w, "invalid token", http.StatusUnauthorized)
		return
	}
	var p gitlabWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		jsonError(w, "invalid webhook payload", http.StatusBadRequest)
		return
	}
	cfg := s.forgeWebhookConfig()
	if !forgeWebhookRepoManaged(cfg, p.Project.PathWithNamespace) {
		jsonResponse(w, map[string]any{"status": "ignored", "reason": "unknown repository", "event": p.ObjectKind})
		return
	}
	reason, ok := p.wakeReason()
	if !ok || s.deps == nil || s.deps.WebhookWake == nil {
		jsonResponse(w, map[string]any{"status": "ok", "event": p.ObjectKind, "repo": p.Project.PathWithNamespace})
		return
	}
	s.deps.WebhookWake(reason)
	jsonResponse(w, map[string]any{"status": "ok", "event": p.ObjectKind, "repo": p.Project.PathWithNamespace, "wake": reason})
}

// handleGiteaWebhook verifies a Gitea webhook delivery and wakes the governor
// when it changed work state on a managed repo.
func (s *Server) handleGiteaWebhook(w http.ResponseWriter, r *http.Request) {
	body, ok := s.readForgeWebhookBody(w, r)
	if !ok {
		return
	}
	secret := s.forgeWebhookSecret(config.ForgeGitea)
	if secret == "" {
		s.forgeWebhookNoSecret(giteaWebhookPath, "gitea.webhook_secret_env (default "+config.DefaultGiteaWebhookSecretEnv+")")
		jsonError(w, "webhooks disabled: no secret configured", http.StatusServiceUnavailable)
		return
	}
	if !verifyGiteaWebhookSignature(body, r.Header.Get(giteaSignatureHeader), secret) {
		s.webhookLogger().Warn("gitea webhook signature verification failed", "event", r.Header.Get(giteaEventHeader))
		jsonError(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	var p giteaWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		jsonError(w, "invalid webhook payload", http.StatusBadRequest)
		return
	}
	cfg := s.forgeWebhookConfig()
	if !forgeWebhookRepoManaged(cfg, p.Repository.FullName) {
		jsonResponse(w, map[string]any{"status": "ignored", "reason": "unknown repository", "event": r.Header.Get(giteaEventHeader)})
		return
	}
	reason, ok := p.wakeReason(r.Header.Get(giteaEventHeader))
	if !ok || s.deps == nil || s.deps.WebhookWake == nil {
		jsonResponse(w, map[string]any{"status": "ok", "event": r.Header.Get(giteaEventHeader), "repo": p.Repository.FullName})
		return
	}
	s.deps.WebhookWake(reason)
	jsonResponse(w, map[string]any{"status": "ok", "event": r.Header.Get(giteaEventHeader), "repo": p.Repository.FullName, "wake": reason})
}

// readForgeWebhookBody reads a bounded delivery body and answers the request
// itself on failure.
func (s *Server) readForgeWebhookBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, forgeWebhookMaxBodyBytes))
	if err != nil {
		jsonError(w, "failed to read body", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

// forgeWebhookNoSecret warns once per process about a receiver that cannot
// verify anything, so a misconfigured forge hive learns why its webhooks are
// refused without log spam per delivery.
func (s *Server) forgeWebhookNoSecret(path, setting string) {
	msg := "forge webhook rejected: no webhook secret configured (set " + setting + ")"
	s.webhookNoSecretOnce.Do(func() {
		s.webhookLogger().Warn(msg, "path", path)
	})
}

// forgeWebhookConfig is the config the managed-repo check reads, nil-safe.
func (s *Server) forgeWebhookConfig() *config.Config {
	if s.deps == nil {
		return nil
	}
	return s.deps.Config
}

// forgeWebhookRepoManaged reports whether repo (a GitLab
// path_with_namespace or a Gitea full_name) is one this hive manages: the
// same owner/name match the GitHub receiver applies, over the configured
// repos and repo_policies entries. An empty configuration manages nothing,
// so every delivery is ignored rather than waking on unmanaged traffic.
func forgeWebhookRepoManaged(cfg *config.Config, repo string) bool {
	if cfg == nil {
		return false
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return false
	}
	org := strings.TrimSpace(cfg.Project.Org)
	names := append([]string{}, cfg.Project.Repos...)
	for _, rp := range cfg.Project.RepoPolicies {
		names = append(names, rp.Repo)
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if owner, rest, ok := strings.Cut(name, "/"); ok {
			if rest != "" && strings.EqualFold(owner+"/"+rest, repo) {
				return true
			}
			continue
		}
		if org != "" {
			if strings.EqualFold(org+"/"+name, repo) {
				return true
			}
			continue
		}
		if strings.EqualFold(name, repo) {
			return true
		}
	}
	return false
}

// gitlabWebhookPayload is the subset of a GitLab webhook delivery the wake
// path reads. object_kind picks the delivery family; project names the repo;
// object_attributes carries the item (an issue or merge request) and, for a
// note, the commented item is reachable through its own fields.
type gitlabWebhookPayload struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		IID    int    `json:"iid"`
		Action string `json:"action"`
	} `json:"object_attributes"`
	Issue struct {
		IID int `json:"iid"`
	} `json:"issue"`
	MergeRequest struct {
		IID int `json:"iid"`
	} `json:"merge_request"`
}

// wakeReason names the delivery for the wake log line, mirroring
// webhookWakeReason's shape (event, repo, item). It reports false for a
// delivery kind that never changes work state.
func (p gitlabWebhookPayload) wakeReason() (string, bool) {
	if !gitlabWakeKinds[p.ObjectKind] {
		return "", false
	}
	item := ""
	switch p.ObjectKind {
	case "merge_request":
		if p.ObjectAttributes.IID > 0 {
			item = " !" + strconv.Itoa(p.ObjectAttributes.IID)
		}
	case "note":
		if p.MergeRequest.IID > 0 {
			item = " !" + strconv.Itoa(p.MergeRequest.IID)
		} else if p.Issue.IID > 0 {
			item = " #" + strconv.Itoa(p.Issue.IID)
		}
	case "issue":
		if p.ObjectAttributes.IID > 0 {
			item = " #" + strconv.Itoa(p.ObjectAttributes.IID)
		}
	}
	return "gitlab " + p.ObjectKind + " " + p.Project.PathWithNamespace + item, true
}

// giteaWebhookPayload is the subset of a Gitea webhook delivery the wake path
// reads. The event family arrives in the X-Gitea-Event header, not the body.
type giteaWebhookPayload struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue struct {
		Number int `json:"number"`
	} `json:"issue"`
	PullRequest struct {
		Number int `json:"number"`
	} `json:"pull_request"`
}

// wakeReason is gitlabWebhookPayload.wakeReason for Gitea's event naming.
func (p giteaWebhookPayload) wakeReason(event string) (string, bool) {
	if !giteaWakeEvents[event] {
		return "", false
	}
	item := ""
	switch event {
	case "pull_request":
		if p.PullRequest.Number > 0 {
			item = " #" + strconv.Itoa(p.PullRequest.Number)
		}
	case "issues", "issue_comment":
		if p.Issue.Number > 0 {
			item = " #" + strconv.Itoa(p.Issue.Number)
		}
	}
	return "gitea " + event + " " + p.Repository.FullName + item, true
}

// verifyGiteaWebhookSignature checks the hex HMAC-SHA256 Gitea computes over
// the raw delivery body, the Gitea analogue of GitHub's
// X-Hub-Signature-256 (without the "sha256=" prefix).
func verifyGiteaWebhookSignature(payload []byte, signature, secret string) bool {
	sig, err := hex.DecodeString(strings.TrimSpace(signature))
	if err != nil || len(sig) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hmac.Equal(sig, mac.Sum(nil))
}
