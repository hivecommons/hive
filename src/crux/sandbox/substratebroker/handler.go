package substratebroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	// PushPath takes a git bundle of the kick's branch and publishes it.
	PushPath = "/v1/push"
	// PullsPath opens the kick's pull request from its pushed branch.
	PullsPath = "/v1/pulls"

	// DefaultMaxBundleBytes caps a pushed bundle.
	DefaultMaxBundleBytes int64 = 64 << 20
	// DefaultWriteTimeout bounds one request from acquiring the kick to the
	// Writer's answer, including the time to read the bundle.
	DefaultWriteTimeout = 10 * time.Minute
	maxPRRequestBytes   = 256 << 10

	// RepoParam and BranchParam name the write target on a push; they must
	// equal the kick's own, so an actor cannot aim a write anywhere else.
	RepoParam   = "repo"
	BranchParam = "branch"
)

// TokenVerifier is the slice of Verifier the handler needs.
type TokenVerifier interface {
	Verify(ctx context.Context, raw string) (Identity, error)
}

// HandlerOptions configure the broker's HTTP handler.
type HandlerOptions struct {
	Verifier TokenVerifier
	Registry *Registry
	// RequireGatewaySVID refuses every request whose TLS client certificate
	// is not GatewaySPIFFEID (CheckGatewaySVID). Off by default.
	RequireGatewaySVID bool
	GatewaySPIFFEID    string
	// MaxBundleBytes caps a push body; zero is DefaultMaxBundleBytes.
	MaxBundleBytes int64
	// WriteTimeout bounds one write; zero is DefaultWriteTimeout.
	WriteTimeout time.Duration
	Logger       *slog.Logger
}

// Response is the JSON body of every broker answer.
type Response struct {
	OK     bool        `json:"ok"`
	Error  string      `json:"error,omitempty"`
	Push   *PushResult `json:"push,omitempty"`
	PR     *PRResult   `json:"pr,omitempty"`
	Branch string      `json:"branch,omitempty"`
}

type handler struct {
	opts HandlerOptions
}

// NewHandler returns the broker's handler. It refuses to build without a
// verifier and a registry, and with the gateway check on but no identity.
func NewHandler(opts HandlerOptions) (http.Handler, error) {
	if opts.Verifier == nil || opts.Registry == nil {
		return nil, errors.New("substrate broker: a verifier and a registry are required")
	}
	if opts.RequireGatewaySVID && strings.TrimSpace(opts.GatewaySPIFFEID) == "" {
		return nil, errors.New("substrate broker: require_gateway_svid needs gateway_spiffe_id")
	}
	if opts.MaxBundleBytes <= 0 {
		opts.MaxBundleBytes = DefaultMaxBundleBytes
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = DefaultWriteTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &handler{opts: opts}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	serveInstrumented(w, r, h.serve)
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != PushPath && r.URL.Path != PullsPath {
		h.refuse(w, r, http.StatusNotFound, "not found", nil)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.refuse(w, r, http.StatusMethodNotAllowed, "POST only", nil)
		return
	}
	if h.opts.RequireGatewaySVID {
		if err := CheckGatewaySVID(r.TLS, h.opts.GatewaySPIFFEID); err != nil {
			h.refuse(w, r, http.StatusForbidden, "the request did not come through the egress gateway", err)
			return
		}
	}
	raw, err := BearerToken(r)
	if err != nil {
		h.refuse(w, r, http.StatusUnauthorized, "no actor identity", err)
		return
	}
	id, err := h.opts.Verifier.Verify(r.Context(), raw)
	if err != nil {
		h.refuse(w, r, http.StatusUnauthorized, "the actor identity did not verify", err)
		return
	}
	kick, done, err := h.opts.Registry.acquire(id)
	if err != nil {
		h.refuse(w, r, http.StatusForbidden, "no live kick for this actor", err)
		return
	}
	defer done()
	// The write target is the kick's, never the actor's choice: a request
	// that names any other repository or branch is refused outright.
	if repo := r.URL.Query().Get(RepoParam); !strings.EqualFold(strings.TrimSpace(repo), kick.Repo) {
		h.refuse(w, r, http.StatusForbidden, fmt.Sprintf("this kick may only write to %s", kick.Repo), fmt.Errorf("repo %q out of scope for %s/%s", repo, id.Atespace, id.Name))
		return
	}
	if branch := strings.TrimPrefix(r.URL.Query().Get(BranchParam), "refs/heads/"); branch != kick.Branch {
		h.refuse(w, r, http.StatusForbidden, fmt.Sprintf("this kick may only write to branch %s", kick.Branch), fmt.Errorf("branch %q out of scope for %s/%s", branch, id.Atespace, id.Name))
		return
	}
	// The write runs until the first of: the request ends, the write
	// timeout, or the kick is released.
	ctx, cancel := context.WithTimeout(r.Context(), h.opts.WriteTimeout)
	defer cancel()
	stop := context.AfterFunc(kick.ctx, cancel)
	defer stop()
	if err := kick.lockWrite(ctx); err != nil {
		h.refuse(w, r, http.StatusServiceUnavailable, "the kick ended or another write took too long", err)
		return
	}
	defer kick.unlockWrite()
	r = r.WithContext(ctx)
	switch r.URL.Path {
	case PushPath:
		h.push(w, r, kick)
	case PullsPath:
		h.pulls(w, r, kick)
	}
}

func (h *handler) push(w http.ResponseWriter, r *http.Request, kick *liveKick) {
	body := http.MaxBytesReader(w, r.Body, h.opts.MaxBundleBytes)
	res, err := kick.Writer.Push(r.Context(), body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.refuse(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("the bundle is larger than %d bytes", h.opts.MaxBundleBytes), err)
			return
		}
		h.refuse(w, r, http.StatusUnprocessableEntity, PublicReason(err), err)
		return
	}
	h.opts.Logger.Info("substrate broker: branch pushed for actor", "actor", kick.Atespace+"/"+kick.Name, "repo", kick.Repo, "branch", res.Branch, "sha", res.SHA)
	writeJSON(w, http.StatusOK, Response{OK: true, Push: &res, Branch: kick.Branch})
}

func (h *handler) pulls(w http.ResponseWriter, r *http.Request, kick *liveKick) {
	var req PRRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPRRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.refuse(w, r, http.StatusBadRequest, "the body must be {\"title\": ..., \"body\": ...}", err)
		return
	}
	res, err := kick.Writer.OpenPR(r.Context(), req)
	if err != nil {
		h.refuse(w, r, http.StatusUnprocessableEntity, PublicReason(err), err)
		return
	}
	h.opts.Logger.Info("substrate broker: pull request opened for actor", "actor", kick.Atespace+"/"+kick.Name, "repo", kick.Repo, "number", res.Number)
	writeJSON(w, http.StatusOK, Response{OK: true, PR: &res, Branch: kick.Branch})
}

// refuse answers status with a short, hive-written reason and logs the
// cause with URL userinfo removed. The token is never logged.
func (h *handler) refuse(w http.ResponseWriter, r *http.Request, status int, reason string, cause error) {
	attrs := []any{"path", r.URL.Path, "status", status, "reason", reason}
	if cause != nil {
		attrs = append(attrs, "cause", urlUserinfo.ReplaceAllString(cause.Error(), "${1}[REDACTED]@"))
	}
	h.opts.Logger.Warn("substrate broker: request refused", attrs...)
	writeJSON(w, status, Response{OK: false, Error: reason})
}

// urlUserinfo matches the userinfo of a URL (scheme://user:pass@host), which
// git and HTTP errors can carry.
var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)

func writeJSON(w http.ResponseWriter, status int, v Response) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
