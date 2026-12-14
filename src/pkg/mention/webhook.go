package mention

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	githubSignatureHeader = "X-Hub-Signature-256"
	githubEventHeader     = "X-GitHub-Event"
	webhookMaxBody        = 256 << 10
	webhookDefaultMinGap  = 30 * time.Second
)

type WebhookPoller interface {
	PollRepo(context.Context, string)
}

type WebhookReceiver struct {
	secret      func() string
	repos       func() []string
	repoOwner   func() string
	poller      WebhookPoller
	minInterval time.Duration
	logger      *slog.Logger
	now         func() time.Time

	mu       sync.Mutex
	lastPoll map[string]time.Time
}

// NewWebhookReceiver builds the receiver behind the standalone
// /api/github/mentions/webhook endpoint, which verifies X-Hub-Signature-256
// with the mention secret.
func NewWebhookReceiver(secret func() string, poller WebhookPoller, minInterval time.Duration, logger *slog.Logger) *WebhookReceiver {
	w := newWebhookReceiver(secret, poller, minInterval, logger)
	if secret == nil || strings.TrimSpace(secret()) == "" {
		w.logger.Warn("mention: webhook accelerator secret is not configured; deliveries will be ignored")
	}
	return w
}

// NewVerifiedEventReceiver builds a receiver that only takes deliveries the
// caller already verified (HandleVerifiedEvent), such as the main GitHub App
// webhook (hivecommons/hive#21459). It has no secret, so ServeHTTP drops
// every delivery.
func NewVerifiedEventReceiver(poller WebhookPoller, minInterval time.Duration, logger *slog.Logger) *WebhookReceiver {
	return newWebhookReceiver(nil, poller, minInterval, logger)
}

func newWebhookReceiver(secret func() string, poller WebhookPoller, minInterval time.Duration, logger *slog.Logger) *WebhookReceiver {
	if logger == nil {
		logger = slog.Default()
	}
	if minInterval <= 0 {
		minInterval = webhookDefaultMinGap
	}
	return &WebhookReceiver{
		secret:      secret,
		poller:      poller,
		minInterval: minInterval,
		logger:      logger,
		now:         time.Now,
		lastPoll:    map[string]time.Time{},
	}
}

func (w *WebhookReceiver) SetReposFunc(f func() []string) {
	w.repos = f
}

// SetRepoOwnerFunc supplies the config's `org`, which qualifies bare `repos:`
// entries when matching a delivery's `owner/name`.
func (w *WebhookReceiver) SetRepoOwnerFunc(f func() string) {
	w.repoOwner = f
}

func (w *WebhookReceiver) SetClock(f func() time.Time) {
	w.now = f
}

func (w *WebhookReceiver) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, webhookMaxBody))
	if err != nil {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if !w.verify(body, r.Header.Get(githubSignatureHeader)) {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	w.HandleVerifiedEvent(r.Header.Get(githubEventHeader), body)
	rw.WriteHeader(http.StatusNoContent)
}

// HandleVerifiedEvent schedules a poll of the delivery's repository when it
// is a mention-bearing event for a configured repo and the per-repo min-gap
// allows it. The caller MUST have verified the delivery's signature: this
// skips HMAC verification. The poll applies the usual authorization and
// dedup, so a delivery only ever speeds up what polling would find. It
// reports whether a poll was scheduled.
func (w *WebhookReceiver) HandleVerifiedEvent(event string, body []byte) bool {
	if w == nil || w.poller == nil {
		return false
	}
	repo, ok := webhookRepo(event, body)
	if ok {
		repo, ok = w.configuredRepo(repo)
	}
	if !ok || !w.admit(repo) {
		return false
	}
	go w.poller.PollRepo(context.Background(), repo)
	return true
}

func (w *WebhookReceiver) configuredRepo(repo string) (string, bool) {
	if w == nil || w.repos == nil {
		return repo, strings.TrimSpace(repo) != ""
	}
	owner := ""
	if w.repoOwner != nil {
		owner = w.repoOwner()
	}
	// The configured spelling is returned: the poller and its watermarks are
	// keyed by it.
	for _, configured := range w.repos() {
		if RepoMatches(configured, repo, owner) {
			return strings.TrimSpace(configured), true
		}
	}
	return "", false
}

func (w *WebhookReceiver) verify(body []byte, signature string) bool {
	if w == nil || w.secret == nil {
		return false
	}
	secret := strings.TrimSpace(w.secret())
	if secret == "" {
		return false
	}
	sig := strings.TrimSpace(signature)
	if !strings.HasPrefix(sig, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

func (w *WebhookReceiver) admit(repo string) bool {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if last := w.lastPoll[repo]; !last.IsZero() && now.Sub(last) < w.minInterval {
		w.logger.Debug("mention: webhook accelerator coalesced", "repo", repo)
		return false
	}
	w.lastPoll[repo] = now
	return true
}

func webhookRepo(event string, body []byte) (string, bool) {
	switch event {
	case "issue_comment", "pull_request_review_comment", "issues":
	default:
		return "", false
	}
	var payload struct {
		Action     string `json:"action"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", false
	}
	if (event == "issues" && payload.Action != "opened") || (event != "issues" && payload.Action != "created") {
		return "", false
	}
	repo := strings.TrimSpace(payload.Repository.FullName)
	return repo, repo != ""
}
